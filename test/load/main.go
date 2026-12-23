// Command load is a fleet of simulated Agents for measuring the UI under load (M8-03, Q526): it adds Hosts through the
// API, enrolls an Agent for each over the real protocol, gives each one Application from a local repository, then
// reports one Application's change every -every, in turn across the fleet. POST /flip?app=NAME&health=H on -trigger
// reports one at once, for update latency (Q527). Test-only, never in a release.
//
//	OMEGACD_TOKEN=... go run ./test/load [-server URL] [-hosts 200] [-every 100ms] [-trigger ADDR] [-dir DIR]
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"filippo.io/age"

	"github.com/obleey/omegacd/internal/agents"
	"github.com/obleey/omegacd/internal/domain"
	agentv1 "github.com/obleey/omegacd/internal/proto/agent/v1"
	"github.com/obleey/omegacd/internal/wire"
)

func main() {
	server := flag.String("server", "http://127.0.0.1:18080", "the Control Plane")
	hosts := flag.Int("hosts", 200, "Hosts, one Application each")
	every := flag.Duration("every", 100*time.Millisecond, "one Application changes this often, in turn across the fleet")
	trigger := flag.String("trigger", "127.0.0.1:18099", "where POST /flip?app=NAME&health=H reports at once")
	dir := flag.String("dir", "", "where the repository goes (default: a new temporary directory)")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	f := &fleet{api: strings.TrimSuffix(*server, "/"), token: os.Getenv("OMEGACD_TOKEN")}
	if err := f.run(ctx, *dir, *hosts, *every, *trigger); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

type fleet struct {
	api, token, repo, sha string
	agents                map[string]*wire.Conn
	errc                  chan error
	mu                    sync.Mutex      // a scheduled report and a flip of the same Application, one after the other
	flipped               map[string]bool // Applications /flip set: the schedule leaves them alone, so the measured change stays
}

func (f *fleet) run(ctx context.Context, dir string, n int, every time.Duration, trigger string) error {
	ln, err := net.Listen("tcp", trigger)
	if err != nil {
		return err
	}
	if dir == "" {
		if dir, err = os.MkdirTemp("", "omegacd-load-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	}
	if err := f.newRepo(dir, n); err != nil {
		return err
	}
	f.agents, f.errc, f.flipped = map[string]*wire.Conn{}, make(chan error, n+1), map[string]bool{}
	start := time.Now()
	for i := range n {
		if err := f.add(ctx, name(i)); err != nil {
			return fmt.Errorf("%s: %w", name(i), err)
		}
	}
	for i := range n {
		if err := f.report(ctx, name(i), domain.Healthy); err != nil {
			return err
		}
	}
	go func() { f.errc <- http.Serve(ln, http.HandlerFunc(f.flip)) }()
	fmt.Printf("ready: %d Hosts with an Application each in %s; one changes every %s; POST http://%s/flip?app=NAME&health=H\n",
		n, time.Since(start).Round(time.Millisecond), every, ln.Addr())
	t := time.NewTicker(every)
	defer t.Stop()
	for tick := 0; ; tick++ {
		select {
		case <-ctx.Done():
			return nil
		case err := <-f.errc:
			return err
		case <-t.C:
			i, health := change(tick, n)
			f.mu.Lock()
			if !f.flipped[name(i)] {
				err = f.report(ctx, name(i), health)
			}
			f.mu.Unlock()
			if err != nil {
				return err
			}
		}
	}
}

func name(i int) string { return fmt.Sprintf("load-%03d", i+1) }

// change is the Application that changes on tick, and its Health: in turn across the fleet, flipping on each pass.
func change(tick, n int) (int, domain.HealthStatus) {
	if tick/n%2 == 0 {
		return tick % n, domain.Progressing
	}
	return tick % n, domain.Healthy
}

// newRepo is a repository with a folder per Application, each a Compose file no Agent here ever runs.
func (f *fleet) newRepo(dir string, n int) error {
	f.repo = filepath.Join(dir, "repo")
	for i := range n {
		if err := os.MkdirAll(filepath.Join(f.repo, name(i)), 0o755); err != nil {
			return err
		}
		compose := "services:\n  web:\n    image: busybox:1.36\n"
		if err := os.WriteFile(filepath.Join(f.repo, name(i), "compose.yaml"), []byte(compose), 0o644); err != nil {
			return err
		}
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-qm", "load"}} {
		git := append([]string{"-C", f.repo, "-c", "user.name=load", "-c", "user.email=load@local"}, args...)
		if out, err := exec.Command("git", git...).CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %w: %s", args[0], err, out)
		}
	}
	out, err := exec.Command("git", "-C", f.repo, "rev-parse", "HEAD").Output()
	f.sha = strings.TrimSpace(string(out))
	return err
}

// add makes the Host, enrolls and approves its Agent as an admin would, and gives it its Application.
func (f *fleet) add(ctx context.Context, host string) error {
	var inv struct{ Invite string }
	if err := f.call(ctx, "/api/settings/hosts/"+host+"/invite", nil, &inv); err != nil {
		return err
	}
	pub, key, _ := ed25519.GenerateKey(nil) // nil: crypto/rand, which doesn't fail
	id, _ := age.GenerateX25519Identity()   // the same
	c, err := wire.Dial(ctx, "ws"+strings.TrimPrefix(f.api, "http")+"/api/agents/v1/connect", nil)
	if err != nil {
		return err
	}
	e, err := c.Recv(ctx)
	if err != nil || e.GetChallenge() == nil {
		return fmt.Errorf("want a challenge first, got %v, %v", e, err)
	}
	sig := ed25519.Sign(key, append([]byte(agents.ChallengePrefix), e.GetChallenge().Nonce...))
	for _, e := range []*agentv1.Envelope{
		{Body: &agentv1.Envelope_Hello{Hello: &agentv1.Hello{AgentVersion: "(devel)", ProtocolVersion: 1}}},
		{Body: &agentv1.Envelope_Enroll{Enroll: &agentv1.Enroll{Invite: inv.Invite, AgeRecipient: id.Recipient().String()}}},
		{Body: &agentv1.Envelope_ChallengeResponse{ChallengeResponse: &agentv1.ChallengeResponse{PublicKey: pub, Signature: sig}}},
	} {
		if err := c.Send(ctx, e); err != nil {
			return err
		}
	}
	if err := enrolled(ctx, c, false); err != nil {
		return err
	}
	if err := f.call(ctx, "/api/settings/hosts/"+host+"/approve", map[string]string{"fingerprint": domain.Fingerprint(pub)}, nil); err != nil {
		return err
	}
	if err := enrolled(ctx, c, true); err != nil {
		return err
	}
	f.agents[host] = c
	go func() { // read what the Control Plane sends, so its pings are answered; nothing here acts on it
		for {
			if _, err := c.Recv(ctx); err != nil {
				f.errc <- fmt.Errorf("%s: the connection ended: %w", host, err)
				return
			}
		}
	}()
	return f.call(ctx, "/api/apps", domain.Application{Name: host, RepoURL: f.repo, Path: host, Host: host}, nil)
}

func enrolled(ctx context.Context, c *wire.Conn, approved bool) error {
	e, err := c.Recv(ctx)
	if err != nil {
		return err
	}
	if s := e.GetEnrollmentStatus(); s == nil || s.Approved != approved {
		return fmt.Errorf("want enrolled, approved %v, got %v", approved, e)
	}
	return nil
}

func (f *fleet) report(ctx context.Context, app string, health domain.HealthStatus) error {
	return f.agents[app].Send(ctx, &agentv1.Envelope{Body: &agentv1.Envelope_StatusReport{StatusReport: &agentv1.StatusReport{
		App: app, Revision: f.sha, Health: string(health), TimeUnix: time.Now().Unix()}}})
}

// flip reports app's Health at once: the start of an update latency measurement.
func (f *fleet) flip(w http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app")
	if r.Method != http.MethodPost || f.agents[app] == nil {
		http.Error(w, "POST /flip?app=NAME&health=H, NAME one of this fleet's", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flipped[app] = true
	if err := f.report(r.Context(), app, domain.HealthStatus(r.URL.Query().Get("health"))); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// call POSTs body to the Control Plane's API as the admin whose token it has, decoding the answer into out.
func (f *fleet) call(ctx context.Context, path string, body, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.api+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		msg, _ := io.ReadAll(res.Body)
		return fmt.Errorf("POST %s: %s: %s", path, res.Status, bytes.TrimSpace(msg))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}
