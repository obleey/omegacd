package agent

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/obleey/omegacd/internal/domain"
	agentv1 "github.com/obleey/omegacd/internal/proto/agent/v1"
)

// The files the Agent decrypted are the secret ones: "x.sops.env" became "x.env", ".sops.env" became ".env".
func TestDecryptedFrom(t *testing.T) {
	rendered := []domain.File{{Path: ".sops.env"}, {Path: "app.sops.env"}, {Path: "conf/tls.sops.pem"}, {Path: "conf.txt"}}
	for file, want := range map[string]bool{
		".env": true, "app.env": true, "conf/tls.pem": true, "conf.txt": false, "other.env": false, ".other": false,
	} {
		if got := decryptedFrom(file, rendered); got != want {
			t.Errorf("decryptedFrom(%q) = %v", file, got)
		}
	}
}

// The reporter sends nothing while not connected, and once per burst of changes while connected.
func TestReporter(t *testing.T) {
	reportDelay = 50 * time.Millisecond
	t.Cleanup(func() { reportDelay = 500 * time.Millisecond })
	got := make(chan *agentv1.Envelope, 8)
	conn, _ := peer(t, func(e *agentv1.Envelope) *agentv1.Envelope { got <- e; return nil })
	db := openDB(t, filepath.Join(t.TempDir(), "agent.db"))
	defer db.Close()
	ag := New(db, nil, nil, nil, nil, nil)
	ag.reports.soon(context.Background(), "web") // not connected: nothing
	ag.reports.connected(conn)
	for range 3 {
		ag.reports.soon(context.Background(), "web")
	}
	time.Sleep(200 * time.Millisecond)
	if len(got) != 0 { // nothing deployed: no report to send, asked once
		t.Fatalf("sent %d", len(got))
	}
	ag.reports.mu.Lock()
	pending := len(ag.reports.pending)
	ag.reports.mu.Unlock()
	if pending != 0 {
		t.Fatal("a burst left pending")
	}
	if _, err := (chunks{context.Background(), conn, 1}).Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if _, err := (chunks{context.Background(), conn, 1}).Write([]byte("x")); err == nil {
		t.Fatal("wrote logs on a closed connection")
	}
}

// failingEngine fails at the step named in fail: "status", "diff" or "files".
type failingEngine struct {
	domain.Engine
	fail string
}

func (f failingEngine) Status(context.Context, domain.Application) (domain.LiveState, error) {
	if f.fail == "status" {
		return domain.LiveState{}, errors.New("engine down")
	}
	return domain.LiveState{}, nil
}

func (f failingEngine) Drift(context.Context, domain.Application, string, string) ([]domain.ServiceDiff, error) {
	if f.fail == "diff" {
		return nil, errors.New("project won't load")
	}
	return nil, nil
}

func (f failingEngine) ProjectFiles(context.Context, domain.Application, string, string) ([]domain.Resource, error) {
	return nil, errors.New("files unreadable")
}

// The deployed Revision is staged once for its reports (Q572): a second report reads the same copy, a new deploy
// replaces it, a Remove takes it away; one that can't be staged leaves nothing.
func TestDeployedStageKept(t *testing.T) {
	ag, src, logs := testRig(t, scriptedEngine{})
	ctx := t.Context()
	dir := filepath.Join(ag.work.Root, stagingDir, deployedDir, "web")
	staged := func() int { return strings.Count(logs.String(), "staged the deployed Revision for reports") }
	deploy := func(rev, conf string) {
		t.Helper()
		files := map[string]string{"compose.yaml": "services: {}\n", "conf.txt": conf}
		if err := ag.Deploy(ctx, App{Name: "web"}, src.revision("web", rev, files), src.fetch, nil); err != nil {
			t.Fatal(err)
		}
	}
	deploy("r1", "one")
	for range 2 {
		if _, err := ag.statusReport(ctx, "web"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ag.Drift(ctx, "web"); err != nil || staged() != 1 {
		t.Fatalf("staged %d times for two reports and a Drift: %v", staged(), err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "conf.txt")); string(b) != "one" {
		t.Errorf("staged %q", b)
	}
	deploy("r2", "two")
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the last Revision's kept after a deploy: %v", err)
	}
	if _, err := ag.statusReport(ctx, "web"); err != nil || staged() != 2 {
		t.Fatalf("staged %d times: %v", staged(), err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "conf.txt")); string(b) != "two" {
		t.Errorf("staged %q after a new deploy", b)
	}
	// another process deployed r3 (a rollback by hand): this one's copy is of r2, so it stages again
	r3 := src.revision("web", "r3", map[string]string{"compose.yaml": "services: {}\n", "conf.txt": "three"})
	ag.cache.Add(ctx, r3, src.fetch)
	a, _ := ag.db.GetApp(ctx, "web")
	a.Revision = "r3"
	ag.db.SaveApp(ctx, a)
	if _, err := ag.Drift(ctx, "web"); err != nil || staged() != 3 {
		t.Fatalf("staged %d times: %v", staged(), err)
	}
	// one that can't be staged leaves nothing, and is staged again next time
	ag.secrets = NewSecrets(-1, failSource{})
	ag.staged["web"] = ""
	if _, err := ag.Drift(ctx, "web"); err == nil {
		t.Error("a Drift of what can't be staged")
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) || ag.staged["web"] != "" {
		t.Errorf("a failed staging left %v, %q", err, ag.staged["web"])
	}
	ag.secrets = NewSecrets(-1)
	if _, err := ag.Drift(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if err := ag.Forget(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("kept after the app was forgotten: %v", err)
	}
}

// An engine that fails while a report is built: no report, the error says why (logged, the next change tries again).
func TestStatusReportEngineFails(t *testing.T) {
	cache, db, state := openCache(t, 10)
	src := &source{}
	r := src.revision("web", "r1", map[string]string{"compose.yaml": "services: {}\n"})
	if err := cache.Add(t.Context(), r, src.fetch); err != nil {
		t.Fatal(err)
	}
	db.SaveApp(t.Context(), App{Name: "web", Revision: "r1", Dir: t.TempDir()})
	work := NewWorkDir(filepath.Join(t.TempDir(), "work"), db, cache, nil)
	for _, step := range []string{"status", "diff", "files", "stage"} {
		secrets := NewSecrets(-1)
		if step == "stage" { // the Revision's own files can't be staged: nothing is loaded
			secrets = NewSecrets(-1, failSource{})
		}
		ag := New(db, cache, work, secrets, failingEngine{fail: step}, nil)
		if _, err := ag.statusReport(t.Context(), "web"); err == nil {
			t.Errorf("%s fails: a report anyway", step)
		}
		if _, err := ag.Drift(t.Context(), "web"); step == "stage" && err == nil {
			t.Error("a Drift of what can't be staged")
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(work.Root, stagingDir)); len(entries) != 1 || entries[0].Name() != deployedDir {
		t.Errorf("staged folders left: %v", entries)
	}
	// a file of the deployed Revision gone from the cache: nothing to stage, the error says so
	h := r.Files[0].SHA256
	os.Remove(filepath.Join(state, "cache", h[:2], h))
	ag := New(db, cache, work, NewSecrets(-1), failingEngine{}, nil)
	if _, err := ag.Drift(t.Context(), "web"); !errors.Is(err, domain.ErrNotFound) || !strings.Contains(err.Error(), "not in the cache") {
		t.Errorf("a file not in the cache: %v", err)
	}
}
