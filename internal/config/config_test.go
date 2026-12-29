package config

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Remove(path) // one read-only before
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // past the umask
		t.Fatal(err)
	}
}

func TestPath(t *testing.T) {
	home, xdg := t.TempDir(), t.TempDir()
	if p, explicit := Path(env(map[string]string{"OMEGACD_CONFIG": "/x.yaml", "HOME": home})); p != "/x.yaml" || !explicit {
		t.Errorf("OMEGACD_CONFIG: %s %v", p, explicit)
	}
	if p, explicit := Path(env(map[string]string{"HOME": home})); p != System || explicit {
		t.Errorf("no user file: %s %v", p, explicit)
	}
	if p, _ := Path(env(nil)); p != System {
		t.Errorf("no HOME: %s", p)
	}
	write(t, filepath.Join(home, ".config/omegacd/omegacd.yaml"), "", 0o600)
	if p, _ := Path(env(map[string]string{"HOME": home})); p != filepath.Join(home, ".config/omegacd/omegacd.yaml") {
		t.Errorf("the user's own: %s", p)
	}
	if p, _ := Path(env(map[string]string{"HOME": home, "XDG_CONFIG_HOME": xdg})); p != System {
		t.Errorf("XDG_CONFIG_HOME without one: %s", p)
	}
	write(t, filepath.Join(xdg, "omegacd/omegacd.yaml"), "", 0o600)
	if p, _ := Path(env(map[string]string{"HOME": home, "XDG_CONFIG_HOME": xdg})); p != filepath.Join(xdg, "omegacd/omegacd.yaml") {
		t.Errorf("XDG_CONFIG_HOME: %s", p)
	}
	if os.Geteuid() != 0 { // a folder it can't look into (sudo -u keeping root's HOME): the system's
		os.Chmod(filepath.Join(xdg, "omegacd"), 0)
		defer os.Chmod(filepath.Join(xdg, "omegacd"), 0o700)
		if p, _ := Path(env(map[string]string{"XDG_CONFIG_HOME": xdg})); p != System {
			t.Errorf("unreadable: %s", p)
		}
	}
}

func TestLoad(t *testing.T) {
	d := t.TempDir()
	f, err := Load(env(map[string]string{"HOME": d}))
	if err != nil || f.Path != "" || len(f.Values) != 0 {
		t.Fatalf("none: %+v %v", f, err)
	}
	cfg := filepath.Join(d, "omegacd.yaml")
	use := env(map[string]string{"OMEGACD_CONFIG": cfg})
	if _, err := Load(use); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("OMEGACD_CONFIG naming none: %v", err)
	}
	os.Mkdir(cfg, 0o700)
	if _, err := Load(use); err == nil || !strings.Contains(err.Error(), "is not a file (Docker makes a missing bind-mount source a folder") {
		t.Errorf("a folder: %v", err)
	}
	os.Remove(cfg)
	for _, mode := range []os.FileMode{0o644, 0o604, 0o660} {
		write(t, cfg, "", mode)
		_, err := Load(use)
		if err == nil || !strings.Contains(err.Error(), cfg+" is mode ") || !strings.Contains(err.Error(), "chmod 600 "+cfg+" (or 640 for its group) (Q391)") {
			t.Errorf("mode %o: %v", mode, err)
		}
	}
	write(t, cfg, "", 0o644)
	if _, err := Load(use); err == nil || !strings.Contains(err.Error(), "is mode 0644") {
		t.Errorf("0644 named: %v", err)
	}
	for _, mode := range []os.FileMode{0o600, 0o640, 0o400} { // 0640: the Agent's decrypted files with its secret group (Q391)
		write(t, cfg, "controlPlane:\n  pollInterval: 1m\n", mode)
		f, err := Load(use)
		if err != nil || f.Path != cfg || f.Values["controlPlane"]["pollInterval"] != "1m" {
			t.Errorf("mode %o: %+v %v", mode, f, err)
		}
	}
	write(t, cfg, "controlPlane:\n  pollIntervall: 1m\n", 0o600)
	if _, err := Load(use); err == nil || err.Error() != "settings file "+cfg+": line 2: controlPlane.pollIntervall: no such setting; did you mean pollInterval?" {
		t.Errorf("unknown key: %v", err)
	}
	if os.Geteuid() != 0 {
		write(t, cfg, "", 0)
		if _, err := Load(use); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("unreadable: %v", err)
		}
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"":                                   "",
		"null\n":                             "",
		"controlPlane:\n":                    "",
		"- a\n":                              "line 1: want the sections controlPlane:, sourceServer:, agent:",
		"controlPlane: [\n":                  "did not find expected node content",
		"agnet:\n  invite: x\n":              "line 1: agnet: no such section; did you mean agent?",
		"agent:\n\nagent:\n":                 "line 3: agent: the section is there twice",
		"agent: x\n":                         "line 1: agent: want its settings, key: value",
		"agent:\n  workdir: /w\n":            "line 2: agent.workdir: no such setting; did you mean workDir?",
		"agent:\n  invite: a\n  invite: b\n": "line 3: agent.invite: set twice",
		"agent:\n  invite: {a: b}\n":         "line 2: agent.invite: want a value, or a list of values",
		"agent:\n  workDirAllow: [[a]]\n":    "line 2: agent.workDirAllow: want a value, or a list of values",
		"sourceServer:\n  PollInterval: 1\n": "line 2: sourceServer.PollInterval: no such setting; did you mean logLevel?",
		"agent:\n  allow: x\n":               "line 2: agent.allow: want a list of entries, each with apps:",
		"agent:\n  allow:\n    - apps: [web]\n      sokcet: true\n":      "line 3: agent.allow: field sokcet not found",
		"agent:\n  allow:\n    - apps: [web]\n      privileged: often\n": "line 3: agent.allow: an entry: yaml: unmarshal errors",
	} {
		v, err := Parse([]byte(in))
		if want == "" {
			if err != nil || len(v["agent"]) != 0 || len(v["controlPlane"]) != 0 {
				t.Errorf("%q: %v %v", in, v, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %s", in, err, want)
		}
	}
	v, err := Parse([]byte(`# every process reads its own section
controlPlane:
  webhookSecret: "a b"
  pollInterval: 0
  trustedProxies: [10.0.0.1, 10.0.0.0/8]
sourceServer:
  addr: :9091
agent:
  invite:
  allowRoot: true
  allow:
    - apps: [traefik]
      socket: true
    - apps: ["*"]
      binds: [/srv/shared]
`))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[[2]string]string{
		{"controlPlane", "webhookSecret"}: "a b", {"controlPlane", "pollInterval"}: "0",
		{"controlPlane", "trustedProxies"}: "10.0.0.1,10.0.0.0/8", {"sourceServer", "addr"}: ":9091", {"agent", "allowRoot"}: "true",
		{"agent", "allow"}: `[{"apps":["traefik"],"socket":true},{"apps":["*"],"binds":["/srv/shared"]}]`,
	} {
		if v[k[0]][k[1]] != want {
			t.Errorf("%s.%s = %q, want %q", k[0], k[1], v[k[0]][k[1]], want)
		}
	}
	if _, ok := v["agent"]["invite"]; ok {
		t.Error("a key without a value is unset")
	}
}

func TestApply(t *testing.T) {
	f := &File{Values: map[string]map[string]string{"agent": {"controlPlane": "https://file", "invite": "x", "logLevel": "debug"},
		"controlPlane": {"addr": ":1"}}}
	got := map[string]string{"OMEGACD_AGENT_CONTROL_PLANE": "https://env", "OMEGACD_AGENT_INVITE": ""}
	set, err := f.Apply("agent", env(got), func(k, v string) error { got[k] = v; return nil })
	if err != nil || strings.Join(set, ",") != "invite,logLevel" {
		t.Fatalf("%v %v", set, err)
	}
	if got["OMEGACD_AGENT_CONTROL_PLANE"] != "https://env" || got["OMEGACD_AGENT_INVITE"] != "x" || got["OMEGACD_LOG_LEVEL"] != "debug" || got["OMEGACD_ADDR"] != "" {
		t.Errorf("the environment wins, an empty variable is unset, another section untouched: %v", got)
	}
	_, err = f.Apply("controlPlane", env(nil), func(string, string) error { return errors.New("no") })
	if err == nil || err.Error() != "OMEGACD_ADDR: no" {
		t.Errorf("setenv failing: %v", err)
	}
	_, err = f.Apply("agent", env(map[string]string{"OMEGACD_AGENT_ALLOW": `[{"apps":["*"],"privileged":true}]`}), func(string, string) error { return nil })
	if err == nil || err.Error() != "agent.allow is set in omegacd.yaml only: unset OMEGACD_AGENT_ALLOW" {
		t.Errorf("agent.allow from the environment: %v", err)
	}
	if s := section("agent").Settings; !slices.ContainsFunc(s, func(s Setting) bool { return s.Key == "allow" && s.Variable() == "omegacd.yaml only" }) {
		t.Error("agent.allow has no variable to show")
	}
}

func TestShow(t *testing.T) {
	secret := rand.Text()
	f := &File{Path: "/etc/omegacd/omegacd.yaml", Values: map[string]map[string]string{
		"controlPlane": {"webhookSecret": secret, "pollInterval": "1m", "addr": ":1", "trustedProxies": ""}}}
	var b strings.Builder
	if err := f.Show(&b, env(map[string]string{"OMEGACD_ADDR": ":2"}), ""); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{"# /etc/omegacd/omegacd.yaml\n", "controlPlane:\n", "  webhookSecret:", "••••", "# file\n",
		"  addr:", ":2", "# environment OMEGACD_ADDR\n", "# default\n",
		"sourceServer:\n", "agent:\n", "  invite:"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, secret) {
		t.Error("a secret shown")
	}
	b.Reset()
	if err := (&File{}).Show(&b, env(map[string]string{"OMEGACD_AGENT_INVITE": secret}), "agent"); err != nil {
		t.Fatal(err)
	}
	if s := b.String(); !strings.HasPrefix(s, "# no settings file: defaults and environment\nagent:\n") || strings.Contains(s, "\ncontrolPlane:\n") ||
		strings.Contains(s, secret) || !strings.Contains(s, "# environment OMEGACD_AGENT_INVITE") {
		t.Errorf("one section:\n%s", s)
	}
	if err := (&File{}).Show(&b, env(nil), "agents"); err == nil || err.Error() != "no section agents; did you mean agent?" {
		t.Errorf("unknown section: %v", err)
	}
	if err := (&File{}).Show(failing{}, env(nil), ""); err == nil {
		t.Error("a write failing")
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestKeys(t *testing.T) {
	if Key("agent", "DOCKER_HOST") != "dockerHost" || Key("agent", "OMEGACD_ADDR") != "" {
		t.Error("Key")
	}
	if SecretKeys != "^(webhookSecret|invite)$" {
		t.Errorf("SecretKeys = %s", SecretKeys)
	}
}

// Q395: the env files before omegacd.yaml are refused, not ignored
func TestLoadRefusesOldEnvFiles(t *testing.T) {
	sys, home := t.TempDir(), t.TempDir()
	defer func(s string) { System = s }(System)
	System = filepath.Join(sys, "omegacd.yaml")
	use := env(map[string]string{"HOME": home})
	for _, f := range []string{filepath.Join(sys, "agent.env"), filepath.Join(sys, "omegacd.env"), filepath.Join(home, ".config/omegacd/agent.env")} {
		write(t, f, "", 0o600)
		if _, err := Load(use); err == nil || err.Error() != f+" is no longer read (Q395): run install.sh again, or upgrade the package, which "+
			"moves its settings into omegacd.yaml; or move them yourself and delete it (README → Configuration)" {
			t.Errorf("%s: %v", f, err)
		}
		os.Remove(f)
	}
	if f, err := Load(env(nil)); err != nil || f.Path != "" {
		t.Errorf("none: %v", err)
	}
}
