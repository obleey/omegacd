package main

import (
	"bytes"
	"crypto/rand"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/obleey/omegacd/internal/agent"
	"github.com/obleey/omegacd/internal/config"
)

func TestPollInterval(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 3 * time.Minute, "30s": 30 * time.Second, " 1h ": time.Hour, "0": 0, "0s": 0} {
		if got, err := pollInterval(v); err != nil || got != want {
			t.Errorf("%q: %v, %v", v, got, err)
		}
	}
	for _, v := range []string{"-1m", "3", "often"} {
		if _, err := pollInterval(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// M4-04: the engine is settled before anything talks to it: a DOCKER_HOST that isn't an address stops OmegaCD with its
// own message (the Docker client would exit on it), a found socket is set for everything after, and the choice is logged.
func TestUseDockerHost(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	none := func(string) bool { return false }
	if err := useDockerHost(log, env(map[string]string{"DOCKER_HOST": "http://x:2375"}), none); err == nil ||
		!strings.Contains(err.Error(), "isn't a container engine address") {
		t.Fatalf("a bad DOCKER_HOST: %v", err)
	}
	if err := useDockerHost(log, env(map[string]string{"DOCKER_HOST": "unix:///custom.sock"}), none); err != nil ||
		!strings.Contains(logs.String(), "from=DOCKER_HOST") {
		t.Fatalf("set: %v\n%s", err, logs.String())
	}
	if err := useDockerHost(log, env(nil), none); err != nil || !strings.Contains(logs.String(), "no container engine socket found") {
		t.Fatalf("none: %v\n%s", err, logs.String())
	}
	t.Setenv("DOCKER_HOST", "") // restored after
	both := func(p string) bool { return p == "/var/run/docker.sock" || p == "/run/podman/podman.sock" }
	if err := useDockerHost(log, env(nil), both); err != nil || os.Getenv("DOCKER_HOST") != "unix:///var/run/docker.sock" ||
		!strings.Contains(logs.String(), "others too") {
		t.Fatalf("found: %v %q\n%s", err, os.Getenv("DOCKER_HOST"), logs.String())
	}
	if err := useDockerHost(log, env(nil), func(p string) bool { return p == "/run/podman/podman.sock" }); err != nil ||
		!strings.Contains(logs.String(), `msg="container engine socket found" dockerHost=unix:///run/podman/podman.sock`) {
		t.Fatalf("one found: %v\n%s", err, logs.String())
	}
	dir := t.TempDir()
	if isSocket(dir) || isSocket(filepath.Join(dir, "none")) {
		t.Fatal("a folder or nothing taken for a socket")
	}
}

// Q149: only macOS gets the warning that it's for development.
func TestWarnPlatform(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	warnPlatform(log, "linux")
	if logs.Len() != 0 {
		t.Fatalf("Linux warned: %s", logs.String())
	}
	warnPlatform(log, "darwin")
	if !strings.Contains(logs.String(), `level=WARN msg="macOS is for development only (Q61)`) {
		t.Fatalf("macOS not warned: %s", logs.String())
	}
}

// omegacd agent rollback lists every Application's cached Revisions, the deployed one marked, or one Application's;
// none says so, and a database it can't read fails it.
func TestListCached(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	db, err := agent.OpenDB(filepath.Join(state, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	cache, err := agent.OpenCache(db, filepath.Join(state, "cache"), 10)
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.New(db, cache, nil, nil, nil, nil)
	var out bytes.Buffer
	if err := listCached(ctx, &out, ag, db, nil); err != nil || out.String() != "no Applications deployed on this Host\n" {
		t.Fatalf("none: %q, %v", out.String(), err)
	}
	for _, rev := range []string{"r1", "r2"} {
		if err := cache.Add(ctx, agent.Revision{App: "web", Revision: rev}, nil); err != nil {
			t.Fatal(err)
		}
	}
	db.SaveApp(ctx, agent.App{Name: "web", Revision: "r1"})
	out.Reset()
	if err := listCached(ctx, &out, ag, db, nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || lines[0] != "web" || !strings.HasPrefix(lines[1], "  r2  ") || !strings.HasSuffix(lines[2], "  (deployed)") {
		t.Fatalf("listed %q", out.String())
	}
	if err := listCached(ctx, &out, ag, db, []string{"ghost"}); err == nil {
		t.Error("listed an Application not on this Host")
	}
	db.Close()
	if err := listCached(ctx, &out, ag, db, nil); err == nil {
		t.Error("listed from a closed database")
	}
}

func TestShowConfig(t *testing.T) {
	cfg := &config.File{Path: "/etc/omegacd/omegacd.yaml", Values: map[string]map[string]string{"agent": {"logLevel": "debug"}}}
	var b strings.Builder
	if err := showConfig(&b, cfg, func(string) string { return "" }, []string{"show", "--section", "agent"}); err != nil ||
		!strings.Contains(b.String(), "logLevel:") || strings.Contains(b.String(), "controlPlane:\n") {
		t.Errorf("%v\n%s", err, b.String())
	}
	for _, args := range [][]string{nil, {"list"}, {"show", "--x"}, {"show", "extra"}} {
		if err := showConfig(&b, cfg, os.Getenv, args); err == nil || !strings.HasPrefix(err.Error(), "usage: omegacd config show") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

func TestLogSettings(t *testing.T) {
	var b bytes.Buffer
	log := slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logSettings(log, &config.File{Path: "/x/omegacd.yaml"}, "agent", []string{"invite"})
	logSettings(log, &config.File{}, "agent", nil)
	logSettings(log, &config.File{}, "", nil)
	s := b.String()
	if !strings.Contains(s, "msg=settings file=/x/omegacd.yaml section=agent fromFile=[invite]") ||
		!strings.Contains(s, `msg="no settings file: defaults and environment" looked=`) || strings.Count(s, "\n") != 2 {
		t.Error(s)
	}
}

func TestConfigExample(t *testing.T) {
	d := t.TempDir()
	secret := rand.Text()
	env := filepath.Join(d, "agent.env")
	os.WriteFile(env, []byte("OMEGACD_AGENT_INVITE='"+secret+"'\nGOCOVERDIR=/x\n"), 0o600)
	var out, errs strings.Builder
	err := configExample(strings.NewReader("agent:\n  logLevel: warn\n"), &out, &errs,
		[]string{"--update", "-", "--env-file", env, "--set", "OMEGACD_AGENT_CONTROL_PLANE=https://cp", "--default", "OMEGACD_LOG_LEVEL=debug", "--default", "OMEGACD_AGENT_CACHE_REVISIONS=3", "--section", "agent"})
	v, perr := config.Parse([]byte(out.String()))
	if err != nil || perr != nil || v["agent"]["invite"] != secret || v["agent"]["controlPlane"] != "https://cp" || v["agent"]["logLevel"] != "warn" || v["agent"]["cacheRevisions"] != "3" {
		t.Fatalf("%v %v %v\n%s", err, perr, v, out.String())
	}
	if e := errs.String(); strings.Contains(e, secret) || !strings.Contains(e, "omegacd.yaml: agent.invite from OMEGACD_AGENT_INVITE\n") ||
		!strings.Contains(e, "GOCOVERDIR left out: not a setting of agent") {
		t.Errorf("stderr: %s", e)
	}
	out.Reset()
	if err := configExample(nil, &out, &errs, []string{"--update", filepath.Join(d, "none.yaml")}); err != nil || !strings.HasPrefix(out.String(), "# OmegaCD's settings") {
		t.Errorf("a file not there yet: the whole example: %v", err)
	}
	os.WriteFile(filepath.Join(d, "o.yaml"), []byte("agent:\n"), 0o600)
	out.Reset()
	if err := configExample(nil, &out, &errs, []string{"--update", filepath.Join(d, "o.yaml")}); err != nil || !strings.Contains(out.String(), "agent:\n  # new in ") {
		t.Errorf("a file: %v\n%s", err, out.String())
	}
	for args, want := range map[string]string{
		"x":                        "usage: omegacd config example",
		"--update " + d:            "is a directory",
		"--env-file " + d + "/no":  "no such file",
		"--set NOEQUALS":           "want NAME=VALUE",
		"a b":                      "too many arguments",
		"--env-file " + d + "/bad": "bad:",
	} {
		os.WriteFile(filepath.Join(d, "bad"), []byte("A='unterminated\n"), 0o600)
		if err := configExample(nil, &out, &errs, strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", args, err, want)
		}
	}
	if err := configExample(nil, failingWriter{}, &errs, nil); err == nil {
		t.Error("a write failing")
	}
}

func TestListenPort(t *testing.T) {
	for addr, want := range map[string]string{":8080": "8080", "127.0.0.1:18080": "18080", "[::1]:9": "9", "nonsense": ""} {
		if got := listenPort(addr); got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
}
