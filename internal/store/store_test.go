package store

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/obleey/omegacd/internal/crypto"
	"github.com/obleey/omegacd/internal/domain"
)

var ctx = context.Background()

func open(t *testing.T) (*Store, string) {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "omegacd.db")
	s, err := Open(path, crypto.NewSealer(id))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}

func TestReopenKeepsSchema(t *testing.T) {
	s, path := open(t)
	must(t, s.CreateApp(ctx, domain.Application{Name: "a"}))
	s.Close()
	s2, err := Open(path, s.sealer)
	must(t, err)
	defer s2.Close()
	_, err = s2.GetApp(ctx, "a")
	must(t, err)
}

// Q105: a new database starts at v0.2's schema, past every version v0.1 counted to.
func TestNewDatabaseIsV02(t *testing.T) {
	s, _ := open(t)
	var v int
	must(t, s.db.QueryRow(`PRAGMA user_version`).Scan(&v))
	if v != schemaBase+len(migrations) {
		t.Fatalf("user_version %d", v)
	}
}

// Q90, Q105: a v0.1 database (or v0.2's before its fresh schema) is refused with what to do, and left as it was:
// not a byte changed, no journal files next to it.
func TestOldDatabaseIsRefusedUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "omegacd.db")
	old, err := sql.Open("sqlite", "file:"+path)
	must(t, err)
	_, err = old.Exec(`CREATE TABLE apps (name TEXT PRIMARY KEY); INSERT INTO apps VALUES ('web'); PRAGMA user_version = 16`)
	must(t, err)
	must(t, old.Close())
	before, err := os.ReadFile(path)
	must(t, err)

	id, _ := age.GenerateX25519Identity()
	_, err = Open(path, crypto.NewSealer(id))
	wantErr(t, err, ErrOldDatabase)
	if !strings.Contains(err.Error(), "user_version 16") || !strings.Contains(err.Error(), "omegacd app export") {
		t.Fatalf("message: %v", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("the old database changed")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("files next to it: %v", entries)
	}
}

func TestApps(t *testing.T) {
	s, _ := open(t)
	a := domain.Application{
		Name: "web", RepoURL: "https://example.com/r.git", Path: "apps/web", TargetRevision: "main",
		ComposeFiles: []string{"compose.yaml", "override.yaml"}, Profiles: []string{"prod"},
		Host: "edge", AutoSync: true, Prune: true, PruneVolumes: true, RolledBack: true,
		Kind: domain.KindCompose, Parent: "root", NotInGit: true, WorkDir: "/srv/apps",
		CreatedAt: time.Unix(1700000000, 0).UTC(),
	}
	must(t, s.CreateApp(ctx, a))
	wantErr(t, s.CreateApp(ctx, a), domain.ErrAlreadyExists)

	got, err := s.GetApp(ctx, "web")
	must(t, err)
	if !reflect.DeepEqual(got, a) {
		t.Fatalf("got %+v\nwant %+v", got, a)
	}

	a.SelfHeal, a.RolledBack, a.Profiles, a.Parent, a.NotInGit = true, false, nil, "", false
	must(t, s.UpdateApp(ctx, a))
	got, _ = s.GetApp(ctx, "web")
	if !got.SelfHeal || got.RolledBack || got.Profiles != nil || got.Parent != "" || got.NotInGit || !got.CreatedAt.Equal(a.CreatedAt) {
		t.Fatalf("update not applied: %+v", got)
	}
	wantErr(t, s.UpdateApp(ctx, domain.Application{Name: "nope"}), domain.ErrNotFound)

	must(t, s.CreateApp(ctx, domain.Application{Name: "api"}))
	apps, err := s.ListApps(ctx)
	must(t, err)
	if len(apps) != 2 || apps[0].Name != "api" || apps[1].Name != "web" {
		t.Fatalf("list: %+v", apps)
	}
	if apps[0].CreatedAt.IsZero() {
		t.Fatal("CreatedAt should default to now")
	}

	must(t, s.DeleteApp(ctx, "web"))
	wantErr(t, s.DeleteApp(ctx, "web"), domain.ErrNotFound)
	_, err = s.GetApp(ctx, "web")
	wantErr(t, err, domain.ErrNotFound)
}

func TestOps(t *testing.T) {
	s, _ := open(t)
	must(t, s.CreateApp(ctx, domain.Application{Name: "web"}))
	_, err := s.CreateOp(ctx, domain.SyncOperation{App: "missing"})
	wantErr(t, err, domain.ErrNotFound)

	_, err = s.LastSucceededOp(ctx, "web")
	wantErr(t, err, domain.ErrNotFound)

	var ids []int64
	for i := range 25 {
		id, err := s.CreateOp(ctx, domain.SyncOperation{App: "web", Revision: "sha", TreeHash: "tree", Trigger: "manual"})
		must(t, err)
		ids = append(ids, id)
		phase := domain.OpSucceeded
		if i == 24 {
			phase = domain.OpFailed
		}
		must(t, s.FinishOp(ctx, id, phase, "msg"))
	}
	wantErr(t, s.FinishOp(ctx, 99999, domain.OpFailed, ""), domain.ErrNotFound)

	ops, err := s.ListOps(ctx, "web")
	must(t, err)
	if len(ops) != 25 || ops[0].ID != ids[24] || ops[24].ID != ids[0] { // kept until retention prunes (Q112)
		t.Fatalf("want all 25, newest first, got %d (first %d)", len(ops), ops[0].ID)
	}
	if ops[0].Phase != domain.OpFailed || ops[0].Message != "msg" || ops[0].FinishedAt.IsZero() || ops[0].StartedAt.IsZero() {
		t.Fatalf("op fields: %+v", ops[0])
	}

	last, err := s.LastSucceededOp(ctx, "web")
	must(t, err)
	if last.ID != ids[23] {
		t.Fatalf("last succeeded = %d, want %d", last.ID, ids[23])
	}

	running, err := s.CreateOp(ctx, domain.SyncOperation{App: "web", Revision: "r2"})
	must(t, err)
	op, err := s.GetOp(ctx, running)
	must(t, err)
	if op.Phase != domain.OpRunning || op.Revision != "r2" || !op.FinishedAt.IsZero() {
		t.Fatalf("running op: %+v", op)
	}
	_, err = s.GetOp(ctx, 99999)
	wantErr(t, err, domain.ErrNotFound)

	must(t, s.DeleteApp(ctx, "web"))
	ops, _ = s.ListOps(ctx, "web")
	if len(ops) != 0 {
		t.Fatalf("ops not deleted with app: %d", len(ops))
	}
}

func TestRegistryCredentials(t *testing.T) {
	s, _ := open(t)
	id, err := s.SaveRegistryCredential(ctx, domain.RegistryCredential{Registry: "ghcr.io", Username: "u", Password: "pw"})
	must(t, err)
	_, err = s.SaveRegistryCredential(ctx, domain.RegistryCredential{Registry: "ghcr.io"})
	wantErr(t, err, domain.ErrAlreadyExists)

	_, err = s.SaveRegistryCredential(ctx, domain.RegistryCredential{ID: id, Registry: "ghcr.io", Username: "u2"})
	must(t, err)
	creds, err := s.ListRegistryCredentials(ctx)
	must(t, err)
	want := domain.RegistryCredential{ID: id, Registry: "ghcr.io", Username: "u2", Password: "pw", HasPassword: true}
	if len(creds) != 1 || creds[0] != want {
		t.Fatalf("got %+v", creds)
	}

	_, err = s.SaveRegistryCredential(ctx, domain.RegistryCredential{ID: 999, Registry: "x"})
	wantErr(t, err, domain.ErrNotFound)
	must(t, s.DeleteRegistryCredential(ctx, id))
	wantErr(t, s.DeleteRegistryCredential(ctx, id), domain.ErrNotFound)
}

// People's keys (Q189, Q291): changed by name, their Hosts renamed and deleted with them, a key whose Hosts are all
// gone covering none; the Master Key, a Host Key, a key twice and an unknown Host refused.
func TestEncryptionKeys(t *testing.T) {
	s, _ := open(t)
	for _, h := range []string{"web", "db"} {
		_, err := s.CreateInvite(ctx, h, time.Now().Add(time.Hour))
		must(t, err)
	}
	invite, err := s.CreateInvite(ctx, "edge", time.Now().Add(time.Hour))
	must(t, err)
	_, err = s.Enroll(ctx, invite, []byte("key"), "age1edge", time.Now())
	must(t, err)

	must(t, s.SaveEncryptionKey(ctx, domain.EncryptionKey{Name: "laptop", Recipient: "age1laptop", AllHosts: true}))
	must(t, s.SaveEncryptionKey(ctx, domain.EncryptionKey{Name: "ana", Recipient: "age1ana", Hosts: []string{"web", "db"}}))
	must(t, s.SaveEncryptionKey(ctx, domain.EncryptionKey{Name: "laptop", Recipient: "age1laptop2", Hosts: []string{"web"}}))
	must(t, s.RenameHost(ctx, "web", "web-1"))
	must(t, s.DeleteHost(ctx, "db"))
	keys, err := s.ListEncryptionKeys(ctx)
	must(t, err)
	want := []domain.EncryptionKey{{Name: "ana", Recipient: "age1ana", Hosts: []string{"web-1"}},
		{Name: "laptop", Recipient: "age1laptop2", Hosts: []string{"web-1"}}}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("got %+v", keys)
	}
	must(t, s.DeleteHost(ctx, "web-1"))
	if keys, _ = s.ListEncryptionKeys(ctx); len(keys) != 2 || len(keys[0].Hosts) != 0 || keys[0].AllHosts {
		t.Fatalf("a key whose Hosts are gone: %+v", keys)
	}

	for _, c := range []struct {
		k    domain.EncryptionKey
		want error
		says string
	}{
		{domain.EncryptionKey{Name: "x", Recipient: s.sealer.Recipient(), AllHosts: true}, domain.ErrInvalid, "Master Key"},
		{domain.EncryptionKey{Name: "x", Recipient: "age1edge", AllHosts: true}, domain.ErrInvalid, "Host Key of edge"},
		{domain.EncryptionKey{Name: "x", Recipient: "age1ana", AllHosts: true}, domain.ErrAlreadyExists, ""},
		{domain.EncryptionKey{Name: "x", Recipient: "age1x", Hosts: []string{"gone"}}, domain.ErrNotFound, `no Host "gone"`},
		{domain.EncryptionKey{Name: "x", Recipient: "age1x", Hosts: []string{"edge", "edge"}}, domain.ErrAlreadyExists, ""},
	} {
		if err := s.SaveEncryptionKey(ctx, c.k); !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%+v: %v", c.k, err)
		}
	}
	if keys, _ = s.ListEncryptionKeys(ctx); len(keys) != 2 {
		t.Fatalf("a refused key was kept: %+v", keys)
	}
	must(t, s.DeleteEncryptionKey(ctx, "ana"))
	wantErr(t, s.DeleteEncryptionKey(ctx, "ana"), domain.ErrNotFound)
}

func TestTokens(t *testing.T) {
	s, _ := open(t)
	tok, plain, err := s.CreateToken(ctx, "ci")
	must(t, err)
	if !strings.HasPrefix(plain, "ocd_") || len(plain) != 4+43 || tok.ID == 0 || tok.Hash != hashToken(plain) {
		t.Fatalf("token: %+v %q", tok, plain)
	}
	_, _, err = s.CreateToken(ctx, "ci")
	wantErr(t, err, domain.ErrAlreadyExists)
	_, _, err = s.CreateToken(ctx, "")
	wantErr(t, err, domain.ErrInvalid)

	_, err = s.VerifyToken(ctx, "ocd_wrong")
	wantErr(t, err, domain.ErrNotFound)
	got, err := s.VerifyToken(ctx, plain)
	must(t, err)
	if got.ID != tok.ID || got.LastUsed.IsZero() {
		t.Fatalf("verify: %+v", got)
	}

	list, err := s.ListTokens(ctx)
	must(t, err)
	if len(list) != 1 || list[0].Name != "ci" || list[0].LastUsed.IsZero() || list[0].CreatedAt.IsZero() {
		t.Fatalf("list: %+v", list)
	}

	must(t, s.DeleteToken(ctx, tok.ID))
	wantErr(t, s.DeleteToken(ctx, tok.ID), domain.ErrNotFound)
	_, err = s.VerifyToken(ctx, plain)
	wantErr(t, err, domain.ErrNotFound)
}

func TestAdmin(t *testing.T) {
	s, _ := open(t)
	_, _, err := s.AdminPasswordHash(ctx)
	wantErr(t, err, domain.ErrNotFound)
	must(t, s.SetAdminPassword(ctx, "h1", true))
	must(t, s.SetAdminPassword(ctx, "h2", false))
	h, mc, err := s.AdminPasswordHash(ctx)
	must(t, err)
	if h != "h2" || mc {
		t.Fatalf("got %q %v", h, mc)
	}
}

func TestSessions(t *testing.T) {
	s, path := open(t)
	exp := time.Now().Add(time.Hour).Truncate(time.Microsecond).UTC()
	must(t, s.CreateSession(ctx, "a", exp, exp.Add(time.Hour)))
	must(t, s.CreateSession(ctx, "b", exp, exp.Add(time.Hour)))
	must(t, s.CreateSession(ctx, "c", exp, exp.Add(time.Hour)))
	wantErr(t, s.CreateSession(ctx, "a", exp, exp), domain.ErrAlreadyExists)
	got, err := s.GetSession(ctx, "a")
	must(t, err)
	if !got.Equal(exp) {
		t.Fatalf("expires %v, want %v", got, exp)
	}
	_, err = s.GetSession(ctx, "nope")
	wantErr(t, err, domain.ErrNotFound)

	must(t, s.ExtendSession(ctx, "a", time.Now().Add(-time.Second)))
	_, err = s.GetSession(ctx, "a")
	wantErr(t, err, domain.ErrNotFound)
	wantErr(t, s.ExtendSession(ctx, "nope", exp), domain.ErrNotFound)
	must(t, s.CreateSession(ctx, "d", exp, exp.Add(time.Hour))) // purges expired "a"
	var n int
	must(t, s.db.QueryRow(`SELECT count(*) FROM sessions WHERE hash = 'a'`).Scan(&n))
	if n != 0 {
		t.Fatal("expired session not purged")
	}

	must(t, s.DeleteSession(ctx, "d"))
	_, err = s.GetSession(ctx, "d")
	wantErr(t, err, domain.ErrNotFound)

	must(t, s.DeleteSessionsExcept(ctx, "b"))
	_, err = s.GetSession(ctx, "c")
	wantErr(t, err, domain.ErrNotFound)

	// Q430: never past its end: created with an expiry beyond it, slid beyond it, or ended while it would still slide
	end := time.Now().Add(time.Minute).Truncate(time.Microsecond).UTC()
	must(t, s.CreateSession(ctx, "e", end.Add(time.Hour), end))
	if got, _ := s.GetSession(ctx, "e"); !got.Equal(end) {
		t.Fatalf("created past its end: expires %v, want %v", got, end)
	}
	must(t, s.ExtendSession(ctx, "e", end.Add(time.Hour)))
	if got, _ := s.GetSession(ctx, "e"); !got.Equal(end) {
		t.Fatalf("slid past its end: expires %v, want %v", got, end)
	}
	must(t, s.CreateSession(ctx, "f", exp, time.Now().Add(-time.Second)))
	_, err = s.GetSession(ctx, "f")
	wantErr(t, err, domain.ErrNotFound)
	// a session from before ends_at (0): idle only, slid as before
	must(t, s.db.QueryRow(`SELECT 1`).Err())
	_, dbErr := s.db.Exec(`INSERT INTO sessions (hash, expires_at) VALUES ('old', ?)`, exp.UnixNano())
	must(t, dbErr)
	later := exp.Add(time.Hour)
	must(t, s.ExtendSession(ctx, "old", later))
	if got, _ := s.GetSession(ctx, "old"); !got.Equal(later) {
		t.Fatalf("an old session: expires %v, want %v", got, later)
	}

	s.Close()
	s2, err := Open(path, s.sealer)
	must(t, err)
	defer s2.Close()
	_, err = s2.GetSession(ctx, "b")
	must(t, err)
}

// long enough that random sealed base64 never contains it by chance
const secretPW = "correct-horse-battery-staple"

func TestHosts(t *testing.T) {
	s, _ := open(t)
	_, err := s.GetHost(ctx, "prod")
	wantErr(t, err, domain.ErrNotFound)

	for _, name := range []string{"prod", "a"} {
		_, err := s.CreateInvite(ctx, name, time.Now().Add(time.Hour))
		must(t, err)
	}
	hosts, err := s.ListHosts(ctx)
	must(t, err)
	if len(hosts) != 2 || hosts[0].Name != "a" || hosts[0].CreatedAt.IsZero() {
		t.Fatalf("got %+v", hosts)
	}

	must(t, s.DeleteHost(ctx, "prod"))
	wantErr(t, s.DeleteHost(ctx, "prod"), domain.ErrNotFound)
}

// A renamed Host keeps its invite (Q162); a name taken or a Host that isn't there is refused.
func TestRenameHost(t *testing.T) {
	s, _ := open(t)
	now := time.Now()
	invite, err := s.CreateInvite(ctx, "web", now.Add(time.Hour))
	must(t, err)
	_, err = s.CreateInvite(ctx, "db", now.Add(time.Hour))
	must(t, err)
	wantErr(t, s.RenameHost(ctx, "web", "db"), domain.ErrAlreadyExists)
	wantErr(t, s.RenameHost(ctx, "gone", "x"), domain.ErrNotFound)
	must(t, s.RenameHost(ctx, "web", "web-1"))
	if _, err := s.GetHost(ctx, "web"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("the old name: %v", err)
	}
	h, err := s.Enroll(ctx, invite, []byte("key-1"), "age1web", now)
	must(t, err)
	if h.Name != "web-1" {
		t.Fatalf("the invite enrolled %+v", h)
	}
}

func TestEnrollment(t *testing.T) {
	s, _ := open(t)
	now := time.Now()
	invite, err := s.CreateInvite(ctx, "web", now.Add(time.Hour))
	must(t, err)
	var stored string
	must(t, s.db.QueryRow(`SELECT hash FROM invites WHERE host = 'web'`).Scan(&stored))
	if !strings.HasPrefix(invite, "omegacd-invite-") || stored == "" || strings.Contains(invite, stored) || stored == invite {
		t.Fatalf("invite %q stored as %q: want a hash", invite, stored)
	}
	h, err := s.GetHost(ctx, "web")
	must(t, err)
	if h.Fingerprint != "" || h.Approved {
		t.Fatalf("an invited Host: %+v", h)
	}

	again, err := s.CreateInvite(ctx, "web", now.Add(time.Hour)) // a new invite replaces the last
	must(t, err)
	_, err = s.Enroll(ctx, invite, []byte("key-1"), "age1web", now)
	wantErr(t, err, domain.ErrInvalid)

	_, err = s.HostByInvite(ctx, invite) // the one replaced
	wantErr(t, err, domain.ErrNotFound)
	if h, err := s.HostByInvite(ctx, again); err != nil || h.Name != "web" { // looked up, not used (Q572)
		t.Fatalf("by invite: %+v %v", h, err)
	}
	h, err = s.Enroll(ctx, again, []byte("key-1"), "age1web", now)
	must(t, err)
	if h.Name != "web" || h.Fingerprint != domain.Fingerprint([]byte("key-1")) || h.AgeRecipient != "age1web" || h.Approved {
		t.Fatalf("enrolled: %+v", h)
	}
	_, err = s.Enroll(ctx, again, []byte("key-2"), "age1other", now) // used up
	wantErr(t, err, domain.ErrInvalid)
	_, err = s.HostByInvite(ctx, again)
	wantErr(t, err, domain.ErrNotFound)
	got, err := s.HostBySigningKey(ctx, []byte("key-1"))
	must(t, err)
	if got.Name != "web" {
		t.Fatalf("by key: %+v", got)
	}
	_, err = s.HostBySigningKey(ctx, []byte("key-2"))
	wantErr(t, err, domain.ErrNotFound)
	_, err = s.CreateInvite(ctx, "web", now.Add(time.Hour)) // re-enrolling means revoking first (M3-03)
	wantErr(t, err, domain.ErrAlreadyExists)

	wantErr(t, s.ApproveHost(ctx, "web", domain.Fingerprint([]byte("key-2"))), domain.ErrInvalid)
	must(t, s.ApproveHost(ctx, "web", h.Fingerprint))
	if h, _ = s.GetHost(ctx, "web"); !h.Approved {
		t.Fatalf("not approved: %+v", h)
	}

	expired, err := s.CreateInvite(ctx, "db", now.Add(time.Hour))
	must(t, err)
	_, err = s.Enroll(ctx, expired, []byte("key-3"), "age1db", now.Add(time.Hour))
	wantErr(t, err, domain.ErrInvalid)
	_, err = s.Enroll(ctx, expired, []byte("key-3"), "age1db", now) // and used up by the try
	wantErr(t, err, domain.ErrInvalid)
	wantErr(t, s.ApproveHost(ctx, "db", "SHA256:x"), domain.ErrInvalid) // no key to approve

	_, err = s.CreateInvite(ctx, "db", now.Add(time.Hour))
	must(t, err)
	must(t, s.DeleteHost(ctx, "db")) // its invite goes with it
	var n int
	must(t, s.db.QueryRow(`SELECT count(*) FROM invites`).Scan(&n))
	if n != 0 {
		t.Fatalf("%d invites left", n)
	}
}

func TestKeyRotationAndLock(t *testing.T) {
	s, _ := open(t)
	invite, err := s.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	must(t, err)
	_, err = s.Enroll(ctx, invite, []byte("key-1"), "age1web", time.Now())
	must(t, err)

	wantErr(t, s.RotateSigningKey(ctx, "web", []byte("not its key"), []byte("key-2")), domain.ErrInvalid)
	must(t, s.RotateSigningKey(ctx, "web", []byte("key-1"), []byte("key-2")))
	if h, err := s.HostBySigningKey(ctx, []byte("key-2")); err != nil || h.Name != "web" {
		t.Fatalf("by the new key: %+v %v", h, err)
	}
	_, err = s.HostBySigningKey(ctx, []byte("key-1")) // a rotated-away key is refused at once
	wantErr(t, err, domain.ErrNotFound)
	if h, _ := s.GetHost(ctx, "web"); h.Fingerprint != domain.Fingerprint([]byte("key-2")) {
		t.Fatalf("shows %s, want the new key", h.Fingerprint)
	}

	since := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	conns := []domain.AgentConnection{{Address: "10.0.0.1", Since: since}, {Address: "10.0.0.2", Since: since.Add(time.Hour)}}
	must(t, s.LockHost(ctx, "web", conns))
	if h, _ := s.GetHost(ctx, "web"); !reflect.DeepEqual(h.Locked, conns) {
		t.Fatalf("locked: %+v", h.Locked)
	}
	must(t, s.UnlockHost(ctx, "web"))
	if h, _ := s.GetHost(ctx, "web"); h.Locked != nil {
		t.Fatalf("still locked: %+v", h.Locked)
	}
	wantErr(t, s.LockHost(ctx, "nope", conns), domain.ErrNotFound)

	// Q378: a Host deleted, its key is known as revoked by it; one a rotation replaced was refused already
	must(t, s.RotateSigningKey(ctx, "web", []byte("key-2"), []byte("key-4")))
	must(t, s.DeleteHost(ctx, "web"))
	for _, k := range []string{"key-4"} {
		_, err = s.HostBySigningKey(ctx, []byte(k))
		var rev domain.RevokedError
		if !errors.As(err, &rev) || rev.Host != "web" || !errors.Is(err, domain.ErrNotFound) ||
			err.Error() != "this Agent's Host web was deleted and its key revoked: add the Host again for a new invite" {
			t.Fatalf("%s after its Host's delete: %v", k, err)
		}
	}
	_, err = s.HostBySigningKey(ctx, []byte("key-1"))
	if errors.As(err, new(domain.RevokedError)) {
		t.Fatalf("a key replaced by a rotation before the delete: %v", err)
	}
}

// M3-06: an outbox entry applies once, only to Applications on the Agent's own Host.
func TestApplyAgentReport(t *testing.T) {
	s, _ := open(t)
	for _, h := range []string{"edge", "other"} {
		inv, _ := s.CreateInvite(ctx, h, time.Now().Add(time.Hour))
		_, err := s.Enroll(ctx, inv, []byte("key-"+h), "age1"+h, time.Now())
		must(t, err)
	}
	must(t, s.CreateApp(ctx, domain.Application{Name: "web", Host: "edge", AutoSync: true}))
	must(t, s.CreateApp(ctx, domain.Application{Name: "db", Host: "other"}))
	id, err := s.CreateOp(ctx, domain.SyncOperation{App: "web", Revision: "r1", TreeHash: "t1"})
	must(t, err)
	must(t, s.SetOpPhase(ctx, id, domain.OpRunning, "Host edge disconnected"))

	applied, err := s.ApplyAgentReport(ctx, "edge", 1, domain.AgentReport{App: "web", Op: id, Phase: domain.OpSucceeded, Message: "synced"})
	must(t, err)
	op, _ := s.GetOp(ctx, id)
	if !applied || op.Phase != domain.OpSucceeded || op.Message != "synced" || op.FinishedAt.IsZero() {
		t.Fatalf("applied %v, op %+v", applied, op)
	}
	again, err := s.ApplyAgentReport(ctx, "edge", 1, domain.AgentReport{App: "web", Trigger: "self-heal", Phase: domain.OpSucceeded})
	must(t, err)
	if ops, _ := s.ListOps(ctx, "web"); again || len(ops) != 1 {
		t.Fatalf("an entry sent again applied again: %v, %d ops", again, len(ops))
	}

	waiting, _ := s.CreateOp(ctx, domain.SyncOperation{App: "web", Revision: "r2"})
	must(t, s.SetOpPhase(ctx, waiting, domain.OpWaiting, "waiting for Host edge"))
	at := time.Date(2026, 11, 9, 3, 0, 0, 0, time.UTC)
	applied, err = s.ApplyAgentReport(ctx, "edge", 2, domain.AgentReport{App: "web", Revision: "r0", Checksum: "t0", Trigger: "rollback",
		Phase: domain.OpSucceeded, At: at})
	must(t, err)
	ops, _ := s.ListOps(ctx, "web")
	a, _ := s.GetApp(ctx, "web")
	if !applied || len(ops) != 3 || ops[0].Trigger != domain.TriggerHostRollback || ops[0].TreeHash != "t0" ||
		ops[0].Message != "rolled back on edge with omegacd agent rollback" || !ops[0].StartedAt.Equal(at) || !a.RolledBack || a.AutoSync {
		t.Fatalf("a rollback on the Host: ops %+v, app rolled back %v auto-sync %v", ops, a.RolledBack, a.AutoSync)
	}
	if op, _ := s.GetOp(ctx, waiting); op.Phase != domain.OpSuperseded {
		t.Fatalf("a Sync waiting for the Host would undo its rollback on reconnect: %+v", op)
	}

	// Q572: a report that changes nothing is consumed, but not applied: nothing to tell the controller
	applied, err = s.ApplyAgentReport(ctx, "edge", 3, domain.AgentReport{App: "db", Trigger: "self-heal", Phase: domain.OpFailed})
	must(t, err)
	if ops, _ := s.ListOps(ctx, "db"); applied || len(ops) != 0 {
		t.Fatalf("an Agent reported on another Host's Application: %+v", ops)
	}
	theirs, _ := s.CreateOp(ctx, domain.SyncOperation{App: "db", Revision: "r9"})
	must(t, s.SetOpPhase(ctx, theirs, domain.OpWaiting, "waiting for Host other"))
	applied, err = s.ApplyAgentReport(ctx, "edge", 4, domain.AgentReport{App: "db", Trigger: "rollback", Phase: domain.OpSucceeded})
	must(t, err)
	if op, _ := s.GetOp(ctx, theirs); applied || op.Phase != domain.OpWaiting {
		t.Fatalf("another Host's rollback superseded this Host's Sync (applied %v): %+v", applied, op)
	}
	for i, r := range []domain.AgentReport{
		{App: "web", Op: id, Phase: domain.OpFailed, Message: "late"}, // already finished
		{App: "db", Op: theirs, Phase: domain.OpFailed},               // another Host's
	} {
		seq := uint64(5 + i)
		applied, err = s.ApplyAgentReport(ctx, "edge", seq, r)
		if op, _ := s.GetOp(ctx, int64(r.Op)); err != nil || applied || op.Phase == domain.OpFailed {
			t.Fatalf("seq %d: applied %v, %v, op %+v", seq, applied, err, op)
		}
	}
	_, err = s.ApplyAgentReport(ctx, "nope", 1, domain.AgentReport{App: "web"})
	wantErr(t, err, domain.ErrNotFound)
}

// M4-08: a delete waiting for its Host is recorded on the app; the Agent's removal from its outbox drops it, once,
// only for an app on that Host that is being deleted.
func TestAgentRemoval(t *testing.T) {
	s, _ := open(t)
	for _, h := range []string{"edge", "other"} {
		inv, _ := s.CreateInvite(ctx, h, time.Now().Add(time.Hour))
		_, err := s.Enroll(ctx, inv, []byte("key-"+h), "age1"+h, time.Now())
		must(t, err)
	}
	must(t, s.CreateApp(ctx, domain.Application{Name: "web", Host: "edge"}))
	must(t, s.CreateApp(ctx, domain.Application{Name: "db", Host: "edge"}))
	must(t, s.CreateApp(ctx, domain.Application{Name: "api", Host: "other"}))
	wantErr(t, s.SetAppDeleting(ctx, "nope", "volumes"), domain.ErrNotFound)
	must(t, s.SetAppDeleting(ctx, "web", "volumes"))
	must(t, s.SetAppDeleting(ctx, "api", "containers"))
	if a, _ := s.GetApp(ctx, "web"); a.Deleting != "volumes" {
		t.Fatalf("deleting %q", a.Deleting)
	}
	must(t, s.UpdateApp(ctx, domain.Application{Name: "web", Host: "edge", AutoSync: true}))
	if a, _ := s.GetApp(ctx, "web"); a.Deleting != "volumes" {
		t.Fatalf("UpdateApp cleared deleting: %q", a.Deleting)
	}

	for i, app := range []string{"db", "api"} { // not being deleted; another Host's (in seq order: a later seq goes first)
		applied, err := s.ApplyAgentRemoval(ctx, "edge", uint64(i+1), app)
		must(t, err)
		if _, gerr := s.GetApp(ctx, app); applied || gerr != nil {
			t.Fatalf("%s: applied %v, then %v", app, applied, gerr)
		}
	}
	applied, err := s.ApplyAgentRemoval(ctx, "edge", 3, "web")
	must(t, err)
	if _, gerr := s.GetApp(ctx, "web"); !applied || !errors.Is(gerr, domain.ErrNotFound) {
		t.Fatalf("applied %v, app %v", applied, gerr)
	}
	must(t, s.CreateApp(ctx, domain.Application{Name: "web", Host: "edge"}))
	must(t, s.SetAppDeleting(ctx, "web", "keep"))
	if applied, err := s.ApplyAgentRemoval(ctx, "edge", 3, "web"); err != nil || applied {
		t.Fatalf("an entry sent again applied again: %v %v", applied, err)
	}
	if _, err := s.GetApp(ctx, "web"); err != nil {
		t.Fatal("the new app of the same name went with the old entry")
	}
	_, err = s.ApplyAgentRemoval(ctx, "nope", 1, "web")
	wantErr(t, err, domain.ErrNotFound)
}

// M4-02: an Application's latest report from its Host's Agent, only from that Host; when the Agent left.
func TestAgentStatus(t *testing.T) {
	s, _ := open(t)
	for _, h := range []string{"edge", "other"} {
		inv, _ := s.CreateInvite(ctx, h, time.Now().Add(time.Hour))
		_, err := s.Enroll(ctx, inv, []byte("key-"+h), "age1"+h, time.Now())
		must(t, err)
	}
	must(t, s.CreateApp(ctx, domain.Application{Name: "web", Host: "edge"}))
	_, err := s.AgentStatus(ctx, "web")
	wantErr(t, err, domain.ErrNotFound)

	at := time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)
	st := domain.AgentStatus{Revision: "r1", Health: domain.Healthy, Drifted: true, Message: "web stopped",
		Live:  domain.LiveState{Services: []string{"web"}, Containers: []domain.Container{{Name: "web-1", State: "running"}}},
		Drift: []domain.ServiceDiff{{Service: "web", Change: "changed"}}, Details: map[string]map[string]string{"volume/data": {"driver": "local"}}, At: at}
	must(t, s.SaveAgentStatus(ctx, "edge", "web", st))
	got, err := s.AgentStatus(ctx, "web")
	must(t, err)
	if !reflect.DeepEqual(got, st) {
		t.Fatalf("got %+v\nwant %+v", got, st)
	}
	st.Health = domain.Degraded
	must(t, s.SaveAgentStatus(ctx, "edge", "web", st)) // the latest wins
	if got, _ := s.AgentStatus(ctx, "web"); got.Health != domain.Degraded {
		t.Fatalf("not updated: %+v", got)
	}
	wantErr(t, s.SaveAgentStatus(ctx, "other", "web", st), domain.ErrNotFound) // another Host's Agent

	wantErr(t, s.AgentLeft(ctx, "edge", at), domain.ErrNotFound) // no Hello recorded yet
	must(t, s.RecordAgent(ctx, "edge", domain.AgentInfo{Version: "v0.2.0", SeenAt: at}))
	must(t, s.AgentLeft(ctx, "edge", at.Add(time.Hour)))
	h, _ := s.GetHost(ctx, "edge")
	if h.Agent == nil || !h.Agent.LeftAt.Equal(at.Add(time.Hour)) || h.Agent.Version != "v0.2.0" {
		t.Fatalf("left at: %+v", h.Agent)
	}
	must(t, s.RecordAgent(ctx, "edge", domain.AgentInfo{Version: "v0.2.0", SeenAt: at.Add(2 * time.Hour)})) // back
	if h, _ := s.GetHost(ctx, "edge"); !h.Agent.LeftAt.IsZero() {
		t.Fatalf("still left: %+v", h.Agent)
	}

	must(t, s.DeleteApp(ctx, "web"))
	_, err = s.AgentStatus(ctx, "web")
	wantErr(t, err, domain.ErrNotFound)
}

// Q534: a fleet's Agents all reporting at once, as after a restart, each wait their turn to write; none is dropped
// with "database is locked" for having lost the race in SQLite's busy handler for 5 s.
func TestWritesAtOnce(t *testing.T) {
	s, _ := open(t)
	const n = 200
	for i := range n {
		h := fmt.Sprintf("h%03d", i)
		inv, _ := s.CreateInvite(ctx, h, time.Now().Add(time.Hour))
		_, err := s.Enroll(ctx, inv, []byte("key-"+h), "age1"+h, time.Now())
		must(t, err)
		must(t, s.CreateApp(ctx, domain.Application{Name: h, Host: h}))
	}
	errs := make(chan error, n*20)
	var wg sync.WaitGroup
	for i := range n {
		h := fmt.Sprintf("h%03d", i)
		wg.Go(func() {
			for range 10 {
				errs <- s.SaveAgentStatus(ctx, h, h, domain.AgentStatus{Health: domain.Healthy, At: time.Now()})
				_, err := s.AgentStatus(ctx, h)
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
}

// M4-11: the last Diff an Application's Agent computed, gone with the app.
func TestAgentDiff(t *testing.T) {
	s, _ := open(t)
	_, err := s.AgentDiff(ctx, "web")
	wantErr(t, err, domain.ErrNotFound)
	wantErr(t, s.SaveAgentDiff(ctx, "web", domain.AgentDiff{Revision: "r1"}), domain.ErrNotFound) // no such app
	must(t, s.CreateApp(ctx, domain.Application{Name: "web", Host: "edge"}))
	at := time.Date(2026, 11, 9, 16, 0, 0, 0, time.UTC)
	d := domain.AgentDiff{Revision: "r2", Services: []domain.ServiceDiff{{Service: "web", Change: "changed"}}, At: at}
	must(t, s.SaveAgentDiff(ctx, "web", domain.AgentDiff{Revision: "r1"}))
	must(t, s.SaveAgentDiff(ctx, "web", d)) // the latest wins
	got, err := s.AgentDiff(ctx, "web")
	must(t, err)
	if !reflect.DeepEqual(got, d) {
		t.Fatalf("got %+v", got)
	}
	must(t, s.DeleteApp(ctx, "web"))
	_, err = s.AgentDiff(ctx, "web")
	wantErr(t, err, domain.ErrNotFound)
}

// Q112: retention by count and by age deletes finished Sync Operations, never the newest succeeded one of an
// Application (its deployed Revision's) nor one still running.
func TestPruneOps(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	for _, app := range []string{"web", "db"} {
		must(t, s.CreateApp(ctx, domain.Application{Name: app}))
	}
	op := func(app string, phase domain.OpPhase) int64 {
		id, err := s.CreateOp(ctx, domain.SyncOperation{App: app, Revision: "r", Phase: domain.OpRunning, StartedAt: time.Now()})
		must(t, err)
		if phase != domain.OpRunning {
			must(t, s.FinishOp(ctx, id, phase, ""))
		}
		return id
	}
	deployed := op("web", domain.OpSucceeded)
	failed := []int64{op("web", domain.OpFailed), op("web", domain.OpFailed), op("web", domain.OpFailed)}
	running := op("web", domain.OpRunning)
	dbOK := op("db", domain.OpSucceeded)
	ids := func(app string) []int64 {
		ops, err := s.ListOps(ctx, app)
		must(t, err)
		var out []int64
		for _, o := range ops {
			out = append(out, o.ID)
		}
		slices.Sort(out)
		return out
	}

	if n, err := s.PruneOps(ctx, 0, time.Time{}); err != nil || n != 0 {
		t.Fatalf("no retention set: %d %v", n, err)
	}
	if n, err := s.PruneOps(ctx, 2, time.Time{}); err != nil || n != 2 {
		t.Fatalf("keep 2: %d %v", n, err)
	}
	if got := ids("web"); !slices.Equal(got, []int64{deployed, failed[2], running}) {
		t.Fatalf("web keeps the newest two and its deployed one: %v", got)
	}
	if n, err := s.PruneOps(ctx, 0, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("by age: %d %v", n, err)
	}
	if got := ids("web"); !slices.Equal(got, []int64{deployed, running}) || !slices.Equal(ids("db"), []int64{dbOK}) {
		t.Fatalf("by age keeps the deployed and running ones: %v %v", got, ids("db"))
	}
	s.Close()
	if _, err := s.PruneOps(ctx, 1, time.Time{}); err == nil {
		t.Fatal("pruned a closed database")
	}
}

// Q118, Q119: what a Host's Agent said at its resync is kept per Host, replaced at each: its Applications' checksums
// and the ones the Control Plane doesn't know, none as an empty list; an unknown Host is not found, and a column that
// isn't JSON is an error.
func TestSetAgentApps(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	if _, err := s.CreateInvite(ctx, "edge", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	must(t, s.SetAgentApps(ctx, "edge", map[string]string{"handmade": "c1", "web": "c2"}, []string{"handmade"}))
	h, _ := s.GetHost(ctx, "edge")
	if !slices.Equal(h.Unmanaged, []string{"handmade"}) || h.AgentApps["web"] != "c2" {
		t.Fatalf("%v %v", h.Unmanaged, h.AgentApps)
	}
	must(t, s.SetAgentApps(ctx, "edge", nil, nil))
	if h, _ := s.GetHost(ctx, "edge"); len(h.Unmanaged) != 0 || len(h.AgentApps) != 0 {
		t.Fatalf("after a resync with none: %v %v", h.Unmanaged, h.AgentApps)
	}
	wantErr(t, s.SetAgentApps(ctx, "nope", nil, nil), domain.ErrNotFound)
	for _, col := range []string{"unmanaged", "agent_apps"} {
		if _, err := s.db.ExecContext(ctx, `UPDATE hosts SET `+col+` = 'not json' WHERE name = 'edge'`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetHost(ctx, "edge"); err == nil || !strings.Contains(err.Error(), col) {
			t.Fatalf("a broken %s: %v", col, err)
		}
		must(t, s.SetAgentApps(ctx, "edge", nil, nil))
	}
}

// Q120, Q125: a render is kept once by its tree; the ones no Sync Operation names are pruned, and what the rest use is
// reported; a render that doesn't read is an error, not an empty one.
func TestRenders(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	must(t, s.CreateApp(ctx, domain.Application{Name: "web"}))
	_, err := s.CreateOp(ctx, domain.SyncOperation{App: "web", Revision: "r", TreeHash: "t1", StartedAt: time.Now()})
	must(t, err)
	must(t, s.SaveRender(ctx, "t1", []domain.File{{Path: "compose.yaml", Mode: 0o644, SHA256: "a"}}))
	must(t, s.SaveRender(ctx, "t1", []domain.File{{Path: "other", SHA256: "x"}})) // kept already: stays
	must(t, s.SaveRender(ctx, "t2", []domain.File{{Path: "compose.yaml", SHA256: "b"}}))
	if files, err := s.Render(ctx, "t1"); err != nil || len(files) != 1 || files[0].SHA256 != "a" || files[0].Mode != 0o644 {
		t.Fatalf("t1: %+v, %v", files, err)
	}
	if _, err := s.Render(ctx, "nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown tree: %v", err)
	}
	n, used, err := s.PruneRenders(ctx)
	if err != nil || n != 1 || !used["a"] || used["b"] {
		t.Fatalf("pruned %d, used %v, %v", n, used, err)
	}
	if _, err := s.Render(ctx, "t2"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("t2 kept: %v", err)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE renders SET files = 'not json'`)
	must(t, err)
	if _, err := s.Render(ctx, "t1"); err == nil {
		t.Fatal("a broken render read")
	}
	if _, _, err := s.PruneRenders(ctx); err == nil {
		t.Fatal("a broken render pruned without error")
	}
	s.Close()
	if _, _, err := s.PruneRenders(ctx); err == nil {
		t.Fatal("pruned a closed database")
	}
}

// Q134: a database newer than this binary knows is refused, saying to upgrade; a file that isn't a database and a
// schema a migration can't apply to fail with their errors.
func TestDatabaseThisVersionCantOpen(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	write := func(sqlText string) string {
		path := filepath.Join(t.TempDir(), "omegacd.db")
		db, err := sql.Open("sqlite", "file:"+path)
		must(t, err)
		_, err = db.Exec(sqlText)
		must(t, err)
		must(t, db.Close())
		return path
	}
	newer := write(fmt.Sprintf(`PRAGMA user_version = %d`, schemaBase+len(migrations)+1))
	if _, err := Open(newer, crypto.NewSealer(id)); err == nil || !strings.Contains(err.Error(), "newer than this OmegaCD knows") ||
		!strings.Contains(err.Error(), "upgrade OmegaCD") {
		t.Fatalf("newer: %v", err)
	}
	broken := write(fmt.Sprintf(`PRAGMA user_version = %d`, schemaBase+1)) // says migrated, has no tables
	if _, err := Open(broken, crypto.NewSealer(id)); err == nil || !strings.Contains(err.Error(), "migration 2") {
		t.Fatalf("broken schema: %v", err)
	}
	junk := filepath.Join(t.TempDir(), "omegacd.db")
	must(t, os.WriteFile(junk, bytes.Repeat([]byte("not a database "), 512), 0o600))
	if _, err := Open(junk, crypto.NewSealer(id)); err == nil {
		t.Fatal("opened a file that isn't a database")
	}
}

// Every read and write fails with an error, never a zero value, once the database is gone.
func TestClosedStore(t *testing.T) {
	s, _ := open(t)
	s.Close()
	key, _, _ := ed25519.GenerateKey(nil)
	for name, err := range map[string]error{
		"ListApps":                func() error { _, err := s.ListApps(ctx); return err }(),
		"CreateOp":                func() error { _, err := s.CreateOp(ctx, domain.SyncOperation{App: "web"}); return err }(),
		"ListOps":                 func() error { _, err := s.ListOps(ctx, "web"); return err }(),
		"ListRegistryCredentials": func() error { _, err := s.ListRegistryCredentials(ctx); return err }(),
		"ListEncryptionKeys":      func() error { _, err := s.ListEncryptionKeys(ctx); return err }(),
		"SaveEncryptionKey":       s.SaveEncryptionKey(ctx, domain.EncryptionKey{Name: "x", Recipient: "age1x"}),
		"ListHosts":               func() error { _, err := s.ListHosts(ctx); return err }(),
		"ApplyAgentReport":        func() error { _, err := s.ApplyAgentReport(ctx, "edge", 1, domain.AgentReport{}); return err }(),
		"CreateInvite":            func() error { _, err := s.CreateInvite(ctx, "edge", time.Now()); return err }(),
		"Enroll":                  func() error { _, err := s.Enroll(ctx, "x", key, "age1x", time.Now()); return err }(),
		"ListTokens":              func() error { _, err := s.ListTokens(ctx); return err }(),
		"CreateSession":           s.CreateSession(ctx, "h", time.Now(), time.Now()),
		"FinishOp":                s.FinishOp(ctx, 1, domain.OpFailed, ""),
		"Backup":                  s.Backup(ctx, filepath.Join(t.TempDir(), "b.db")),
	} {
		if err == nil || errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s on a closed store: %v", name, err)
		}
	}
}

// Rows a store can't read (a column edited by hand, a restore gone wrong) are errors naming what broke; registry
// credentials sealed with another Master Key say they can't be opened.
func TestUnreadableRows(t *testing.T) {
	s, path := open(t)
	must(t, s.CreateApp(ctx, domain.Application{Name: "web"}))
	_, err := s.CreateInvite(ctx, "edge", time.Now().Add(time.Hour))
	must(t, err)
	_, err = s.SaveRegistryCredential(ctx, domain.RegistryCredential{Registry: "ghcr.io", Username: "u", Password: "p"})
	must(t, err)
	other, _ := age.GenerateX25519Identity()
	s2, err := Open(path, crypto.NewSealer(other))
	must(t, err)
	defer s2.Close()
	if _, err := s2.ListRegistryCredentials(ctx); err == nil || !strings.Contains(err.Error(), "open registry credential") {
		t.Fatalf("another Master Key: %v", err)
	}

	_, err = s.db.Exec(`UPDATE apps SET compose_files = 'not json'`)
	must(t, err)
	if _, err := s.ListApps(ctx); err == nil {
		t.Fatal("listed an unreadable Application")
	}
	for _, col := range []string{"allow_ips", "agent", "locked"} {
		_, err = s.db.Exec(`UPDATE hosts SET allow_ips = '[]', agent = '', locked = '', ` + col + ` = 'not json'`)
		must(t, err)
		if _, err := s.ListHosts(ctx); err == nil || !strings.Contains(err.Error(), col) {
			t.Errorf("%s: %v", col, err)
		}
	}
}

// What a caller can get wrong: no key to look up or rotate to, enrolling without keys, approving an unknown Host.
func TestKeysRefused(t *testing.T) {
	s, _ := open(t)
	if _, err := s.HostBySigningKey(ctx, nil); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no key: %v", err)
	}
	if err := s.RotateSigningKey(ctx, "edge", []byte("old"), nil); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("rotate to nothing: %v", err)
	}
	if _, err := s.Enroll(ctx, "x", nil, "", time.Now()); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("enroll without keys: %v", err)
	}
	if err := s.ApproveHost(ctx, "nope", "SHA256:x"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("approve an unknown Host: %v", err)
	}
}

// A newer Sync supersedes the ones still waiting for their Host (Q81), not itself; an empty allowlist is stored as none.
func TestSupersedeAndEmptyAllowlist(t *testing.T) {
	s, _ := open(t)
	must(t, s.CreateApp(ctx, domain.Application{Name: "web"}))
	waiting, err := s.CreateOp(ctx, domain.SyncOperation{App: "web", Revision: "a"})
	must(t, err)
	must(t, s.SetOpPhase(ctx, waiting, domain.OpWaiting, "waiting"))
	newer, err := s.CreateOp(ctx, domain.SyncOperation{App: "web", Revision: "b"})
	must(t, err)
	must(t, s.SetOpPhase(ctx, newer, domain.OpWaiting, "waiting"))
	must(t, s.SupersedeWaitingOps(ctx, "web", newer))
	if op, _ := s.GetOp(ctx, waiting); op.Phase != domain.OpSuperseded || !strings.Contains(op.Message, "superseded by Sync Operation") {
		t.Fatalf("waiting: %+v", op)
	}
	if op, _ := s.GetOp(ctx, newer); op.Phase != domain.OpWaiting {
		t.Fatalf("newer: %+v", op)
	}
	// Q154: one waiting is cancelled, only by its own app and only while it waits
	wantErr(t, s.CancelWaitingOp(ctx, "other", newer, "cancelled by admin"), domain.ErrNotFound)
	must(t, s.CancelWaitingOp(ctx, "web", newer, "cancelled by admin"))
	if op, _ := s.GetOp(ctx, newer); op.Phase != domain.OpSuperseded || op.Message != "cancelled by admin" || op.FinishedAt.IsZero() {
		t.Fatalf("cancelled: %+v", op)
	}
	wantErr(t, s.CancelWaitingOp(ctx, "web", newer, "cancelled by admin"), domain.ErrNotFound)
	_, err = s.CreateInvite(ctx, "edge", time.Now().Add(time.Hour))
	must(t, err)
	must(t, s.SetAllowIPs(ctx, "edge", []string{"10.0.0.0/8"}))
	must(t, s.SetAllowIPs(ctx, "edge", nil))
	if h, _ := s.GetHost(ctx, "edge"); h.AllowIPs == nil || len(h.AllowIPs) != 0 {
		t.Fatalf("allow %#v", h.AllowIPs)
	}
}

// The Control Plane's ID (Q341): 32 hex digits made once, the same after reopening, another for another database, and
// neither changed nor removed by anything.
func TestControlPlaneID(t *testing.T) {
	s, path := open(t)
	id, err := s.ControlPlaneID(ctx)
	must(t, err)
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("ID %q", id)
	}
	s.Close()
	again, err := Open(path, s.sealer)
	must(t, err)
	defer again.Close()
	if got, _ := again.ControlPlaneID(ctx); got != id {
		t.Fatalf("reopened: %q, want %q", got, id)
	}
	other, _ := open(t)
	if got, _ := other.ControlPlaneID(ctx); got == id {
		t.Fatal("two databases with one ID")
	}
	for _, q := range []string{`UPDATE control_plane SET id = 'mine'`, `DELETE FROM control_plane`, `INSERT INTO control_plane VALUES (2, 'x')`} {
		if _, err := again.db.ExecContext(ctx, q); err == nil {
			t.Errorf("%s: allowed", q)
		}
	}
	if got, _ := again.ControlPlaneID(ctx); got != id {
		t.Fatalf("changed to %q", got)
	}
}

// An Agent of another OmegaCD refusing an invite (Q340): recorded on its Host, the invite still usable, cleared when an
// Agent enrolls with it; an invite of no Host is not found.
func TestRefuseInvite(t *testing.T) {
	s, _ := open(t)
	invite, err := s.CreateInvite(ctx, "web", time.Now().Add(time.Hour))
	must(t, err)
	host, err := s.RefuseInvite(ctx, invite, "its Agent belongs to OmegaCD 1234")
	must(t, err)
	if h, _ := s.GetHost(ctx, "web"); host != "web" || h.Refused != "its Agent belongs to OmegaCD 1234" {
		t.Fatalf("RefuseInvite = %q; Host %+v", host, h)
	}
	if _, err := s.RefuseInvite(ctx, "omegacd-invite-none", "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("an unknown invite: %v", err)
	}
	h, err := s.Enroll(ctx, invite, []byte("key"), "age1web", time.Now())
	must(t, err)
	if h.Refused != "" {
		t.Fatalf("after enrolling: %+v", h)
	}
}
