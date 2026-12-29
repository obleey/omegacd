package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"filippo.io/age"
	"github.com/obleey/omegacd/internal/importer"
	"github.com/obleey/omegacd/internal/secrets"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/obleey/omegacd/internal/crypto"
	"github.com/obleey/omegacd/internal/domain"
)

// fakeAPI serves canned responses keyed by "METHOD path"; a func value is called per request.
type fakeAPI struct {
	mu     sync.Mutex
	routes map[string]any
	calls  []string
	bodies []string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer ocd_good" {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid token"})
		return
	}
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	b, _ := io.ReadAll(r.Body)
	if len(b) > 0 {
		f.bodies = append(f.bodies, string(b))
	}
	r.Body = io.NopCloser(bytes.NewReader(b)) // for a route that answers by itself
	v, ok := f.routes[key]
	f.mu.Unlock()
	if fn, isFn := v.(func() any); isFn {
		v = fn()
	}
	switch h, raw := v.(http.Handler); {
	case raw: // a route answering by itself, e.g. with a file
		h.ServeHTTP(w, r)
	case !ok:
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": key + ": not found"})
	case v == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		json.NewEncoder(w).Encode(v)
	}
}

func (f *fakeAPI) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, srv *httptest.Server, env map[string]string, stdin string, args ...string) result {
	t.Helper()
	return runCLI(t, srv, env, stdin, nil, args...)
}

// runWith is run with a hook to set up the CLI (e.g. a fake Docker host for import).
func runWith(t *testing.T, srv *httptest.Server, env map[string]string, setup func(*CLI), args ...string) result {
	t.Helper()
	return runCLI(t, srv, env, "", setup, args...)
}

func runCLI(t *testing.T, srv *httptest.Server, env map[string]string, stdin string, setup func(*CLI), args ...string) result {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["XDG_CONFIG_HOME"]; !ok {
		env["XDG_CONFIG_HOME"] = t.TempDir()
	}
	if srv != nil {
		if _, ok := env["OMEGACD_SERVER"]; !ok {
			env["OMEGACD_SERVER"] = srv.URL
		}
		if _, ok := env["OMEGACD_TOKEN"]; !ok {
			env["OMEGACD_TOKEN"] = "ocd_good"
		}
	}
	var out, errOut bytes.Buffer
	c := &CLI{
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string { return env[k] }, Poll: time.Millisecond,
		StdinTTY: env["STDIN_TTY"] == "1",
	}
	if setup != nil {
		setup(c)
	}
	code := c.Run(context.Background(), args)
	return result{code, out.String(), errOut.String()}
}

func newAPI(t *testing.T, routes map[string]any) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{routes: routes}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func TestListAndGet(t *testing.T) {
	apps := []domain.AppView{
		{Application: domain.Application{Name: "web", Kind: "compose", Host: "local", Parent: "platform", TargetRevision: "main"}, SyncStatus: domain.Synced, Health: domain.Healthy, DeployedSHA: "abcdef123456"},
		{Application: domain.Application{Name: "platform", Kind: "apps", Host: "local", TargetRevision: "main"}, SyncStatus: domain.OutOfSync, Health: domain.Progressing},
		{Application: domain.Application{Name: "api", Kind: "compose", Host: "edge"}, SyncStatus: domain.Unknown, Health: domain.Missing, HostOffline: true,
			LastOperation: &domain.SyncOperation{ID: 3, Phase: domain.OpFailed, StartedAt: time.Now()}},
	}
	left, seen := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 18, 8, 59, 0, 0, time.UTC)
	offline := domain.AppView{Application: domain.Application{Name: "api", Kind: "compose", Host: "edge"}, SyncStatus: domain.Synced,
		Health: domain.Healthy, HostOffline: true, HostOfflineSince: left, StateAt: seen}
	waiting := []domain.SyncOperation{{ID: 9, App: "api", Phase: domain.OpWaiting}, {ID: 8, App: "api", Phase: domain.OpSucceeded}}
	f, srv := newAPI(t, map[string]any{"GET /api/apps": apps, "GET /api/apps/web": apps[0], "GET /api/apps/api": offline,
		"GET /api/apps/api/history": waiting, "POST /api/apps/api/syncs/9/cancel": nil, "GET /api/apps/web/history": []domain.SyncOperation{},
		"GET /api/apps/gone/history": waiting}) // its cancel isn't served: the request fails

	// Q184: offline, since when and as of when, in this computer's time
	if r := run(t, srv, nil, "", "app", "get", "api"); r.code != 0 || !strings.Contains(r.stdout,
		"Host edge offline since "+left.Local().Format(time.DateTime)+"; last known state from "+seen.Local().Format(time.DateTime)) {
		t.Fatalf("offline: %+v", r)
	}
	// Q186: the Sync waiting for its Host cancelled; none waiting says so
	if r := run(t, srv, nil, "", "app", "cancel", "api"); r.code != 0 || !strings.Contains(r.stdout, "Sync Operation #9 of api cancelled") ||
		!f.called("POST /api/apps/api/syncs/9/cancel") {
		t.Fatalf("cancel: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "cancel", "web"); r.code == 0 || !strings.Contains(r.stderr, "no Sync of web waits for its Host") {
		t.Fatalf("none waiting: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "cancel", "gone"); r.code == 0 || strings.Contains(r.stdout, "cancelled") {
		t.Fatalf("cancel refused: %+v", r)
	}

	r := run(t, srv, nil, "", "app", "list")
	if r.code != 0 {
		t.Fatalf("list: %+v", r)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "NAME") || !strings.HasPrefix(lines[1], "api ") ||
		!strings.HasPrefix(lines[2], "platform ") || !strings.HasPrefix(lines[3], "  web ") {
		t.Fatalf("list output:\n%s", r.stdout)
	}
	// Q428: the last known Health of an offline Host's Application, said to be that
	if !strings.Contains(lines[3], "main (abcdef1)") || !strings.Contains(lines[1], "Failed") || !strings.Contains(lines[1], "Missing (offline)") ||
		strings.Contains(lines[3], "offline") {
		t.Fatalf("list columns:\n%s", r.stdout)
	}

	r = run(t, srv, nil, "", "app", "get", "web", "-o", "json")
	var got domain.AppView
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &got) != nil || got.Name != "web" {
		t.Fatalf("get json: %+v", r)
	}
	r = run(t, srv, nil, "", "app", "get", "nope")
	if r.code != 1 || !strings.Contains(r.stderr, "GET /api/apps/nope: not found") {
		t.Fatalf("get missing: %+v", r)
	}
}

func TestUnauthorized(t *testing.T) {
	_, srv := newAPI(t, nil)
	r := run(t, srv, map[string]string{"OMEGACD_TOKEN": "ocd_bad"}, "", "app", "list")
	if r.code != 1 || !strings.Contains(r.stderr, "run omegacd login") {
		t.Fatalf("%+v", r)
	}
}

// syncAPI fakes a sync whose op goes Running → final after a few polls, then health turns Healthy/Degraded.
func syncAPI(t *testing.T, final domain.OpPhase, health domain.HealthStatus) *httptest.Server {
	var mu sync.Mutex
	polls := 0
	finished := time.Now().Add(time.Hour) // set when the op finishes
	_, srv := newAPI(t, map[string]any{
		"POST /api/apps/app/sync": map[string]int64{"opID": 7},
		"GET /api/apps/app/history": func() any {
			mu.Lock()
			defer mu.Unlock()
			polls++
			op := domain.SyncOperation{ID: 7, Phase: domain.OpRunning, StartedAt: time.Now()}
			if polls > 2 {
				if finished.After(time.Now()) {
					finished = time.Now()
				}
				op.Phase, op.Message, op.FinishedAt = final, "compose up: boom", finished
			}
			return []domain.SyncOperation{op, {ID: 6, Phase: domain.OpSucceeded}}
		},
		"GET /api/apps/app": func() any {
			mu.Lock()
			defer mu.Unlock()
			// a stale Degraded from before the op must be ignored
			v := domain.AppView{Application: domain.Application{Name: "app"}, Health: domain.Degraded, ReconciledAt: finished.Add(-time.Hour)}
			if polls > 2 {
				v.Health, v.ReconciledAt = health, finished.Add(time.Millisecond)
			}
			return v
		},
	})
	return srv
}

func TestSyncWait(t *testing.T) {
	r := run(t, syncAPI(t, domain.OpSucceeded, domain.Healthy), nil, "", "app", "sync", "app", "--wait")
	if r.code != 0 || !strings.Contains(r.stdout, "#7 Succeeded") || !strings.Contains(r.stdout, "app: Healthy") {
		t.Fatalf("success: %+v", r)
	}
	r = run(t, syncAPI(t, domain.OpFailed, domain.Healthy), nil, "", "app", "sync", "--wait", "app")
	if r.code != 1 || !strings.Contains(r.stderr, "compose up: boom") {
		t.Fatalf("failed op: %+v", r)
	}
	r = run(t, syncAPI(t, domain.OpSucceeded, domain.Degraded), nil, "", "app", "sync", "app", "--wait")
	if r.code != 1 || !strings.Contains(r.stderr, "Degraded") {
		t.Fatalf("degraded: %+v", r)
	}
	r = run(t, syncAPI(t, domain.OpSucceeded, domain.Degraded), nil, "", "app", "sync", "app", "--wait", "--no-health")
	if r.code != 0 {
		t.Fatalf("no-health: %+v", r)
	}

	_, srv := newAPI(t, map[string]any{
		"POST /api/apps/app/sync":   map[string]int64{"opID": 7},
		"GET /api/apps/app/history": []domain.SyncOperation{{ID: 7, Phase: domain.OpRunning}},
	})
	// the timeout comes while it sleeps between looks, never during one: the sleep's own return is covered every run
	r = runWith(t, srv, nil, func(c *CLI) { c.Poll = time.Hour }, "app", "sync", "app", "--wait", "--timeout", "30ms")
	if r.code != 1 || !strings.Contains(r.stderr, "timed out after 30ms") {
		t.Fatalf("timeout: %+v", r)
	}

	// the history failing while it waits fails the wait, with the server's answer
	_, srv = newAPI(t, map[string]any{"POST /api/apps/app/sync": map[string]int64{"opID": 7}}) // its history isn't served
	if r = run(t, srv, nil, "", "app", "sync", "app", "--wait"); r.code != 1 || !strings.Contains(r.stderr, "GET /api/apps/app/history: not found") {
		t.Fatalf("history failing: %+v", r)
	}
}

func TestDiffExitCodes(t *testing.T) {
	_, srv := newAPI(t, map[string]any{
		"GET /api/apps/same/diff": domain.DiffView{FromSHA: "a", ToSHA: "a",
			Services: []domain.ServiceDiff{{Kind: "network", Service: "same_old", Change: "removed"}}},
		"GET /api/apps/drift/diff": domain.DiffView{FromSHA: "a", ToSHA: "b",
			Services: []domain.ServiceDiff{{Service: "web", Change: "changed", Fields: []string{"image"}}, {Kind: "volume", Service: "drift_old", Change: "removed"}},
			GitDiff:  "--- a/compose.yaml\n+++ b/compose.yaml\n@@ -1 +1 @@\n-image: nginx:1\n+image: nginx:2\n"},
	})
	if r := run(t, srv, nil, "", "app", "diff", "same"); r.code != 0 || !strings.Contains(r.stdout, "no differences") {
		t.Fatalf("same: %+v", r)
	}
	r := run(t, srv, nil, "", "app", "diff", "drift")
	if r.code != 1 || !strings.Contains(r.stdout, "~ web: image") || !strings.Contains(r.stdout, "- volume drift_old") || !strings.Contains(r.stdout, "+image: nginx:2") || strings.Contains(r.stdout, "\x1b[") {
		t.Fatalf("drift: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "diff", "missing"); r.code != 2 {
		t.Fatalf("error: %+v", r)
	}
}

func TestLoginWritesConfigAndEnvOverrides(t *testing.T) {
	_, srv := newAPI(t, map[string]any{
		"GET /api/auth/me": map[string]any{"username": "admin"},
		"GET /api/apps":    []domain.AppView{},
	})
	cfgDir := t.TempDir()
	env := map[string]string{"XDG_CONFIG_HOME": cfgDir, "OMEGACD_SERVER": "", "OMEGACD_TOKEN": ""}

	if r := run(t, srv, env, "", "login", "--server", srv.URL, "--token", "ocd_bad"); r.code != 1 {
		t.Fatalf("bad token login: %+v", r)
	}
	r := run(t, srv, env, "", "login", "--server", srv.URL+"/", "--token", "ocd_good")
	if r.code != 0 {
		t.Fatalf("login: %+v", r)
	}
	p := filepath.Join(cfgDir, "omegacd", "config.json")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("config file: %v %v", st, err)
	}
	b, _ := os.ReadFile(p)
	var cfg config
	if json.Unmarshal(b, &cfg) != nil || cfg.Server != srv.URL || cfg.Token != "ocd_good" {
		t.Fatalf("config: %s", b)
	}
	if r := run(t, srv, env, "", "app", "list"); r.code != 0 {
		t.Fatalf("list from config: %+v", r)
	}
	// the environment beats the config file
	env["OMEGACD_TOKEN"] = "ocd_bad"
	if r := run(t, srv, env, "", "app", "list"); r.code != 1 || !strings.Contains(r.stderr, "omegacd login") {
		t.Fatalf("env override: %+v", r)
	}
	env["OMEGACD_TOKEN"] = ""
	if r := run(t, srv, env, "", "logout"); r.code != 0 {
		t.Fatalf("logout: %+v", r)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("config still there: %v", err)
	}
}

func TestDeleteConfirmation(t *testing.T) {
	f, srv := newAPI(t, map[string]any{"DELETE /api/apps/web": nil})
	// a terminal that answers no: nothing is deleted
	r := run(t, srv, map[string]string{"STDIN_TTY": "1"}, "n\n", "app", "delete", "web")
	if r.code != 1 || f.called("DELETE") {
		t.Fatalf("declined: %+v", r)
	}
	// no terminal and no --yes: refused, nothing deleted
	r = run(t, srv, nil, "", "app", "delete", "web")
	if r.code != 1 || f.called("DELETE") || !strings.Contains(r.stderr, "--yes") {
		t.Fatalf("non-tty without --yes: %+v %v", r, f.calls)
	}
	// no terminal with --yes: no prompt
	r = run(t, srv, nil, "", "app", "delete", "web", "--cascade=false", "--yes")
	if r.code != 0 || !f.called("DELETE /api/apps/web?cascade=false") {
		t.Fatalf("non-tty --yes: %+v %v", r, f.calls)
	}
	// --volumes: the prompt names the volumes, the request asks for them
	r = run(t, srv, map[string]string{"STDIN_TTY": "1"}, "y\n", "app", "delete", "web", "--volumes")
	if r.code != 0 || !strings.Contains(r.stderr, "volumes") || !f.called("DELETE /api/apps/web?cascade=true&volumes=true") {
		t.Fatalf("--volumes: %+v %v", r, f.calls)
	}
	if r := run(t, srv, nil, "", "app", "delete", "web", "--cascade=false", "--volumes", "--yes"); r.code == 0 {
		t.Fatalf("--volumes without --cascade: %+v", r)
	}
}

func TestCreateFromFile(t *testing.T) {
	f, srv := newAPI(t, map[string]any{"POST /api/apps": domain.AppView{}})
	file := filepath.Join(t.TempDir(), "apps.yaml")
	os.WriteFile(file, []byte("name: a\nrepoURL: x\n---\nname: b\nkind: apps\nrepoURL: x\n"), 0o600)
	r := run(t, srv, nil, "", "app", "create", "-f", file)
	if r.code != 0 || len(f.calls) != 2 {
		t.Fatalf("%+v %v", r, f.calls)
	}
	if r := run(t, srv, nil, "", "app", "create", "c"); r.code != 1 || !strings.Contains(r.stderr, "--repo is required") {
		t.Fatalf("missing repo: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "create", "c", "--repo", "x", "--prune-volumes"); r.code != 1 || !strings.Contains(r.stderr, "--prune-volumes requires --prune") {
		t.Fatalf("--prune-volumes alone: %+v", r)
	}
	f.bodies = nil
	if r := run(t, srv, nil, "", "app", "create", "c", "--repo", "x", "--prune", "--prune-volumes"); r.code != 0 || len(f.bodies) != 1 || !strings.Contains(f.bodies[0], `"pruneVolumes":true`) {
		t.Fatalf("--prune --prune-volumes: %+v %v", r, f.bodies)
	}
	f.bodies = nil // Q213: its own work dir, as workDir: in a definition and the form
	if r := run(t, srv, nil, "", "app", "create", "c", "--repo", "x", "--host", "edge", "--work-dir", "/srv/apps"); r.code != 0 ||
		len(f.bodies) != 1 || !strings.Contains(f.bodies[0], `"workDir":"/srv/apps"`) {
		t.Fatalf("--work-dir: %+v %v", r, f.bodies)
	}
}

func TestSyncPrune(t *testing.T) {
	f, srv := newAPI(t, map[string]any{"POST /api/apps/app/sync": map[string]int64{"opID": 7}})
	if r := run(t, srv, nil, "", "app", "sync", "app"); r.code != 0 || len(f.bodies) != 0 {
		t.Fatalf("plain sync sent a body: %+v %v", r, f.bodies)
	}
	if r := run(t, srv, nil, "", "app", "sync", "app", "--prune"); r.code != 0 || len(f.bodies) != 1 || !strings.Contains(f.bodies[0], `"prune":true`) {
		t.Fatalf("--prune: %+v %v", r, f.bodies)
	}
}

func TestHostKeys(t *testing.T) {
	_, srv := newAPI(t, map[string]any{
		"GET /api/settings/hosts/prod/keys": []domain.HostKey{{Recipient: "age1prod", Current: true}},
		"GET /api/settings/hosts/new/keys":  []domain.HostKey{},
	})
	if r := run(t, srv, nil, "", "host", "key", "show", "prod"); r.code != 0 || r.stdout != "age1prod\n" {
		t.Fatalf("show: %+v", r)
	}
	if r := run(t, srv, nil, "", "host", "key", "show", "new"); r.code != 1 || !strings.Contains(r.stderr, "its Agent makes one when it enrolls") {
		t.Fatalf("show before enrollment: %+v", r)
	}
	// the private half never leaves the Agent (Q108): nothing generates, imports or removes one
	for _, sub := range []string{"generate", "import", "remove", "nope"} {
		if r := run(t, srv, nil, "", "host", "key", sub, "prod"); r.code != 2 {
			t.Fatalf("host key %s: %+v", sub, r)
		}
	}
}

func TestKeygen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "age.key")
	r := run(t, nil, nil, "", "keygen", "--out", path)
	if r.code != 0 || r.stdout != "" {
		t.Fatalf("%+v", r)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", st.Mode().Perm(), err)
	}
	id, err := crypto.LoadIdentity(path) // what the server reads OMEGACD_AGE_KEY_FILE with
	if err != nil {
		t.Fatal(err)
	}
	if want := "Public key: " + id.Recipient().String() + "\n"; r.stderr != want {
		t.Fatalf("stderr %q, want %q", r.stderr, want)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "# public key: "+id.Recipient().String()) {
		t.Fatalf("no public key comment:\n%s", b)
	}

	// never overwrites: losing the Master Key loses every sealed credential
	if r := run(t, nil, nil, "", "keygen", "--out", path); r.code == 0 {
		t.Fatal("overwrote an existing key")
	}
	if b2, _ := os.ReadFile(path); !bytes.Equal(b, b2) {
		t.Fatal("existing key changed")
	}

	// --out -: the key on stdout, a different one each time
	r1, r2 := run(t, nil, nil, "", "keygen", "--out", "-"), run(t, nil, nil, "", "keygen", "--out", "-")
	if r1.code != 0 || !strings.Contains(r1.stdout, "AGE-SECRET-KEY-1") || r1.stdout == r2.stdout {
		t.Fatalf("%+v", r1)
	}
}

// Without --out the key goes where sops reads it (Q290): $XDG_CONFIG_HOME, else the user's config dir; a key there
// already is kept and its public key printed.
func TestKeygenForSops(t *testing.T) {
	xdg := t.TempDir()
	r := run(t, nil, map[string]string{"XDG_CONFIG_HOME": xdg}, "", "keygen")
	path := filepath.Join(xdg, "sops", "age", "keys.txt")
	id, err := crypto.LoadIdentity(path)
	if r.code != 0 || err != nil || !strings.Contains(r.stderr, "Written to "+path) ||
		!strings.Contains(r.stderr, "omegacd secrets key add NAME "+id.Recipient().String()) {
		t.Fatalf("%+v %v", r, err)
	}
	if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm() != 0o700 {
		t.Errorf("its folder: %v", st.Mode().Perm())
	}
	b, _ := os.ReadFile(path)
	r = run(t, nil, map[string]string{"XDG_CONFIG_HOME": xdg}, "", "keygen")
	if b2, _ := os.ReadFile(path); r.code != 0 || !bytes.Equal(b, b2) || !strings.Contains(r.stderr, "holds a key already") ||
		!strings.Contains(r.stderr, "Public key: "+id.Recipient().String()) {
		t.Fatalf("a key there already: %+v", r)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if r := run(t, nil, map[string]string{"XDG_CONFIG_HOME": ""}, "", "keygen"); r.code != 0 || !strings.Contains(r.stderr, filepath.Join(dir, "sops", "age", "keys.txt")) {
		t.Fatalf("the config dir: %+v", r)
	}
	os.WriteFile(filepath.Join(dir, "sops", "age", "keys.txt"), []byte("not a key\n"), 0o600)
	if r := run(t, nil, map[string]string{"XDG_CONFIG_HOME": ""}, "", "keygen"); r.code != 1 {
		t.Errorf("a keys file without a key: %+v", r)
	}
	t.Setenv("HOME", "")
	if r := run(t, nil, map[string]string{"XDG_CONFIG_HOME": ""}, "", "keygen"); r.code != 1 || !strings.Contains(r.stderr, "or pass --out FILE") {
		t.Errorf("no home: %+v", r)
	}
	if os.Getuid() == 0 {
		return // root makes folders whatever the mode
	}
	locked := filepath.Join(home, "locked")
	os.Mkdir(locked, 0o500)
	if r := run(t, nil, map[string]string{"XDG_CONFIG_HOME": locked}, "", "keygen"); r.code != 1 || !strings.Contains(r.stderr, "permission denied") {
		t.Errorf("its folder can't be made: %+v", r)
	}
}

// importHost is one running stack with a secret in an env file, as importer.Host.
type importHost struct{}

func (importHost) Stacks(context.Context) ([]importer.Stack, error) {
	return []importer.Stack{{Name: "blog", Dir: "/srv/blog", Files: []string{"compose.yaml"}}}, nil
}
func (importHost) Info(_ context.Context, _ string, paths []string) (map[string]importer.Info, error) {
	out := map[string]importer.Info{}
	for _, p := range paths {
		if p == "app.env" {
			out[p] = importer.Info{Kind: 'f', Size: 20}
		}
	}
	return out, nil
}
func (importHost) Storage(context.Context) (map[string]string, error) { return nil, nil }
func (importHost) Read(_ context.Context, _ string, paths []string) (map[string][]byte, []string, error) {
	all := map[string][]byte{
		"compose.yaml": []byte("services:\n  web:\n    image: nginx\n    env_file: app.env\n"),
		"app.env":      []byte("DB_PASSWORD=s3cret\n"),
	}
	out := map[string][]byte{}
	for _, p := range paths {
		if b, ok := all[p]; ok {
			out[p] = b
		}
	}
	return out, nil, nil
}

// fakeAgent answers the import endpoint as the Control Plane does with an Agent on h: the importer's Agent half on h,
// every stack's result in the API's answer.
func fakeAgent(h importer.Host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req importer.Request
		json.NewDecoder(r.Body).Decode(&req)
		results := []importer.Result{}
		if err := importer.Plan(r.Context(), h, req, func(x importer.Result) error { results = append(results, x); return nil }); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(results)
	}
}

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"remote", "add", "origin", "git@github.com:acme/server.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	t.Chdir(dir)
	return dir
}

func TestImport(t *testing.T) {
	id, person := newIdentity(t), newIdentity(t)
	t.Setenv("SOPS_AGE_KEY", person.String()) // import gives each secret a new data key with it
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	_, srv := newAPI(t, map[string]any{"GET /api/settings/hosts": []domain.HostView{
		{Host: domain.Host{Name: "edge", AgeRecipient: "age1edge"}},
		{Host: domain.Host{Name: "vps", AgeRecipient: id.Recipient().String()}},
	}, "GET /api/settings/encryption-keys": []domain.EncryptionKey{{Name: "ana", Recipient: person.Recipient().String(), AllHosts: true}},
		"POST /api/settings/hosts/vps/import": fakeAgent(importHost{})})
	repo := gitRepo(t)
	r := run(t, srv, nil, "", "import", "--host", "vps", "--accept-keys", id.Recipient().String(), "--accept-keys", person.Recipient().String())
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	enc, err := os.ReadFile(filepath.Join(repo, "apps/blog/app.sops.env"))
	if err != nil || bytes.Contains(enc, []byte("s3cret")) {
		t.Fatalf("app.sops.env: %v\n%s", err, enc)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "app.sops.env"), enc, 0o600)
	if _, err := (secrets.Decryptor{}).DecryptDir(dir, []string{id.String()}); err != nil {
		t.Fatalf("encrypted for the Host Key looked up on the server? %v", err)
	}
	os.WriteFile(filepath.Join(dir, "app.sops.env"), enc, 0o600)
	if _, err := (secrets.Decryptor{}).DecryptDir(dir, []string{person.String()}); err != nil {
		t.Fatalf("encrypted for the person's key covering the Host (Q194)? %v", err)
	}
	defs, _ := os.ReadFile(filepath.Join(repo, "platform/apps.yaml"))
	for _, want := range []string{"name: blog", "repoURL: git@github.com:acme/server.git", "path: apps/blog", "targetRevision: main", "host: vps", "adopt: true", "autoSync: false"} {
		if !strings.Contains(string(defs), want) {
			t.Errorf("definitions lack %q:\n%s", want, defs)
		}
	}
	if !strings.Contains(r.stdout, "✓ blog → apps/blog") || !strings.Contains(r.stdout, "git diff") {
		t.Errorf("stdout:\n%s", r.stdout)
	}
}

// Q385: the new definitions take the repoURL the definitions file's entries use (the one OmegaCD has a credential
// for), saying so where the origin remote differs; with several in the file, the origin, said too.
func TestImportRepoURLFromDefinitions(t *testing.T) {
	id := newIdentity(t)
	_, srv := newAPI(t, map[string]any{"GET /api/settings/hosts": []domain.HostView{{Host: domain.Host{Name: "vps", AgeRecipient: id.Recipient().String()}}},
		"GET /api/settings/encryption-keys": []domain.EncryptionKey{}, "POST /api/settings/hosts/vps/import": fakeAgent(importHost{})})
	repo := gitRepo(t) // origin git@github.com:acme/server.git
	exec.Command("git", "-C", repo, "remote", "set-url", "origin", "https://github.com/acme/server").Run()
	os.MkdirAll(filepath.Join(repo, "platform"), 0o755)
	os.WriteFile(filepath.Join(repo, "platform/apps.yaml"), []byte("name: web\nrepoURL: git@github.com:acme/server.git\npath: apps/web\nhost: vps\n"), 0o644)
	r := run(t, srv, nil, "", "import", "--host", "vps", "--host-only", "--accept-keys", id.Recipient().String())
	defs, _ := os.ReadFile(filepath.Join(repo, "platform/apps.yaml"))
	if r.code != 0 || strings.Count(string(defs), "repoURL: git@github.com:acme/server.git") != 2 ||
		!strings.Contains(r.stderr, "the origin remote is https://github.com/acme/server, but apps.yaml's definitions use git@github.com:acme/server.git: took git@github.com:acme/server.git") {
		t.Fatalf("%+v\n%s", r, defs)
	}

	os.RemoveAll(filepath.Join(repo, "apps"))
	os.WriteFile(filepath.Join(repo, "platform/apps.yaml"), []byte("name: web\nrepoURL: git@github.com:acme/server.git\npath: apps/web\nhost: vps\n"+
		"---\nname: api\nrepoURL: https://example.com/other.git\npath: apps/api\nhost: vps\n"), 0o644)
	r = run(t, srv, nil, "", "import", "--host", "vps", "--host-only")
	defs, _ = os.ReadFile(filepath.Join(repo, "platform/apps.yaml"))
	if r.code != 0 || !strings.Contains(string(defs), "name: blog\nrepoURL: https://github.com/acme/server\n") ||
		!strings.Contains(r.stderr, "apps.yaml's definitions use several repoURLs (git@github.com:acme/server.git, https://example.com/other.git): took the origin remote") {
		t.Fatalf("several: %+v\n%s", r, defs)
	}
}

func TestImportRecipientFlagAndErrors(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	repo := gitRepo(t)
	hosts := []domain.HostView{{Host: domain.Host{Name: "new"}}, {Host: domain.Host{Name: "solo", AgeRecipient: id.Recipient().String()}}}
	_, srv := newAPI(t, map[string]any{"GET /api/settings/hosts": hosts, "GET /api/settings/encryption-keys": []domain.EncryptionKey{},
		"POST /api/settings/hosts/edge/import": fakeAgent(importHost{}), "POST /api/settings/hosts/solo/import": fakeAgent(importHost{})})
	// --recipient: the keys aren't looked up
	if r := run(t, srv, nil, "", "import", "--host", "edge", "--recipient", id.Recipient().String(), "--dry-run"); r.code != 0 || !strings.Contains(r.stdout, "blog would go to apps/blog") {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(repo, "apps")); err == nil {
		t.Fatal("--dry-run wrote files")
	}
	for _, c := range []struct {
		args []string
		srv  bool
		want string
	}{
		{[]string{"import", "--host", "vps", "--ssh", "root@vps"}, false, "-ssh"}, // no SSH path (Q47)
		{[]string{"import"}, false, "import needs --host NAME"},                   // no default Host (Q104)
		{[]string{"import", "--host", "vps", "--host-only", "--recipient", id.Recipient().String()}, false, "--host-only and --recipient: pass one"},
		{[]string{"import", "--host", "edge"}, false, "run omegacd login"},                                            // the Agent is reached through OmegaCD (Q321)
		{[]string{"import", "--host", "nope"}, true, "Host nope is not in OmegaCD"},                                   // unknown Host on the server
		{[]string{"import", "--host", "new"}, true, "Host new has no Host Key yet"},                                   // invited, its Agent not enrolled
		{[]string{"import", "--host", "solo", "--accept-keys", id.Recipient().String()}, true, "or pass --host-only"}, // a stack with secrets nobody could open again (Q201, Q320)
	} {
		var s *httptest.Server
		if c.srv {
			s = srv
		}
		r := run(t, s, nil, "", c.args...)
		if r.code == 0 || !strings.Contains(r.stdout+r.stderr, c.want) {
			t.Errorf("%v: %+v, want %q", c.args, r, c.want)
		}
	}
	if r := run(t, srv, nil, "", "import", "--host", "solo", "--host-only", "--dry-run", "--accept-keys", id.Recipient().String()); r.code != 0 {
		t.Errorf("--host-only: %+v", r)
	}
	// the repository giving the Host a key more than the one OmegaCD gives: --host-only refused
	other, _ := age.GenerateX25519Identity()
	if err := (secrets.SOPS{}).WriteRules(repo, []secrets.Rule{{Host: "solo", Recipients: []string{id.Recipient().String(), other.Recipient().String()}}}); err != nil {
		t.Fatal(err)
	}
	if r := run(t, srv, nil, "", "import", "--host", "solo", "--host-only", "--dry-run"); r.code == 0 ||
		!strings.Contains(r.stderr, "--host-only: .sops.yaml lists more keys for Host solo than the one your OmegaCD gives") {
		t.Errorf("--host-only, a key more in .sops.yaml: %+v", r)
	}
	t.Chdir(t.TempDir()) // not a Git checkout
	if r := run(t, srv, nil, "", "import", "--host", "edge", "--recipient", id.Recipient().String()); r.code == 0 || !strings.Contains(r.stderr, "inside your Git repository") {
		t.Errorf("outside a repository: %+v", r)
	}
}

func TestHostEnrollment(t *testing.T) {
	f, srv := newAPI(t, map[string]any{
		"POST /api/settings/hosts/web/invite":  map[string]any{"invite": "omegacd-invite-abc", "expiresAt": time.Now().Add(time.Hour)},
		"POST /api/settings/hosts/db/invite":   map[string]any{"invite": "omegacd-invite-d", "expiresAt": time.Now().Add(time.Hour), "caFingerprint": "SHA256:ca"},
		"POST /api/settings/hosts/web/approve": nil,
		"GET /api/settings/hosts": []domain.HostView{
			{Host: domain.Host{Name: "web", Fingerprint: "SHA256:abc", AgeRecipient: "age1web"}},
			{Host: domain.Host{Name: "db"}},
			{Host: domain.Host{Name: "stage", Refused: "its Agent belongs to another OmegaCD (1234)"}},
			{Host: domain.Host{Name: "cache", Fingerprint: "SHA256:def", Approved: true, Agent: &domain.AgentInfo{Version: "v0.2.1", Outdated: true},
				AllowIPs: []string{"10.0.0.0/8"}, Unmanaged: []string{"handmade", "legacy"}}},
			{Host: domain.Host{Name: "old", Fingerprint: "SHA256:jkl", Approved: true, Agent: &domain.AgentInfo{Version: "v0.0.9", Refused: "too old"}}},
			{Host: domain.Host{Name: "twin", Refused: "this machine already runs the Agent of Host web: one Agent per machine (Q383)"}},
			{Host: domain.Host{Name: "twin2", Fingerprint: "SHA256:mno", Approved: true, Agent: &domain.AgentInfo{Version: "v0.2.0",
				Refused: "this machine already runs the Agent of Host cache: one Agent per machine (Q383)"}}},
			{Host: domain.Host{Name: "copied", Fingerprint: "SHA256:ghi", Approved: true,
				Locked: []domain.AgentConnection{{Address: "10.0.0.1"}, {Address: "10.0.0.2"}}}},
		},
		"POST /api/settings/hosts/web/rotate":   map[string]string{"fingerprint": "SHA256:new"},
		"POST /api/settings/hosts/web/unlock":   nil,
		"PUT /api/settings/hosts/web/allow-ips": func() any { return map[string][]string{"allowIPs": {"10.0.0.0/8", "203.0.113.7/32"}} },
		"PUT /api/settings/hosts/db/allow-ips":  map[string][]string{"allowIPs": {}},
		"DELETE /api/settings/hosts/web":        nil,
		"POST /api/settings/hosts/web/rename":   nil,
	})
	r := run(t, srv, nil, "", "host", "add", "web")
	if r.code != 0 || !strings.Contains(r.stdout, "OMEGACD_AGENT_CONTROL_PLANE="+srv.URL+" OMEGACD_AGENT_INVITE=omegacd-invite-abc omegacd agent") ||
		!strings.Contains(r.stdout, "omegacd host approve web") {
		t.Fatalf("add: %+v", r)
	}
	// a private CA: its certificate copied to the Host first, compared by its fingerprint, and named to the Agent (Q482)
	if r := run(t, srv, nil, "", "host", "add", "db"); r.code != 0 || !strings.Contains(r.stdout, "copy ca.pem from OmegaCD's folder to the Host as /etc/omegacd/ca.pem") ||
		!strings.Contains(r.stdout, "SHA256:ca") || !strings.Contains(r.stdout, "OMEGACD_AGENT_CA_FILE=/etc/omegacd/ca.pem OMEGACD_AGENT_CONTROL_PLANE=") {
		t.Fatalf("add, private CA: %+v", r)
	}
	r = run(t, srv, nil, "", "host", "list")
	for _, want := range []string{"to approve SHA256:abc", "age1web", "approved SHA256:def", "invited",
		"invited, REFUSED: its Agent belongs to another OmegaCD",
		"invited, REFUSED: this machine already runs the Agent of Host web: one Agent per machine (Q383)",
		"REFUSED: this machine already runs the Agent of Host cache: one Agent per machine (Q383)",
		"LOCKED: two connections (10.0.0.1, 10.0.0.2)", "agent v0.2.1 (outdated)", "REFUSED: Agent v0.0.9", "approved SHA256:def, only from 10.0.0.0/8", "NOT MANAGED", "handmade, legacy"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("list lacks %q:\n%s", want, r.stdout)
		}
	}
	if r := run(t, srv, nil, "", "host", "approve", "web", "SHA256:abc"); r.code != 0 || !strings.Contains(r.stdout, "Host web approved") ||
		!slices.Contains(f.bodies, `{"fingerprint":"SHA256:abc"}`) {
		t.Fatalf("approve: %+v %v", r, f.bodies)
	}
	if r := run(t, srv, nil, "", "host", "approve", "web"); r.code != 2 {
		t.Fatalf("approve without the fingerprint: %+v", r)
	}
	if r := run(t, srv, nil, "", "host", "allow", "web", "10.0.0.0/8", "203.0.113.7"); r.code != 0 ||
		strings.TrimSpace(r.stdout) != "Host web: its Agent may connect only from 10.0.0.0/8, 203.0.113.7/32" ||
		!slices.Contains(f.bodies, `{"allowIPs":["10.0.0.0/8","203.0.113.7"]}`) {
		t.Fatalf("allow: %+v %v", r, f.bodies)
	}
	if r := run(t, srv, nil, "", "host", "allow", "db"); r.code != 0 || !strings.Contains(r.stdout, "from anywhere") ||
		!slices.Contains(f.bodies, `{"allowIPs":[]}`) {
		t.Fatalf("allow none: %+v %v", r, f.bodies)
	}
	if r := run(t, srv, nil, "", "host", "rename", "web", "web-1"); r.code != 0 || strings.TrimSpace(r.stdout) != "Host web renamed web-1" ||
		!slices.Contains(f.bodies, `{"name":"web-1"}`) {
		t.Fatalf("rename: %+v %v", r, f.bodies)
	}
	if r := run(t, srv, nil, "", "host", "rename", "web"); r.code != 2 {
		t.Fatalf("rename without the new name: %+v", r)
	}
	for args, want := range map[string]string{
		"rotate": "Host web: its Agent's new key is SHA256:new",
		"unlock": "Host web unlocked: its Agent can connect again",
		"delete": "Host web deleted: its Agent's key is revoked",
	} {
		if r := run(t, srv, nil, "", "host", args, "web"); r.code != 0 || strings.TrimSpace(r.stdout) != want {
			t.Fatalf("host %s: %+v", args, r)
		}
	}
}

func TestDeleteForgetAndWaiting(t *testing.T) {
	f, srv := newAPI(t, map[string]any{
		"DELETE /api/apps/gone": nil,
		"DELETE /api/apps/web":  map[string]string{"message": "waiting for the Host edge: its Agent removes web when it connects"},
	})
	if r := run(t, srv, nil, "", "app", "delete", "gone", "--forget", "--yes"); r.code != 0 || !f.called("DELETE /api/apps/gone?forget=true") {
		t.Fatalf("forget: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "delete", "gone", "--forget", "--volumes", "--yes"); r.code == 0 || !strings.Contains(r.stderr, "--forget asks no Agent") {
		t.Fatalf("--forget with --volumes: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "delete", "web", "--yes"); r.code != 0 ||
		!strings.Contains(r.stdout, "application web: deleting, waiting for the Host edge") {
		t.Fatalf("waiting: %+v", r)
	}
}

func TestDeleteForgetConfirmation(t *testing.T) {
	f, srv := newAPI(t, map[string]any{"DELETE /api/apps/gone": nil})
	r := run(t, srv, map[string]string{"STDIN_TTY": "1"}, "y\n", "app", "delete", "gone", "--forget")
	if r.code != 0 || !strings.Contains(r.stderr, "from OmegaCD only (its Host is not asked") || !f.called("DELETE /api/apps/gone?forget=true") {
		t.Fatalf("%+v", r)
	}
	if r := run(t, srv, nil, "", "app", "delete", "nope", "--forget", "--yes"); r.code == 0 || !strings.Contains(r.stderr, "not found") {
		t.Fatalf("an app the server doesn't have: %+v", r)
	}
}

// app diff says what the Diff's warnings say, e.g. that an offline Host's Agent computed it earlier.
func TestDiffWarnings(t *testing.T) {
	_, srv := newAPI(t, map[string]any{"GET /api/apps/web/diff": domain.DiffView{
		Services: []domain.ServiceDiff{{Service: "web", Change: "changed"}},
		Warnings: []string{"Host edge offline: the services' changes as its Agent computed them at 2026-11-09 16:00:00"}}})
	r := run(t, srv, nil, "", "app", "diff", "web")
	if r.code != 1 || !strings.Contains(r.stderr, "warning: Host edge offline") || !strings.Contains(r.stdout, "web") {
		t.Fatalf("%+v", r)
	}
}

// Q134: on a detached HEAD there is no branch to follow: import says it uses main.
func TestImportDetachedHead(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	repo := gitRepo(t)
	for _, args := range [][]string{{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "x"}, {"checkout", "-q", "--detach"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	_, srv := newAPI(t, map[string]any{"POST /api/settings/hosts/edge/import": fakeAgent(importHost{})})
	r := run(t, srv, nil, "", "import", "--host", "edge", "--recipient", id.Recipient().String(), "--dry-run")
	if r.code != 0 || !strings.Contains(r.stderr, "no current branch (a detached HEAD?): the Applications follow main") {
		t.Fatalf("%+v", r)
	}
}

func newIdentity(t *testing.T) *age.X25519Identity {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Q439: an App of Apps' --wait waits for its children that sync with it, names those that won't (Auto-Sync off, never
// synced, as import makes them) without waiting for them, and a timeout says what it still waited for.
func TestSyncWaitAppOfApps(t *testing.T) {
	done := time.Now()
	aoa := func(children ...domain.AppView) *httptest.Server {
		routes := map[string]any{
			"POST /api/apps/platform/sync":   map[string]int64{"opID": 3},
			"GET /api/apps/platform/history": []domain.SyncOperation{{ID: 3, Phase: domain.OpSucceeded, FinishedAt: done}},
			"GET /api/apps/platform": domain.AppView{Application: domain.Application{Name: "platform", Kind: domain.KindApps},
				Health: domain.HealthUnknown, ReconciledAt: done.Add(time.Second)},
		}
		if children != nil {
			routes["GET /api/apps"] = children
		}
		_, srv := newAPI(t, routes)
		return srv
	}
	child := func(name string, autoSync bool, h domain.HealthStatus, synced bool) domain.AppView {
		v := domain.AppView{Application: domain.Application{Name: name, Parent: "platform", AutoSync: autoSync}, Health: h}
		if synced {
			v.LastOperation = &domain.SyncOperation{ID: 1, Phase: domain.OpSucceeded}
		}
		return v
	}
	other := domain.AppView{Application: domain.Application{Name: "hello"}, Health: domain.Degraded} // not its child
	r := run(t, aoa(child("web", true, domain.Healthy, true), child("omegacd", false, domain.HealthUnknown, false), other), nil, "",
		"app", "sync", "platform", "--wait")
	if r.code != 0 || !strings.Contains(r.stdout, "omegacd: Auto-Sync off and never synced, not waited for") || !strings.Contains(r.stdout, "platform: Healthy") {
		t.Fatalf("skipped child: %+v", r)
	}
	r = runWith(t, aoa(child("web", true, domain.Progressing, true), child("blog", false, domain.Healthy, true)), nil,
		func(c *CLI) { c.Poll = 10 * time.Millisecond }, "app", "sync", "platform", "--wait", "--timeout", "50ms")
	if r.code != 1 || !strings.Contains(r.stderr, "timed out after 50ms, waiting for web to be Healthy") {
		t.Fatalf("timeout names what it waited for: %+v", r)
	}
	r = run(t, aoa(child("web", true, domain.Degraded, true), child("api", true, domain.Progressing, true)), nil, "", "app", "sync", "platform", "--wait")
	if r.code != 1 || !strings.Contains(r.stderr, "platform is Degraded") {
		t.Fatalf("degraded child: %+v", r)
	}
	if r = run(t, aoa(), nil, "", "app", "sync", "platform", "--wait"); r.code != 1 || !strings.Contains(r.stderr, "GET /api/apps: not found") {
		t.Fatalf("apps failing: %+v", r)
	}
}

// M7-04 finding 54: login URL takes OmegaCD's address as its argument and asks for the token, without echo on a
// terminal, else from stdin, so it never sits in the shell's history.
func TestLoginAsksForTheToken(t *testing.T) {
	_, srv := newAPI(t, map[string]any{"GET /api/auth/me": map[string]any{"username": "admin"}})
	env := func() map[string]string {
		return map[string]string{"XDG_CONFIG_HOME": t.TempDir(), "OMEGACD_SERVER": "", "OMEGACD_TOKEN": ""}
	}
	saved := func(e map[string]string) string {
		b, _ := os.ReadFile(filepath.Join(e["XDG_CONFIG_HOME"], "omegacd", "config.json"))
		return string(b)
	}
	e := env()
	if r := run(t, srv, e, "ocd_good\n", "login", srv.URL); r.code != 0 || !strings.Contains(saved(e), `"token": "ocd_good"`) {
		t.Fatalf("from stdin: %+v", r)
	}
	e = env()
	r := runCLI(t, srv, e, "", func(c *CLI) {
		c.StdinTTY, c.ReadHidden = true, func() ([]byte, error) { return []byte("ocd_good\n"), nil }
	}, "login", srv.URL)
	if r.code != 0 || !strings.Contains(r.stderr, "API token (OmegaCD → Settings → API tokens): ") || !strings.Contains(saved(e), `"token": "ocd_good"`) {
		t.Fatalf("on a terminal: %+v", r)
	}
	if r := run(t, srv, env(), "", "login", srv.URL); r.code != 1 || !strings.Contains(r.stderr, "no API token: type it when asked, or pipe it in") {
		t.Fatalf("none: %+v", r)
	}
	if r := run(t, nil, env(), "", "login"); r.code != 1 || !strings.Contains(r.stderr, "login needs OmegaCD's URL") {
		t.Fatalf("no URL: %+v", r)
	}
	f, _ := os.Open(os.DevNull) // not a terminal: reading without echo fails, it doesn't hang
	defer f.Close()
	if _, err := readHidden(f); err == nil {
		t.Fatal("readHidden of a file that isn't a terminal")
	}
}

// A wait stopped by Ctrl-C, not timed out, is the cancellation as it is (Q439).
func TestWaitCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&CLI{}).timeout(ctx, time.Minute, waitingFor{"Sync Operation #1 to end", ctx.Err()}); err == nil || err.Error() != "context canceled" {
		t.Fatalf("%v", err)
	}
}

// The deadline hitting during a request, not during the poll's sleep, still says what was waited for (Q439; it did
// only by the timing of the gate's debian13-amd64).
func TestSyncWaitTimesOutMidRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			json.NewEncoder(w).Encode(map[string]int64{"opID": 3})
			return
		}
		<-r.Context().Done() // the history never answers before the deadline
	}))
	t.Cleanup(srv.Close)
	if r := run(t, srv, nil, "", "app", "sync", "web", "--wait", "--timeout", "50ms"); r.code != 1 ||
		!strings.Contains(r.stderr, "timed out after 50ms, waiting for Sync Operation #3 to end") {
		t.Fatalf("%+v", r)
	}
}

// M7-04 finding 73: an Application waiting for its Host's Agent to remove it says so, in the list and in get.
func TestDeletingShown(t *testing.T) {
	gone := domain.AppView{Application: domain.Application{Name: "web", Kind: "compose", Host: "edge", Deleting: "containers"},
		SyncStatus: domain.Synced, Health: domain.Healthy, HostOffline: true}
	_, srv := newAPI(t, map[string]any{"GET /api/apps": []domain.AppView{gone}, "GET /api/apps/web": gone})
	if r := run(t, srv, nil, "", "app", "list"); r.code != 0 || !strings.Contains(r.stdout, "Deleting") || strings.Contains(r.stdout, "Synced") {
		t.Fatalf("list: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "get", "web"); r.code != 0 || !strings.Contains(r.stdout, "Deleting (waiting for Host edge to remove it)") {
		t.Fatalf("get: %+v", r)
	}
}

// M7-11 (Q421–Q425): app set changes only the flags given, by the Application as the server has it; without a flag it
// says what to give; the server's refusals reach the user as they are.
func TestAppSet(t *testing.T) {
	web := domain.AppView{Application: domain.Application{Name: "web", Kind: "compose", Host: "edge", RepoURL: "https://g/r.git",
		Path: "apps/web", TargetRevision: "main", Prune: true, PruneVolumes: true}}
	saved := web
	saved.AutoSync, saved.SelfHeal = true, true
	f, srv := newAPI(t, map[string]any{"GET /api/apps/web": web, "PUT /api/apps/web": saved})
	r := run(t, srv, nil, "", "app", "set", "web", "--auto-sync", "--self-heal=true", "--prune-volumes=false")
	if r.code != 0 || !strings.Contains(r.stdout, "web: Sync policy auto-sync, self-heal, prune (volumes yes)") {
		t.Fatalf("%+v", r)
	}
	var sent domain.Application
	json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &sent)
	if !sent.AutoSync || !sent.SelfHeal || !sent.Prune || sent.PruneVolumes || sent.RepoURL != web.RepoURL || sent.Path != web.Path {
		t.Fatalf("sent %+v: only the flags given change", sent)
	}
	if r := run(t, srv, nil, "", "app", "set", "web"); r.code != 1 || !strings.Contains(r.stderr, "give --auto-sync, --self-heal, --prune or --prune-volumes") {
		t.Fatalf("no flag: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "set", "--prune"); r.code != 2 {
		t.Fatalf("no name: %+v", r)
	}
	_, refuses := newAPI(t, map[string]any{"GET /api/apps/web": web, "PUT /api/apps/web": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid: Self-Heal needs Auto-Sync: turn both on"})
	})})
	if r := run(t, refuses, nil, "", "app", "set", "web", "--self-heal"); r.code != 1 || !strings.Contains(r.stderr, "Self-Heal needs Auto-Sync") {
		t.Fatalf("refused: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "set", "web", "--prune", "-o", "json"); r.code != 0 || !strings.Contains(r.stdout, `"autoSync": true`) {
		t.Fatalf("json: %+v", r)
	}
	if r := run(t, nil, nil, "", "app", "set", "web", "--prune"); r.code != 1 {
		t.Fatalf("no server: %+v", r)
	}
	if r := run(t, srv, nil, "", "app", "set", "gone", "--prune"); r.code != 1 {
		t.Fatalf("unknown app: %+v", r)
	}
	// Q479: --auto-sync=false and --prune=false take their sub-option along, saying so
	on := domain.AppView{Application: domain.Application{Name: "on", AutoSync: true, SelfHeal: true, Prune: true, PruneVolumes: true}}
	f2, s2 := newAPI(t, map[string]any{"GET /api/apps/on": on, "PUT /api/apps/on": domain.AppView{Application: domain.Application{Name: "on"}}})
	if r := run(t, s2, nil, "", "app", "set", "on", "--auto-sync=false", "--prune=false"); r.code != 0 ||
		!strings.Contains(r.stdout, "(Self-Heal off with Auto-Sync; Prune volumes off with Prune)") {
		t.Fatalf("sub-options: %+v", r)
	}
	var off domain.Application
	json.Unmarshal([]byte(f2.bodies[len(f2.bodies)-1]), &off)
	if off.AutoSync || off.SelfHeal || off.Prune || off.PruneVolumes {
		t.Fatalf("sent %+v", off)
	}
	manual := domain.AppView{Application: domain.Application{Name: "m"}}
	_, m := newAPI(t, map[string]any{"GET /api/apps/m": manual})
	if r := run(t, m, nil, "", "app", "get", "m"); !strings.Contains(r.stdout, "manual (no Auto-Sync, Self-Heal or Prune)") {
		t.Fatalf("get, manual: %+v", r)
	}
}

// tlsAPI is an OmegaCD on a private CA (Q499): its certificate isn't in the system's store, and it serves that
// certificate, its own root, at /api/ca.pem; noCA: a server that serves none.
func tlsAPI(t *testing.T, noCA bool) (*httptest.Server, string) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/ca.pem" && !noCA:
			pem.Encode(w, &pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		case r.URL.Path == "/api/auth/me" && r.Header.Get("Authorization") == "Bearer ocd_good":
			json.NewEncoder(w).Encode(map[string]string{"username": "admin"})
		case r.URL.Path == "/api/apps":
			w.Write([]byte("[]"))
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, domain.CertFingerprint(srv.Certificate().Raw)
}

func TestLoginTrustsAPrivateCA(t *testing.T) {
	srv, fp := tlsAPI(t, false)
	env := func(tty string) map[string]string {
		return map[string]string{"XDG_CONFIG_HOME": t.TempDir(), "OMEGACD_SERVER": "", "OMEGACD_TOKEN": "", "STDIN_TTY": tty}
	}
	saved := func(e map[string]string) string {
		b, _ := os.ReadFile(filepath.Join(e["XDG_CONFIG_HOME"], "omegacd", "config.json"))
		return string(b)
	}
	hidden := func(c *CLI) { c.ReadHidden = func() ([]byte, error) { return []byte("ocd_good\n"), nil } }

	// on a terminal: the fingerprint shown, a yes trusts it, kept beside the server; the next command uses it
	e := env("1")
	r := runCLI(t, srv, e, "y\n", hidden, "login", srv.URL)
	if r.code != 0 || !strings.Contains(r.stderr, "from a private CA, SHA-256 fingerprint:\n\n  "+fp+"\n") ||
		!strings.Contains(r.stderr, "Trust it? [y/N] ") || !strings.Contains(saved(e), `"ca": "-----BEGIN CERTIFICATE-----`) {
		t.Fatalf("yes: %+v\n%s", r, saved(e))
	}
	if r := run(t, srv, map[string]string{"XDG_CONFIG_HOME": e["XDG_CONFIG_HOME"], "OMEGACD_SERVER": "", "OMEGACD_TOKEN": ""},
		"", "app", "list"); r.code != 0 {
		t.Fatalf("with the saved CA: %+v", r)
	}
	// a no: nothing trusted, nothing saved
	e = env("1")
	if r := runCLI(t, srv, e, "n\n", hidden, "login", srv.URL); r.code != 1 || !strings.Contains(r.stderr, "not trusted") || saved(e) != "" {
		t.Fatalf("no: %+v", r)
	}
	// no terminal: only with --ca-fingerprint, checked (any case)
	e = env("")
	if r := run(t, srv, e, "ocd_good\n", "login", srv.URL); r.code != 1 ||
		!strings.Contains(r.stderr, "--ca-fingerprint "+fp) || saved(e) != "" {
		t.Fatalf("no terminal: %+v", r)
	}
	if r := run(t, srv, e, "ocd_good\n", "login", "--ca-fingerprint", "AA:BB", srv.URL); r.code != 1 ||
		!strings.Contains(r.stderr, "has SHA-256 fingerprint "+fp+", not --ca-fingerprint's AA:BB") || saved(e) != "" {
		t.Fatalf("wrong fingerprint: %+v", r)
	}
	if r := run(t, srv, e, "ocd_good\n", "login", "--ca-fingerprint", strings.ToLower(fp), srv.URL); r.code != 0 ||
		!strings.Contains(saved(e), `"ca": "-----BEGIN CERTIFICATE-----`) {
		t.Fatalf("fingerprint given: %+v", r)
	}
	// a server that serves no CA: its certificate stays untrusted, said so
	bare, _ := tlsAPI(t, true)
	if r := run(t, bare, env(""), "ocd_good\n", "login", bare.URL); r.code != 1 ||
		!strings.Contains(r.stderr, "certificate signed by unknown authority") || !strings.Contains(r.stderr, "serves no private CA") {
		t.Fatalf("no CA: %+v", r)
	}
	// one that drops the connection asking for it: both errors said
	var cut *httptest.Server
	cut = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	}))
	t.Cleanup(cut.Close)
	if r := run(t, cut, env(""), "ocd_good\n", "login", cut.URL); r.code != 1 ||
		!strings.Contains(r.stderr, "certificate signed by unknown authority; and "+cut.URL+"/api/ca.pem: ") {
		t.Fatalf("cut: %+v", r)
	}
	// a saved CA that isn't one: every command says to log in again
	e = env("")
	os.MkdirAll(filepath.Join(e["XDG_CONFIG_HOME"], "omegacd"), 0o700)
	os.WriteFile(filepath.Join(e["XDG_CONFIG_HOME"], "omegacd", "config.json"),
		[]byte(`{"server":"`+srv.URL+`","token":"ocd_good","ca":"junk"}`), 0o600)
	if r := run(t, srv, e, "", "app", "list"); r.code != 1 || !strings.Contains(r.stderr, "the saved private CA holds no certificate: omegacd login again") {
		t.Fatalf("junk CA: %+v", r)
	}
	// a saved CA is its own server's only: another server isn't trusted by it, said at debug
	if r := run(t, bare, map[string]string{"XDG_CONFIG_HOME": e["XDG_CONFIG_HOME"], "OMEGACD_SERVER": bare.URL, "OMEGACD_TOKEN": "",
		"OMEGACD_LOG_LEVEL": "debug"}, "", "app", "list"); r.code != 1 ||
		!strings.Contains(r.stderr, "the saved private CA is another server's: not trusted here") ||
		!strings.Contains(r.stderr, "certificate signed by unknown authority") {
		t.Fatalf("another server: %+v", r)
	}
}

// /dev/null is a character device but no terminal: a script's `< /dev/null` gets no prompt, it is refused (as
// `omegacd login` without --ca-fingerprint is, Q499); found by https-modes' e2e
func TestIsTerminal(t *testing.T) {
	null, _ := os.Open(os.DevNull)
	defer null.Close()
	file, _ := os.CreateTemp(t.TempDir(), "x")
	defer file.Close()
	if isTerminal(null) || isTerminal(file) {
		t.Fatal("a terminal")
	}
}

// colors only on a terminal, and not with NO_COLOR
func TestPaint(t *testing.T) {
	env := ""
	c := &CLI{StdoutTTY: true, Getenv: func(string) string { return env }}
	if got := c.paint("1", "x"); got != "\x1b[1mx\x1b[0m" {
		t.Errorf("terminal: %q", got)
	}
	env = "1"
	if got := c.paint("1", "x"); got != "x" {
		t.Errorf("NO_COLOR: %q", got)
	}
}
