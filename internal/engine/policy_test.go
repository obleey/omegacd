package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/obleey/omegacd/internal/domain"
)

// policyHost is a Host's layout for the policy's tests: a state dir, a work dir holding the Application's folder and
// another's, the engine's socket and a folder outside them all.
type policyHost struct{ state, work, app, other, socket, srv string }

func newPolicyHost(t *testing.T) policyHost {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	h := policyHost{state: filepath.Join(base, "state"), work: filepath.Join(base, "work"), srv: filepath.Join(base, "srv")}
	h.app, h.other, h.socket = filepath.Join(h.work, "web"), filepath.Join(h.work, "other"), filepath.Join(base, "run", "e.sock")
	for _, d := range []string{h.state, h.app, h.other, filepath.Join(h.srv, "media"), filepath.Dir(h.socket)} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(h.state, "host.key"), []byte("k"), 0o600)
	os.WriteFile(h.socket, nil, 0o600) // the engine's socket is known by its path
	return h
}

func (h policyHost) engine(t *testing.T, allow ...domain.Allow) *Engine {
	t.Helper()
	e, err := New(Config{Allow: allow, StateDir: h.state, WorkRoots: []string{h.work}, Socket: h.socket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func (h policyHost) validate(t *testing.T, e *Engine, service string) error {
	t.Helper()
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n"+service), 0o644)
	return e.Validate(t.Context(), domain.Application{Name: "web"}, h.app)
}

// Q552, Q556, Q568: what a project may use beyond its own folder is refused unless the Host's settings allow it for
// that Application; the refusal names the entry that would allow it. Some things no entry allows.
func TestPolicy(t *testing.T) {
	h := newPolicyHost(t)
	for _, tc := range []struct {
		name, service string
		allow         domain.Allow // what allows it; zero: nothing does
		want          string       // in the refusal
	}{
		{"privileged", "    privileged: true\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"a privileged hook", "    post_start: [{command: id, privileged: true}]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"another runtime", "    runtime: runsc\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"a cgroup parent", "    cgroup_parent: /x\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"confinement off", "    security_opt: [apparmor=unconfined]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"a capability", "    cap_add: [NET_ADMIN]\n", domain.Allow{Capabilities: []string{"NET_ADMIN"}}, "capabilities:\n        - NET_ADMIN"},
		{"a device", "    devices: [/dev/net/tun]\n", domain.Allow{Devices: []string{"/dev/net/tun"}}, "devices:\n        - /dev/net/tun"},
		{"device rules", "    device_cgroup_rules: ['c 1:3 mr']\n", domain.Allow{Devices: []string{"*"}}, "devices:\n        - '*'"},
		{"a gpu", "    gpus: all\n", domain.Allow{Devices: []string{"gpu"}}, "devices:\n        - gpu"},
		{"the host's pid", "    pid: host\n", domain.Allow{HostNamespaces: []string{"pid"}}, "hostNamespaces:\n        - pid"},
		{"the host's userns", "    userns_mode: host\n", domain.Allow{HostNamespaces: []string{"userns"}}, "hostNamespaces:\n        - userns"},
		{"another container's network", "    network_mode: container:db\n", domain.Allow{Containers: true}, "containers: true"},
		{"another container's volumes", "    volumes_from: [container:db]\n", domain.Allow{Containers: true}, "containers: true"},
		{"the engine's socket", "    volumes: [" + h.socket + ":/s]\n", domain.Allow{Socket: true}, "socket: true"},
		{"the API socket", "    use_api_socket: true\n", domain.Allow{Socket: true}, "socket: true"},
		{"a folder holding the socket", "    volumes: [" + filepath.Dir(h.socket) + ":/r]\n", domain.Allow{Socket: true, Binds: []string{filepath.Dir(h.socket)}}, "holding the engine's socket"},
		{"a folder of the Host", "    volumes: [" + h.srv + "/media:/m]\n", domain.Allow{Binds: []string{h.srv}}, "binds:\n        - " + h.srv + "/media"},
		{"an external volume", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    external: true\n", domain.Allow{Volumes: []string{"vol"}}, "volumes:\n        - vol"},
		{"a volume binding a folder", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: none, o: bind, device: " + h.srv + "/media}\n", domain.Allow{Binds: []string{h.srv}}, "binds:\n        - " + h.srv + "/media"},
		{"a provider", "    provider: {type: x}\n", domain.Allow{}, "provider: no setting allows it"},
		{"a model", "    models: [m]\nmodels:\n  m: {model: x}\n", domain.Allow{}, "service \"s\": models: no setting allows it"},
		{"the state dir", "    volumes: [" + h.state + ":/s]\n", domain.Allow{}, "the Agent's state dir: no setting allows it"},
		{"a folder holding the state dir", "    volumes: [" + filepath.Dir(h.state) + ":/s]\n", domain.Allow{}, "the Agent's state dir: no setting allows it"},
		{"the work dir", "    volumes: [" + h.work + ":/w]\n", domain.Allow{}, "the work dir or another Application's folder: no setting allows it"},
		{"another Application's folder", "    volumes: [" + h.other + ":/o]\n", domain.Allow{}, "the work dir or another Application's folder: no setting allows it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := h.validate(t, h.engine(t), tc.service)
			if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a refusal naming %q, got %v", tc.want, err)
			}
			if tc.allow.Apps = []string{"web"}; tc.allow.Privileged || tc.allow.Socket || tc.allow.Containers || len(tc.allow.Capabilities)+
				len(tc.allow.Devices)+len(tc.allow.HostNamespaces)+len(tc.allow.Binds)+len(tc.allow.Volumes) > 0 {
				if err := h.validate(t, h.engine(t, tc.allow), tc.service); err != nil {
					t.Fatalf("allowed: %v", err)
				}
				other := tc.allow
				other.Apps = []string{"another"}
				if err := h.validate(t, h.engine(t, other), tc.service); err == nil {
					t.Fatal("allowed for another Application")
				}
			} else if err := h.validate(t, h.engine(t, domain.Allow{Apps: []string{"*"}, Privileged: true, Socket: true, Binds: []string{"/"}}), tc.service); err == nil {
				t.Fatal("allowed by an entry")
			}
		})
	}
	// what stays allowed without an entry: its own folder, named volumes, host networking, sysctls
	os.MkdirAll(filepath.Join(h.app, "data"), 0o755)
	if err := h.validate(t, h.engine(t), "    volumes: [./data:/d, vol:/v]\n    network_mode: host\n    sysctls: {net.core.somaxconn: 1024}\nvolumes:\n  vol: {}\n"); err != nil {
		t.Fatalf("its own folder, a named volume, host networking, sysctls: %v", err)
	}
	// an entry for every Application, and the whole refusal at once
	err := h.validate(t, h.engine(t), "    privileged: true\n    cap_add: [SYS_ADMIN]\n")
	if err == nil || !strings.Contains(err.Error(), "  allow:\n    - apps: [web]\n      privileged: true\n      capabilities:\n        - SYS_ADMIN") {
		t.Fatalf("the entry to add: %v", err)
	}
	if err := h.validate(t, h.engine(t, domain.Allow{Apps: []string{"*"}, Privileged: true, Capabilities: []string{"SYS_ADMIN"}}), "    privileged: true\n    cap_add: [SYS_ADMIN]\n"); err != nil {
		t.Fatalf("for every Application: %v", err)
	}
}

// Q556, D7: every file the Agent reads for a project is inside its folder, whatever the project names; what's outside
// is refused before it is read, and nothing of it is told.
func TestLoadReadsOnlyTheFolder(t *testing.T) {
	h := newPolicyHost(t)
	e := h.engine(t, domain.Allow{Apps: []string{"*"}, Binds: []string{"/"}, Privileged: true})
	secret := filepath.Join(h.srv, "secret.env")
	os.WriteFile(secret, []byte("TOKEN=hush\nservices: {}\n"), 0o644)
	os.WriteFile(filepath.Join(h.app, "ok.env"), []byte("A=1\n"), 0o644)
	for name, tc := range map[string]struct{ compose, link string }{
		"an env_file":                {compose: "services:\n  s:\n    image: x\n    env_file: [" + secret + "]\n"},
		"an env_file climbing":       {compose: "services:\n  s:\n    image: x\n    env_file: [../../srv/secret.env]\n"},
		"a label_file":               {compose: "services:\n  s:\n    image: x\n    label_file: [" + secret + "]\n"},
		"an include":                 {compose: "include: [" + secret + "]\nservices:\n  s:\n    image: x\n"},
		"an include climbing":        {compose: "include: [../../srv/secret.env]\nservices:\n  s:\n    image: x\n"},
		"an extends":                 {compose: "services:\n  s:\n    extends: {file: " + secret + ", service: x}\n"},
		"a config's file":            {compose: "services:\n  s:\n    image: x\n    configs: [c]\nconfigs:\n  c:\n    file: " + secret + "\n"},
		"a secret's file":            {compose: "services:\n  s:\n    image: x\n    secrets: [c]\nsecrets:\n  c:\n    file: " + secret + "\n"},
		"a .env through a link":      {compose: "services:\n  s:\n    image: x\n", link: ".env"},
		"an env_file through a link": {compose: "services:\n  s:\n    image: x\n    env_file: [l.env]\n", link: "l.env"},
	} {
		t.Run(name, func(t *testing.T) {
			os.Remove(filepath.Join(h.app, ".env"))
			os.Remove(filepath.Join(h.app, "l.env"))
			if tc.link != "" {
				os.Symlink(secret, filepath.Join(h.app, tc.link))
			}
			os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte(tc.compose), 0o644)
			err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app)
			if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "outside the Application's folder") || strings.Contains(err.Error(), "hush") {
				t.Fatalf("want a refusal, nothing of the file told: %v", err)
			}
		})
	}
	os.Remove(filepath.Join(h.app, ".env"))
	os.Remove(filepath.Join(h.app, "l.env"))
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    env_file: [ok.env]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err != nil {
		t.Fatalf("a file in its folder: %v", err)
	}
	app := domain.Application{Name: "web", ComposeFiles: []string{"../other/compose.yaml"}}
	os.WriteFile(filepath.Join(h.other, "compose.yaml"), []byte("services:\n  s:\n    image: x\n"), 0o644)
	if err := e.Validate(t.Context(), app, h.app); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "outside the Application's folder") {
		t.Fatalf("a compose file outside: %v", err)
	}
}

// C4: a .env or env_file that doesn't parse is named with its line, never with what's on it: it may be a secret.
func TestLoadTellsNoValue(t *testing.T) {
	h := newPolicyHost(t)
	e := h.engine(t)
	for name, tc := range map[string]struct{ file, want string }{
		".env":     {".env", ".env doesn't parse as KEY=value (line 2)"},
		"env_file": {"db.env", "db.env doesn't parse as KEY=value (line 2)"},
	} {
		t.Run(name, func(t *testing.T) {
			os.Remove(filepath.Join(h.app, ".env"))
			os.WriteFile(filepath.Join(h.app, tc.file), []byte("A=1\nPASS WORD=hunter2\n"), 0o600)
			os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    env_file: [db.env]\n"), 0o644)
			if tc.file == ".env" {
				os.WriteFile(filepath.Join(h.app, "db.env"), []byte("B=2\n"), 0o600)
			}
			err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "WORD") {
				t.Fatalf("want %q and nothing of the line: %v", tc.want, err)
			}
		})
	}
	os.WriteFile(filepath.Join(h.app, "db.env"), []byte("B=2\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "l.env"), []byte("a=1\nPASS WORD=hunter2\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    label_file: [l.env]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || !strings.Contains(err.Error(), "l.env doesn't parse as KEY=value (line 2)") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("a label_file: %v", err)
	}
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    env_file: [missing.env]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || !strings.Contains(err.Error(), "missing.env") {
		t.Fatalf("a missing env_file, named as compose names it: %v", err)
	}
}

// The policy knows the engine's socket by the endpoint the Agent connects to; one that isn't a socket file, none.
func TestEngineSocket(t *testing.T) {
	for host, want := range map[string]string{"unix:///nowhere/e.sock": "/nowhere/e.sock", "tcp://127.0.0.1:2375": ""} {
		t.Setenv("DOCKER_HOST", host)
		e, err := New(Config{})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.socket(); got != want {
			t.Errorf("%s: %q, want %q", host, got, want)
		}
		e.Close()
	}
}
