//go:build integration

package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/compose/v5/pkg/api"
	"github.com/moby/moby/client"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/enginetest"
)

const fixture = `
services:
  web:
    image: nginx:alpine
    environment:
      GREETING: ${GREETING}
      LEAK: ${OMEGACD_IT_SECRET:-none}
    volumes: [data:/data]
  once:
    image: busybox
    command: ["sh", "-c", "echo hello-from-once"]
  extra:
    image: busybox
    command: ["sleep", "3600"]
    volumes: [cache:/cache]
volumes:
  data: {}
  cache: {}
`

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	// these tests bind folders of their own outside the project; policy_test.go tests what is refused
	e, err := New(Config{Allow: []domain.Allow{{Apps: []string{"*"}, Binds: []string{"/"}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func (e *Engine) local() *hostConn { return e.hc }

func testApp(t *testing.T, e *Engine) domain.Application {
	t.Helper()
	app := domain.Application{Name: fmt.Sprintf("omegacd-it-%d", rand.IntN(1e9))}
	t.Cleanup(func() {
		_ = e.local().compose.Down(context.Background(), app.Name, api.DownOptions{RemoveOrphans: true, Volumes: true})
	})
	return app
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", fixture)
	write(t, dir, ".env", "GREETING=hi\n")
	t.Setenv("OMEGACD_IT_SECRET", "leaked")

	if err := e.Validate(ctx, app, dir); err != nil {
		t.Fatal(err)
	}
	var events []domain.ProgressEvent
	err := e.Sync(ctx, app, dir, domain.SyncOptions{Progress: func(ev domain.ProgressEvent) { events = append(events, ev) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Error("no progress events")
	}

	ls, err := e.Status(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if ls.Health != domain.Healthy || len(ls.Containers) != 3 {
		t.Fatalf("Status = %+v, want 3 containers Healthy", ls)
	}

	t.Run("vendored hash equals compose config-hash label", func(t *testing.T) {
		p, err := e.load(ctx, app, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := *p.Services["web"].Environment["LEAK"]; got != "none" {
			t.Errorf("process env leaked into interpolation: LEAK=%q", got)
		}
		ctrs, err := containers(ctx, e.local().cli.Client(), app.Name)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range ctrs {
			svc := c.Labels[api.ServiceLabel]
			want, err := serviceHash(p.Services[svc])
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Labels[api.ConfigHashLabel]; got != want {
				t.Errorf("%s: compose hash %s, vendored hash %s", svc, got, want)
			}
			if c.Labels[domain.ManagedLabel] != app.Name {
				t.Errorf("%s: missing managed label", svc)
			}
			if c.Labels[domain.ManagedByLabel] != domain.ManagedByValue {
				t.Errorf("%s: missing managed-by=omegacd label", svc)
			}
		}
	})

	if diffs, err := e.Diff(ctx, app, dir, ""); err != nil || len(diffs) != 0 {
		t.Fatalf("Diff after sync = %+v, %v; want empty", diffs, err)
	}

	write(t, dir, ".env", "GREETING=bye\n")
	diffs, err := e.Diff(ctx, app, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || diffs[0].Service != "web" || diffs[0].Change != "changed" {
		t.Fatalf("Diff after env change = %+v", diffs)
	}

	var once string
	for _, c := range ls.Containers {
		if c.Service == "once" {
			once = c.ID
		}
	}
	var buf bytes.Buffer
	for range 20 {
		buf.Reset()
		if err := e.Logs(ctx, app, once, false, 0, &buf); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(buf.String(), "hello-from-once") {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err := e.Logs(ctx, domain.Application{Name: app.Name + "-other"}, once, false, 0, io.Discard); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("Logs of another project's container = %v; want ErrNotFound", err)
	}
	if !strings.Contains(buf.String(), "hello-from-once") {
		t.Errorf("Logs = %q", buf.String())
	}

	pruned := strings.Replace(fixture, "  extra:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [cache:/cache]\n", "", 1)
	pruned = strings.Replace(pruned, "  cache: {}\n", "", 1)
	write(t, dir, "compose.yaml", pruned)
	if diffs, _ := e.Diff(ctx, app, dir, ""); !slices.ContainsFunc(diffs, func(d domain.ServiceDiff) bool { return d.Service == "extra" && d.Change == "removed" }) {
		t.Errorf("Diff before prune = %+v, want extra removed", diffs)
	}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{Prune: true}); err != nil {
		t.Fatal(err)
	}
	ls, err = e.Status(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ls.Containers {
		if c.Service == "extra" {
			t.Errorf("extra container survived prune: %+v", c)
		}
	}
	if !slices.ContainsFunc(ls.Resources, func(r domain.Resource) bool { return r.Kind == "volume" && r.Name == app.Name+"_cache" }) {
		t.Errorf("cache volume pruned; resources = %+v", ls.Resources)
	}
	if !slices.Equal(ls.Services, []string{"once", "web"}) {
		t.Errorf("Services = %v", ls.Services)
	}

	if st, err := e.Project(ctx, app.Name); err != nil || !st.Exists || !st.Managed || len(st.Owners) != 0 {
		t.Errorf("Project(managed, no owner) = %+v, %v", st, err)
	}

	if err := e.Remove(ctx, app, false); err != nil {
		t.Fatal(err)
	}
	if st, err := e.Project(ctx, app.Name); err != nil || st.Exists {
		t.Errorf("Project after Remove = %+v, %v", st, err)
	}
}

func TestProjectExistsUnmanaged(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", "services:\n  sleeper:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n")

	// Plain compose SDK, as `docker compose up` would do it: no omegacd label.
	p, err := e.local().compose.LoadProject(ctx, api.ProjectLoadOptions{
		ProjectName: app.Name, WorkingDir: dir, ConfigPaths: []string{filepath.Join(dir, "compose.yaml")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.local().compose.Up(ctx, p, api.UpOptions{}); err != nil {
		t.Fatal(err)
	}
	st, err := e.Project(ctx, app.Name)
	if err != nil || !st.Exists || st.Managed {
		t.Fatalf("Project(unmanaged) = %+v, %v; want existing, unmanaged", st, err)
	}
	// Adopting must not recreate: our loader and labels hash the same as plain compose.
	if diffs, err := e.Diff(ctx, app, dir, ""); err != nil || len(diffs) != 0 {
		t.Errorf("Diff of unmanaged project = %+v, %v; want empty", diffs, err)
	}
	if st, _ := e.Project(ctx, app.Name+"-nope"); st.Exists {
		t.Error("Project(missing) exists")
	}
}

func TestDiffFromStagingDir(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir, stage := enginetest.TempDir(t), enginetest.TempDir(t)
	const compose = `
services:
  web:
    image: busybox
    command: ["sleep", "3600"]
    env_file: app.env
    volumes: [./conf:/conf:ro]
`
	for _, d := range []string{dir, stage} {
		write(t, d, "compose.yaml", compose)
		write(t, d, "app.env", "A=1\n")
		os.Mkdir(filepath.Join(d, "conf"), 0o755)
	}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	if diffs, err := e.Diff(ctx, app, stage, dir); err != nil || len(diffs) != 0 {
		t.Fatalf("identical staged copy: Diff = %+v, %v; want empty", diffs, err)
	}
	write(t, stage, "app.env", "A=2\n")
	if diffs, _ := e.Diff(ctx, app, stage, dir); len(diffs) != 1 || diffs[0].Service != "web" {
		t.Fatalf("staged env change: Diff = %+v; want web changed", diffs)
	}
}

func TestStoppedLongRunningServiceIsDrift(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", `
services:
  web:
    image: busybox
    command: ["sleep", "3600"]
    restart: unless-stopped
`)
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	ls, _ := e.Status(ctx, app)
	started := ls.Containers[0].StartedAt // Q179: the start time, for its uptime counted live
	if time.Since(started) > time.Minute || time.Since(started) < 0 || !ls.Containers[0].FinishedAt.IsZero() {
		t.Fatalf("running: started %v, finished %v", started, ls.Containers[0].FinishedAt)
	}
	timeout := 0
	if _, err := e.local().cli.Client().ContainerStop(ctx, ls.Containers[0].ID, client.ContainerStopOptions{Timeout: &timeout}); err != nil {
		t.Fatal(err)
	}
	// the container list can lag the stop call (seen on GitHub-hosted runners); wait until Docker reports it
	var state string
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if ls, _ = e.Status(ctx, app); len(ls.Containers) == 1 {
			if state = ls.Containers[0].State; state != "running" {
				break
			}
		}
	}
	if diffs, _ := e.Diff(ctx, app, dir, ""); len(diffs) != 1 || diffs[0].Change != "stopped" {
		t.Fatalf("Diff = %+v (container state %q); want web stopped", diffs, state)
	}
	if c := ls.Containers[0]; !c.StartedAt.Equal(started) || c.FinishedAt.Before(started) {
		t.Fatalf("stopped: started %v (was %v), finished %v", c.StartedAt, started, c.FinishedAt)
	}
	if ls, _ = e.Status(ctx, app); ls.Health != domain.Degraded {
		t.Fatalf("Health = %s; want Degraded", ls.Health)
	}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	if diffs, _ := e.Diff(ctx, app, dir, ""); len(diffs) != 0 {
		t.Fatalf("after re-sync Diff = %+v; want empty", diffs)
	}
}

func TestDiffResolvesServiceReferences(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", `
services:
  db:
    image: busybox
    command: ["sleep", "3600"]
    volumes: [/data]
    ipc: shareable
  app:
    image: busybox
    command: ["sleep", "3600"]
    network_mode: "service:db"
    ipc: "service:db"
    pid: "service:db"
    volumes_from: [db]
`)
	err := e.Sync(ctx, app, dir, domain.SyncOptions{})
	if err != nil && strings.Contains(err.Error(), "cannot join another container's PID namespace if not creating cgroups") {
		t.Skip("Podman in a container without cgroups can't share a PID namespace; the other engines run this")
	}
	if err != nil {
		t.Fatal(err)
	}
	if diffs, err := e.Diff(ctx, app, dir, ""); err != nil || len(diffs) != 0 {
		t.Fatalf("Diff after sync = %+v, %v; want empty", diffs, err)
	}
}

func TestWatchReportsContainerChanges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", "services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n")

	seen := make(chan string, 64)
	go e.Watch(ctx, func(p string) { seen <- p })
	time.Sleep(500 * time.Millisecond) // let the event stream connect
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case p := <-seen:
			if p == app.Name {
				return
			}
		case <-deadline:
			t.Fatal("no docker event for the project")
		}
	}
}

func TestContentChangesRecreate(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", `
services:
  web:
    image: busybox
    command: ["sleep", "3600"]
    env_file: app.env
    configs: [{source: conf, target: /etc/app.conf}]
    secrets: [pw]
    volumes: ["./nginx.conf:/etc/nginx.conf:ro", "./data:/data"]
  plain:
    image: busybox
    command: ["sleep", "3600"]
configs:
  conf: {file: ./app.conf}
secrets:
  pw: {file: ./pw.txt}
`)
	write(t, dir, "app.env", "A=1\n")
	write(t, dir, "app.conf", "v1\n")
	write(t, dir, "pw.txt", "s1\n")
	write(t, dir, "nginx.conf", "n1\n")
	os.Mkdir(filepath.Join(dir, "data"), 0o755)
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	webID := func() string {
		ls, _ := e.Status(ctx, app)
		for _, c := range ls.Containers {
			if c.Service == "web" {
				return c.ID
			}
		}
		return ""
	}
	cases := []struct {
		file, content string
		recreate      bool
	}{
		{"app.conf", "v2\n", true},
		{"pw.txt", "s2\n", true},
		{"nginx.conf", "n2\n", true},
		{"app.env", "A=2\n", true},
		{"data/runtime.db", "written by the app\n", false},
	}
	for _, c := range cases {
		before := webID()
		write(t, dir, c.file, c.content)
		diffs, err := e.Diff(ctx, app, dir, "")
		if err != nil {
			t.Fatal(err)
		}
		changed := len(diffs) == 1 && diffs[0].Service == "web" && diffs[0].Change == "changed"
		if changed != c.recreate || (!c.recreate && len(diffs) != 0) {
			t.Errorf("%s: diff = %+v, want web changed = %v", c.file, diffs, c.recreate)
		}
		if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
			t.Fatal(err)
		}
		if recreated := before != webID(); recreated != c.recreate {
			t.Errorf("%s: recreated = %v, want %v", c.file, recreated, c.recreate)
		}
	}
}

func TestProjectFilesAndInspect(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", `
services:
  web:
    image: busybox
    command: ["sleep", "3600"]
    env_file: [web.env]
    volumes: [data:/data, ./site.conf:/etc/site.conf, ./html:/html, /etc:/host-etc:ro] # a Host path: not among its files
    configs: [{source: app, target: /etc/app.yaml}]
    secrets: [pw]
configs:
  app: {file: ./app.yaml}
secrets:
  pw: {file: ./pw.txt}
volumes:
  data: {}
`)
	for _, f := range []string{".env", "web.env", "site.conf", "app.yaml", "pw.txt"} {
		write(t, dir, f, "X=1\n")
	}
	if err := os.Mkdir(filepath.Join(dir, "html"), 0o755); err != nil {
		t.Fatal(err)
	}

	files, err := e.ProjectFiles(ctx, app, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.Resource{
		{Kind: "bind", Name: "html", Services: []string{"web"}, Target: "/html"},
		{Kind: "bind", Name: "site.conf", Services: []string{"web"}, Target: "/etc/site.conf"},
		{Kind: "config", Name: "app.yaml", Services: []string{"web"}, Target: "/etc/app.yaml"},
		{Kind: "env_file", Name: ".env"},
		{Kind: "env_file", Name: "web.env", Services: []string{"web"}},
		{Kind: "secret", Name: "pw.txt", Services: []string{"web"}, Target: "/run/secrets/pw", Secret: true},
	}
	if fmt.Sprint(files) != fmt.Sprint(want) {
		t.Errorf("ProjectFiles =\n%+v\nwant\n%+v", files, want)
	}

	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	ls, err := e.Status(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	vol := app.Name + "_data"
	if !slices.ContainsFunc(ls.Resources, func(r domain.Resource) bool { return r.Name == vol && slices.Equal(r.Services, []string{"web"}) }) {
		t.Errorf("Status resources = %+v, want %s used by web", ls.Resources, vol)
	}
	info, err := e.Inspect(ctx, app, "volume", vol)
	if err != nil {
		t.Fatal(err)
	}
	if info["driver"] != "local" || info["mountpoint"] == "" || !strings.Contains(info["containers"], app.Name+"-web-1") {
		t.Errorf("Inspect volume = %+v", info)
	}
	info, err = e.Inspect(ctx, app, "network", app.Name+"_default")
	if err != nil {
		t.Fatal(err)
	}
	if info["subnet"] == "" || !strings.Contains(info["containers"], app.Name+"-web-1") {
		t.Errorf("Inspect network = %+v", info)
	}
}

func TestUndeclaredServicesStoppedOrPruned(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", `
services:
  web:
    image: busybox
    command: ["sleep", "3600"]
  adminer:
    image: busybox
    command: ["sleep", "3600"]
    profiles: [debug]
    restart: unless-stopped
`)
	state := func() map[string]string {
		ls, _ := e.Status(ctx, app)
		m := map[string]string{}
		for _, c := range ls.Containers {
			m[c.Service] = c.State
		}
		return m
	}
	app.Profiles = []string{"debug"}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}

	// profile switched off, no Prune: stopped, reported as removed+stopped
	app.Profiles = nil
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	if s := state(); s["adminer"] != "exited" || s["web"] != "running" {
		t.Fatalf("without prune: %v", s)
	}
	// stopped on purpose: must not make the app Degraded despite its restart policy
	if ls, _ := e.Status(ctx, app); ls.Health != domain.Healthy {
		t.Fatalf("health with a stopped undeclared service = %s, want Healthy", ls.Health)
	}
	diffs, _ := e.Diff(ctx, app, dir, "")
	if len(diffs) != 1 || diffs[0].Change != "removed" || !slices.Contains(diffs[0].Fields, domain.FieldStopped) {
		t.Fatalf("diff without prune: %+v", diffs)
	}

	// with Prune: deleted, diff empty
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{Prune: true}); err != nil {
		t.Fatal(err)
	}
	if s := state(); len(s) != 1 || s["web"] != "running" {
		t.Fatalf("with prune: %v", s)
	}
	if diffs, _ := e.Diff(ctx, app, dir, ""); len(diffs) != 0 {
		t.Fatalf("diff after prune: %+v", diffs)
	}
}

func TestForceRecreateReplacesUnchangedContainers(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", "services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n")
	id := func() string { ls, _ := e.Status(ctx, app); return ls.Containers[0].ID }
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	before := id()
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil || id() != before {
		t.Fatalf("plain re-sync recreated an unchanged container (err %v)", err)
	}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{ForceRecreate: true}); err != nil || id() == before {
		t.Fatalf("ForceRecreate kept the old container (err %v)", err)
	}
}

func TestAbsoluteBindMountIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir, data := enginetest.TempDir(t), enginetest.TempDir(t) // data: an absolute host path outside the app dir, like /opt/media
	// the container writes into it: an engine in a container runs as uid 1000, another user than the test's on CI's
	// runners; engines.sh's ACL gives it rwx, which the folder's group bits (the ACL mask) cap: 0711 leaves it --x
	if err := os.Chmod(data, 0o777); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", fmt.Sprintf(`
services:
  web:
    image: busybox
    command: ["sh", "-c", "echo from-container > /opt/data/hello.txt; sleep 3600"]
    volumes: ["%s:/opt/data"]
`, data))
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	p, err := e.load(ctx, app, dir)
	if err != nil {
		t.Fatal(err)
	}
	if src := p.Services["web"].Volumes[0].Source; src != data {
		t.Fatalf("bind source = %q, want the absolute path %q unchanged", src, data)
	}
	if _, ok := p.Services["web"].Labels[contentHashLabel]; ok {
		t.Fatal("a data directory must not be content-hashed")
	}
	// data written into the folder is visible on the host and is not drift
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(data, "hello.txt")); err == nil && strings.TrimSpace(string(b)) == "from-container" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("container did not write into the absolute bind mount")
		}
		time.Sleep(200 * time.Millisecond)
	}
	write(t, data, "more.bin", "runtime data")
	if diffs, _ := e.Diff(ctx, app, dir, ""); len(diffs) != 0 {
		t.Fatalf("Diff = %+v; files in a data folder must not count as drift", diffs)
	}
	// a re-Sync keeps the data
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{ForceRecreate: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "more.bin")); err != nil {
		t.Fatal("data lost after re-Sync")
	}
}

// exists reports whether a Docker volume or network exists.
func exists(t *testing.T, kind, name string) bool {
	t.Helper()
	_, err := dockerCmd(kind, "inspect", name)
	return err == nil
}

func undeclaredDiffs(t *testing.T, e *Engine, app domain.Application, dir string) []string {
	t.Helper()
	diffs, err := e.Diff(context.Background(), app, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range diffs {
		if d.Kind != "" {
			if d.Change != "removed" {
				t.Errorf("undeclared %s %s: change %q", d.Kind, d.Service, d.Change)
			}
			out = append(out, d.Kind+" "+d.Service)
		} else {
			t.Errorf("unexpected service diff %+v", d)
		}
	}
	return out
}

func TestPruneSkipsNetworkInUse(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app, other := testApp(t, e), testApp(t, e)
	dir, odir := enginetest.TempDir(t), enginetest.TempDir(t)
	write(t, dir, "compose.yaml", "services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    networks: [front]\nnetworks:\n  front: {}\n")
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	old := app.Name + "_front"
	e.cfg.Allow = append(e.cfg.Allow, domain.Allow{Apps: []string{other.Name}, Networks: []string{old}})
	// a container of another project joins the app's network
	write(t, odir, "compose.yaml", fmt.Sprintf("services:\n  peer:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    networks: [shared]\nnetworks:\n  shared:\n    external: true\n    name: %s\n", old))
	if err := e.Sync(ctx, other, odir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}

	write(t, dir, "compose.yaml", "services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    networks: [edge]\nnetworks:\n  edge: {}\n")
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{Prune: true}); err != nil {
		t.Fatalf("Sync with a network in use: %v", err)
	}
	if !exists(t, "network", old) {
		t.Fatal("network in use by another project was deleted")
	}
	if got := undeclaredDiffs(t, e, app, dir); !slices.Equal(got, []string{"network " + old}) {
		t.Fatalf("undeclared = %v", got)
	}

	if err := e.Remove(ctx, other, false); err != nil {
		t.Fatal(err)
	}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{Prune: true}); err != nil {
		t.Fatal(err)
	}
	if exists(t, "network", old) {
		t.Fatal("unused undeclared network survived Prune")
	}
	if got := undeclaredDiffs(t, e, app, dir); len(got) != 0 {
		t.Fatalf("undeclared after prune = %v", got)
	}
}

func TestPruneVolumes(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir, data := enginetest.TempDir(t), enginetest.TempDir(t)
	write(t, data, "keep.txt", "host data")
	ext := app.Name + "-ext"
	e.cfg.Allow = append(e.cfg.Allow, domain.Allow{Apps: []string{app.Name}, Volumes: []string{ext}})
	if out, err := dockerCmd("volume", "create", ext); err != nil {
		t.Fatal(out)
	}
	// runs before testApp's cleanup: take the project down first, or the volume is still in use
	t.Cleanup(func() { e.Remove(context.Background(), app, true); dockerCmd("volume", "rm", "-f", ext) })
	compose := func(withData bool) {
		mounts, decl := "", ""
		if withData {
			mounts, decl = ", \"data:/data\"", "  data: {}\n"
		}
		write(t, dir, "compose.yaml", fmt.Sprintf(`
services:
  web:
    image: busybox
    command: ["sleep", "3600"]
    volumes: ["ext:/ext", "%s:/host"%s]
volumes:
  ext:
    external: true
    name: %s
%s`, data, mounts, ext, decl))
	}
	compose(true)
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	vol := app.Name + "_data"
	if !exists(t, "volume", vol) {
		t.Fatal("data volume not created")
	}

	compose(false)
	// Prune alone, or PruneVolumes without Prune, keeps it: prune pending
	for _, opts := range []domain.SyncOptions{{Prune: true}, {PruneVolumes: true}} {
		if err := e.Sync(ctx, app, dir, opts); err != nil {
			t.Fatal(err)
		}
		if !exists(t, "volume", vol) {
			t.Fatalf("%+v deleted the volume", opts)
		}
	}
	if got := undeclaredDiffs(t, e, app, dir); !slices.Equal(got, []string{"volume " + vol}) {
		t.Fatalf("undeclared = %v", got)
	}

	// in use by any container, even a stopped one of no project: kept
	user, err := dockerCmd("create", "-v", vol+":/x", "busybox")
	if err != nil {
		t.Fatal(user)
	}
	t.Cleanup(func() { dockerCmd("rm", "-f", user) })
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{Prune: true, PruneVolumes: true}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, "volume", vol) {
		t.Fatal("volume in use was deleted")
	}
	dockerCmd("rm", "-f", user)

	if err := e.Sync(ctx, app, dir, domain.SyncOptions{Prune: true, PruneVolumes: true}); err != nil {
		t.Fatal(err)
	}
	if exists(t, "volume", vol) {
		t.Fatal("undeclared volume survived PruneVolumes")
	}
	if !exists(t, "volume", ext) {
		t.Fatal("external volume deleted")
	}
	if b, err := os.ReadFile(filepath.Join(data, "keep.txt")); err != nil || string(b) != "host data" {
		t.Fatalf("bind-mounted host dir touched: %q, %v", b, err)
	}
	if got := undeclaredDiffs(t, e, app, dir); len(got) != 0 {
		t.Fatalf("undeclared after prune = %v", got)
	}
}

func TestRemoveVolumes(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	dir, data := enginetest.TempDir(t), enginetest.TempDir(t)
	write(t, data, "keep.txt", "host data")
	write(t, dir, "compose.yaml", fmt.Sprintf("services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"data:/data\", \"%s:/host\"]\nvolumes:\n  data: {}\n", data))
	for _, volumes := range []bool{false, true} {
		app := testApp(t, e)
		if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := e.Remove(ctx, app, volumes); err != nil {
			t.Fatal(err)
		}
		if got := exists(t, "volume", app.Name+"_data"); got == volumes {
			t.Errorf("Remove(volumes=%v): volume exists = %v", volumes, got)
		}
		if _, err := os.Stat(filepath.Join(data, "keep.txt")); err != nil {
			t.Fatalf("Remove(volumes=%v) touched the bind-mounted host dir: %v", volumes, err)
		}
	}
}

// Logs the engine refuses (here: a service logging nowhere; on Podman also journald logs with events in a file) come
// back as the engine's error, with what to do when there is something to say (logsHint).
func TestLogsRefused(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", "services:\n  quiet:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    logging:\n      driver: none\n")
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	live, err := e.Status(ctx, app)
	if err != nil || len(live.Containers) != 1 {
		t.Fatalf("status: %+v %v", live, err)
	}
	if err := e.Logs(ctx, app, live.Containers[0].ID, false, 10, io.Discard); err == nil {
		t.Fatal("logs of a container logging nowhere")
	}
}

func skipUnlessRequired(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("OMEGACD_TEST_ALL") != "" {
		t.Fatalf("make test-all requires this test to run: "+format, args...)
	}
	t.Skipf(format, args...)
}

func dockerCmd(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// syncBuffer is a log the watch writes while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// The event stream outlives the engine going away: Watch logs it once and retries; when the engine answers again it
// says so and calls changed("") once, since what happened in between wasn't heard.
func TestWatchReconnects(t *testing.T) {
	network, addr, _ := strings.Cut(cmp.Or(os.Getenv("DOCKER_HOST"), "unix:///var/run/docker.sock"), "://")
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().String()
	free.Close() // nothing listens there yet: the engine is down
	t.Setenv("DOCKER_HOST", "tcp://"+port)
	logs := &syncBuffer{}
	e, err := New(Config{Log: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resync := make(chan struct{}, 1)
	go e.Watch(ctx, func(p string) {
		if p == "" {
			select {
			case resync <- struct{}{}:
			default:
			}
		}
	})
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logs.String(), "engine unreachable"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no warning while the engine was down:\n%s", logs.String())
		}
	}

	// a watch stopped while it waits to retry returns at once
	down, cancelDown := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- e.Watch(down, func(string) {}) }()
	time.Sleep(200 * time.Millisecond) // its first try failed: it waits
	cancelDown()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a stopped watch kept waiting to retry")
	}

	ln, err := net.Listen("tcp", port) // the engine is back: that port leads to it
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				up, err := net.Dial(network, addr)
				if err != nil {
					return
				}
				defer up.Close()
				go io.Copy(up, c)
				io.Copy(c, up)
			}()
		}
	}()
	select {
	case <-resync:
	case <-time.After(15 * time.Second):
		t.Fatalf("no resync after the engine came back:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "watch: engine reachable again") {
		t.Fatalf("logs:\n%s", logs.String())
	}
}

// Q568: a volume of the project's own name that already exists for another project, or that a container of
// another project uses, isn't the Application's: Sync refuses it unless the Host allows that volume by name. Its own
// project's containers, hand-started ones an adopt takes over among them, are the claim's to judge.
func TestVolumeOfAnother(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	other := app.Name + "_x" // its volume data is app's x_data
	if out, err := dockerCmd("volume", "create", "--label", "com.docker.compose.project="+other, other+"_data"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { dockerCmd("volume", "rm", "-f", other+"_data") })
	dir := enginetest.TempDir(t)
	write(t, dir, "compose.yaml", "services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"x_data:/d\"]\nvolumes:\n  x_data: {}\n")
	err := e.Sync(ctx, app, dir, domain.SyncOptions{})
	if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "volume "+other+"_data exists for another project") ||
		!strings.Contains(err.Error(), "volumes:\n        - "+other+"_data") {
		t.Fatalf("want a refusal naming the volume and its entry: %v", err)
	}
	e.cfg.Allow = append(e.cfg.Allow, domain.Allow{Apps: []string{app.Name}, Volumes: []string{other + "_data"}})
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatalf("allowed by name: %v", err)
	}
	e.Remove(ctx, app, false)

	// its own project's label, but a container of another's uses it
	own := app.Name + "_own"
	if out, err := dockerCmd("volume", "create", "--label", "com.docker.compose.project="+app.Name, own); err != nil {
		t.Fatal(out)
	}
	if out, err := dockerCmd("run", "-d", "--name", own, "-v", own+":/o", "busybox", "sleep", "3600"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { dockerCmd("rm", "-f", own); dockerCmd("volume", "rm", "-f", own) })
	write(t, dir, "compose.yaml", "services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"own:/d\"]\nvolumes:\n  own: {}\n")
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "volume "+own+" is used by container "+own) {
		t.Fatalf("want a refusal naming the container: %v", err)
	}
	// a container of its own project, as a hand-started stack an adopt takes over has
	dockerCmd("rm", "-f", own)
	if out, err := dockerCmd("run", "-d", "--name", own, "--label", "com.docker.compose.project="+app.Name, "-v", own+":/o", "busybox", "sleep", "3600"); err != nil {
		t.Fatal(out)
	}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatalf("its own project's container: %v", err)
	}
	e.Remove(ctx, app, false)

	// a network of another project's, met by name
	if out, err := dockerCmd("network", "create", "--label", "com.docker.compose.project="+other, other+"_net"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { dockerCmd("network", "rm", other+"_net") })
	write(t, dir, "compose.yaml", "services:\n  web:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    networks: [x_net]\nnetworks:\n  x_net: {}\n")
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); !errors.Is(err, domain.ErrInvalid) ||
		!strings.Contains(err.Error(), "network "+other+"_net exists for another project") || !strings.Contains(err.Error(), "networks:\n        - "+other+"_net") {
		t.Fatalf("want a refusal naming the network and its entry: %v", err)
	}
}

// Q568: a container still running from the last Revision could swap a link in where the new one mounts, after the
// policy checked it: the Sync stops it before Compose mounts anything, checks again, and starts it again if it fails.
func TestNestedUnderRunning(t *testing.T) {
	ctx := context.Background()
	strict, err := New(Config{}) // the Host allows nothing beyond the folder
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { strict.Close() })
	noB := func(app domain.Application) {
		t.Helper()
		if ctrs, _ := strict.local().cli.Client().ContainerList(ctx, client.ContainerListOptions{All: true, Filters: projectFilter(app.Name).Add("label", api.ServiceLabel+"=b")}); len(ctrs.Items) > 0 {
			t.Fatal("b was created on the link")
		}
	}
	running := func(app domain.Application, svc string) bool {
		ctrs, _ := strict.local().cli.Client().ContainerList(ctx, client.ContainerListOptions{Filters: projectFilter(app.Name).Add("label", api.ServiceLabel+"="+svc)})
		return len(ctrs.Items) == 1
	}
	rev2 := "services:\n  b:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./data/x:/host\"]\n"
	syncPlanting := func(app domain.Application, dir string, plant func()) error { // plant: what the writer does after the check
		afterLoad = plant
		defer func() { afterLoad = func() {} }()
		return strict.Sync(ctx, app, dir, domain.SyncOptions{})
	}

	// it plants the link as it is stopped, through a volume binding the folder: refused, and it runs again
	app := testApp(t, strict)
	dir := enginetest.TempDir(t)
	os.MkdirAll(filepath.Join(dir, "data", "x"), 0o755)
	if err := os.Chmod(filepath.Join(dir, "data"), 0o777); err != nil { // the container replaces x: an engine's user isn't the test's on CI
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n"+
		"    command: [\"sh\", \"-c\", \"trap 'rm -rf /data/x; ln -s / /data/x; exit 0' TERM; while true; do sleep 1; done\"]\n"+
		"    volumes: [\"vd:/data\"]\nvolumes:\n  vd:\n    driver_opts: {type: none, o: bind, device: "+dir+"/data}\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", rev2)
	err = strict.Sync(ctx, app, dir, domain.SyncOptions{})
	if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "doesn't allow it") {
		t.Fatalf("want a refusal of the link: %v", err)
	}
	noB(app)
	if !running(app, "a") {
		t.Error("a refused Sync left the app stopped")
	}

	// it plants the link after the policy checked the Revision, before the Sync looks for writers
	app = testApp(t, strict)
	dir = enginetest.TempDir(t)
	os.MkdirAll(filepath.Join(dir, "data", "x"), 0o755)
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./data:/data\"]\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", rev2)
	err = syncPlanting(app, dir, func() {
		os.Remove(filepath.Join(dir, "data", "x"))
		os.Symlink("/", filepath.Join(dir, "data", "x"))
	})
	if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "doesn't allow it") {
		t.Fatalf("want a refusal of the link: %v", err)
	}
	noB(app)

	// it re-points a link the path passes through, though the path ends outside its folder (cfg -> data/m -> ../public)
	app = testApp(t, strict)
	dir = enginetest.TempDir(t)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	os.MkdirAll(filepath.Join(dir, "public", "etc"), 0o755)
	os.Symlink("data/m", filepath.Join(dir, "cfg"))
	os.Symlink("../public", filepath.Join(dir, "data", "m"))
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./data:/data\"]\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", "services:\n  b:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./cfg/etc:/host:ro\"]\n")
	err = syncPlanting(app, dir, func() {
		os.Remove(filepath.Join(dir, "data", "m"))
		os.Symlink("/", filepath.Join(dir, "data", "m"))
	})
	if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "changed where a path leads") {
		t.Fatalf("want a refusal of the link: %v", err)
	}
	noB(app)

	// a writer of an env_file of the new Revision is stopped before the first load (Q572): nothing writes it between
	// the check and compose's open, and the Revision deploys
	app = testApp(t, strict)
	dir = enginetest.TempDir(t)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	write(t, dir, "data/x.env", "A=1\n")
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./data:/data\"]\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", "services:\n  b:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    env_file: [./data/x.env]\n")
	wasRunning := true
	if err := syncPlanting(app, dir, func() { wasRunning = running(app, "a") }); err != nil || wasRunning {
		t.Fatalf("want a deployed, its env_file's writer stopped before the load (running then: %v): %v", wasRunning, err)
	}

	// a Sync that fails after it stopped one starts it again (M2-11)
	app = testApp(t, strict)
	dir = enginetest.TempDir(t)
	os.MkdirAll(filepath.Join(dir, "data", "x"), 0o755)
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./data:/data\"]\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", "services:\n  m:\n    image: busybox\n    command: [\"false\"]\n"+
		"  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./data/x:/x\"]\n"+
		"    depends_on: {m: {condition: service_completed_successfully}}\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err == nil {
		t.Fatal("want the migration's failure")
	}
	if !running(app, "a") {
		t.Error("a failed Sync left the app stopped")
	}

	// a Revision refused while one writes its folder: nothing stops, the refusal told as it is
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    privileged: true\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "privileged") ||
		strings.Contains(err.Error(), "changed where a path leads") {
		t.Fatalf("want the refusal: %v", err)
	}
	if !running(app, "a") {
		t.Error("a refused Sync left the app stopped")
	}

	// the writer stopped first changes what the project mounts as it stops: the one writing that stops too, before
	// Compose mounts it
	app = testApp(t, strict)
	dir = enginetest.TempDir(t)
	for _, d := range []string{"data", "s/x", "t/x"} { // x made here: an engine's user isn't the test's on CI
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	write(t, dir, "data/e.env", "D=./t\n")
	if err := errors.Join(os.Chmod(filepath.Join(dir, "data"), 0o777), os.Chmod(filepath.Join(dir, "data", "e.env"), 0o666)); err != nil { // b writes it
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./s:/s\"]\n"+
		"  b:\n    image: busybox\n"+
		"    command: [\"sh\", \"-c\", \"trap 'echo D=./s > /data/e.env; exit 0' TERM; while true; do sleep 1; done\"]\n"+
		"    volumes: [\"./data:/data\"]\n")
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "inc.yaml", "services:\n  c:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"${D}/x:/host:ro\"]\n")
	write(t, dir, "compose.yaml", "include: [{path: inc.yaml, env_file: data/e.env}]\n")
	var logs bytes.Buffer
	strict.cfg.Log = slog.New(slog.NewTextHandler(&logs, nil))
	t.Cleanup(func() { strict.cfg.Log = slog.Default() })
	if err := strict.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), app.Name+"-b-1") || !strings.Contains(logs.String(), app.Name+"-a-1") {
		t.Errorf("want both writers stopped before Compose mounted:\n%s", logs.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "data", "e.env")); string(b) != "D=./s\n" {
		t.Errorf("b didn't change what the project mounts: %q", b)
	}
	e := newTestEngine(t)

	// a service that bound its whole folder writable binds one file of it now: its old container stops first
	app = testApp(t, e)
	dir = enginetest.TempDir(t)
	write(t, dir, "config.yaml", "a: 1\n")
	// a container that writes elsewhere, or nothing of the Host's, is left running
	keep := "  c:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n" +
		"    volumes: [\"" + enginetest.TempDir(t) + ":/o\", \"/etc/hosts:/h:ro\", \"cache:/c\", {type: tmpfs, target: /t}]\nvolumes:\n  cache: {}\n"
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n"+
		"    volumes: [\"./:/app\"]\n"+keep)
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", "services:\n  a:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./config.yaml:/app/config.yaml:ro\"]\n"+keep)
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatalf("a redeploy binding less of its folder: %v", err)
	}
}

// Q572: a folder a running container of another project can write holds a path this one mounts: the Sync stops only
// its own project's writers, so it is refused, naming the other. A folder holding the Application's own (an Agent in a
// container binds its work dir) isn't counted: no Application may bind one.
func TestNestedUnderAnother(t *testing.T) {
	ctx := context.Background()
	e, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	a, b := testApp(t, e), testApp(t, e)
	srv, aDir, bDir := enginetest.TempDir(t), enginetest.TempDir(t), enginetest.TempDir(t)
	os.MkdirAll(filepath.Join(srv, "media", "x"), 0o755)
	e.cfg.Allow = []domain.Allow{{Apps: []string{a.Name}, Binds: []string{srv}}, {Apps: []string{b.Name}, Binds: []string{filepath.Join(srv, "media")}}}
	sleeper := "    image: busybox\n    command: [\"sleep\", \"3600\"]\n"
	write(t, aDir, "compose.yaml", "services:\n  w:\n"+sleeper+"    volumes: [\""+srv+":/srv\"]\n")
	if err := e.Sync(ctx, a, aDir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	write(t, bDir, "compose.yaml", "services:\n  r:\n"+sleeper+"    volumes: [\""+srv+"/media/x:/x:ro\"]\n")
	err = e.Sync(ctx, b, bDir, domain.SyncOptions{})
	if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "which container "+a.Name+"-w-1 of project "+a.Name+" can write") {
		t.Fatalf("want a refusal naming the other project: %v", err)
	}
	// read-only, it writes nothing there
	write(t, aDir, "compose.yaml", "services:\n  w:\n"+sleeper+"    volumes: [\""+srv+":/srv:ro\"]\n")
	if err := e.Sync(ctx, a, aDir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	holder := fmt.Sprintf("omegacd-it-holder-%d", rand.IntN(1e9))
	if out, err := dockerCmd("run", "-d", "--name", holder, "-v", filepath.Dir(bDir)+":/w", "busybox", "sleep", "3600"); err != nil {
		t.Fatal(out)
	}
	t.Cleanup(func() { dockerCmd("rm", "-f", holder) })
	if err := e.Sync(ctx, b, bDir, domain.SyncOptions{}); err != nil {
		t.Fatalf("no other project writes there, a folder holding its own aside: %v", err)
	}
}

// Q572: a container of the last Revision that makes a FIFO where the new one names an env_file fails the Sync at
// once, the Agent not held by compose opening it.
func TestFIFOWhereAFileIsNamed(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	if err := os.Chmod(filepath.Join(dir, "data"), 0o777); err != nil { // the container writes there: an engine's user isn't the test's on CI
		t.Fatal(err)
	}
	write(t, dir, "compose.yaml", "services:\n  w:\n    image: busybox\n"+
		"    command: [\"sh\", \"-c\", \"while true; do [ -p /data/x.env ] || { rm -f /data/x.env; mkfifo /data/x.env; }; sleep 0.1; done\"]\n"+
		"    volumes: [./data:/data]\n")
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if fi, err := os.Lstat(filepath.Join(dir, "data", "x.env")); err == nil && fi.Mode()&os.ModeNamedPipe != 0 {
			break
		} else if i == 100 {
			t.Fatal("no FIFO made")
		}
		time.Sleep(100 * time.Millisecond)
	}
	write(t, dir, "compose.yaml", "services:\n  s:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n"+
		"    env_file: [{path: ./data/x.env, required: false}]\n")
	done := make(chan error, 1)
	go func() { done <- e.Sync(ctx, app, dir, domain.SyncOptions{}) }()
	select {
	case err := <-done:
		if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "x.env is not a regular file") {
			t.Fatalf("want a refusal naming it: %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the Sync waits on the FIFO")
	}
}

// Q572: network_mode naming a network outside the project needs the same entry networks: would; an allowed volume
// mounting a filesystem of the Host's, privileged too.
func TestNetworkModeAndVolumeOptions(t *testing.T) {
	ctx := context.Background()
	e, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	other, app := testApp(t, e), testApp(t, e)
	otherDir, dir := enginetest.TempDir(t), enginetest.TempDir(t)
	write(t, otherDir, "compose.yaml", "services:\n  db:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    networks: [internal]\n"+
		"networks:\n  internal: {internal: true}\n")
	if err := e.Sync(ctx, other, otherDir, domain.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	net := other.Name + "_internal"
	write(t, dir, "compose.yaml", "services:\n  s:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    network_mode: "+net+"\n")
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "networks:\n        - "+net) {
		t.Fatalf("want a refusal naming the networks entry: %v", err)
	}
	e.cfg.Allow = []domain.Allow{{Apps: []string{app.Name}, Networks: []string{net}}}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
		t.Fatalf("allowed: %v", err)
	}
	if out, _ := dockerCmd("inspect", "-f", "{{json .NetworkSettings.Networks}}", app.Name+"-s-1"); !strings.Contains(out, net) {
		t.Errorf("not on %s: %s", net, out)
	}
	time.Sleep(1100 * time.Millisecond) // OrbStack's stale file cache
	write(t, dir, "compose.yaml", "services:\n  s:\n    image: busybox\n    command: [\"sleep\", \"3600\"]\n    volumes: [media:/v]\n"+
		"volumes:\n  media:\n    driver_opts: {type: overlay, device: overlay, o: \"lowerdir="+otherDir+":"+dir+"\"}\n")
	e.cfg.Allow = []domain.Allow{{Apps: []string{app.Name}, Volumes: []string{app.Name + "_media"}}}
	if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "privileged too") ||
		!strings.Contains(err.Error(), "privileged: true") {
		t.Fatalf("want a refusal naming privileged: %v", err)
	}
}

// Q572: the project's own container writing the folder of a file compose opens (.env, an env_file) stops before the
// load and deploys, as on main: one swapping .env for a FIFO can't hold the Sync, and a refused one leaves it running.
func TestOwnWriterOfWhatComposeOpens(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	sleeper := "    image: busybox\n    command: [\"sh\", \"-c\", \"trap exit TERM; sleep 3600 & wait\"]\n" // quick to stop, with no init binary (Podman on Debian has none)
	for name, layout := range map[string]struct{ compose, file string }{
		"the folder":   {"services:\n  s:\n" + sleeper + "    volumes: [.:/app]\n    env_file: [.env]\n", ".env"},
		"a sub folder": {"services:\n  s:\n" + sleeper + "    volumes: [./config:/config]\n    env_file: [./config/app.env]\n", "config/app.env"},
	} {
		t.Run(name, func(t *testing.T) {
			app, dir := testApp(t, e), enginetest.TempDir(t)
			os.MkdirAll(filepath.Join(dir, "config"), 0o755)
			write(t, dir, layout.file, "A=1\n")
			write(t, dir, "compose.yaml", layout.compose)
			for i := range 2 { // the second with its writer running
				if err := e.Validate(ctx, app, dir); err != nil {
					t.Fatal(err)
				}
				if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
					t.Fatalf("Sync %d: %v", i, err)
				}
			}
			if out, _ := dockerCmd("inspect", "-f", "{{.State.Running}}", app.Name+"-s-1"); out != "true" {
				t.Errorf("not running: %s", out)
			}
		})
	}
	t.Run("swapping a FIFO in", func(t *testing.T) {
		logs := &syncBuffer{}
		e := newTestEngine(t)
		e.cfg.Log = slog.New(slog.NewTextHandler(logs, nil))
		dir := enginetest.TempDir(t) // before the app: its cleanup, removing the writer, runs first
		app := testApp(t, e)
		if err := os.Chmod(dir, 0o777); err != nil { // the container writes there: an engine's user isn't the test's on CI
			t.Fatal(err)
		}
		write(t, dir, ".env", "A=1\n")
		write(t, dir, "compose.yaml", "services:\n  s:\n    image: busybox\n    volumes: [.:/app]\n"+
			"    command: [\"sh\", \"-c\", \"trap exit TERM; cd /app; while :; do mkfifo .f; echo A=1 > .r; mv .f .env; mv .r .env; done\"]\n")
		if err := e.Sync(ctx, app, dir, domain.SyncOptions{}); err != nil {
			t.Fatal(err)
		}
		for i := range 5 {
			done := make(chan error, 1)
			go func() {
				err := e.Validate(ctx, app, dir)
				if err == nil {
					err = e.Sync(ctx, app, dir, domain.SyncOptions{})
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil && !strings.Contains(err.Error(), "is not a regular file") {
					t.Fatalf("Sync %d: %v", i, err)
				}
			case <-time.After(2 * time.Minute):
				t.Fatalf("Sync %d waits on a FIFO", i)
			}
			if out, _ := dockerCmd("inspect", "-f", "{{.State.Running}}", app.Name+"-s-1"); out != "true" {
				t.Fatalf("Sync %d: not running after: %s", i, out)
			}
		}
		if n := strings.Count(logs.String(), "stop a container that can write what the Revision reads or mounts"); n < 5 {
			t.Errorf("the writer stopped %d times for 5 Syncs:\n%s", n, logs.String())
		}
	})
}

// C4: what Compose streams while it deploys tells no value of .env, as the Sync's error doesn't.
func TestProgressRedacted(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	app := testApp(t, e)
	dir := enginetest.TempDir(t)
	write(t, dir, ".env", "IMG=omegacd-it-hunter2-none\n")
	write(t, dir, "compose.yaml", "services:\n  web:\n    image: ${IMG}\n")
	var events []string
	err := e.Sync(ctx, app, dir, domain.SyncOptions{Progress: func(ev domain.ProgressEvent) {
		events = append(events, ev.Resource+" "+ev.Status+" "+ev.Text)
	}})
	all := strings.Join(events, "\n")
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(all, "hunter2") || !strings.Contains(all, "${IMG}") {
		t.Fatalf("a .env value told: %v\n%s", err, all)
	}
}
