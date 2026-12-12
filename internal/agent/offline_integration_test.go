//go:build integration

package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/engine"
	"github.com/obleey/omegacd/internal/logging"
)

const restartCompose = `services:
  web:
    image: docker.io/library/busybox:1.36
    restart: unless-stopped
    command: ["sh", "-c", "cat /conf.txt; echo \"secret=$$SECRET\"; sleep 3600"]
    environment:
      SECRET: ${SECRET}
    volumes: ["./conf.txt:/conf.txt:ro"]
`

func reports(t *testing.T, ag *Agent, trigger string) (n int) {
	es, err := ag.db.Outbox(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if r := e.GetSyncOperationReport(); r.GetTrigger() == trigger && r.GetPhase() == string(domain.OpSucceeded) {
			n++
		}
	}
	return n
}

// reboot is what a Host's reboot does to a RAM work dir: the containers stop, the work dir is empty.
func reboot(t *testing.T, ag *Agent, c *client.Client, a App) []string {
	live, err := ag.Status(t.Context(), a.Name)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, ct := range live.Containers {
		ids = append(ids, ct.ID)
		if _, err := c.ContainerStop(t.Context(), ct.ID, client.ContainerStopOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(ag.work.Root); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestAgentRestoresAfterReboot(t *testing.T) {
	ag, src, recipient := testAgent(t)
	ctx := t.Context()
	c, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	name := appName(t)
	a := App{Name: name}
	t.Cleanup(func() { ag.Remove(context.Background(), name, true) })
	files := map[string]string{"compose.yaml": restartCompose, "conf.txt": "conf from the cache",
		".sops.env": encrypted(t, "SECRET=restored-offline\n", ".sops.env", recipient)}
	if err := ag.Deploy(ctx, a, src.revision(name, "r1", files), src.fetch, nil); err != nil {
		t.Fatal(err)
	}
	running := func() bool {
		live, _ := ag.Status(ctx, name)
		l := logs(t, ag, name)
		return live.Health == domain.Healthy && strings.Contains(l, "conf from the cache") && strings.Contains(l, "secret=restored-offline")
	}
	eventually(t, "deployed", running)

	// Q59 as a native Agent does it: the files come back before the engine starts anything, then Compose
	reboot(t, ag, c, a)
	if err := ag.RestoreFiles(ctx); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(ag.work.Dir(a) + "/.env"); !strings.Contains(string(b), "restored-offline") {
		t.Fatalf("the files restore didn't decrypt .env: %q", b)
	}
	if err := ag.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "restored after the files came back first", running)

	// the engine was first: it restarted the container and made what was missing; the Agent still brings it back
	ids := reboot(t, ag, c, a)
	if _, err := c.ContainerStart(ctx, ids[0], client.ContainerStartOptions{}); err != nil {
		t.Logf("the engine refused to restart without the files (%v); nothing to clear then", err)
	}
	if err := ag.Restore(ctx); err != nil {
		// a native Agent can't remove a rootful engine's placeholders: it says how, and this is that fix
		if !strings.Contains(err.Error(), "restore --files") {
			t.Fatalf("the error doesn't say how to fix it: %v", err)
		}
		if err := reclaim(ctx, ag.work.Root, ag.work.Dir(a), "docker.io/library/busybox:1.36"); err != nil {
			t.Fatal(err)
		}
		if err := ag.Restore(ctx); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "restored after the engine restarted it first", running)
	if b, err := os.ReadFile(ag.work.Dir(a) + "/conf.txt"); err != nil || string(b) != "conf from the cache" {
		t.Fatalf("conf.txt = %q, %v", b, err)
	}
	if n := reports(t, ag, triggerRestore); n < 2 {
		t.Fatalf("%d restores in the outbox, want 2", n)
	}
	if got, _ := ag.db.GetApp(ctx, name); got.Revision != "r1" {
		t.Fatalf("deployed Revision %q after restores, want r1", got.Revision)
	}
}

// Q380: an Agent reinstalled with its keys (M4-07) starts with an empty database and cache while its folders are still
// in the work dir (RAM, until a reboot): the folder its Control Plane's containers run from is its own, and the
// Control Plane's deploy goes through.
func TestReinstalledAgentDeploysIntoItsFolder(t *testing.T) {
	ag, src, _ := testAgent(t)
	ctx := t.Context()
	if err := ag.db.BindControlPlane(ctx, "cp-reinstall"); err != nil {
		t.Fatal(err)
	}
	name := appName(t)
	a := App{Name: name, Parent: "platform"}
	t.Cleanup(func() { ag.Remove(context.Background(), name, true) })
	files := map[string]string{"compose.yaml": "services:\n  web:\n    image: docker.io/library/busybox:1.36\n    command: [\"sleep\", \"3600\"]\n    volumes: [\"./conf.txt:/conf.txt:ro\"]\n", "conf.txt": "v1"}
	if err := ag.Deploy(ctx, a, src.revision(name, "r1", files), src.fetch, nil); err != nil {
		t.Fatal(err)
	}
	// reinstalled: the keys kept, the database and the cache new
	state := t.TempDir()
	db := openDB(t, filepath.Join(state, "agent.db"))
	t.Cleanup(func() { db.Close() })
	if err := db.BindControlPlane(ctx, "cp-reinstall"); err != nil {
		t.Fatal(err)
	}
	cache, err := OpenCache(db, filepath.Join(state, "cache"), 10)
	if err != nil {
		t.Fatal(err)
	}
	again := New(db, cache, NewWorkDir(ag.work.Root, db, cache, nil), ag.secrets, ag.engine, nil)
	files["conf.txt"] = "v2"
	if err := again.Deploy(ctx, a, src.revision(name, "r2", files), src.fetch, nil); err != nil {
		t.Fatalf("the reinstalled Agent refused its own folder: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(again.work.Dir(a), "conf.txt")); string(b) != "v2" {
		t.Fatalf("conf.txt = %q", b)
	}
}

// Q369: after a reboot rootless Podman leaves the containers that ran only created, and nothing starts them: the
// engine says Degraded, not Progressing, and Restore brings them up. Here the container is made again as created.
func TestAgentRestoresCreatedContainers(t *testing.T) {
	ag, src, _ := testAgent(t)
	ctx := t.Context()
	c, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	name := appName(t)
	t.Cleanup(func() { ag.Remove(context.Background(), name, true) })
	files := map[string]string{"compose.yaml": "services:\n  web:\n    image: docker.io/library/busybox:1.36\n    command: [\"sleep\", \"3600\"]\n"}
	if err := ag.Deploy(ctx, App{Name: name}, src.revision(name, "r1", files), src.fetch, nil); err != nil {
		t.Fatal(err)
	}
	live, err := ag.Status(ctx, name)
	if err != nil || len(live.Containers) != 1 {
		t.Fatalf("deployed: %+v, %v", live, err)
	}
	insp, err := c.ContainerInspect(ctx, live.Containers[0].ID, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ContainerRemove(ctx, insp.Container.ID, client.ContainerRemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	// its labels (Compose's config hash among them) and network: Podman's inspected HostConfig doesn't go back in as is
	insp.Container.Config.Hostname = ""
	if _, err := c.ContainerCreate(ctx, client.ContainerCreateOptions{Name: strings.TrimPrefix(insp.Container.Name, "/"),
		Config: insp.Container.Config, HostConfig: &container.HostConfig{NetworkMode: insp.Container.HostConfig.NetworkMode}}); err != nil {
		t.Fatal(err)
	}
	live, err = ag.Status(ctx, name)
	if err != nil || len(live.Containers) != 1 || live.Containers[0].State != "created" || live.Health != domain.Degraded {
		t.Fatalf("a container only created: %+v, %v, want state created, Degraded", live, err)
	}
	if err := ag.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "restored", func() bool {
		live, _ := ag.Status(ctx, name)
		return live.Health == domain.Healthy && len(live.Containers) == 1 && live.Containers[0].State == "running"
	})
	if n := reports(t, ag, triggerRestore); n != 1 {
		t.Fatalf("%d restores in the outbox, want 1", n)
	}
}

func TestAgentSelfHealsOffline(t *testing.T) {
	ag, src, recipient := testAgent(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	name := appName(t)
	a := App{Name: name, SelfHeal: true}
	t.Cleanup(func() { ag.Remove(context.Background(), name, true) })
	files := map[string]string{"compose.yaml": strings.Replace(compose, "%s", "", 1), "conf.txt": "conf",
		".sops.env": encrypted(t, "SECRET=x\n", ".sops.env", recipient)}
	if err := ag.Deploy(ctx, a, src.revision(name, "r1", files), src.fetch, nil); err != nil {
		t.Fatal(err)
	}
	var log logging.Buffer
	ag.log, _ = logging.New(&log, "debug", "text")
	go ag.Run(ctx) // no Control Plane anywhere
	live, _ := ag.Status(ctx, name)
	eventually(t, "running", func() bool { live, _ = ag.Status(ctx, name); return len(live.Containers) == 1 })
	time.Sleep(2 * time.Second) // Run's event stream is open

	if _, err := c.ContainerStop(ctx, live.Containers[0].ID, client.ContainerStopOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "repaired by Self-Heal", func() bool {
		live, _ := ag.Status(ctx, name)
		return live.Health == domain.Healthy && reports(t, ag, triggerSelfHeal) >= 1
	})
	apps, _ := ag.db.ListApps(ctx)
	if !slices.ContainsFunc(apps, func(x App) bool { return x.Name == name && x.Revision == "r1" }) {
		t.Fatal("Self-Heal changed what is deployed")
	}
	// Q62: it says why it did, and why the restore before did nothing
	for _, want := range []string{
		`msg="restore: nothing to do, files present and containers running" health=Healthy app=` + name + " revision=r1",
		`msg=self-healing why="containers `, " app=" + name + " revision=r1",
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("no %q in the Agent's log:\n%s", want, log.String())
		}
	}
}

// Q25: a rollback run on the Host goes back to a cached Revision with no Control Plane anywhere, from its own process
// (omegacd agent rollback: another Agent on the same state dir) while the Agent service runs with Self-Heal on. The
// service doesn't undo it, and the outbox says it was a rollback.
func TestAgentRollsBackOffline(t *testing.T) {
	ag, src, recipient := testAgent(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	name := appName(t)
	a := App{Name: name, SelfHeal: true}
	t.Cleanup(func() { ag.Remove(context.Background(), name, true) })
	for _, rev := range []string{"r1-aaaa", "r2-bbbb"} {
		files := map[string]string{"compose.yaml": strings.Replace(compose, "%s", "", 1), "conf.txt": rev,
			".sops.env": encrypted(t, "SECRET=x\n", ".sops.env", recipient)}
		if err := ag.Deploy(ctx, a, src.revision(name, rev, files), src.fetch, nil); err != nil {
			t.Fatal(err)
		}
	}
	go ag.Run(ctx) // the service
	time.Sleep(2 * time.Second)

	state := filepath.Dir(ag.db.path)
	db := openDB(t, ag.db.path)
	defer db.Close()
	cache, err := OpenCache(db, filepath.Join(state, "cache"), 10)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := HostKey(state)
	eng, err := engine.New(engine.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	byHand := New(db, cache, NewWorkDir(ag.work.Root, db, cache, nil), NewSecrets(-1, SOPS{HostKey: key}), eng, nil)
	if err := byHand.Rollback(ctx, name, "r1"); err != nil { // a prefix will do
		t.Fatal(err)
	}

	conf := func() string { b, _ := os.ReadFile(filepath.Join(ag.work.Dir(a), "conf.txt")); return string(b) }
	deployed := func() string { x, _ := ag.db.GetApp(ctx, name); return x.Revision }
	if conf() != "r1-aaaa" || deployed() != "r1-aaaa" {
		t.Fatalf("after the rollback: files of %q, deployed %q", conf(), deployed())
	}
	time.Sleep(selfHealDelay + 3*time.Second) // the service saw the containers change: it must not heal back to r2
	live, _ := ag.Status(ctx, name)
	if conf() != "r1-aaaa" || deployed() != "r1-aaaa" || !running(live) {
		t.Fatalf("the service undid the rollback: files of %q, deployed %q, %s", conf(), deployed(), live.Health)
	}
	if reports(t, ag, triggerRollback) != 1 {
		t.Fatal("the rollback isn't in the outbox")
	}
}
