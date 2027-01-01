// Package agents is the Control Plane's side of the Agents' connections (Q20, Q22, Q28): it authenticates each one by
// a signed challenge, enrolls an Agent that brings an invite, and holds an unapproved Agent's connection without
// sending it anything until an admin approves its key. Two live connections with one key lock the Host (Q75); an
// admin rotates an Agent's key (Q76) or revokes it by deleting the Host.
package agents

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"filippo.io/age"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/importer"
	"github.com/obleey/omegacd/internal/logging"
	agentv1 "github.com/obleey/omegacd/internal/proto/agent/v1"
	"github.com/obleey/omegacd/internal/version"
	"github.com/obleey/omegacd/internal/wire"
)

// ChallengePrefix comes before the nonce in what an Agent signs, RotatePrefix before its new public key: its key signs
// nothing else that could pass for either.
const (
	ChallengePrefix = "omegacd-agent-v1 challenge\n"
	RotatePrefix    = "omegacd-agent-v1 rotate\n"
)

// authTimeout bounds how long a connection may take to authenticate, aliveTimeout how long a connection may take to
// answer the ping that decides whether a second one with its key is a duplicate, rotateTimeout a key rotation.
var (
	authTimeout   = 30 * time.Second // tests wait less
	aliveTimeout  = 5 * time.Second
	rotateTimeout = 30 * time.Second
)

// What a connection may send before it answered the challenge: anyone may open one, so a few small messages (an
// Agent's Hello, Enroll and answer, or why it refused), not the 8 MiB frames an authenticated one may.
const (
	preAuthFrame  = 64 << 10
	preAuthFrames = 4
)

// ErrNotApproved: the Host's Agent is connected but waits for approval; nothing is sent to it (Q28, Q74).
var ErrNotApproved = errors.New("its Agent is not approved yet")

// ErrOffline: no Agent of the Host is connected.
var ErrOffline = errors.New("its Agent is not connected")

// ErrDisconnected: the Agent's connection dropped during a Sync; the Agent finishes it and reports through its outbox
// on reconnect (Q93).
var ErrDisconnected = errors.New("its Agent disconnected during the Sync")

type Hub struct {
	store     domain.Store
	log       *slog.Logger
	noMachine sync.Map         // Hosts whose Agent sent no machine, said once (Q383)
	now       func() time.Time // tests move it
	version   string           // this Control Plane's, which Agents' versions are checked against (Q41)
	// Blob is a file's content by its sha256 (hex), as the Source Server rendered it: what Agents ask for
	Blob func(ctx context.Context, hash string) ([]byte, error)
	// Reported is told an Application's Sync Operations changed by an Agent's report (M3-06); may be nil
	Reported func(ctx context.Context, app string)
	// Resynced is told a Host's Agent sent its checksums (Q78): each Application it runs with its deployed tree's
	// checksum (hex), and the Sync Operations still going (deploying on it, or sent and not reported yet). Syncs
	// waiting for the Host can go (Q81), the Applications the Control Plane doesn't know are listed (Q118), and one
	// created over an app it runs at the target is taken over (Q119); may be nil
	Resynced func(ctx context.Context, host string, apps map[string]string, active []uint64)
	// Removed is told an Agent reported, from its outbox, an Application removed (Q83); may be nil
	Removed func(ctx context.Context, host, app string)
	// SyncFile reports whether hash is a file of a Sync still Running on host (Q484): an Agent whose connection dropped
	// mid-Sync asks again over the next one, which wasn't sent that Desired State; may be nil
	SyncFile func(ctx context.Context, host, hash string) bool
	// Progress is told of a Sync's progress on an Agent (Q87); may be nil
	Progress func(ctx context.Context, app string, p domain.ProgressEvent)
	// Status is told an Application's report from its Agent was stored (M4-02); may be nil
	Status func(ctx context.Context, app string)
	// HostChanged is told a Host changed: its Agent enrolled, said Hello, connected or left, was approved, locked,
	// unlocked, rotated its key, or the Host's allowlist changed (Q153); may be nil
	HostChanged func(ctx context.Context, host string)

	mu    sync.Mutex
	conns map[string]*session // by Host
	// connections still authenticating, by addressKey: anyone may open one, so one address gets a few (Q566)
	authenticating map[string]int

	// every connection's session, which Close waits for: a session ends recording its Agent leaving, in the store
	sessions  sync.WaitGroup
	closing   chan struct{}
	closeOnce sync.Once
}

type session struct {
	conn     *wire.Conn
	at       domain.AgentConnection
	approved chan struct{} // closed once approved
	once     sync.Once

	mu      sync.Mutex
	key     []byte           // the key it authenticated with; a rotation's signature must be by it
	rotated chan rotateReply // an admin's rotation waiting for the Agent's KeyRotation
	// deploys waiting for their SyncOperationReport, by op; files, the blobs this Agent was sent Desired States with:
	// all it may ask for, so no Host reads another's files by guessing hashes
	deploys map[uint64]chan *agentv1.SyncOperationReport
	removes map[uint64]chan *agentv1.AppRemoved // RemoveApps waiting for their answer, by envelope id
	logs    map[uint64]chan *agentv1.LogChunk   // LogsRequests being answered, by envelope id
	diffs   map[uint64]chan *agentv1.DiffResult // DiffRequests waiting for their answer, by envelope id
	imports map[uint64]importWait               // ImportRequests being answered, by envelope id
	version string                              // the Agent's, from its Hello
	sent    map[uint64]*agentv1.DesiredState    // in flight, by op: a resync re-sends one the Agent doesn't have
	files   map[string]bool
}

// importWait is an Import reading its answers; stop is closed once it no longer does, so the reader never waits on it.
type importWait struct {
	answers chan *agentv1.ImportResult
	stop    chan struct{}
}

type rotateReply struct {
	fingerprint string
	err         error
}

func New(store domain.Store, log *slog.Logger) *Hub {
	return &Hub{store: store, log: cmp.Or(log, logging.Discard), now: time.Now, version: version.String(), conns: map[string]*session{},
		authenticating: map[string]int{}, closing: make(chan struct{})}
}

// maxAuthenticating is how many connections one address may have authenticating at once: an honest Agent takes
// milliseconds, so many Agents behind one NAT reconnecting together stay well under it (Q566).
const maxAuthenticating = 16

// addressKey is what an address counts as: an IPv6 one by its /64, which one client usually holds whole.
func addressKey(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	ip = ip.Unmap()
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.Prefix(64) // a valid IPv6 address always has one
	return p.String()
}

// startAuthenticating takes one of addr's slots, if it has one free; done gives it back, once.
func (h *Hub) startAuthenticating(addr string) (done func(), ok bool) {
	k := addressKey(addr)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.authenticating[k] >= maxAuthenticating {
		return nil, false
	}
	h.authenticating[k]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.authenticating[k]--; h.authenticating[k] == 0 {
			delete(h.authenticating, k)
		}
	}, true
}

// changed tells HostChanged, if set, that host changed.
func (h *Hub) changed(ctx context.Context, host string) {
	if h.HostChanged != nil {
		h.HostChanged(ctx, host)
	}
}

// Close ends every Agent connection and returns once their sessions are over, each having recorded its Agent leaving:
// the server calls it after the HTTP server stopped and before the store closes (a hijacked connection outlives
// http.Server.Shutdown).
func (h *Hub) Close() {
	h.closeOnce.Do(func() { close(h.closing) })
	h.sessions.Wait()
	h.log.Debug("every agent session ended")
}

// ServeHTTP is /api/agents/v1/connect.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.sessions.Add(1)
	defer h.sessions.Done()
	addr := clientIP(r)
	done, ok := h.startAuthenticating(addr)
	if !ok {
		h.log.Warn("agent connection refused: too many authenticating from its address", "remote", addr)
		http.Error(w, "too many connections authenticating from this address", http.StatusTooManyRequests)
		return
	}
	c, err := wire.Accept(w, r)
	if err != nil {
		done()
		h.log.Warn("agent connection", "err", err)
		return
	}
	defer c.Close()
	go func() {
		select {
		case <-h.closing: // the server is stopping
			c.Close()
		case <-c.Done():
		}
	}()
	ctx := r.Context()
	host, key, hello, enrolled, err := h.authenticate(ctx, c, addr)
	if err == nil {
		ctx = logging.With(ctx, "host", host.Name)
		err = allowed(host, addr)
	}
	at := connection(addr, hello, h.now())
	// a lock first: a connection refused or locking the Host never records its facts as the Host's (Q377)
	if err == nil {
		err = h.admit(ctx, host, at)
	}
	if err == nil {
		err = h.checkVersion(ctx, host, addr, hello)
	}
	if err != nil {
		h.log.WarnContext(ctx, "agent refused", "remote", addr, "err", err)
		go func() { // reading finds the Agent hanging up
			for {
				if _, err := c.Recv(ctx); err != nil {
					return
				}
			}
		}()
		refuse(ctx, c, 0, err)
		done() // closed: a refused connection holds its address's slot until then (Q572)
		return
	}
	done()             // admitted: the slot is free for the next
	c.ResetReadLimit() // a Desired State, a blob's chunks
	s := &session{conn: c, at: at, approved: make(chan struct{}), key: key,
		deploys: map[uint64]chan *agentv1.SyncOperationReport{}, removes: map[uint64]chan *agentv1.AppRemoved{}, logs: map[uint64]chan *agentv1.LogChunk{},
		diffs: map[uint64]chan *agentv1.DiffResult{}, imports: map[uint64]importWait{}, version: hello.AgentVersion, sent: map[uint64]*agentv1.DesiredState{}, files: map[string]bool{}}
	if host.Approved {
		s.once.Do(func() { close(s.approved) })
	}
	h.mu.Lock()
	h.conns[host.Name] = s
	h.mu.Unlock()
	// an approval between authenticating and the line above found no session to tell: read it again
	if now, err := h.store.GetHost(ctx, host.Name); err == nil && now.Approved && now.Fingerprint == domain.Fingerprint(key) {
		s.once.Do(func() { close(s.approved) })
	}
	defer func() {
		h.mu.Lock()
		gone := h.conns[host.Name] == s
		if gone {
			delete(h.conns, host.Name)
		}
		h.mu.Unlock()
		if gone { // "offline since" (Q38)
			if err := h.store.AgentLeft(context.WithoutCancel(ctx), host.Name, h.now()); errors.Is(err, domain.ErrNotFound) {
				h.log.DebugContext(ctx, "the agent left a Host renamed or deleted meanwhile")
			} else if err != nil {
				h.log.ErrorContext(ctx, "record the agent leaving", "err", err)
			}
			h.changed(context.WithoutCancel(ctx), host.Name)
		}
	}()
	fingerprint := domain.Fingerprint(key)
	h.log.InfoContext(ctx, "agent connected", "fingerprint", fingerprint, "approved", host.Approved, "remote", addr)
	h.changed(ctx, host.Name)
	status(ctx, c, 0, host.Name, fingerprint, host.Approved, enrolled) // sends queue: a closed connection is the reads' to log
	go func() {
		select {
		case <-s.approved:
			if !host.Approved {
				h.log.InfoContext(ctx, "agent approved", "fingerprint", fingerprint)
				status(ctx, c, 0, host.Name, fingerprint, true, false)
			}
		case <-c.Done():
		}
	}()
	for { // reads answer the pings; what else an Agent sends is handled from M3-06 and M4 on
		e, err := c.Recv(ctx)
		if err != nil {
			h.log.InfoContext(ctx, "agent disconnected", "err", err)
			return
		}
		select {
		case <-s.approved:
		default: // nothing an Agent says counts before an admin approved it (Q28)
			h.log.DebugContext(ctx, "an envelope from an Agent not approved yet: ignored", "id", e.Id, "body", fmt.Sprintf("%T", e.Body))
			continue
		}
		switch {
		case e.GetKeyRotation() != nil:
			h.rotated(ctx, host.Name, s, e.Id, e.GetKeyRotation())
		case e.GetBlobRequest() != nil:
			go h.serveBlobs(ctx, host.Name, s, e.Id, e.GetBlobRequest())
		case e.GetSyncOperationReport() != nil:
			r := e.GetSyncOperationReport()
			s.mu.Lock()
			wait := s.deploys[r.Op]
			delete(s.deploys, r.Op)
			s.mu.Unlock()
			if wait != nil {
				wait <- r
			}
		case e.GetAppRemoved() != nil:
			s.mu.Lock()
			wait := s.removes[e.ReplyTo]
			delete(s.removes, e.ReplyTo)
			s.mu.Unlock()
			if wait != nil {
				wait <- e.GetAppRemoved()
			}
		case e.GetRegistryAuthRequest() != nil:
			go h.registryAuth(ctx, host.Name, s, e.Id, e.GetRegistryAuthRequest())
		case e.GetDiffResult() != nil:
			s.mu.Lock()
			wait := s.diffs[e.ReplyTo]
			delete(s.diffs, e.ReplyTo)
			s.mu.Unlock()
			if wait != nil {
				wait <- e.GetDiffResult()
			}
		case e.GetImportResult() != nil:
			s.mu.Lock()
			w, ok := s.imports[e.ReplyTo]
			s.mu.Unlock()
			if ok {
				select {
				case w.answers <- e.GetImportResult():
				case <-w.stop:
				case <-ctx.Done():
				}
			}
		case e.GetStatusReport() != nil:
			h.status(ctx, host.Name, e.GetStatusReport())
		case e.GetLogChunk() != nil:
			s.mu.Lock()
			out := s.logs[e.ReplyTo]
			s.mu.Unlock()
			if out != nil {
				select {
				case out <- e.GetLogChunk():
				case <-ctx.Done():
				}
			}
		case e.GetSyncProgress() != nil:
			if p := e.GetSyncProgress(); h.Progress != nil && h.ownApp(ctx, host.Name, p.App) {
				h.Progress(ctx, p.App, domain.ProgressEvent{OpID: int64(p.Op), Resource: p.Resource, Status: p.Status, Text: p.Text})
			}
		case e.GetOutboxEntry() != nil:
			h.outbox(ctx, host.Name, s, e.GetOutboxEntry())
		case e.GetResync() != nil:
			h.resync(ctx, host.Name, s, e.GetResync())
		default: // a newer Agent's, or an answer to a request no longer waiting (Q144)
			h.log.DebugContext(ctx, "an envelope the hub doesn't handle: ignored", "id", e.Id, "replyTo", e.ReplyTo, "body", fmt.Sprintf("%T", e.Body))
		}
	}
}

type clientIPKey struct{}

// ownApp reports whether app is one of host's Applications: an Agent speaks only for its own (Q28).
func (h *Hub) ownApp(ctx context.Context, host, app string) bool {
	a, err := h.store.GetApp(ctx, app)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		h.log.ErrorContext(ctx, "look up the Application an Agent reports on", "app", app, "err", err)
		return false
	}
	if err != nil || a.Host != host {
		h.log.DebugContext(ctx, "an Agent's word on an Application not of its Host: ignored", "app", app)
		return false
	}
	return true
}

// WithClientIP gives the hub the client's address as the API worked it out: behind trusted proxies, from
// X-Forwarded-For (OMEGACD_TRUSTED_PROXIES).
func WithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPKey{}, ip)
}

func clientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(clientIPKey{}).(string); ok {
		return ip
	}
	addr, _, _ := net.SplitHostPort(r.RemoteAddr)
	return addr
}

// allowed refuses an address outside the Host's allowlist (Q28), whatever key it holds.
func allowed(host domain.Host, addr string) error {
	if len(host.AllowIPs) == 0 {
		return nil
	}
	prefixes, err := domain.ParsePrefixes(host.AllowIPs)
	if err != nil {
		return err
	}
	if a, err := netip.ParseAddr(addr); err == nil {
		for _, p := range prefixes {
			if p.Contains(a.Unmap()) {
				return nil
			}
		}
	}
	return fmt.Errorf("Host %s's Agent may connect only from %s, not from %s", host.Name, strings.Join(host.AllowIPs, ", "), addr)
}

// SetAllowlist limits where the Host's Agent may connect from (CIDRs or IPs; none: anywhere). A live connection from
// outside the new list is closed.
func (h *Hub) SetAllowlist(ctx context.Context, host string, cidrs []string) ([]string, error) {
	prefixes, err := domain.ParsePrefixes(cidrs)
	if err != nil {
		return nil, err
	}
	list := []string{}
	for _, p := range prefixes {
		list = append(list, p.String())
	}
	if err := h.store.SetAllowIPs(ctx, host, list); err != nil {
		return nil, err
	}
	h.log.InfoContext(ctx, "host allowlist", "host", host, "allow", list)
	h.changed(ctx, host)
	if s := h.session(host); s != nil {
		if err := allowed(domain.Host{Name: host, AllowIPs: list}, s.at.Address); err != nil {
			h.log.WarnContext(ctx, "agent outside the new allowlist: disconnected", "host", host, "remote", s.at.Address)
			h.drop(ctx, host, s, err)
		}
	}
	return list, nil
}

// connection is a connection from addr with what its Agent said about its machine (nothing without a Hello).
func connection(addr string, hello *agentv1.Hello, since time.Time) domain.AgentConnection {
	return domain.AgentConnection{Address: addr, Since: since, Hostname: hello.GetHostname(), OS: hello.GetOs(), Arch: hello.GetArch(),
		Engine: hello.GetEngine(), EngineVersion: hello.GetEngineVersion(), Rootless: hello.GetRootless(), WorkDir: hello.GetWorkDir()}
}

// machineTaken is why an Agent on a machine another Host's Agent runs on is refused (Q383).
func machineTaken(host string) error {
	return fmt.Errorf("this machine already runs the Agent of Host %s: one Agent per machine (Q383)", host)
}

// machineFree refuses an Agent on a machine where another Host's Agent runs (Q383); one without a machine (macOS, an
// older Agent) isn't checked, said once per Host.
func (h *Hub) machineFree(ctx context.Context, host string, hello *agentv1.Hello) error {
	if hello.GetMachine() == "" {
		if _, said := h.noMachine.LoadOrStore(host, true); !said {
			h.log.InfoContext(ctx, "the Agent sent no machine ID: one Agent per machine not checked for it (Q383)")
		}
		return nil
	}
	other, err := h.store.HostByMachine(ctx, hello.Machine)
	h.log.DebugContext(ctx, "machine", "machine", hello.Machine, "host", other, "err", err)
	if err == nil && other != host {
		return machineTaken(other)
	}
	return nil
}

// checkVersion records what the admitted Agent said about itself and its machine, and refuses a version this Control
// Plane doesn't serve (Q41), or an Agent on another Host's machine (Q383). A refused one changes only the version and
// why on the Host's record: the machine's facts stay those of the last Agent served (Q377).
func (h *Hub) checkVersion(ctx context.Context, host domain.Host, addr string, hello *agentv1.Hello) error {
	if hello == nil {
		return errors.New("the Agent sent no Hello before its challenge response")
	}
	err := compatible(h.version, hello.AgentVersion)
	if err == nil {
		err = h.machineFree(ctx, host.Name, hello)
	}
	info := domain.AgentInfo{Version: hello.AgentVersion, Protocol: hello.ProtocolVersion, Hostname: hello.Hostname,
		OS: hello.Os, Arch: hello.Arch, Engine: hello.Engine, EngineVersion: hello.EngineVersion, Rootless: hello.Rootless,
		Address: addr, WorkDir: hello.WorkDir, WorkDirAllow: hello.WorkDirAllow, SeenAt: h.now(), Outdated: err == nil && outdated(h.version, hello.AgentVersion)}
	if err != nil {
		if host.Agent != nil {
			info = *host.Agent
			info.Version, info.Protocol, info.Outdated = hello.AgentVersion, hello.ProtocolVersion, false
		}
		info.Refused = err.Error()
	}
	if rerr := h.store.RecordAgent(ctx, host.Name, info); rerr != nil {
		h.log.ErrorContext(ctx, "record the agent", "err", rerr)
	}
	if err == nil && hello.Machine != "" {
		if merr := h.store.SetHostMachine(ctx, host.Name, hello.Machine); merr != nil {
			h.log.ErrorContext(ctx, "record the agent's machine", "err", merr)
		}
	}
	h.changed(ctx, host.Name) // its version, engine, or why it was refused
	return err
}

// admit refuses a locked Host, and locks one whose Agent is connected and still answers: two live connections with one
// key mean a copied key (Q28, Q75). A connection that doesn't answer is a dead one the new connection replaces (a
// network change, a restarted Agent).
func (h *Hub) admit(ctx context.Context, host domain.Host, at domain.AgentConnection) error {
	addr := at.Address
	locked := func(conns []domain.AgentConnection) error {
		var at []string
		for _, c := range conns {
			at = append(at, c.Address+" since "+c.Since.Format(time.RFC3339))
		}
		return fmt.Errorf("Host %s is locked: two connections used its key at once (%s); an admin unlocks it, or "+
			"revokes it and adds it again", host.Name, strings.Join(at, ", "))
	}
	if len(host.Locked) > 0 {
		return locked(host.Locked)
	}
	old := h.session(host.Name)
	if old == nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, aliveTimeout)
	defer cancel()
	if err := old.conn.Ping(pctx); err != nil {
		h.log.InfoContext(ctx, "agent reconnected: its old connection is gone", "old", old.at.Address, "err", err)
		old.conn.Close()
		return nil
	}
	conns := []domain.AgentConnection{old.at, at} // each with its own machine's facts, to tell the Host's from a copy (Q377)
	if err := h.store.LockHost(ctx, host.Name, conns); err != nil {
		return err
	}
	h.changed(ctx, host.Name)
	h.log.ErrorContext(ctx, "two live connections with one Host's key: the Host is locked until an admin unlocks or "+
		"revokes it", "first", old.at.Address, "second", addr)
	err := locked(conns)
	h.drop(ctx, host.Name, old, err)
	return err
}

// refuse sends err (as the answer to replyTo, if not 0) and waits for the Agent to hang up: closing first could drop
// the error.
func refuse(ctx context.Context, c *wire.Conn, replyTo uint64, err error) {
	c.Send(ctx, &agentv1.Envelope{ReplyTo: replyTo, Body: &agentv1.Envelope_Error{Error: &agentv1.Error{Message: err.Error()}}})
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
	}
	c.Close()
}

func status(ctx context.Context, c *wire.Conn, replyTo uint64, host, fingerprint string, approved, enrolledNow bool) error {
	return c.Send(ctx, &agentv1.Envelope{ReplyTo: replyTo, Body: &agentv1.Envelope_EnrollmentStatus{EnrollmentStatus: &agentv1.EnrollmentStatus{
		Host: host, Approved: approved, Fingerprint: fingerprint, EnrolledNow: enrolledNow}}})
}

// authenticate sends a fresh challenge and returns the Host whose key signed it, the key and the Agent's Hello,
// enrolling the key first when the Agent brings an invite (enrolled: it did, just now) from an address its Host allows.
func (h *Hub) authenticate(ctx context.Context, c *wire.Conn, addr string) (domain.Host, []byte, *agentv1.Hello, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	nonce := make([]byte, 32)
	rand.Read(nonce)
	cp, err := h.store.ControlPlaneID(ctx)
	if err != nil {
		return domain.Host{}, nil, nil, false, err
	}
	// sends queue: a closed connection is the Recv's below to report
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Challenge{Challenge: &agentv1.Challenge{Nonce: nonce, ControlPlane: cp}}})
	// before the challenge is answered anyone may be talking: a few small frames, not 8 MiB ones
	c.SetReadLimit(preAuthFrame) // lifted once the connection is admitted
	var enroll *agentv1.Enroll
	var hello *agentv1.Hello
	for frames := 1; ; frames++ {
		if frames > preAuthFrames {
			return domain.Host{}, nil, nil, false, fmt.Errorf("%w: more than %d messages before the challenge's answer", domain.ErrInvalid, preAuthFrames)
		}
		e, err := c.Recv(ctx)
		if err != nil {
			return domain.Host{}, nil, nil, false, err
		}
		switch {
		case e.GetHello() != nil:
			hello = e.GetHello()
		case e.GetEnroll() != nil:
			enroll = e.GetEnroll()
		case e.GetRefused() != nil: // an Agent another Control Plane approved (Q340): shown on the Host its invite is for
			r := e.GetRefused()
			why := fmt.Sprintf("its Agent belongs to another OmegaCD (%s) and refused this one; only reinstalled with an "+
				"empty state dir does it enroll here", r.ControlPlane)
			if r.Invite != "" {
				if host, err := h.store.RefuseInvite(ctx, r.Invite, why); err == nil {
					h.changed(ctx, host)
				}
			}
			return domain.Host{}, nil, nil, false, fmt.Errorf("an Agent refused this Control Plane: %s", why)
		case e.GetChallengeResponse() != nil:
			r := e.GetChallengeResponse()
			if len(r.PublicKey) != ed25519.PublicKeySize ||
				!ed25519.Verify(r.PublicKey, append([]byte(ChallengePrefix), nonce...), r.Signature) {
				return domain.Host{}, nil, nil, false, errors.New("the challenge's signature doesn't verify")
			}
			host, err := h.store.HostBySigningKey(ctx, r.PublicKey)
			var revoked domain.RevokedError
			if errors.As(err, &revoked) && enroll == nil {
				return host, nil, nil, false, err // its Host was deleted: said first (Q378)
			}
			if enroll == nil || !errors.Is(err, domain.ErrNotFound) { // an enrolled key needs no invite, even if it brings one
				if errors.Is(err, domain.ErrNotFound) {
					return host, nil, nil, false, fmt.Errorf("no Host has the key %s: enroll with an invite (OMEGACD_AGENT_INVITE)", domain.Fingerprint(r.PublicKey))
				}
				return host, r.PublicKey, hello, false, err
			}
			// its Host Key is what secrets and registry credentials get encrypted to: a wrong one would fail them all later
			if _, err := age.ParseX25519Recipient(enroll.AgeRecipient); err != nil {
				return domain.Host{}, nil, nil, false, fmt.Errorf("the Host Key %q isn't an age recipient: %w", enroll.AgeRecipient, err)
			}
			// one Agent per machine (Q383): refused before the invite is used, said on the Host it's for
			if other, merr := h.store.HostByMachine(ctx, hello.GetMachine()); merr == nil {
				why := machineTaken(other)
				if invited, rerr := h.store.RefuseInvite(ctx, enroll.Invite, why.Error()); rerr == nil {
					h.changed(ctx, invited)
				} else { // an invite unknown or gone: no Host to show it on
					h.log.DebugContext(ctx, "machine refusal not shown on a Host", "err", rerr)
				}
				return domain.Host{}, nil, nil, false, why
			}
			// and from outside its Host's allowlist (Q572): the invite stays unused, no key recorded
			if invited, ierr := h.store.HostByInvite(ctx, enroll.Invite); ierr != nil {
				h.log.DebugContext(ctx, "no Host for the invite before enrolling: enrolling says why", "err", ierr)
			} else if err := allowed(invited, addr); err != nil {
				return domain.Host{}, nil, nil, false, err
			}
			host, err = h.store.Enroll(ctx, enroll.Invite, r.PublicKey, enroll.AgeRecipient, h.now())
			if err != nil && revoked.Host != "" { // its used invite again: why it can't be used comes after (Q378)
				err = fmt.Errorf("%s; %w", revoked.Error(), err)
			}
			return host, r.PublicKey, hello, err == nil, err
		}
	}
}

// Approve approves the Host's Agent if fingerprint is its key's (Q28): a connected Agent hears it at once.
func (h *Hub) Approve(ctx context.Context, host, fingerprint string) error {
	if err := h.store.ApproveHost(ctx, host, fingerprint); err != nil {
		return err
	}
	if s := h.session(host); s != nil {
		s.once.Do(func() { close(s.approved) })
	}
	h.changed(ctx, host)
	return nil
}

// Unlock lets the Host's Agent connect again (Q75): the second connection had a harmless cause, such as a cloned
// machine that is gone.
func (h *Hub) Unlock(ctx context.Context, host string) error {
	if err := h.store.UnlockHost(ctx, host); err != nil {
		return err
	}
	h.log.InfoContext(ctx, "host unlocked", "host", host)
	h.changed(ctx, host)
	return nil
}

// Disconnect closes the Host's live connection: its Host was deleted, which revokes its key (Q22).
func (h *Hub) Disconnect(host string) {
	if s := h.session(host); s != nil {
		h.log.Info("agent revoked: its Host was deleted", "host", host)
		s.conn.Close()
	}
}

// Rotate has the Host's connected, approved Agent make a new signing key (Q76) and returns its fingerprint. The
// connection stays up; the next one authenticates with the new key.
func (h *Hub) Rotate(ctx context.Context, host string) (string, error) {
	s, err := h.approved(host)
	if err != nil {
		return "", err
	}
	reply := make(chan rotateReply, 1)
	s.mu.Lock()
	s.rotated = reply
	s.mu.Unlock()
	if err := s.conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_RotateKey{RotateKey: &agentv1.RotateKey{}}}); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, rotateTimeout)
	defer cancel()
	select {
	case r := <-reply:
		return r.fingerprint, r.err
	case <-s.conn.Done():
		return "", fmt.Errorf("host %s: the Agent disconnected during the rotation: %w", host, ErrOffline)
	case <-ctx.Done():
		return "", fmt.Errorf("host %s: the Agent didn't rotate its key: %w", host, ctx.Err())
	}
}

// rotated takes the Agent's new key, signed by the one it authenticated with, answers it and tells Rotate.
func (h *Hub) rotated(ctx context.Context, host string, s *session, id uint64, r *agentv1.KeyRotation) {
	s.mu.Lock()
	key, reply := s.key, s.rotated
	s.rotated = nil
	s.mu.Unlock()
	err := errors.New("no rotation was asked for")
	if reply != nil {
		err = errors.New("the new key's signature doesn't verify")
		if len(r.PublicKey) == ed25519.PublicKeySize && ed25519.Verify(key, append([]byte(RotatePrefix), r.PublicKey...), r.Signature) {
			err = h.store.RotateSigningKey(ctx, host, key, r.PublicKey)
		}
	}
	fingerprint := domain.Fingerprint(r.PublicKey)
	if err != nil {
		h.log.WarnContext(ctx, "key rotation refused", "err", err)
		s.conn.Send(ctx, &agentv1.Envelope{ReplyTo: id, Body: &agentv1.Envelope_Error{Error: &agentv1.Error{Message: err.Error()}}})
	} else {
		s.mu.Lock()
		s.key = r.PublicKey
		s.mu.Unlock()
		h.log.InfoContext(ctx, "agent key rotated", "fingerprint", fingerprint)
		status(ctx, s.conn, id, host, fingerprint, true, false)
		h.changed(ctx, host)
	}
	if reply != nil {
		reply <- rotateReply{fingerprint, err}
	}
}

// drop refuses a live session with err and forgets it now, not when its Agent hangs up: a connection right after must
// not find it (and, still answering, take it for a second live one).
func (h *Hub) drop(ctx context.Context, host string, s *session, err error) {
	h.mu.Lock()
	if h.conns[host] == s {
		delete(h.conns, host)
	}
	h.mu.Unlock()
	go refuse(ctx, s.conn, 0, err)
}

func (h *Hub) session(host string) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[host]
}

func (h *Hub) approved(host string) (*session, error) {
	s := h.session(host)
	if s == nil {
		return nil, fmt.Errorf("host %s: %w", host, ErrOffline)
	}
	select {
	case <-s.approved:
		return s, nil
	default:
		return nil, fmt.Errorf("host %s: %w", host, ErrNotApproved)
	}
}

// Deploy sends ds to the Host's Agent and waits for its report: nil once it deployed, or why it failed. ErrOffline
// and ErrNotApproved when there's no Agent to send it to; ErrDisconnected when the connection dropped meanwhile.
func (h *Hub) Deploy(ctx context.Context, host string, ds *agentv1.DesiredState) error {
	s, err := h.approved(host)
	if err != nil {
		return err
	}
	report := make(chan *agentv1.SyncOperationReport, 1)
	s.mu.Lock()
	s.deploys[ds.Op] = report
	s.sent[ds.Op] = ds
	for _, f := range ds.Files {
		s.files[hex.EncodeToString(f.Sha256)] = true
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.deploys, ds.Op)
		delete(s.sent, ds.Op)
		s.mu.Unlock()
	}()
	if err := s.conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_DesiredState{DesiredState: ds}}); err != nil {
		return fmt.Errorf("host %s: %w", host, ErrDisconnected)
	}
	select {
	case r := <-report:
		if r.Phase != string(domain.OpSucceeded) {
			return errors.New(r.Message)
		}
		return nil
	case <-s.conn.Done():
		return fmt.Errorf("host %s: %w", host, ErrDisconnected)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// outbox applies an entry the Agent recorded (offline, or when a report couldn't be sent) and acknowledges it; one
// sent again is acknowledged again and applied once (M3-06).
func (h *Hub) outbox(ctx context.Context, host string, s *session, e *agentv1.OutboxEntry) {
	if rm := e.GetAppRemoved(); rm != nil {
		applied, err := h.store.ApplyAgentRemoval(ctx, host, e.Seq, rm.App)
		if err != nil {
			h.log.ErrorContext(ctx, "apply the agent's removal", "seq", e.Seq, "err", err)
			return
		}
		h.log.InfoContext(ctx, "agent report: application removed", "seq", e.Seq, "app", rm.App, "applied", applied)
		s.conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxAck{OutboxAck: &agentv1.OutboxAck{Seq: e.Seq}}})
		if applied && h.Removed != nil {
			h.Removed(ctx, host, rm.App)
		}
		return
	}
	r := e.GetSyncOperationReport()
	if r == nil { // Q144: an Agent is never newer than its Control Plane (Q41); unacknowledged it would come back forever
		h.log.WarnContext(ctx, "outbox entry of a kind this Control Plane doesn't know: acknowledged and dropped; upgrade the Control Plane", "seq", e.Seq)
		s.conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxAck{OutboxAck: &agentv1.OutboxAck{Seq: e.Seq}}})
		return
	}
	applied, err := h.store.ApplyAgentReport(ctx, host, e.Seq, domain.AgentReport{App: r.App, Revision: r.Revision,
		Checksum: r.Checksum, Phase: domain.OpPhase(r.Phase), Message: r.Message, Trigger: r.Trigger, Op: int64(r.Op),
		At: time.Unix(e.TimeUnix, 0)})
	if err != nil { // no ack: the Agent sends it again on its next connection
		h.log.ErrorContext(ctx, "apply the agent's report", "seq", e.Seq, "err", err)
		return
	}
	h.log.InfoContext(ctx, "agent report", "seq", e.Seq, "app", r.App, "op", r.Op, "trigger", r.Trigger, "phase", r.Phase, "applied", applied)
	s.conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxAck{OutboxAck: &agentv1.OutboxAck{Seq: e.Seq}}})
	if applied && h.Reported != nil {
		h.Reported(ctx, r.App)
	}
}

// resync takes the Agent's checksums (Q78): a Desired State in flight that the Agent doesn't have was lost on the way
// and goes again; then Syncs waiting for the Host go (Resynced). It never deletes (Q91).
func (h *Hub) resync(ctx context.Context, host string, s *session, r *agentv1.Resync) {
	active := slices.Clone(r.Deploying)
	s.mu.Lock()
	var again []*agentv1.DesiredState
	for _, ds := range s.sent {
		active = append(active, ds.Op)
		if hex.EncodeToString(r.Checksums[ds.App]) != ds.Checksum {
			again = append(again, ds)
		}
	}
	s.mu.Unlock()
	for _, ds := range again {
		h.log.InfoContext(ctx, "resync: a desired state the agent lacks, again", "app", ds.App, "op", ds.Op)
		s.conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_DesiredState{DesiredState: ds}})
	}
	if h.Resynced != nil {
		apps := map[string]string{}
		for app, sum := range r.Checksums {
			apps[app] = hex.EncodeToString(sum)
		}
		h.Resynced(ctx, host, apps, active)
	}
}

// status keeps an Application's report from its Agent (M4-02): only for an Application on that Host.
func (h *Hub) status(ctx context.Context, host string, r *agentv1.StatusReport) {
	st := domain.AgentStatus{Revision: r.Revision, Health: domain.HealthStatus(r.Health), Drifted: r.Drifted,
		Message: r.Message, At: time.Unix(r.TimeUnix, 0)}
	for _, part := range []struct {
		b []byte
		v any
	}{{r.LiveState, &st.Live}, {r.Drift, &st.Drift}, {r.Details, &st.Details}} {
		if len(part.b) == 0 {
			continue
		}
		if err := json.Unmarshal(part.b, part.v); err != nil {
			h.log.WarnContext(ctx, "an agent's status report", "app", r.App, "err", err)
			return
		}
	}
	if err := h.store.SaveAgentStatus(ctx, host, r.App, st); err != nil {
		h.log.WarnContext(ctx, "keep an agent's status report", "app", r.App, "err", err)
		return
	}
	if h.Status != nil {
		h.Status(ctx, r.App)
	}
}

// Online reports whether the Host's Agent is connected now.
func (h *Hub) Online(host string) bool { return h.session(host) != nil }

// Logs writes an Application's logs from its Host's Agent to w (container: a container's ID or name, or a service;
// empty: every container), following them until ctx ends when follow is set. ErrOffline without a connected Agent.
func (h *Hub) Logs(ctx context.Context, host, app, container string, follow bool, tail int, w io.Writer) error {
	s, err := h.approved(host)
	if err != nil {
		return err
	}
	e := &agentv1.Envelope{Body: &agentv1.Envelope_LogsRequest{LogsRequest: &agentv1.LogsRequest{App: app, Service: container,
		Tail: uint32(max(tail, 0)), Follow: follow}}}
	chunks := make(chan *agentv1.LogChunk, 16)
	s.mu.Lock() // registered before the first chunk can be read
	err = s.conn.Send(ctx, e)
	s.logs[e.Id] = chunks
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.logs, e.Id)
		s.mu.Unlock()
	}()
	if err != nil {
		return fmt.Errorf("host %s: %w", host, ErrDisconnected)
	}
	for {
		select {
		case c := <-chunks:
			if c.Done {
				if c.Error != "" {
					return errors.New(c.Error)
				}
				return nil
			}
			if _, err := w.Write(c.Data); err != nil { // the viewer went away
				s.conn.Send(context.WithoutCancel(ctx), &agentv1.Envelope{ReplyTo: e.Id, Body: &agentv1.Envelope_LogsStop{LogsStop: &agentv1.LogsStop{}}})
				return err
			}
		case <-ctx.Done():
			s.conn.Send(context.WithoutCancel(ctx), &agentv1.Envelope{ReplyTo: e.Id, Body: &agentv1.Envelope_LogsStop{LogsStop: &agentv1.LogsStop{}}})
			return ctx.Err()
		case <-s.conn.Done():
			return fmt.Errorf("host %s: %w", host, ErrDisconnected)
		}
	}
}

// Diff has the Host's Agent tell how ds, a Revision not deployed yet, would change what runs (M4-11): it stages,
// decrypts and diffs it without deploying. ErrOffline and ErrNotApproved without an Agent to ask; ErrDisconnected when
// the connection dropped meanwhile.
func (h *Hub) Diff(ctx context.Context, host string, ds *agentv1.DesiredState) ([]domain.ServiceDiff, error) {
	s, err := h.approved(host)
	if err != nil {
		return nil, err
	}
	e := &agentv1.Envelope{Body: &agentv1.Envelope_DiffRequest{DiffRequest: &agentv1.DiffRequest{DesiredState: ds}}}
	answer := make(chan *agentv1.DiffResult, 1)
	s.mu.Lock() // registered before the answer can be read; its files are this Agent's to fetch
	for _, f := range ds.Files {
		s.files[hex.EncodeToString(f.Sha256)] = true
	}
	err = s.conn.Send(ctx, e)
	s.diffs[e.Id] = answer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.diffs, e.Id)
		s.mu.Unlock()
	}()
	if err != nil {
		return nil, fmt.Errorf("host %s: %w", host, ErrDisconnected)
	}
	select {
	case r := <-answer:
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		var services []domain.ServiceDiff
		if err := json.Unmarshal(r.Services, &services); err != nil {
			return nil, fmt.Errorf("host %s: the Agent's diff: %w", host, err)
		}
		return services, nil
	case <-s.conn.Done():
		return nil, fmt.Errorf("host %s: %w", host, ErrDisconnected)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Import has the Host's Agent import the Compose stacks running there (M6-05) and returns every stack's result, its
// secrets encrypted on the Host (Q230). ErrOffline and ErrNotApproved without an Agent to ask, an Agent too old to
// import says so at once (Q322); ErrDisconnected when the connection dropped meanwhile.
func (h *Hub) Import(ctx context.Context, host string, req importer.Request) ([]importer.Result, error) {
	s, err := h.approved(host)
	if err != nil {
		return nil, err
	}
	if err := canImport(h.version, s.version); err != nil {
		return nil, fmt.Errorf("host %s: %w", host, err)
	}
	b, _ := json.Marshal(req) // strings and lists: it always encodes
	e := &agentv1.Envelope{Body: &agentv1.Envelope_ImportRequest{ImportRequest: &agentv1.ImportRequest{Request: b}}}
	w := importWait{answers: make(chan *agentv1.ImportResult), stop: make(chan struct{})}
	s.mu.Lock() // registered before an answer can be read
	err = s.conn.Send(ctx, e)
	s.imports[e.Id] = w
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.imports, e.Id)
		s.mu.Unlock()
		close(w.stop)
	}()
	if err != nil {
		return nil, fmt.Errorf("host %s: %w", host, ErrDisconnected)
	}
	results := []importer.Result{}
	for {
		select {
		case r := <-w.answers:
			switch {
			case r.Done && r.Error != "":
				return nil, errors.New(r.Error)
			case r.Done:
				return results, nil
			}
			var res importer.Result
			if err := json.Unmarshal(r.Result, &res); err != nil {
				return nil, fmt.Errorf("host %s: the Agent's import: %w", host, err)
			}
			res.Files = r.Files
			results = append(results, res)
		case <-s.conn.Done():
			return nil, fmt.Errorf("host %s: %w", host, ErrDisconnected)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Remove has the Host's Agent remove app (with its volumes when asked), or with keepContainers only forget it, and
// waits for its answer (Q83). ErrOffline and ErrNotApproved when there's no Agent to tell; ErrDisconnected when the
// connection dropped meanwhile (the Agent finishes and reports through its outbox).
func (h *Hub) Remove(ctx context.Context, host, app string, volumes, keepContainers bool) error {
	s, err := h.approved(host)
	if err != nil {
		return err
	}
	e := &agentv1.Envelope{Body: &agentv1.Envelope_RemoveApp{RemoveApp: &agentv1.RemoveApp{App: app, Volumes: volumes, KeepContainers: keepContainers}}}
	answer := make(chan *agentv1.AppRemoved, 1)
	s.mu.Lock() // registered before the answer can be read
	err = s.conn.Send(ctx, e)
	s.removes[e.Id] = answer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.removes, e.Id)
		s.mu.Unlock()
	}()
	if err != nil {
		return fmt.Errorf("host %s: %w", host, ErrDisconnected)
	}
	select {
	case r := <-answer:
		if r.Error != "" {
			return errors.New(r.Error)
		}
		return nil
	case <-s.conn.Done():
		return fmt.Errorf("host %s: %w", host, ErrDisconnected)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// registryAuth answers an Agent's request for registry credentials (Q85, Q86): only a Host the Control Plane serves an
// Application to gets any, only for the registries it asked for, each sealed to its Host Key.
func (h *Hub) registryAuth(ctx context.Context, host string, s *session, id uint64, req *agentv1.RegistryAuthRequest) {
	answer, err := h.sealedCredentials(ctx, host, req.Registries)
	if err != nil { // coverage: unreachable, only the store failing (a healthy SQLite), or a Host Key enrollment refuses
		h.log.WarnContext(ctx, "registry credentials for an agent", "err", err)
		s.conn.Send(ctx, &agentv1.Envelope{ReplyTo: id, Body: &agentv1.Envelope_Error{Error: &agentv1.Error{Message: err.Error()}}})
		return
	}
	s.conn.Send(ctx, &agentv1.Envelope{ReplyTo: id, Body: &agentv1.Envelope_RegistryAuth{RegistryAuth: answer}})
}

func (h *Hub) sealedCredentials(ctx context.Context, host string, registries []string) (*agentv1.RegistryAuth, error) {
	out := &agentv1.RegistryAuth{}
	apps, err := h.store.ListApps(ctx)
	if err != nil { // coverage: unreachable, a healthy SQLite read
		return nil, err
	}
	if !slices.ContainsFunc(apps, func(a domain.Application) bool { return a.Host == host }) {
		return out, nil // nothing to pull for
	}
	h0, err := h.store.GetHost(ctx, host)
	if err != nil { // coverage: unreachable, the Host was just authenticated by its key: it exists
		return nil, err
	}
	creds, err := h.store.ListRegistryCredentials(ctx)
	if err != nil { // coverage: unreachable, a healthy SQLite read
		return nil, err
	}
	for _, c := range creds {
		if !slices.Contains(registries, registryHost(c.Registry)) {
			continue
		}
		b, err := SealCredential(h0.AgeRecipient, c)
		if err != nil { // coverage: unreachable, enrollment refuses a Host Key that isn't an age recipient
			return nil, err
		}
		out.Credentials = append(out.Credentials, &agentv1.SealedCredential{Registry: c.Registry, Sealed: b})
		h.log.InfoContext(ctx, "registry credentials to an agent, sealed to its host key", "registry", c.Registry)
	}
	return out, nil
}

// registryHost names a registry as image references do (docker.io for Docker Hub), whatever way it was entered.
func registryHost(r string) string {
	r = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(r, "https://"), "http://"), "/")
	r, _, _ = strings.Cut(r, "/")
	switch r {
	case "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		return "docker.io"
	}
	return r
}

// serveBlobs sends the blobs the Agent asks for, each from the offset it already has: only files of Desired States
// it was sent, or of a Sync still Running on its Host, sent over a connection that dropped (Q484). A blob it can't
// have is answered with an Error to the request.
func (h *Hub) serveBlobs(ctx context.Context, host string, s *session, id uint64, req *agentv1.BlobRequest) {
	for i, sum := range req.Sha256 {
		hash := hex.EncodeToString(sum)
		s.mu.Lock()
		ok := s.files[hash]
		s.mu.Unlock()
		if !ok && h.SyncFile != nil && h.SyncFile(ctx, host, hash) {
			h.log.DebugContext(ctx, "blob of a sync running on the agent's host, sent over a connection that dropped", "blob", hash)
			ok = true
		}
		err := fmt.Errorf("blob %s: not a file of a Sync of this Agent's Host", hash)
		var b []byte
		if ok && h.Blob != nil {
			b, err = h.Blob(ctx, hash)
		}
		var offset uint64
		if i < len(req.Offset) {
			offset = req.Offset[i]
		}
		if err == nil {
			err = s.conn.SendBlob(ctx, sum, b, offset)
		}
		if err != nil {
			h.log.WarnContext(ctx, "blob for an agent", "blob", hash, "err", err)
			s.conn.Send(ctx, &agentv1.Envelope{ReplyTo: id, Body: &agentv1.Envelope_Error{Error: &agentv1.Error{Message: err.Error()}}})
			return
		}
	}
}

// Send sends e to the Host's Agent: never to one that isn't approved.
func (h *Hub) Send(ctx context.Context, host string, e *agentv1.Envelope) error {
	s, err := h.approved(host)
	if err != nil {
		return err
	}
	return s.conn.Send(ctx, e)
}
