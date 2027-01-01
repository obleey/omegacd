//go:build integration

package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/obleey/omegacd/internal/domain"
)

// Q572: a status report, a Drift and a Self-Heal's look read the deployed Revision's own files, not the Application's
// folder, where a running container can make .env or an env_file a FIFO that compose's open would wait on for good
// (a Self-Heal holding the Agent's lock). What they tell stays what they told of the folder.
func TestReportsReadTheRevision(t *testing.T) {
	ag, src, recipient := testAgent(t)
	ctx := t.Context()
	name := appName(t)
	a := App{Name: name, SelfHeal: true}
	t.Cleanup(func() { ag.Remove(context.Background(), name, true) })
	files := map[string]string{
		"compose.yaml": "services:\n  web:\n    image: docker.io/library/busybox:1.36\n    command: [\"sleep\", \"3600\"]\n" +
			"    environment:\n      SECRET: ${SECRET}\n    env_file: [app.env]\n    volumes: [\"./conf.txt:/conf.txt:ro\"]\n",
		"conf.txt":  "conf",
		"app.env":   "A=1\n",
		".sops.env": encrypted(t, "SECRET=s1\n", ".sops.env", recipient),
	}
	if err := ag.Deploy(ctx, a, src.revision(name, "r1", files), src.fetch, nil); err != nil {
		t.Fatal(err)
	}
	a, err := ag.db.GetApp(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	resources := func(rep []byte) []domain.Resource {
		var live domain.LiveState
		json.Unmarshal(rep, &live)
		return slices.DeleteFunc(live.Resources, func(r domain.Resource) bool { return r.Kind == "volume" || r.Kind == "network" })
	}
	before, err := ag.statusReport(ctx, name)
	if err != nil || before.Drifted || len(resources(before.LiveState)) != 3 {
		t.Fatalf("report of the folder: %v, %v", before, err)
	}

	// what a container writing the folder could do: .env and app.env a FIFO, then a file again, over and over
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			for _, f := range []string{".env", "app.env"} {
				syscall.Mkfifo(filepath.Join(a.Dir, ".fifo"), 0o644)
				os.Rename(filepath.Join(a.Dir, ".fifo"), filepath.Join(a.Dir, f))
				os.WriteFile(filepath.Join(a.Dir, ".reg"), []byte("A=1\n"), 0o644)
				os.Rename(filepath.Join(a.Dir, ".reg"), filepath.Join(a.Dir, f))
			}
		}
	}()
	defer func() {
		if stop != nil {
			close(stop)
			<-done
		}
	}()
	bounded := func(what string, f func() error) {
		t.Helper()
		res := make(chan error, 1)
		go func() { res <- f() }()
		select {
		case err := <-res:
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s waits on a FIFO", what)
		}
	}
	for i := range 20 {
		bounded("a status report", func() error {
			rep, err := ag.statusReport(ctx, name)
			if err == nil && (rep.Drifted || !reflect.DeepEqual(resources(rep.LiveState), resources(before.LiveState))) {
				t.Errorf("report %d: %s, want %s", i, rep.LiveState, before.LiveState)
			}
			return err
		})
		bounded("a Drift", func() error {
			d, err := ag.Drift(ctx, name)
			if len(d) != 0 {
				t.Errorf("drift %d: %v", i, d)
			}
			return err
		})
		bounded("a Self-Heal", func() error { return ag.selfHeal(ctx, name) })
	}
	close(stop)
	<-done
	stop = nil

	// a file its container mounts, rewritten in the folder, is drift, as it was when the folder was loaded, and
	// Self-Heal puts it back; one made a FIFO is drift too, not waited on
	os.WriteFile(filepath.Join(a.Dir, ".env"), []byte("SECRET=s1\n"), 0o600)
	os.WriteFile(filepath.Join(a.Dir, "app.env"), []byte("A=1\n"), 0o644)
	os.WriteFile(filepath.Join(a.Dir, "conf.txt"), []byte("rewritten"), 0o644)
	if rep, err := ag.statusReport(ctx, name); err != nil || !rep.Drifted {
		t.Fatalf("a rewritten bind-mounted file: no drift: %v, %v", rep, err)
	}
	bounded("a Self-Heal of a rewritten file", func() error { return ag.selfHeal(ctx, name) })
	if d, err := ag.Drift(ctx, name); err != nil || len(d) != 0 {
		t.Fatalf("after the Self-Heal: %v, %v", d, err)
	}
	if b, _ := os.ReadFile(filepath.Join(a.Dir, "conf.txt")); string(b) != "conf" {
		t.Errorf("conf.txt after the Self-Heal: %q", b)
	}
	os.Remove(filepath.Join(a.Dir, "conf.txt"))
	syscall.Mkfifo(filepath.Join(a.Dir, "conf.txt"), 0o644)
	bounded("a Drift of a FIFO", func() error {
		if d, err := ag.Drift(ctx, name); err == nil && len(d) == 0 {
			t.Error("a FIFO where a file is mounted: no drift")
		}
		return nil
	})
	os.Remove(filepath.Join(a.Dir, "conf.txt"))
	os.WriteFile(filepath.Join(a.Dir, "conf.txt"), []byte("conf"), 0o644)
	if entries, err := os.ReadDir(filepath.Join(ag.work.Root, stagingDir)); err != nil || len(entries) != 1 || entries[0].Name() != deployedDir {
		t.Errorf("staged folders left: %v, %v", entries, err)
	}
	if strings.Contains(string(before.LiveState), "s1") {
		t.Error("a report tells a secret's value")
	}
}
