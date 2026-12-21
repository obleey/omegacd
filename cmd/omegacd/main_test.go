package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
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

// Q427, Q481: where the Control Plane is reached over plain http, checked at its start
func TestListenCheck(t *testing.T) {
	for _, tc := range []struct {
		addr, bind, public string
		container          bool
		want               string // "": fine, quiet; "warn"/"info": a message at that level; else the error's start
	}{
		{"127.0.0.1:8080", "", "", false, ""},
		{"localhost:8080", "", "", false, ""},
		{"[::1]:8080", "", "", false, ""},
		{":8080", "127.0.0.1", "", true, ""},        // Compose: published on loopback
		{":8080", "", "", true, "info"},             // a bare docker run: -p decides
		{"10.0.0.5:8080", "", "", false, "warn"},    // private: plain http on that network
		{":8080", "192.168.1.9", "", true, "warn"},  // Compose on the LAN
		{"100.100.1.2:8080", "", "", false, "warn"}, // a provider's shared range, Tailscale's
		{":8080", "", "", false, "OMEGACD_ADDR=:8080 listens on every address"},
		{"0.0.0.0:8080", "", "", false, "OMEGACD_ADDR=0.0.0.0:8080 listens on every address"},
		{":8080", "203.0.113.9", "", true, "OMEGACD_BIND=203.0.113.9 is a public address"},
		{":8080", "203.0.113.9", "yes", true, "warn"},
		{":8080", "", "yes", false, "warn"},
		{":8080", "omegacd.lan", "", true, `OMEGACD_BIND "omegacd.lan": an IP address`},
		{"nope", "", "", false, `OMEGACD_ADDR "nope"`},
	} {
		msg, level, err := listenCheck(tc.addr, tc.bind, tc.public, tc.container)
		got := ""
		switch {
		case err != nil:
			got = err.Error()
		case msg != "":
			got = strings.ToLower(level.String())
		}
		if tc.want == "" && got != "" || tc.want != "" && !strings.HasPrefix(got, tc.want) {
			t.Errorf("%+v: got %q, want %q", tc, got, tc.want)
		}
	}
	if !inContainer(t.TempDir()) || inContainer(filepath.Join(t.TempDir(), "none")) {
		t.Error("inContainer: a marker that exists, and one that doesn't")
	}
}

// The private CA served for `omegacd login` must be the one install.sh printed (Q499): its fingerprint is
// controlPlane.caFingerprint, or OmegaCD doesn't start.
func TestLoadCA(t *testing.T) {
	dir := t.TempDir()
	pemFile := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(body), 0o644)
		return p
	}
	der := []byte("x") // a stand-in: only its hash is compared
	cert := "-----BEGIN CERTIFICATE-----\n" + base64.StdEncoding.EncodeToString(der) + "\n-----END CERTIFICATE-----\n"
	good := pemFile("ca.pem", cert)
	fp := "2D:71:16:42:B7:26:B0:44:01:62:7C:A9:FB:AC:32:F5:C8:53:0F:B1:90:3C:C4:DB:02:25:87:17:92:1A:48:81"
	if b, err := loadCA("", ""); b != nil || err != nil {
		t.Fatalf("none: %q %v", b, err)
	}
	// internal's ca.pem before Caddy made its CA: empty, and no fingerprint yet
	if b, err := loadCA(pemFile("empty.pem", ""), ""); b != nil || err != nil {
		t.Fatalf("not made yet: %q %v", b, err)
	}
	if b, err := loadCA(good, strings.ToLower(fp)); err != nil || string(b) != cert {
		t.Fatalf("good: %q %v", b, err)
	}
	for _, tc := range []struct{ file, fp, want string }{
		{filepath.Join(dir, "missing.pem"), fp, "controlPlane.caFile: open "},
		{pemFile("junk.pem", "not a certificate"), fp, "holds no PEM certificate"},
		{pemFile("empty2.pem", ""), fp, "holds no PEM certificate"},
		{good, "AA:BB", "has SHA-256 fingerprint " + fp + ", not controlPlane.caFingerprint's AA:BB"},
		{good, "", "has SHA-256 fingerprint " + fp + ", not controlPlane.caFingerprint's (unset)"},
	} {
		if _, err := loadCA(tc.file, tc.fp); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %q: %v, want %q", tc.file, tc.fp, err, tc.want)
		}
	}
}
