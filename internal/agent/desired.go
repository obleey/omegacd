package agent

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"filippo.io/age"

	"github.com/obleey/omegacd/internal/agents"
	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/logging"
	agentv1 "github.com/obleey/omegacd/internal/proto/agent/v1"
	"github.com/obleey/omegacd/internal/wire"
)

// blobs fetches files over the connection for a Deploy: one BlobRequest per missing file, answered by its chunks, or
// by an Error to the request. ponytail: one file at a time; ask for all missing files at once if Syncs of many new
// files get slow.
type blobs struct {
	conn *wire.Conn
	asm  wire.Assembler

	mu      sync.Mutex
	waiting map[string]chan blobResult // by sha256 hex
	asked   map[uint64]string          // request id → sha256 hex
}

type blobResult struct {
	data []byte
	err  error
}

func newBlobs(conn *wire.Conn) *blobs {
	return &blobs{conn: conn, waiting: map[string]chan blobResult{}, asked: map[uint64]string{}}
}

// fetch is a file's content by its sha256 (hex), from the Control Plane.
func (b *blobs) fetch(ctx context.Context, hash string) ([]byte, error) {
	sum, err := hex.DecodeString(hash)
	if err != nil {
		return nil, fmt.Errorf("blob %q: %w", hash, err)
	}
	got := make(chan blobResult, 1)
	req := &agentv1.Envelope{Body: &agentv1.Envelope_BlobRequest{BlobRequest: &agentv1.BlobRequest{
		Sha256: [][]byte{sum}, Offset: []uint64{b.asm.Offset(sum)}}}}
	// under the lock: an answer is read (refused, chunk) only once the request is known by its id
	b.mu.Lock()
	b.waiting[hash] = got
	err = b.conn.Send(ctx, req)
	b.asked[req.Id] = hash
	b.mu.Unlock()
	if err != nil {
		return nil, dropped(ctx, err)
	}
	select {
	case r := <-got:
		return r.data, r.err
	case <-b.conn.Done():
		return nil, fmt.Errorf("blob %s: %w", hash, errDropped)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// chunk takes a BlobChunk; a completed blob goes to its fetch.
func (b *blobs) chunk(c *agentv1.BlobChunk) {
	data, done, err := b.asm.Add(c)
	if err == nil && !done {
		return
	}
	b.deliver(hex.EncodeToString(c.Sha256), blobResult{data, err})
}

// refused takes an Error answering a request; it reports whether it answered one of b's.
func (b *blobs) refused(replyTo uint64, msg string) bool {
	b.mu.Lock()
	hash, ok := b.asked[replyTo]
	delete(b.asked, replyTo)
	b.mu.Unlock()
	if ok {
		b.deliver(hash, blobResult{err: errors.New(msg)})
	}
	return ok
}

func (b *blobs) deliver(hash string, r blobResult) {
	b.mu.Lock()
	got := b.waiting[hash]
	delete(b.waiting, hash)
	for id, h := range b.asked {
		if h == hash {
			delete(b.asked, id)
		}
	}
	b.mu.Unlock()
	if got != nil {
		got <- r
	}
}

// fromDesired is the Application and Revision a Desired State describes.
func fromDesired(ds *agentv1.DesiredState) (App, Revision) {
	a := App{Name: ds.App, Parent: ds.Parent, WorkDir: ds.WorkDir, SelfHeal: ds.SelfHeal, Prune: ds.Prune,
		PruneVolumes: ds.PruneVolumes, Adopt: ds.Adopt}
	r := Revision{App: ds.App, Revision: ds.Revision, Checksum: ds.Checksum, ComposeFiles: ds.ComposeFiles, Profiles: ds.Profiles}
	for _, f := range ds.Files {
		r.Files = append(r.Files, domain.File{Path: f.Path, Mode: fs.FileMode(f.Mode), SHA256: hex.EncodeToString(f.Sha256)})
	}
	return a, r
}

// checkNames refuses an Application or App of Apps name the Control Plane shouldn't have sent: they become this
// Agent's folders, which must stay under the work dir (Q57, Q134).
func checkNames(app, parent string) error {
	if err := domain.CheckName(app); err != nil {
		return err
	}
	if parent != "" {
		return domain.CheckName(parent)
	}
	return nil
}

// refuseSelf refuses an Application whose Compose project holds the Agent's own container (Q109): deploying it would
// restart the Agent mid-deploy. The Control Plane's project is an Application like any other (Q104); an Agent outside
// a container (systemd) has nothing to refuse.
func (ag *Agent) refuseSelf(ctx context.Context, app string) error {
	if ag.self == "" {
		return nil
	}
	live, err := ag.engine.Status(ctx, domain.Application{Name: app, Kind: domain.KindCompose})
	if err != nil {
		return err
	}
	for _, c := range live.Containers {
		if strings.HasPrefix(c.ID, ag.self) || c.Name == ag.self {
			return fmt.Errorf("%w: Application %s is the Compose project this Agent runs in (container %s): an Agent can't "+
				"deploy itself; run it outside OmegaCD, or from another Host's Agent", domain.ErrInvalid, app, ag.self)
		}
	}
	return nil
}

// claim refuses to act on a's Compose project unless it is this Agent's own, before any deploy, restore, rollback or
// Self-Heal touches it (Q336, Q337): one OmegaCD didn't start (a stack started by hand), one another OmegaCD's
// containers are in, and one an OmegaCD started without saying which that this Agent didn't deploy. With a.Adopt it
// takes any of them over; recreate is then true where containers carry no owner or another one, so all get this one.
// dirs are the folders owner's containers of it run from: its folder there is its own (Q380); with a.Adopt, the
// folders any of its containers run from, whoever's: taking the project over takes its folder over too (Q449, M7-04
// finding 57, recovery from nothing, Q342).
func (ag *Agent) claim(ctx context.Context, a App, owner string) (recreate bool, dirs []string, err error) {
	st, err := ag.engine.Project(ctx, a.Name)
	if err != nil || !st.Exists {
		return false, nil, err
	}
	others := slices.DeleteFunc(slices.Clone(st.Owners), func(o string) bool { return o == owner })
	_, known := ag.db.GetApp(ctx, a.Name)
	if known != nil && !errors.Is(known, domain.ErrNotFound) {
		return false, nil, known
	}
	switch {
	case !st.Managed && !a.Adopt:
		return false, nil, fmt.Errorf("%w: a Compose project %s runs on this Host that OmegaCD didn't start: set adopt: true to take it over",
			domain.ErrUnmanaged, a.Name)
	case !st.Managed && !ag.AllowAdopt: // the Host's admin decides, not the Control Plane: its data becomes the Application's
		return false, nil, fmt.Errorf("%w: a Compose project %s runs on this Host that OmegaCD didn't start: to let adopt: true take it "+
			"over, set adopt: true in the agent: section of this Host's omegacd.yaml (or OMEGACD_AGENT_ADOPT=true) and restart the Agent",
			domain.ErrUnmanaged, a.Name)
	case len(others) > 0 && !a.Adopt:
		return false, nil, fmt.Errorf("%w: a Compose project %s on this Host belongs to another OmegaCD (%s): rename the Application, "+
			"or set adopt: true to take it over", domain.ErrOwned, a.Name, strings.Join(others, ", "))
	case st.Managed && len(st.Owners) == 0 && known != nil && !a.Adopt:
		return false, nil, fmt.Errorf("%w: a Compose project %s on this Host was started by an OmegaCD that doesn't say which, not by this "+
			"Agent: rename the Application, or set adopt: true to take it over", domain.ErrOwned, a.Name)
	}
	// a takeover recreates, once, every container that doesn't carry this owner, a hand-started stack's too (Q384): one
	// left as it was could never be labelled, and an owner-aware delete would leave it behind
	dirs = st.Dirs[owner]
	if a.Adopt {
		dirs = slices.Concat(slices.Collect(maps.Values(st.Dirs))...)
	}
	return a.Adopt && (len(others) > 0 || st.Unowned || len(st.Owners) == 0), dirs, nil
}

// requests are the Agent's requests waiting for the Control Plane's answer (reply_to), on one connection.
type requests struct {
	conn *wire.Conn
	mu   sync.Mutex
	wait map[uint64]chan *agentv1.Envelope
}

func newRequests(conn *wire.Conn) *requests {
	return &requests{conn: conn, wait: map[uint64]chan *agentv1.Envelope{}}
}

// ask sends e and returns the answer to it.
func (q *requests) ask(ctx context.Context, e *agentv1.Envelope) (*agentv1.Envelope, error) {
	got := make(chan *agentv1.Envelope, 1)
	q.mu.Lock() // registered before the answer can be read: answer takes the lock too
	err := q.conn.Send(ctx, e)
	q.wait[e.Id] = got
	q.mu.Unlock()
	if err != nil {
		return nil, dropped(ctx, err)
	}
	select {
	case a := <-got:
		if a.GetError() != nil {
			return nil, errors.New(a.GetError().Message)
		}
		return a, nil
	case <-q.conn.Done():
		return nil, errDropped
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// errDropped is a request whose connection ended before its answer: a Sync asks it again on the next one (Q484).
var errDropped = errors.New("the connection to the Control Plane dropped")

// dropped is a request's Send error: the Sync's end as it is, otherwise the connection gone.
func dropped(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return errDropped
}

// answer takes e if it answers one of q's requests.
func (q *requests) answer(e *agentv1.Envelope) bool {
	q.mu.Lock()
	got, ok := q.wait[e.ReplyTo]
	delete(q.wait, e.ReplyTo)
	q.mu.Unlock()
	if ok {
		got <- e
	}
	return ok
}

// registryAuth asks the Control Plane for the registries' credentials and decrypts them with the Host Key, in
// memory, for this Sync only (Q85, Q86): they are never written or logged.
func registryAuth(ask func(context.Context, *agentv1.Envelope) (*agentv1.Envelope, error), hostKey *age.X25519Identity) func(context.Context, []string) ([]domain.RegistryCredential, error) {
	return func(ctx context.Context, registries []string) ([]domain.RegistryCredential, error) {
		if len(registries) == 0 {
			return nil, nil
		}
		if hostKey == nil {
			return nil, errors.New("no Host Key to open registry credentials with")
		}
		a, err := ask(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_RegistryAuthRequest{RegistryAuthRequest: &agentv1.RegistryAuthRequest{
			Registries: registries}}})
		if err != nil {
			return nil, err
		}
		var out []domain.RegistryCredential
		for _, c := range a.GetRegistryAuth().GetCredentials() {
			cred, err := agents.OpenCredential(hostKey, c.Registry, c.Sealed)
			if err != nil {
				return nil, err
			}
			out = append(out, cred)
		}
		return out, nil
	}
}

// link is one connection's requests and blob fetches.
type link struct {
	b *blobs
	q *requests
}

// links holds the approved connection's link, for a Sync whose own connection dropped (Q484).
type links struct {
	mu   sync.Mutex
	cur  link
	next chan struct{} // closed, and replaced, when a connection is approved
}

func (l *links) approved(cur link) {
	l.mu.Lock()
	l.cur = cur
	close(l.next)
	l.next = make(chan struct{})
	l.mu.Unlock()
}

// after is the approved connection's link once it isn't the one that dropped, waiting up to redialWait for it.
func (l *links) after(ctx context.Context, dropped *requests) (link, error) {
	t := time.NewTimer(redialWait)
	defer t.Stop()
	for {
		l.mu.Lock()
		cur, next := l.cur, l.next
		l.mu.Unlock()
		if cur.q != nil && cur.q != dropped {
			return cur, nil
		}
		select {
		case <-next:
		case <-t.C:
			return link{}, fmt.Errorf("%s and wasn't back within %s", errDropped, redialWait)
		case <-ctx.Done():
			return link{}, ctx.Err()
		}
	}
}

// redialWait is how long a Sync whose connection dropped waits for the next one (Q484): a Control Plane restarting,
// not one gone for good, as the Agent's lock stays held meanwhile (Self-Heal waits).
var redialWait = 2 * time.Minute // tests wait less

// syncLink is how a Sync reaches the Control Plane: over the connection its Desired State came on and, once that one
// drops, the next one approved (Q484), so a Control Plane restarted mid-Sync doesn't fail the Sync (Q346).
type syncLink struct {
	ag  *Agent
	cur link
}

// over runs f on the Sync's link; on a drop, again on the next connection's, which the Sync keeps.
func (s *syncLink) over(ctx context.Context, f func(link) error) error {
	for {
		err := f(s.cur)
		if !errors.Is(err, errDropped) {
			return err
		}
		s.ag.log.WarnContext(ctx, "the connection to the Control Plane dropped mid-Sync: asking again once it is back", "err", err, "wait", redialWait)
		if s.cur, err = s.ag.links.after(ctx, s.cur.q); err != nil {
			return err
		}
	}
}

func (s *syncLink) fetch(ctx context.Context, hash string) (data []byte, err error) {
	err = s.over(ctx, func(l link) (err error) { data, err = l.b.fetch(ctx, hash); return err })
	return data, err
}

func (s *syncLink) ask(ctx context.Context, e *agentv1.Envelope) (a *agentv1.Envelope, err error) {
	err = s.over(ctx, func(l link) (err error) {
		e.Id = 0 // a new id on each connection: the last one's may be taken on this one
		a, err = l.q.ask(ctx, e)
		return err
	})
	return a, err
}

// desired deploys a Desired State the Control Plane sent and reports the result, in the Sync Operation's log context
// (Q62), streaming its progress (Q87). A report that can't be sent goes to the outbox (Q93).
func (ag *Agent) desired(ctx context.Context, conn *wire.Conn, b *blobs, q *requests, hostKey *age.X25519Identity, ds *agentv1.DesiredState) {
	ctx = logging.With(ctx, "op", ds.Op)
	if _, busy := ag.deploying.LoadOrStore(ds.Op, true); busy && ds.Op != 0 {
		ag.log.DebugContext(ctx, "desired state again while deploying it: ignored", "app", ds.App)
		return
	}
	defer ag.deploying.Delete(ds.Op)
	a, r := fromDesired(ds)
	err := checkNames(ds.App, ds.Parent)
	if err == nil {
		err = ag.refuseSelf(ctx, ds.App)
	}
	if err == nil {
		progress := func(p domain.ProgressEvent) {
			conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_SyncProgress{SyncProgress: &agentv1.SyncProgress{
				App: ds.App, Op: ds.Op, Resource: p.Resource, Status: p.Status, Text: p.Text}}})
		}
		s := &syncLink{ag: ag, cur: link{b, q}}
		err = ag.deploy(ctx, a, r, func(hash string) ([]byte, error) { return s.fetch(ctx, hash) },
			domain.SyncOptions{Progress: progress, Auth: registryAuth(s.ask, hostKey)})
	}
	rep := &agentv1.SyncOperationReport{App: ds.App, Revision: ds.Revision, Op: ds.Op, Checksum: ds.Checksum,
		Phase: string(domain.OpSucceeded), Message: "synced to " + ds.Revision}
	if err != nil {
		ag.log.ErrorContext(ctx, "deploy failed", "app", ds.App, "err", err)
		rep.Phase, rep.Message = string(domain.OpFailed), err.Error()
	}
	ag.reports.soon(ctx, ds.App)
	if err := conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_SyncOperationReport{SyncOperationReport: rep}}); err != nil {
		ag.log.WarnContext(ctx, "the Control Plane is gone: the Sync's result waits in the outbox", "app", ds.App, "err", err)
		if err := ag.record(context.WithoutCancel(ctx), rep); err != nil {
			ag.log.ErrorContext(ctx, "record the Sync's result", "err", err)
		}
	}
}

// removeApp removes an Application the Control Plane deleted (Q83), or with keep only forgets it: no Self-Heal or
// restore, its containers and folder left alone. It answers; an answer that can't be sent goes to the outbox.
func (ag *Agent) removeApp(ctx context.Context, conn *wire.Conn, id uint64, r *agentv1.RemoveApp) {
	ctx = logging.With(ctx, "app", r.App)
	err := domain.CheckName(r.App)
	switch {
	case err != nil:
	case r.KeepContainers:
		err = ag.Forget(ctx, r.App)
	default:
		err = ag.Remove(ctx, r.App, r.Volumes)
	}
	if errors.Is(err, domain.ErrNotFound) {
		err = nil // not on this Host (any more): removed
	}
	done := &agentv1.AppRemoved{App: r.App}
	if err != nil {
		done.Error = err.Error()
		ag.log.ErrorContext(ctx, "remove application", "err", err)
	} else {
		ag.log.InfoContext(ctx, "application removed", "volumes", r.Volumes, "keepContainers", r.KeepContainers)
	}
	if err := conn.Send(ctx, &agentv1.Envelope{ReplyTo: id, Body: &agentv1.Envelope_AppRemoved{AppRemoved: done}}); err != nil && done.Error == "" {
		if err := ag.recordEntry(context.WithoutCancel(ctx), &agentv1.OutboxEntry{Event: &agentv1.OutboxEntry_AppRemoved{AppRemoved: done}}); err != nil { // coverage: unreachable, the same database just removed the app; failing the very next write needs a broken disk
			ag.log.ErrorContext(ctx, "record the removal", "err", err)
		}
	}
}

// resyncInterval is how often a connected Agent sends its checksums, besides on every connect (Q78).
var resyncInterval = 5 * time.Minute // tests wait less

// keepInSync runs while a connection is approved: it sends the outbox entries the Control Plane hasn't acknowledged,
// oldest first, then the checksums of what is deployed (Q78); again whenever an entry is recorded and every
// resyncInterval, until the connection ends. Each entry goes once per connection; one not acknowledged goes again on
// the next.
func (ag *Agent) keepInSync(ctx context.Context, conn *wire.Conn) {
	var sent uint64
	reported := false
	tick := time.NewTicker(resyncInterval)
	defer tick.Stop()
	for {
		entries, err := ag.db.Outbox(ctx)
		if err != nil {
			ag.log.ErrorContext(ctx, "read the outbox", "err", err)
		}
		for _, e := range entries {
			if e.Seq <= sent {
				continue
			}
			if err := conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: e}}); err != nil {
				return
			}
			sent = e.Seq
		}
		if err := conn.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Resync{Resync: ag.checksums(ctx)}}); err != nil {
			return
		}
		if !reported { // on connect, after the outbox: what runs now, for the Control Plane's views (M4-02)
			reported = true
			apps, err := ag.db.ListApps(ctx)
			if err != nil {
				ag.log.ErrorContext(ctx, "list applications to report", "err", err)
			}
			for _, a := range apps {
				ag.sendReport(ctx, conn, a.Name)
			}
		}
		select {
		case <-conn.Done():
			return
		case <-ctx.Done():
			return
		case <-ag.recorded:
		case <-tick.C:
		}
	}
}

// checksums are the deployed Revisions' checksums, by Application.
func (ag *Agent) checksums(ctx context.Context) *agentv1.Resync {
	r := &agentv1.Resync{Checksums: map[string][]byte{}}
	apps, err := ag.db.ListApps(ctx)
	if err != nil {
		ag.log.ErrorContext(ctx, "resync: list applications", "err", err)
	}
	for _, a := range apps {
		if a.Revision == "" {
			continue
		}
		rev, err := ag.cache.Revision(ctx, a.Name, a.Revision)
		if sum, herr := hex.DecodeString(rev.Checksum); err == nil && herr == nil {
			r.Checksums[a.Name] = sum
		}
	}
	ag.deploying.Range(func(op, _ any) bool { // Q116: still going, not lost
		if op.(uint64) != 0 {
			r.Deploying = append(r.Deploying, op.(uint64))
		}
		return true
	})
	return r
}

// dropOutbox empties the outbox when an invite has just enrolled this Agent (Q117): its reports were for the Control
// Plane it reported to before, whose Sync Operations the one it is enrolled with now doesn't know.
func (ag *Agent) dropOutbox(ctx context.Context) {
	n, err := ag.db.ClearOutbox(ctx)
	switch {
	case err != nil:
		ag.log.ErrorContext(ctx, "clear the outbox after enrolling", "err", err)
	case n > 0:
		ag.log.WarnContext(ctx, "enrolled anew: dropped the reports kept for the Control Plane this Agent reported to before", "reports", n)
	default:
		ag.log.DebugContext(ctx, "enrolled: no reports kept from before")
	}
}
