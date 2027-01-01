package agents

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/obleey/omegacd/internal/crypto"
	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/importer"
	agentv1 "github.com/obleey/omegacd/internal/proto/agent/v1"
	"github.com/obleey/omegacd/internal/store"
	"github.com/obleey/omegacd/internal/wire"
)

func newHub(t *testing.T) (*Hub, *store.Store, string) {
	t.Helper()
	return newHubOn(t, func(st *store.Store) domain.Store { return st })
}

// newHubOn is newHub with the store the hub uses made from the test's.
func newHubOn(t *testing.T, wrap func(*store.Store) domain.Store) (*Hub, *store.Store, string) {
	t.Helper()
	id, _ := age.GenerateX25519Identity()
	st, err := store.Open(filepath.Join(t.TempDir(), "omegacd.db"), crypto.NewSealer(id))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := New(wrap(st), nil)
	// a session outlives srv.Close (its connection is hijacked) and records the Agent leaving: the store and its
	// folder go only after every session ended
	var sessions sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions.Add(1)
		defer sessions.Done()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { srv.Close(); sessions.Wait() })
	return h, st, "ws" + strings.TrimPrefix(srv.URL, "http")
}

// agent is a test Agent: it connects with key, enrolling with invite if not empty, and returns the connection and
// the first answer to its challenge response.
func agent(t *testing.T, url string, key ed25519.PrivateKey, invite string, sign func(nonce []byte) []byte) (*wire.Conn, *agentv1.Envelope) {
	t.Helper()
	return agentV(t, url, key, invite, sign, &agentv1.Hello{AgentVersion: "(devel)", ProtocolVersion: 1})
}

// agentV is agent saying hello (nil: none).
func agentV(t *testing.T, url string, key ed25519.PrivateKey, invite string, sign func(nonce []byte) []byte, hello *agentv1.Hello) (*wire.Conn, *agentv1.Envelope) {
	t.Helper()
	ctx := t.Context()
	c, err := wire.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	e, err := c.Recv(ctx)
	if err != nil || e.GetChallenge() == nil {
		t.Fatalf("want a challenge first, got %v, %v", e, err)
	}
	if sign == nil {
		sign = func(nonce []byte) []byte { return ed25519.Sign(key, append([]byte(ChallengePrefix), nonce...)) }
	}
	if hello != nil {
		c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Hello{Hello: hello}})
	}
	if invite != "" {
		c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Enroll{Enroll: &agentv1.Enroll{Invite: invite, AgeRecipient: testRecipient}}})
	}
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_ChallengeResponse{ChallengeResponse: &agentv1.ChallengeResponse{
		PublicKey: key.Public().(ed25519.PublicKey), Signature: sign(e.GetChallenge().Nonce)}}})
	e, err = c.Recv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return c, e
}

// testRecipient is a real Host Key's recipient: enrollment refuses anything else.
var testRecipient = func() string { id, _ := age.GenerateX25519Identity(); return id.Recipient().String() }()

func newKey() ed25519.PrivateKey { _, k, _ := ed25519.GenerateKey(nil); return k }

func refused(t *testing.T, e *agentv1.Envelope, want string) {
	t.Helper()
	if e.GetError() == nil || !strings.Contains(e.GetError().Message, want) {
		t.Fatalf("got %v, want refused with %q", e, want)
	}
}

// An Agent enrolls with an invite and waits, sent nothing, until an admin approves the fingerprint it printed.
func TestEnrollAndApprove(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	invite, err := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	key := newKey()
	fp := domain.Fingerprint(key.Public().(ed25519.PublicKey))
	c, e := agent(t, url, key, invite, nil)
	s := e.GetEnrollmentStatus()
	if s == nil || s.Host != "web" || s.Approved || s.Fingerprint != fp || !s.EnrolledNow {
		t.Fatalf("want just enrolled, waiting for approval with the key's fingerprint %s, got %v", fp, e)
	}
	host, _ := st.GetHost(ctx, "web")
	if host.Fingerprint != fp || host.AgeRecipient != testRecipient {
		t.Fatalf("the Control Plane shows %+v, the Agent %s", host, fp)
	}

	err = h.Send(ctx, "web", &agentv1.Envelope{Body: &agentv1.Envelope_DesiredState{DesiredState: &agentv1.DesiredState{App: "a"}}})
	if !errors.Is(err, ErrNotApproved) {
		t.Fatalf("sent to an unapproved Agent: %v", err)
	}
	if err := h.Approve(ctx, "web", domain.Fingerprint([]byte("another key"))); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("approved another fingerprint: %v", err)
	}
	if err := h.Approve(ctx, "web", fp); err != nil {
		t.Fatal(err)
	}
	e, err = c.Recv(ctx) // the first thing it receives after waiting: its approval
	if err != nil || !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("want approved, got %v, %v", e, err)
	}
	if err := h.Send(ctx, "web", &agentv1.Envelope{Body: &agentv1.Envelope_DesiredState{DesiredState: &agentv1.DesiredState{App: "a"}}}); err != nil {
		t.Fatal(err)
	}
	if e, _ = c.Recv(ctx); e.GetDesiredState().GetApp() != "a" {
		t.Fatalf("got %v", e)
	}

	c.Close() // reconnecting needs no invite, and an approved Agent is told so at once
	_, e = agent(t, url, key, "", nil)
	if !e.GetEnrollmentStatus().GetApproved() || e.GetEnrollmentStatus().GetEnrolledNow() { // Q117: not enrolled again
		t.Fatalf("reconnected: %v", e)
	}
}

// Q383: one Agent per machine. A second Host's Agent on a machine another Host's Agent runs on is refused, enrolling
// (the invite kept, the refusal shown on its Host) or connecting (shown on its Host's Agent); the same Host's Agent
// reconnecting is fine; a deleted Host frees its machine; an Agent without a machine isn't checked, said once.
func TestOneAgentPerMachine(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	hello := func(machine string) *agentv1.Hello {
		return &agentv1.Hello{AgentVersion: "(devel)", ProtocolVersion: 1, Hostname: "rw-cp", Machine: machine}
	}
	const m = "5e6b0c2f8a"
	web, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	webKey := newKey()
	c, e := agentV(t, url, webKey, web, nil, hello(m))
	if e.GetEnrollmentStatus() == nil {
		t.Fatalf("web: %v", e)
	}
	c.Close()
	const why = "this machine already runs the Agent of Host web: one Agent per machine (Q383)"
	db, _ := st.CreateInvite(ctx, "db", time.Now().Add(time.Hour))
	_, e = agentV(t, url, newKey(), db, nil, hello(m))
	refused(t, e, why)
	if host, _ := st.GetHost(ctx, "db"); host.Refused != why || host.Fingerprint != "" {
		t.Fatalf("db after a refused enrollment: %+v", host)
	}
	_, e = agentV(t, url, newKey(), "omegacd-invite-gone", nil, hello(m)) // no Host to show it on: refused all the same
	refused(t, e, why)
	waitLog(t, logs, `msg="machine refusal not shown on a Host"`)
	dbKey := newKey() // enrolled on another machine, then started on web's
	c, e = agentV(t, url, dbKey, db, nil, hello("other"))
	if e.GetEnrollmentStatus() == nil {
		t.Fatalf("db elsewhere: %v", e)
	}
	c.Close()
	h.Disconnect("db")
	waitGone(t, h, "db")
	_, e = agentV(t, url, dbKey, "", nil, hello(m))
	refused(t, e, why)
	if host, _ := st.GetHost(ctx, "db"); host.Agent == nil || host.Agent.Refused != why {
		t.Fatalf("db's Agent on web's machine: %+v", host.Agent)
	}
	waitGone(t, h, "web")
	c, e = agentV(t, url, webKey, "", nil, hello(m)) // the same Host again: fine
	if e.GetEnrollmentStatus() == nil {
		t.Fatalf("web again: %v", e)
	}
	c.Close()
	waitGone(t, h, "web")
	if err := st.DeleteHost(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	c, e = agentV(t, url, dbKey, "", nil, hello(m)) // web deleted: its machine is free
	if e.GetEnrollmentStatus() == nil {
		t.Fatalf("db after web's delete: %v", e)
	}
	c.Close()
	waitGone(t, h, "db")
	for range 2 {
		c, _ = agentV(t, url, dbKey, "", nil, hello(""))
		c.Close()
		waitGone(t, h, "db")
	}
	if n := strings.Count(logs.String(), `msg="the Agent sent no machine ID: one Agent per machine not checked for it (Q383)" host=db`); n != 1 {
		t.Fatalf("%d lines for an Agent without a machine, want one:\n%s", n, logs)
	}
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, m) && !strings.Contains(line, "level=DEBUG") {
			t.Fatalf("the machine above debug: %s", line)
		}
	}
}

// waitGone waits until the hub has no session for host.
func waitGone(t *testing.T, h *Hub, host string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); h.session(host) != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s still connected", host)
		}
	}
}

// Q378: the Agent of a deleted Host hears that first, with its used invite too, why that can't be used after.
func TestDeletedHostsAgentTold(t *testing.T) {
	_, st, url := newHub(t)
	ctx := t.Context()
	invite, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	key := newKey()
	c, _ := agent(t, url, key, invite, nil)
	c.Close()
	if err := st.DeleteHost(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	const why = "this Agent's Host web was deleted and its key revoked: add the Host again for a new invite"
	_, e := agent(t, url, key, "", nil)
	refused(t, e, why)
	_, e = agent(t, url, key, invite, nil) // install.sh leaves the used invite in agent.env
	refused(t, e, why+"; invalid: the invite is unknown, used or expired")
	again, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour)) // added again: it enrolls anew
	if _, e = agent(t, url, key, again, nil); e.GetEnrollmentStatus() == nil {
		t.Fatalf("with a new invite: %v", e)
	}
}

func TestRefused(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	invite, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	agent(t, url, newKey(), invite, nil)

	_, e := agent(t, url, newKey(), invite, nil)
	refused(t, e, "the invite is unknown, used or expired")

	expired, _ := st.CreateInvite(ctx, "db", time.Now().Add(time.Hour))
	h.now = func() time.Time { return time.Now().Add(time.Hour) }
	_, e = agent(t, url, newKey(), expired, nil)
	refused(t, e, "the invite is unknown, used or expired")
	h.now = time.Now

	key := newKey()
	_, e = agent(t, url, key, "", nil)
	refused(t, e, "no Host has the key "+domain.Fingerprint(key.Public().(ed25519.PublicKey)))

	fresh, _ := st.CreateInvite(ctx, "cache", time.Now().Add(time.Hour))
	_, e = agent(t, url, newKey(), fresh, func(nonce []byte) []byte { return ed25519.Sign(newKey(), nonce) })
	refused(t, e, "signature doesn't verify")
	_, e = agent(t, url, key, fresh, func(nonce []byte) []byte { return ed25519.Sign(key, nonce) }) // the nonce alone
	refused(t, e, "signature doesn't verify")
	if host, _ := st.GetHost(ctx, "cache"); host.Fingerprint != "" {
		t.Fatalf("a refused signature enrolled: %+v", host)
	}

	if err := h.Send(ctx, "nowhere", &agentv1.Envelope{}); !errors.Is(err, ErrOffline) {
		t.Fatal(err)
	}
}

// An Agent that never answers the challenge is cut off.
func TestAuthTimeout(t *testing.T) {
	authTimeout = 300 * time.Millisecond
	t.Cleanup(func() { authTimeout = 30 * time.Second })
	_, _, url := newHub(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, err := wire.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for {
		e, err := c.Recv(ctx)
		if err != nil {
			if ctx.Err() != nil {
				t.Fatal("still connected after the auth timeout")
			}
			return
		}
		if e.GetError() != nil {
			return
		}
	}
}

// Before it answered the challenge a connection is anyone's: a big frame ends it, and so do more messages than an
// Agent sends.
func TestPreAuthLimits(t *testing.T) {
	_, _, url := newHub(t)
	ctx := t.Context()
	dial := func() *wire.Conn {
		c, err := wire.Dial(ctx, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		if e, _ := c.Recv(ctx); e.GetChallenge() == nil {
			t.Fatalf("want the challenge, got %v", e)
		}
		return c
	}
	c := dial()
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Hello{Hello: &agentv1.Hello{Hostname: strings.Repeat("x", 100<<10)}}})
	for {
		if _, err := c.Recv(ctx); err != nil {
			break // closed: too big
		}
	}
	c = dial()
	for range 5 {
		c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Hello{Hello: &agentv1.Hello{AgentVersion: "(devel)", ProtocolVersion: 1}}})
	}
	if e, _ := c.Recv(ctx); !strings.Contains(e.GetError().GetMessage(), "more than 4 messages before the challenge's answer") {
		t.Fatalf("want refused, got %v", e)
	}
}

// One address gets at most 16 connections authenticating at once (an IPv6 one by its /64); the rest are refused
// before the upgrade, and an authenticated connection holds no slot.
func TestAuthenticatingPerAddress(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	key := approvedAgent(t, h, st, url, "web")
	c, e := agent(t, url, key, "", nil) // authenticated: no slot held
	if !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("approved: %v", e)
	}
	defer c.Close()
	var open []*wire.Conn
	for range 16 {
		c, err := wire.Dial(ctx, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, c)
		c.Recv(ctx) // the challenge: it's authenticating
	}
	if _, err := wire.Dial(ctx, url, nil); err == nil {
		t.Fatal("a 17th connection authenticating from one address served")
	}
	waitLog(t, logs, `msg="agent connection refused: too many authenticating from its address" remote=127.0.0.1`)
	open[0].Close()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c, err := wire.Dial(ctx, url, nil)
		if err == nil {
			c.Close()
			break // a slot freed
		}
		if time.Now().After(deadline) {
			t.Fatal("no slot after one closed")
		}
	}
	for _, c := range open[1:] {
		c.Close()
	}
}

// Q572: a connection refused after the challenge keeps its address's slot until it is closed: refused ones left open
// count against the 16, as authenticating ones do.
func TestRefusedHoldsSlot(t *testing.T) {
	h, _, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	var open []*wire.Conn
	for range 16 {
		c, err := wire.Dial(ctx, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, c)
		e, _ := c.Recv(ctx)
		key := newKey()
		c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_ChallengeResponse{ChallengeResponse: &agentv1.ChallengeResponse{
			PublicKey: key.Public().(ed25519.PublicKey), Signature: ed25519.Sign(key, append([]byte(ChallengePrefix), e.GetChallenge().Nonce...))}}})
		e, _ = c.Recv(ctx)
		refused(t, e, "no Host has the key")
	}
	if _, err := wire.Dial(ctx, url, nil); err == nil {
		t.Fatal("a 17th connection served while 16 refused ones are open")
	}
	waitLog(t, logs, `msg="agent connection refused: too many authenticating from its address" remote=127.0.0.1`)
	open[0].Close()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		c, err := wire.Dial(ctx, url, nil)
		if err == nil {
			c.Close()
			break // a slot freed
		}
		if time.Now().After(deadline) {
			t.Fatal("no slot after one closed")
		}
	}
	for _, c := range open[1:] {
		c.Close()
	}
}

func TestAddressKey(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1":             "127.0.0.1",
		"2001:db8:1:2:3::1":     "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::9":  "2001:db8:1:2::/64",
		"::ffff:10.0.0.1":       "10.0.0.1",
		"not an address at all": "not an address at all",
	} {
		if got := addressKey(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// approvedAgent enrolls a key for host, approved, and returns it.
func approvedAgent(t *testing.T, h *Hub, st *store.Store, url, host string) ed25519.PrivateKey {
	t.Helper()
	invite, err := st.CreateInvite(t.Context(), host, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	key := newKey()
	c, _ := agent(t, url, key, invite, nil)
	if err := h.Approve(t.Context(), host, domain.Fingerprint(key.Public().(ed25519.PublicKey))); err != nil {
		t.Fatal(err)
	}
	c.Close()
	for deadline := time.Now().Add(10 * time.Second); h.session(host) != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) { // the hub hears the close a moment later: tests that want it gone wait
			t.Fatal("the hub still has the connection")
		}
	}
	return key
}

// reading keeps reading c, as an Agent does (which answers pings), and hands on what arrives.
func reading(c *wire.Conn) <-chan *agentv1.Envelope {
	ch := make(chan *agentv1.Envelope, 16)
	go func() {
		defer close(ch)
		for {
			e, err := c.Recv(context.Background())
			if err != nil {
				return
			}
			ch <- e
		}
	}()
	return ch
}

func next(t *testing.T, ch <-chan *agentv1.Envelope) *agentv1.Envelope {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("nothing arrived")
		return nil
	}
}

// A signature captured from one connection is worth nothing on the next: every challenge is fresh.
func TestReplayedSignatureRefused(t *testing.T) {
	h, st, url := newHub(t)
	key := approvedAgent(t, h, st, url, "web")
	var captured []byte
	c, e := agent(t, url, key, "", func(nonce []byte) []byte {
		captured = ed25519.Sign(key, append([]byte(ChallengePrefix), nonce...))
		return captured
	})
	if !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("got %v", e)
	}
	c.Close()
	_, e = agent(t, url, key, "", func([]byte) []byte { return captured })
	refused(t, e, "signature doesn't verify")
}

// Two live connections with one key lock the Host (Q28, Q75): both are closed with the reason, the Agent is refused
// until an admin unlocks it, and the lock names both connections.
func TestDuplicateConnectionLocks(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	key := approvedAgent(t, h, st, url, "web")
	first, _ := agent(t, url, key, "", nil)
	got := reading(first)

	_, e := agent(t, url, key, "", nil) // a copy of the key, connected while the first still answers
	refused(t, e, "Host web is locked: two connections used its key at once (127.0.0.1 since ")
	waitLog(t, logs, `level=ERROR msg="two live connections with one Host's key: the Host is locked until an admin unlocks or revokes it" first=127.0.0.1 second=127.0.0.1`)
	if e := next(t, got); e.GetError() == nil || !strings.Contains(e.GetError().Message, "locked") {
		t.Fatalf("the first connection got %v, want the lock", e)
	}
	host, _ := st.GetHost(ctx, "web")
	if len(host.Locked) != 2 || host.Locked[0].Address != "127.0.0.1" || host.Locked[0].Since.After(host.Locked[1].Since) {
		t.Fatalf("locked with %+v", host.Locked)
	}
	_, e = agent(t, url, key, "", nil)
	refused(t, e, "Host web is locked")

	if err := h.Unlock(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, e = agent(t, url, key, "", nil); !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("after unlock: %v", e)
	}
}

// Q377: a copy of the Host's state elsewhere locks the Host but never becomes its facts; the lock holds each
// connection's own, and a connection refused by the lock records nothing either.
func TestCopyLocksWithoutTakingTheHostsFacts(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	key := approvedAgent(t, h, st, url, "web")
	real := &agentv1.Hello{AgentVersion: "(devel)", ProtocolVersion: 1, Hostname: "rw-host", Os: "linux", Arch: "arm64",
		Engine: "podman", EngineVersion: "4.9.3", Rootless: true, WorkDir: "/run/user/1000/omegacd"}
	copied := &agentv1.Hello{AgentVersion: "(devel)", ProtocolVersion: 1, Hostname: "rw-cp", Os: "linux", Arch: "amd64",
		Engine: "docker", EngineVersion: "29.10.2", WorkDir: "/home/obleey/copytest/work"}
	first, _ := agentV(t, url, key, "", nil, real)
	reading(first)
	_, e := agentV(t, url, key, "", nil, copied)
	refused(t, e, "Host web is locked")
	host, _ := st.GetHost(ctx, "web")
	if host.Agent == nil || host.Agent.Hostname != "rw-host" || host.Agent.Engine != "podman" || host.Agent.Arch != "arm64" ||
		host.Agent.WorkDir != "/run/user/1000/omegacd" {
		t.Fatalf("the Host's facts after the copy: %+v", host.Agent)
	}
	if len(host.Locked) != 2 || host.Locked[0].Hostname != "rw-host" || host.Locked[0].EngineVersion != "4.9.3" || !host.Locked[0].Rootless ||
		host.Locked[1].Hostname != "rw-cp" || host.Locked[1].Engine != "docker" || host.Locked[1].Arch != "amd64" ||
		host.Locked[1].WorkDir != "/home/obleey/copytest/work" {
		t.Fatalf("the lock: %+v", host.Locked)
	}
	_, e = agentV(t, url, key, "", nil, copied) // locked: refused, nothing recorded
	refused(t, e, "Host web is locked")
	if host, _ := st.GetHost(ctx, "web"); host.Agent.Hostname != "rw-host" {
		t.Fatalf("a refused connection's facts recorded: %+v", host.Agent)
	}
}

// A connection that no longer answers (the Agent's network changed, it restarted) is replaced, not a reason to lock.
func TestDeadConnectionReplaced(t *testing.T) {
	aliveTimeout = 300 * time.Millisecond
	t.Cleanup(func() { aliveTimeout = 5 * time.Second })
	h, st, url := newHub(t)
	key := approvedAgent(t, h, st, url, "web")
	agent(t, url, key, "", nil) // never reads again: never answers a ping
	if _, e := agent(t, url, key, "", nil); !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("got %v", e)
	}
	if host, _ := st.GetHost(t.Context(), "web"); host.Locked != nil {
		t.Fatalf("locked: %+v", host.Locked)
	}
}

// rotateWith answers the Control Plane's RotateKey on c with next, signed by sign, and returns the answer to it.
func rotateWith(t *testing.T, c *wire.Conn, got <-chan *agentv1.Envelope, nextKey, sign ed25519.PrivateKey) *agentv1.Envelope {
	t.Helper()
	if e := next(t, got); e.GetRotateKey() == nil {
		t.Fatalf("want RotateKey, got %v", e)
	}
	pub := nextKey.Public().(ed25519.PublicKey)
	r := &agentv1.Envelope{Body: &agentv1.Envelope_KeyRotation{KeyRotation: &agentv1.KeyRotation{PublicKey: pub,
		Signature: ed25519.Sign(sign, append([]byte(RotatePrefix), pub...))}}}
	c.Send(t.Context(), r)
	e := next(t, got)
	if e.ReplyTo != r.Id {
		t.Fatalf("want the answer to %d, got %v", r.Id, e)
	}
	return e
}

// Rotation without a gap (Q76): the connection stays up, the next one uses the new key; until it does, the old key
// still works, and using it undoes the rotation.
func TestRotation(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	old := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, old, "", nil)
	got := reading(c)

	nextKey := newKey()
	want := domain.Fingerprint(nextKey.Public().(ed25519.PublicKey))
	done := make(chan error, 1)
	var fp string
	go func() { var err error; fp, err = h.Rotate(ctx, "web"); done <- err }()
	if e := rotateWith(t, c, got, nextKey, old); e.GetEnrollmentStatus().GetFingerprint() != want {
		t.Fatalf("answered %v", e)
	}
	if err := <-done; err != nil || fp != want {
		t.Fatalf("Rotate: %s %v", fp, err)
	}
	if err := h.Send(ctx, "web", &agentv1.Envelope{Body: &agentv1.Envelope_DesiredState{DesiredState: &agentv1.DesiredState{App: "a"}}}); err != nil {
		t.Fatalf("the connection is gone after the rotation: %v", err)
	}
	if host, _ := st.GetHost(ctx, "web"); host.Fingerprint != want || !host.Approved {
		t.Fatalf("after the rotation: %+v", host)
	}
	c.Close()
	for h.session("web") != nil {
		time.Sleep(10 * time.Millisecond)
	}
	// a rotated-away key is refused at once
	_, e := agent(t, url, old, "", nil)
	refused(t, e, "no Host has the key")
	if _, e := agent(t, url, nextKey, "", nil); !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("the new key: %v", e)
	}
}

func TestRotationRefused(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	key := approvedAgent(t, h, st, url, "web")
	if _, err := h.Rotate(ctx, "web"); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline: %v", err)
	}
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	done := make(chan error, 1)
	go func() { _, err := h.Rotate(ctx, "web"); done <- err }()
	if e := rotateWith(t, c, got, newKey(), newKey()); e.GetError() == nil { // signed by a key the Host doesn't have
		t.Fatalf("a new key signed by another was taken: %v", e)
	}
	if err := <-done; err == nil {
		t.Fatal("Rotate succeeded")
	}
	waitLog(t, logs, `level=WARN msg="key rotation refused" err="the new key's signature doesn't verify" host=web`)
	if host, _ := st.GetHost(ctx, "web"); host.Fingerprint != domain.Fingerprint(key.Public().(ed25519.PublicKey)) {
		t.Fatalf("the key changed: %+v", host)
	}

	invite, _ := st.CreateInvite(ctx, "db", time.Now().Add(time.Hour))
	agent(t, url, newKey(), invite, nil)
	if _, err := h.Rotate(ctx, "db"); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("unapproved: %v", err)
	}
}

// Revocation is deleting the Host (Q22): its live connection closes, and its key is refused.
func TestRevocation(t *testing.T) {
	h, st, url := newHub(t)
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	if err := st.DeleteHost(t.Context(), "web"); err != nil {
		t.Fatal(err)
	}
	h.Disconnect("web")
	select {
	case _, ok := <-got:
		if ok {
			t.Fatal("got a message instead of the close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the revoked Agent is still connected")
	}
	_, e := agent(t, url, key, "", nil)
	refused(t, e, "this Agent's Host web was deleted and its key revoked") // Q378
}

// Q162: a renamed Host's connection is closed; its Agent, found by its key, reconnects under the new name.
func TestRenamedHostReconnects(t *testing.T) {
	h, st, url := newHub(t)
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	if err := st.RenameHost(t.Context(), "web", "web-1"); err != nil {
		t.Fatal(err)
	}
	h.Disconnect("web")
	select {
	case _, ok := <-got:
		if ok {
			t.Fatal("got a message instead of the close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still connected under the old name")
	}
	_, e := agent(t, url, key, "", nil)
	if !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("reconnecting: %v", e)
	}
	if host, _ := st.GetHost(t.Context(), "web-1"); host.Agent == nil || !host.Approved {
		t.Fatalf("renamed: %+v", host)
	}
}

// Q41: Agents of the Control Plane's minor version and one behind are served; two behind and newer ones are refused
// with what to upgrade. Every Agent's Hello is recorded, a refused one with the reason.
func TestVersionHandshake(t *testing.T) {
	h, st, url := newHub(t)
	h.version = "v0.3.1"
	key := approvedAgent(t, h, st, url, "web")
	for _, tc := range []struct {
		version, refused string
		outdated         bool // older but served (Q163)
	}{
		{"v0.3.1", "", false},
		{"v0.3.0", "", true},
		{"v0.2.7", "", true},
		{"v0.1.9", "Agent v0.1.9 is too old for this Control Plane (v0.3.1), which serves Agents from v0.2 on: upgrade the Agent", false},
		{"v0.4.0", "Agent v0.4.0 is newer than this Control Plane (v0.3.1): upgrade the Control Plane to v0.4 or later first", false},
	} {
		hello := &agentv1.Hello{AgentVersion: tc.version, ProtocolVersion: 1, Hostname: "web-1", Os: "linux", Arch: "arm64",
			Engine: "podman", EngineVersion: "5.4.2", Rootless: true, WorkDir: "/run/omegacd", WorkDirAllow: []string{"/srv/apps"}}
		c, e := agentV(t, url, key, "", nil, hello)
		if tc.refused == "" && !e.GetEnrollmentStatus().GetApproved() {
			t.Fatalf("%s: got %v", tc.version, e)
		}
		if tc.refused != "" {
			refused(t, e, tc.refused)
		}
		c.Close()
		host, _ := st.GetHost(t.Context(), "web")
		a := host.Agent
		if a == nil || a.Version != tc.version || a.Hostname != "web-1" || a.OS != "linux" || a.Arch != "arm64" ||
			a.Engine != "podman" || a.EngineVersion != "5.4.2" || !a.Rootless || a.Protocol != 1 || a.SeenAt.IsZero() ||
			!strings.Contains(a.Refused, tc.refused) || (tc.refused == "") != (a.Refused == "") || a.Outdated != tc.outdated ||
			a.Address != "127.0.0.1" || a.WorkDir != "/run/omegacd" || len(a.WorkDirAllow) != 1 || a.WorkDirAllow[0] != "/srv/apps" {
			t.Fatalf("%s: recorded %+v", tc.version, a)
		}
	}
	// Q377: a refused Agent's machine isn't taken for the Host's: only its version and why are recorded
	c, e := agentV(t, url, key, "", nil, &agentv1.Hello{AgentVersion: "v0.1.9", ProtocolVersion: 1, Hostname: "elsewhere", Arch: "amd64"})
	refused(t, e, "too old")
	c.Close()
	if a := mustHost(t, st, "web").Agent; a.Hostname != "web-1" || a.Arch != "arm64" || a.Version != "v0.1.9" || a.Refused == "" {
		t.Fatalf("refused: recorded %+v", a)
	}
	_, e = agentV(t, url, key, "", nil, nil)
	refused(t, e, "no Hello")
}

func mustHost(t *testing.T, st interface {
	GetHost(context.Context, string) (domain.Host, error)
}, name string) domain.Host {
	t.Helper()
	h, err := st.GetHost(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Q28: an Agent outside its Host's allowlist is refused even with a valid key; a narrowed list cuts a live connection.
func TestAllowlist(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	key := approvedAgent(t, h, st, url, "web")

	if _, err := h.SetAllowlist(ctx, "web", []string{"10.9.0.0/16", "not an address"}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("a bad entry: %v", err)
	}
	list, err := h.SetAllowlist(ctx, "web", []string{" 10.9.3.4/16 ", "2001:db8::1"})
	if err != nil || strings.Join(list, ",") != "10.9.0.0/16,2001:db8::1/128" {
		t.Fatalf("normalised: %v %v", list, err)
	}
	_, e := agent(t, url, key, "", nil)
	refused(t, e, "Host web's Agent may connect only from 10.9.0.0/16, 2001:db8::1/128, not from 127.0.0.1")
	waitLog(t, logs, `level=WARN msg="agent refused" remote=127.0.0.1 err="Host web's Agent may connect only from`)

	if _, err := h.SetAllowlist(ctx, "web", []string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	c, e := agent(t, url, key, "", nil)
	if !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("inside the list: %v", e)
	}
	got := reading(c)
	if _, err := h.SetAllowlist(ctx, "web", []string{"10.9.0.0/16"}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, got); !strings.Contains(e.GetError().GetMessage(), "may connect only from 10.9.0.0/16") {
		t.Fatalf("the live connection outside the new list got %v", e)
	}
	waitLog(t, logs, `level=WARN msg="agent outside the new allowlist: disconnected" host=web remote=127.0.0.1`)
	if list, err := h.SetAllowlist(ctx, "web", nil); err != nil || len(list) != 0 {
		t.Fatalf("cleared: %v %v", list, err)
	}
	if _, e := agent(t, url, key, "", nil); !e.GetEnrollmentStatus().GetApproved() {
		t.Fatalf("anywhere again: %v", e)
	}
	if host, _ := st.GetHost(ctx, "web"); len(host.AllowIPs) != 0 {
		t.Fatalf("stored %v", host.AllowIPs)
	}
}

// Q572: an invite used from outside its Host's allowlist is refused before it is used: no key recorded, and the
// invite still enrolls an Agent from inside the list.
func TestEnrollOutsideAllowlist(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	invite, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	if _, err := h.SetAllowlist(ctx, "web", []string{"203.0.113.7/32"}); err != nil {
		t.Fatal(err)
	}
	_, e := agent(t, url, newKey(), invite, nil) // from 127.0.0.1
	refused(t, e, "Host web's Agent may connect only from 203.0.113.7/32, not from 127.0.0.1")
	waitLog(t, logs, `level=WARN msg="agent refused" remote=127.0.0.1 err="Host web's Agent may connect only from`)
	if host, _ := st.GetHost(ctx, "web"); host.Fingerprint != "" {
		t.Fatalf("a key recorded: %s", host.Fingerprint)
	}
	if _, err := h.SetAllowlist(ctx, "web", []string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	key := newKey()
	if _, e := agent(t, url, key, invite, nil); !e.GetEnrollmentStatus().GetEnrolledNow() {
		t.Fatalf("the invite, from inside the list: %v", e)
	}
	if host, _ := st.GetHost(ctx, "web"); host.Fingerprint != domain.Fingerprint(key.Public().(ed25519.PublicKey)) {
		t.Fatalf("enrolled %q", host.Fingerprint)
	}
}

// Deploy sends the Desired State, serves the blobs it lists (and no other), and returns the Agent's report.
func TestDeploy(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	logs := logTo(h)
	files := map[string][]byte{"compose.yaml": []byte("services: {}\n"), "secret.sops.env": []byte("ENC[...]")}
	sums := map[string][]byte{}
	for name, b := range files {
		sum := sha256.Sum256(b)
		sums[name] = sum[:]
	}
	h.Blob = func(_ context.Context, hash string) ([]byte, error) {
		for name, sum := range sums {
			if hex.EncodeToString(sum) == hash {
				return files[name], nil
			}
		}
		return nil, domain.ErrNotFound
	}
	if err := h.Deploy(ctx, "web", &agentv1.DesiredState{App: "a"}); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline: %v", err)
	}
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)

	ds := &agentv1.DesiredState{App: "a", Revision: "r1", Op: 7, Files: []*agentv1.File{
		{Path: "compose.yaml", Sha256: sums["compose.yaml"]}, {Path: "secret.sops.env", Sha256: sums["secret.sops.env"]}}}
	done := make(chan error, 1)
	go func() { done <- h.Deploy(ctx, "web", ds) }()
	e := next(t, got)
	if e.GetDesiredState().GetOp() != 7 || len(e.GetDesiredState().GetFiles()) != 2 {
		t.Fatalf("want the Desired State, got %v", e)
	}
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_BlobRequest{BlobRequest: &agentv1.BlobRequest{Sha256: [][]byte{sums["secret.sops.env"]}}}})
	if e := next(t, got); !bytes.Equal(e.GetBlobChunk().GetData(), files["secret.sops.env"]) {
		t.Fatalf("want the blob as rendered (still encrypted), got %v", e)
	}
	other := sha256.Sum256([]byte("another Host's file"))
	req := &agentv1.Envelope{Body: &agentv1.Envelope_BlobRequest{BlobRequest: &agentv1.BlobRequest{Sha256: [][]byte{other[:]}}}}
	c.Send(ctx, req)
	if e := next(t, got); e.ReplyTo != req.Id || !strings.Contains(e.GetError().GetMessage(), "not a file of a Sync of this Agent's Host") {
		t.Fatalf("a blob outside its Desired States: %v", e)
	}
	waitLog(t, logs, `level=WARN msg="blob for an agent" blob=`+hex.EncodeToString(other[:]))
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_SyncOperationReport{SyncOperationReport: &agentv1.SyncOperationReport{
		App: "a", Op: 7, Phase: "Failed", Message: "image not found"}}})
	if err := <-done; err == nil || err.Error() != "image not found" {
		t.Fatalf("Deploy = %v, want the Agent's failure", err)
	}

	go func() { done <- h.Deploy(ctx, "web", &agentv1.DesiredState{App: "a", Op: 8}) }()
	next(t, got)
	c.Close() // the connection drops before the report
	if err := <-done; !errors.Is(err, ErrDisconnected) {
		t.Fatalf("dropped mid-Sync: %v", err)
	}

	// Q484: on the next connection the Agent asks again for a file of the Sync still Running on its Host, which this
	// connection wasn't sent; the Control Plane says which files those are, and none of another Host's
	asked := map[string]string{}
	h.SyncFile = func(_ context.Context, host, hash string) bool {
		asked[hash] = host
		return host == "web" && hash == hex.EncodeToString(sums["compose.yaml"])
	}
	c, _ = agent(t, url, key, "", nil)
	got = reading(c)
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_BlobRequest{BlobRequest: &agentv1.BlobRequest{Sha256: [][]byte{sums["compose.yaml"]}}}})
	if e := next(t, got); !bytes.Equal(e.GetBlobChunk().GetData(), files["compose.yaml"]) {
		t.Fatalf("a file of the Sync still Running on its Host: %v", e)
	}
	req = &agentv1.Envelope{Body: &agentv1.Envelope_BlobRequest{BlobRequest: &agentv1.BlobRequest{Sha256: [][]byte{other[:]}}}}
	c.Send(ctx, req)
	if e := next(t, got); e.ReplyTo != req.Id || !strings.Contains(e.GetError().GetMessage(), "not a file of a Sync of this Agent's Host") {
		t.Fatalf("a file of no Sync of its Host: %v", e)
	}
	if asked[hex.EncodeToString(other[:])] != "web" {
		t.Fatalf("asked about %v", asked)
	}
}

// M3-06: an outbox entry is applied once however often it arrives, each arrival acknowledged.
func TestOutboxExactlyOnce(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	var reported atomic.Int32
	h.Reported = func(context.Context, string) { reported.Add(1) }
	key := approvedAgent(t, h, st, url, "web")
	if err := st.CreateApp(ctx, domain.Application{Name: "app", Host: "web"}); err != nil {
		t.Fatal(err)
	}
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	entry := &agentv1.OutboxEntry{Seq: 1, TimeUnix: time.Now().Unix(), Event: &agentv1.OutboxEntry_SyncOperationReport{
		SyncOperationReport: &agentv1.SyncOperationReport{App: "app", Revision: "r1", Trigger: "self-heal", Phase: "Succeeded"}}}
	for range 3 { // a lost ack: the Agent sends it again on its next connection
		c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: entry}})
		if e := next(t, got); e.GetOutboxAck().GetSeq() != 1 {
			t.Fatalf("want the ack, got %v", e)
		}
	}
	if ops, _ := st.ListOps(ctx, "app"); len(ops) != 1 || ops[0].Trigger != "self-heal" || reported.Load() != 1 {
		t.Fatalf("applied %d times, reported %d", len(ops), reported.Load())
	}
	// Q572: one that changes nothing, on an Application not of its Host, is acknowledged and the controller not told
	approvedAgent(t, h, st, url, "db")
	if err := st.CreateApp(ctx, domain.Application{Name: "theirs", Host: "db"}); err != nil {
		t.Fatal(err)
	}
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: &agentv1.OutboxEntry{Seq: 2, Event: &agentv1.OutboxEntry_SyncOperationReport{
		SyncOperationReport: &agentv1.SyncOperationReport{App: "theirs", Trigger: "self-heal", Phase: "Succeeded"}}}}})
	if e := next(t, got); e.GetOutboxAck().GetSeq() != 2 {
		t.Fatalf("want the ack, got %v", e)
	}
	if ops, _ := st.ListOps(ctx, "theirs"); len(ops) != 0 || reported.Load() != 1 {
		t.Fatalf("another Host's Application: %d ops, reported %d", len(ops), reported.Load())
	}
}

// M3-06: a Desired State lost on the way is sent again at the Agent's next resync, and the controller hears of it.
func TestResyncHealsALostSignal(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	resynced := make(chan string, 4)
	h.Resynced = func(_ context.Context, host string, apps map[string]string, active []uint64) {
		slices.Sort(active)
		resynced <- fmt.Sprintf("%s %v %v", host, slices.Sorted(maps.Keys(apps)), active)
	}
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	sum := sha256.Sum256([]byte("v2"))
	ds := &agentv1.DesiredState{App: "app", Op: 9, Checksum: hex.EncodeToString(sum[:])}
	done := make(chan error, 1)
	go func() { done <- h.Deploy(ctx, "web", ds) }()
	next(t, got) // the Agent never sees this one: lost on the way

	old := sha256.Sum256([]byte("v1"))
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Resync{Resync: &agentv1.Resync{
		Checksums: map[string][]byte{"app": old[:], "other": old[:]}, Deploying: []uint64{4}}}})
	if e := next(t, got); e.GetDesiredState().GetOp() != 9 {
		t.Fatalf("want the lost Desired State again, got %v", e)
	}
	// Q116, Q118: its Applications, and the Sync Operations still going: deploying on it, or sent and not reported
	if r := <-resynced; r != "web [app other] [4 9]" {
		t.Fatal(r)
	}
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_SyncOperationReport{SyncOperationReport: &agentv1.SyncOperationReport{
		App: "app", Op: 9, Phase: "Succeeded"}}})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Resync{Resync: &agentv1.Resync{Checksums: map[string][]byte{"app": sum[:]}}}})
	<-resynced
	select {
	case e := <-got:
		t.Fatalf("an Agent that has it got it again: %v", e)
	case <-time.After(200 * time.Millisecond):
	}
}

// Q83: Remove asks the Agent and waits for its answer; offline there's no one to ask.
func TestRemove(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	if err := h.Remove(ctx, "web", "app", true, false); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline: %v", err)
	}
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	done := make(chan error, 1)
	go func() { done <- h.Remove(ctx, "web", "app", true, false) }()
	e := next(t, got)
	if r := e.GetRemoveApp(); r.GetApp() != "app" || !r.Volumes || r.KeepContainers {
		t.Fatalf("got %v", e)
	}
	c.Send(ctx, &agentv1.Envelope{ReplyTo: e.Id, Body: &agentv1.Envelope_AppRemoved{AppRemoved: &agentv1.AppRemoved{App: "app", Error: "volume in use"}}})
	if err := <-done; err == nil || err.Error() != "volume in use" {
		t.Fatalf("Remove = %v, want the Agent's error", err)
	}
}

// Q85/Q86: an Agent gets the credentials of the registries it asks for, sealed to its Host Key: only that key opens
// them, and a Host with no Application gets none.
func TestRegistryAuth(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	hostKey, _ := age.GenerateX25519Identity()
	invite, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	key := newKey()
	// enroll with this test's Host Key, so the test can open what is sealed to it
	cc, err := wire.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	ch, _ := cc.Recv(ctx)
	cc.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Hello{Hello: &agentv1.Hello{AgentVersion: "(devel)"}}})
	cc.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Enroll{Enroll: &agentv1.Enroll{Invite: invite, AgeRecipient: hostKey.Recipient().String()}}})
	cc.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_ChallengeResponse{ChallengeResponse: &agentv1.ChallengeResponse{
		PublicKey: key.Public().(ed25519.PublicKey), Signature: ed25519.Sign(key, append([]byte(ChallengePrefix), ch.GetChallenge().Nonce...))}}})
	cc.Recv(ctx)
	cc.Close()
	h.Approve(ctx, "web", domain.Fingerprint(key.Public().(ed25519.PublicKey)))
	// made up per run: no password, real or not, is ever written into the repository
	pull, hub := rand.Text(), rand.Text()
	for _, r := range []domain.RegistryCredential{
		{Registry: "registry.example.com:5000", Username: "deploy", Password: pull},
		{Registry: "https://index.docker.io/v1/", Username: "hub", Password: hub},
		{Registry: "ghcr.io", Username: "other", Password: rand.Text()},
	} {
		if _, err := st.SaveRegistryCredential(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ask := func() *agentv1.Envelope {
		c, _ := agent(t, url, key, "", nil)
		got := reading(c)
		req := &agentv1.Envelope{Body: &agentv1.Envelope_RegistryAuthRequest{RegistryAuthRequest: &agentv1.RegistryAuthRequest{
			Registries: []string{"docker.io", "registry.example.com:5000"}}}}
		c.Send(ctx, req)
		e := next(t, got)
		if e.ReplyTo != req.Id {
			t.Fatalf("want the answer, got %v", e)
		}
		c.Close() // gone before the next ask, or two live connections with one key lock the Host
		for h.session("web") != nil {
			time.Sleep(10 * time.Millisecond)
		}
		return e
	}
	if e := ask(); len(e.GetRegistryAuth().GetCredentials()) != 0 {
		t.Fatalf("a Host without Applications got credentials: %v", e)
	}
	st.CreateApp(ctx, domain.Application{Name: "app", Host: "web"})
	creds := ask().GetRegistryAuth().GetCredentials()
	if len(creds) != 2 {
		t.Fatalf("want the two asked for, got %v", creds)
	}
	other, _ := age.GenerateX25519Identity()
	for _, sc := range creds {
		if bytes.Contains(sc.Sealed, []byte(pull)) || bytes.Contains(sc.Sealed, []byte(hub)) {
			t.Fatal("a password in plaintext on the wire")
		}
		if _, err := OpenCredential(other, sc.Registry, sc.Sealed); err == nil {
			t.Fatal("another key opened it")
		}
		cred, err := OpenCredential(hostKey, sc.Registry, sc.Sealed)
		if err != nil || (cred.Password != pull && cred.Password != hub) {
			t.Fatalf("opened %+v, %v", cred, err)
		}
	}
}

// Q87 and Q83 through the outbox: progress goes to the controller; a removal reported later applies once.
func TestProgressAndRemovalFromOutbox(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	progress := make(chan domain.ProgressEvent, 1)
	h.Progress = func(_ context.Context, app string, p domain.ProgressEvent) { progress <- p }
	var removed atomic.Int32
	h.Removed = func(context.Context, string, string) { removed.Add(1) }
	key := approvedAgent(t, h, st, url, "web")
	st.CreateApp(ctx, domain.Application{Name: "app", Host: "web"})
	st.SetAppDeleting(ctx, "app", "volumes")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_SyncProgress{SyncProgress: &agentv1.SyncProgress{App: "app", Op: 4, Resource: "Image busybox", Status: "Pulling"}}})
	if p := <-progress; p.OpID != 4 || p.Status != "Pulling" {
		t.Fatalf("progress %+v", p)
	}
	entry := &agentv1.OutboxEntry{Seq: 1, Event: &agentv1.OutboxEntry_AppRemoved{AppRemoved: &agentv1.AppRemoved{App: "app"}}}
	for range 2 {
		c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: entry}})
		if e := next(t, got); e.GetOutboxAck().GetSeq() != 1 {
			t.Fatalf("want the ack, got %v", e)
		}
	}
	if _, err := st.GetApp(ctx, "app"); !errors.Is(err, domain.ErrNotFound) || removed.Load() != 1 {
		t.Fatalf("removal applied: %v, told %d times", err, removed.Load())
	}
}

// An Agent not approved yet is heard only once it is: until then nothing it says counts.
func TestUnapprovedAgentNotHeard(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	progress := make(chan string, 4)
	h.Progress = func(_ context.Context, app string, _ domain.ProgressEvent) { progress <- app }
	invite, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	must(t, st.CreateApp(ctx, domain.Application{Name: "app", Host: "web", AutoSync: true}))
	if _, err := st.SaveRegistryCredential(ctx, domain.RegistryCredential{Registry: "ghcr.io", Username: "u", Password: rand.Text()}); err != nil {
		t.Fatal(err)
	}
	key := newKey()
	c, _ := agent(t, url, key, invite, nil)
	got := reading(c)
	early := &agentv1.Envelope{Id: 7, Body: &agentv1.Envelope_RegistryAuthRequest{RegistryAuthRequest: &agentv1.RegistryAuthRequest{Registries: []string{"ghcr.io"}}}}
	for _, e := range []*agentv1.Envelope{early,
		{Body: &agentv1.Envelope_SyncProgress{SyncProgress: &agentv1.SyncProgress{App: "app", Op: 1, Status: "Pulling"}}},
		{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: &agentv1.OutboxEntry{Seq: 1, Event: &agentv1.OutboxEntry_SyncOperationReport{
			SyncOperationReport: &agentv1.SyncOperationReport{App: "app", Trigger: "rollback", Phase: string(domain.OpSucceeded)}}}}},
	} {
		c.Send(ctx, e)
	}
	// sends only queue: approved once the hub has read all three, or they'd arrive approved
	for deadline := time.Now().Add(10 * time.Second); strings.Count(logs.String(), "an envelope from an Agent not approved yet: ignored") < 3; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not all three read:\n%s", logs.String())
		}
	}
	must(t, h.Approve(ctx, "web", domain.Fingerprint(key.Public().(ed25519.PublicKey))))
	late := &agentv1.Envelope{Id: 8, Body: &agentv1.Envelope_RegistryAuthRequest{RegistryAuthRequest: &agentv1.RegistryAuthRequest{Registries: []string{"ghcr.io"}}}}
	c.Send(ctx, late)
	for e := next(t, got); e.ReplyTo != late.Id; e = next(t, got) { // read in order: the early ones are behind it
		if e.ReplyTo == early.Id || e.GetOutboxAck() != nil {
			t.Fatalf("answered before its approval: %v", e)
		}
	}
	a, _ := st.GetApp(ctx, "app")
	if ops, _ := st.ListOps(ctx, "app"); len(ops) != 0 || a.RolledBack || len(progress) != 0 {
		t.Fatalf("believed before its approval: ops %v, rolled back %v, progress %d", ops, a.RolledBack, len(progress))
	}
}

// An Agent speaks only for its own Host's Applications: its progress and its removals of another's change nothing.
func TestAgentSpeaksOnlyForItsHost(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	progress := make(chan string, 4)
	h.Progress = func(_ context.Context, app string, _ domain.ProgressEvent) { progress <- app }
	var removed atomic.Int32
	h.Removed = func(context.Context, string, string) { removed.Add(1) }
	approvedAgent(t, h, st, url, "victim")
	key := approvedAgent(t, h, st, url, "web")
	must(t, st.CreateApp(ctx, domain.Application{Name: "theirs", Host: "victim"}))
	must(t, st.SetAppDeleting(ctx, "theirs", "volumes"))
	must(t, st.CreateApp(ctx, domain.Application{Name: "mine", Host: "web"}))
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_SyncProgress{SyncProgress: &agentv1.SyncProgress{App: "theirs", Op: 1, Status: "Pulling"}}})
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: &agentv1.OutboxEntry{Seq: 1,
		Event: &agentv1.OutboxEntry_AppRemoved{AppRemoved: &agentv1.AppRemoved{App: "theirs"}}}}})
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_SyncProgress{SyncProgress: &agentv1.SyncProgress{App: "mine", Op: 2, Status: "Pulling"}}})
	if app := <-progress; app != "mine" { // in order: by now the others were handled
		t.Fatalf("progress for another Host's Application: %s", app)
	}
	if e := next(t, got); e.GetOutboxAck().GetSeq() != 1 {
		t.Fatalf("want the ack, got %v", e)
	}
	if _, err := st.GetApp(ctx, "theirs"); err != nil || removed.Load() != 0 {
		t.Fatalf("another Host's Application removed: %v, told %d times", err, removed.Load())
	}
}

// Enrollment refuses a Host Key that isn't an age recipient: everything later encrypted to it would fail.
func TestEnrollRefusesABadHostKey(t *testing.T) {
	_, st, url := newHub(t)
	ctx := t.Context()
	invite, _ := st.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	c, err := wire.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	key := newKey()
	ch, _ := c.Recv(ctx)
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Hello{Hello: &agentv1.Hello{AgentVersion: "(devel)"}}})
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_Enroll{Enroll: &agentv1.Enroll{Invite: invite, AgeRecipient: "age1-not-a-key"}}})
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_ChallengeResponse{ChallengeResponse: &agentv1.ChallengeResponse{
		PublicKey: key.Public().(ed25519.PublicKey), Signature: ed25519.Sign(key, append([]byte(ChallengePrefix), ch.GetChallenge().Nonce...))}}})
	e, _ := c.Recv(ctx)
	refused(t, e, `the Host Key "age1-not-a-key" isn't an age recipient`)
	if h, _ := st.GetHost(ctx, "web"); h.Fingerprint != "" {
		t.Fatalf("enrolled with it: %+v", h)
	}
}

func TestCredentialFormat(t *testing.T) {
	if _, err := SealCredential("not-a-recipient", domain.RegistryCredential{}); err == nil {
		t.Fatal("sealed to no key")
	}
	id, _ := age.GenerateX25519Identity()
	var buf bytes.Buffer
	w, _ := age.Encrypt(&buf, id.Recipient())
	w.Write([]byte("not json"))
	w.Close()
	if _, err := OpenCredential(id, "r.example.com", buf.Bytes()); err == nil || !strings.Contains(err.Error(), "registry r.example.com") {
		t.Fatalf("opened garbage: %v", err)
	}
}

// Remove on a connection that drops, or a context that ends, before the Agent answers.
func TestRemoveUnanswered(t *testing.T) {
	h, st, url := newHub(t)
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := h.Remove(ctx, "web", "app", false, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no answer: %v", err)
	}
	next(t, got)
	done := make(chan error, 1)
	go func() { done <- h.Remove(t.Context(), "web", "app", false, false) }()
	next(t, got)
	c.Close()
	if err := <-done; !errors.Is(err, ErrDisconnected) {
		t.Fatalf("dropped: %v", err)
	}
}

// A removal from the outbox of a Host deleted meanwhile isn't acknowledged: nothing applied it.
func TestOutboxRemovalOfAGoneHost(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	st.DeleteHost(ctx, "web")
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: &agentv1.OutboxEntry{Seq: 1,
		Event: &agentv1.OutboxEntry_AppRemoved{AppRemoved: &agentv1.AppRemoved{App: "app"}}}}})
	c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_OutboxEntry{OutboxEntry: &agentv1.OutboxEntry{Seq: 2,
		Event: &agentv1.OutboxEntry_SyncOperationReport{SyncOperationReport: &agentv1.SyncOperationReport{App: "app"}}}}})
	select {
	case e := <-got:
		t.Fatalf("acknowledged: %v", e)
	case <-time.After(300 * time.Millisecond):
	}
}

// Remove on a connection that closed but is still registered (the hub hears the close a moment later): the send
// fails, and the delete reads as disconnected, which the controller retries on resync.
func TestRemoveOnAClosingConnection(t *testing.T) {
	h, _, url := newHub(t)
	c, err := wire.Dial(t.Context(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	approved := make(chan struct{})
	close(approved)
	h.mu.Lock()
	h.conns["web"] = &session{conn: c, approved: approved, removes: map[uint64]chan *agentv1.AppRemoved{},
		logs: map[uint64]chan *agentv1.LogChunk{}, diffs: map[uint64]chan *agentv1.DiffResult{}, files: map[string]bool{},
		imports: map[uint64]importWait{}, deploys: map[uint64]chan *agentv1.SyncOperationReport{}, sent: map[uint64]*agentv1.DesiredState{}}
	h.mu.Unlock()
	if err := h.Deploy(t.Context(), "web", &agentv1.DesiredState{Op: 1}); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Deploy = %v", err)
	}
	if _, err := h.Rotate(t.Context(), "web"); err == nil {
		t.Fatal("rotated over a closed connection")
	}
	if err := h.Remove(t.Context(), "web", "app", false, false); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Remove = %v", err)
	}
	if err := h.Logs(t.Context(), "web", "app", "", false, 0, io.Discard); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Logs = %v", err)
	}
	if _, err := h.Diff(t.Context(), "web", &agentv1.DesiredState{}); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Diff = %v", err)
	}
	if _, err := h.Import(t.Context(), "web", importer.Request{}); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("Import = %v", err)
	}
}

// M6-05: Import asks the Agent and collects each stack's answer until it is done: its error, or why there is none. An
// Import that stopped reading never holds up the connection; an Agent too old to import is told at once (Q322).
func TestImport(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	req := importer.Request{HostName: "web"}
	if _, err := h.Import(ctx, "web", req); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline: %v", err)
	}
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	stack := func(name string) *agentv1.ImportResult {
		return &agentv1.ImportResult{Result: []byte(`{"Name":"` + name + `"}`), Files: map[string][]byte{"compose.yaml": []byte("x")}}
	}
	ask := func(answers ...*agentv1.ImportResult) ([]importer.Result, error) {
		var out []importer.Result
		done := make(chan error, 1)
		go func() {
			var err error
			out, err = h.Import(ctx, "web", req)
			done <- err
		}()
		e := next(t, got)
		if string(e.GetImportRequest().GetRequest()) == "" || !strings.Contains(string(e.GetImportRequest().GetRequest()), `"HostName":"web"`) {
			t.Fatalf("want the ImportRequest, got %v", e)
		}
		for _, a := range answers {
			c.Send(ctx, &agentv1.Envelope{ReplyTo: e.Id, Body: &agentv1.Envelope_ImportResult{ImportResult: a}})
		}
		err := <-done
		return out, err
	}
	if out, err := ask(stack("a"), stack("b"), &agentv1.ImportResult{Done: true}); err != nil || len(out) != 2 || out[1].Name != "b" ||
		string(out[0].Files["compose.yaml"]) != "x" {
		t.Fatalf("answers %+v %v", out, err)
	}
	if _, err := ask(&agentv1.ImportResult{Done: true, Error: "list containers: no engine"}); err == nil || err.Error() != "list containers: no engine" {
		t.Fatalf("the Agent's error: %v", err)
	}
	// a broken answer ends the Import; the Agent's later answers to it are dropped, the connection still served
	if _, err := ask(&agentv1.ImportResult{Result: []byte("{not json")}, stack("b"), stack("c"), &agentv1.ImportResult{Done: true}); err == nil ||
		!strings.Contains(err.Error(), "the Agent's import") {
		t.Fatalf("a broken answer: %v", err)
	}
	c.Send(ctx, &agentv1.Envelope{ReplyTo: 999, Body: &agentv1.Envelope_ImportResult{ImportResult: stack("x")}}) // asked by no one
	if out, err := ask(stack("d"), &agentv1.ImportResult{Done: true}); err != nil || len(out) != 1 {
		t.Fatalf("after: %v %v", out, err)
	}

	ictx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := h.Import(ictx, "web", req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no answer: %v", err)
	}
	next(t, got)
	done := make(chan error, 1)
	go func() { _, err := h.Import(ctx, "web", req); done <- err }()
	next(t, got)
	c.Close()
	if err := <-done; !errors.Is(err, ErrDisconnected) {
		t.Fatalf("dropped: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); h.session("web") != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the session didn't end")
		}
	}

	h.version = "v0.2.0"
	c, _ = agentV(t, url, key, "", nil, &agentv1.Hello{AgentVersion: "v0.1.3", ProtocolVersion: 1})
	defer c.Close()
	reading(c)
	if _, err := h.Import(ctx, "web", req); err == nil || err.Error() != "host web: its Agent is v0.1.3, which can't import: upgrade it to v0.2 or later" {
		t.Fatalf("too old: %v", err)
	}
}

// M4-02: an Agent's status reports are kept for its own Host's apps and the controller is told; when it leaves, the
// Host records the time.
func TestStatusReports(t *testing.T) {
	h, st, url := newHub(t)
	logs := logTo(h)
	ctx := t.Context()
	told := make(chan string, 4)
	h.Status = func(_ context.Context, app string) { told <- app }
	key := approvedAgent(t, h, st, url, "web")
	if h.Online("web") {
		t.Fatal("online with no connection")
	}
	st.CreateApp(ctx, domain.Application{Name: "app", Host: "web"})
	st.CreateApp(ctx, domain.Application{Name: "elsewhere", Host: "other"})
	c, _ := agent(t, url, key, "", nil)
	if !h.Online("web") {
		t.Fatal("not online while connected")
	}
	live, _ := json.Marshal(domain.LiveState{Health: domain.Healthy, Containers: []domain.Container{{Name: "app-1"}}})
	send := func(r *agentv1.StatusReport) {
		c.Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_StatusReport{StatusReport: r}})
	}
	send(&agentv1.StatusReport{App: "elsewhere", Health: "Healthy", LiveState: live})          // not its Host's
	send(&agentv1.StatusReport{App: "app", Health: "Healthy", LiveState: []byte("{not json")}) // broken
	send(&agentv1.StatusReport{App: "app", Revision: "r1", Health: "Healthy", Drifted: true, LiveState: live,
		Drift: []byte(`[{"service":"app","change":"changed"}]`), Details: []byte(`{"volume/data":{"driver":"local"}}`), TimeUnix: 1794200000})
	if app := <-told; app != "app" {
		t.Fatalf("told about %s", app)
	}
	got, err := st.AgentStatus(ctx, "app")
	if err != nil || got.Revision != "r1" || got.Health != domain.Healthy || !got.Drifted || got.Live.Containers[0].Name != "app-1" ||
		got.Drift[0].Service != "app" || got.Details["volume/data"]["driver"] != "local" || got.At.Unix() != 1794200000 {
		t.Fatalf("kept %+v %v", got, err)
	}
	if _, err := st.AgentStatus(ctx, "elsewhere"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("kept another Host's app's report")
	}
	waitLog(t, logs, `level=WARN msg="keep an agent's status report" app=elsewhere`)
	waitLog(t, logs, `level=WARN msg="an agent's status report" app=app err=`)
	select {
	case app := <-told:
		t.Fatalf("told about %s too", app)
	default:
	}

	c.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if hst, _ := st.GetHost(ctx, "web"); hst.Agent != nil && !hst.Agent.LeftAt.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no time recorded for the Agent leaving")
		}
	}
	if h.Online("web") {
		t.Fatal("online after leaving")
	}
}

// failWriter is a viewer that went away.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("viewer gone") }

// M4-02: logs stream from the Agent: chunks until done, its error; a viewer that leaves or a context that ends stops
// the Agent (LogsStop); a connection that drops ends them.
func TestLogs(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	var out bytes.Buffer
	if err := h.Logs(ctx, "web", "app", "", false, 10, &out); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline: %v", err)
	}
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	chunk := func(id uint64, ch *agentv1.LogChunk) {
		c.Send(ctx, &agentv1.Envelope{ReplyTo: id, Body: &agentv1.Envelope_LogChunk{LogChunk: ch}})
	}
	done := make(chan error, 1)
	go func() { done <- h.Logs(ctx, "web", "app", "app-1", false, 10, &out) }()
	e := next(t, got)
	if r := e.GetLogsRequest(); r.GetApp() != "app" || r.Service != "app-1" || r.Tail != 10 || r.Follow {
		t.Fatalf("request %v", e)
	}
	chunk(e.Id, &agentv1.LogChunk{Data: []byte("one\n")})
	chunk(e.Id, &agentv1.LogChunk{Data: []byte("two\n")})
	chunk(e.Id, &agentv1.LogChunk{Done: true})
	if err := <-done; err != nil || out.String() != "one\ntwo\n" {
		t.Fatalf("logs %q %v", out.String(), err)
	}
	chunk(999, &agentv1.LogChunk{Data: []byte("for no one")}) // a request that ended: dropped

	go func() { done <- h.Logs(ctx, "web", "app", "nope", false, 0, &out) }()
	e = next(t, got)
	chunk(e.Id, &agentv1.LogChunk{Done: true, Error: "no container for nope"})
	if err := <-done; err == nil || err.Error() != "no container for nope" {
		t.Fatalf("the Agent's error: %v", err)
	}

	go func() { done <- h.Logs(ctx, "web", "app", "", true, 0, failWriter{}) }()
	e = next(t, got)
	chunk(e.Id, &agentv1.LogChunk{Data: []byte("x")})
	if stop := next(t, got); stop.GetLogsStop() == nil || stop.ReplyTo != e.Id {
		t.Fatalf("want LogsStop for %d, got %v", e.Id, stop)
	}
	if err := <-done; err == nil {
		t.Fatal("the viewer left: no error")
	}

	lctx, cancel := context.WithCancel(ctx)
	go func() { done <- h.Logs(lctx, "web", "app", "", true, 0, &out) }()
	e = next(t, got)
	cancel()
	if stop := next(t, got); stop.GetLogsStop() == nil || stop.ReplyTo != e.Id {
		t.Fatalf("want LogsStop, got %v", stop)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	go func() { done <- h.Logs(ctx, "web", "app", "", true, 0, &out) }()
	next(t, got)
	c.Close()
	if err := <-done; !errors.Is(err, ErrDisconnected) {
		t.Fatalf("dropped: %v", err)
	}
}

// M4-11: Diff asks the Agent with the Desired State (its files then fetchable) and returns its answer, its error, or
// why there is none.
func TestDiff(t *testing.T) {
	h, st, url := newHub(t)
	ctx := t.Context()
	ds := &agentv1.DesiredState{App: "app", Revision: "r2", Files: []*agentv1.File{{Path: "compose.yaml", Sha256: bytes.Repeat([]byte{7}, 32)}}}
	if _, err := h.Diff(ctx, "web", ds); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline: %v", err)
	}
	h.Blob = func(context.Context, string) ([]byte, error) { return []byte("services: {}\n"), nil }
	key := approvedAgent(t, h, st, url, "web")
	c, _ := agent(t, url, key, "", nil)
	got := reading(c)
	answer := func(res *agentv1.DiffResult) ([]domain.ServiceDiff, error) {
		done := make(chan struct{})
		var out []domain.ServiceDiff
		var err error
		go func() { out, err = h.Diff(ctx, "web", ds); close(done) }()
		e := next(t, got)
		if e.GetDiffRequest().GetDesiredState().GetRevision() != "r2" {
			t.Fatalf("want the DiffRequest, got %v", e)
		}
		// its files are this Agent's to fetch now
		req := &agentv1.Envelope{Body: &agentv1.Envelope_BlobRequest{BlobRequest: &agentv1.BlobRequest{Sha256: [][]byte{ds.Files[0].Sha256}}}}
		c.Send(ctx, req)
		if b := next(t, got); b.GetBlobChunk() == nil {
			t.Fatalf("its file wasn't served: %v", b)
		}
		c.Send(ctx, &agentv1.Envelope{ReplyTo: e.Id, Body: &agentv1.Envelope_DiffResult{DiffResult: res}})
		<-done
		return out, err
	}
	if out, err := answer(&agentv1.DiffResult{Services: []byte(`[{"service":"web","change":"changed"}]`)}); err != nil || len(out) != 1 || out[0].Service != "web" {
		t.Fatalf("answer %+v %v", out, err)
	}
	if _, err := answer(&agentv1.DiffResult{Error: "compose file not found"}); err == nil || err.Error() != "compose file not found" {
		t.Fatalf("the Agent's error: %v", err)
	}
	if _, err := answer(&agentv1.DiffResult{Services: []byte("{not json")}); err == nil || !strings.Contains(err.Error(), "the Agent's diff") {
		t.Fatalf("a broken answer: %v", err)
	}
	c.Send(ctx, &agentv1.Envelope{ReplyTo: 999, Body: &agentv1.Envelope_DiffResult{DiffResult: &agentv1.DiffResult{}}}) // asked by no one: dropped

	dctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := h.Diff(dctx, "web", ds); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no answer: %v", err)
	}
	next(t, got)
	done := make(chan error, 1)
	go func() { _, err := h.Diff(ctx, "web", ds); done <- err }()
	next(t, got)
	c.Close()
	if err := <-done; !errors.Is(err, ErrDisconnected) {
		t.Fatalf("dropped: %v", err)
	}
}

// From M4-06: closing the hub ends every Agent connection and returns only once their sessions recorded the Agent
// leaving, so the server can close the store after it.
func TestCloseWaitsForSessions(t *testing.T) {
	h, st, url := newHub(t)
	key := approvedAgent(t, h, st, url, "edge")
	c, _ := agent(t, url, key, "", nil)
	for deadline := time.Now().Add(5 * time.Second); h.session("edge") == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not connected")
		}
	}
	h.Close()
	if host, _ := st.GetHost(t.Context(), "edge"); host.Agent == nil || host.Agent.LeftAt.IsZero() {
		t.Fatalf("the Agent's leaving not recorded before Close returned: %+v", host.Agent)
	}
	if _, err := c.Recv(t.Context()); err == nil {
		t.Fatal("the Agent's connection is still open")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
