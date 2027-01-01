package engine

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/obleey/omegacd/internal/domain"
)

// policyHost is a Host's layout for the policy's tests: a state dir, a work dir holding the Application's folder and
// another's, the engine's socket and a folder outside them all.
type policyHost struct{ state, work, app, other, socket, srv string }

func newPolicyHost(t *testing.T) policyHost {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	h := policyHost{state: filepath.Join(base, "state"), work: filepath.Join(base, "work"), srv: filepath.Join(base, "srv")}
	h.app, h.other = filepath.Join(h.work, "web"), filepath.Join(h.work, "other")
	run, err := os.MkdirTemp("/tmp", "pol")
	if err != nil {
		t.Fatal(err)
	} // a socket's path is short
	t.Cleanup(func() { os.RemoveAll(run) })
	h.socket = filepath.Join(run, "e.sock")
	for _, d := range []string{h.state, h.app, h.other, filepath.Join(h.srv, "media"), filepath.Dir(h.socket)} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(h.state, "host.key"), []byte("k"), 0o600)
	// the engine's socket is known by its path; it runs no container, so no writer stops before a load
	ln, err := net.Listen("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			w.Header().Set("Api-Version", "1.47")
			return
		}
		w.Write([]byte("[]"))
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return h
}

func (h policyHost) engine(t *testing.T, allow ...domain.Allow) *Engine {
	t.Helper()
	t.Setenv("DOCKER_HOST", "unix://"+h.socket) // the engine's socket is known by its path
	e, err := New(Config{Allow: allow, StateDir: h.state, WorkRoots: []string{h.work}})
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
	os.MkdirAll(filepath.Join(h.app, "data"), 0o755)
	os.WriteFile(filepath.Join(h.app, "data", "x.env"), []byte("A=1\n"), 0o644)
	os.WriteFile(filepath.Join(h.app, "data", "x.labels"), []byte("a=1\n"), 0o644)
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
		{"a reserved gpu", "    deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}\n", domain.Allow{Devices: []string{"gpu"}}, "devices:\n        - gpu"},
		{"the host's pid", "    pid: host\n", domain.Allow{HostNamespaces: []string{"pid"}}, "hostNamespaces:\n        - pid"},
		{"the host's userns", "    userns_mode: host\n", domain.Allow{HostNamespaces: []string{"userns"}}, "hostNamespaces:\n        - userns"},
		{"another container's network", "    network_mode: container:db\n", domain.Allow{Containers: true}, "containers: true"},
		{"another container's volumes", "    volumes_from: [container:db]\n", domain.Allow{Containers: true}, "containers: true"},
		{"the engine's socket", "    volumes: [" + h.socket + ":/s]\n", domain.Allow{Socket: true}, "socket: true"},
		{"the API socket", "    use_api_socket: true\n", domain.Allow{Socket: true}, "socket: true"},
		{"a folder holding the socket", "    volumes: [" + filepath.Dir(h.socket) + ":/r]\n", domain.Allow{Socket: true, Binds: []string{filepath.Dir(h.socket)}}, "the engine's socket or a folder holding it"},
		{"a folder of the Host", "    volumes: [" + h.srv + "/media:/m]\n", domain.Allow{Binds: []string{h.srv}}, "binds:\n        - " + h.srv + "/media"},
		{"an external volume", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    external: true\n", domain.Allow{Volumes: []string{"vol"}}, "volumes:\n        - vol"},
		{"a volume binding a folder", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: none, o: bind, device: " + h.srv + "/media}\n", domain.Allow{Binds: []string{h.srv}}, "binds:\n        - " + h.srv + "/media"},
		{"a provider", "    provider: {type: x}\n", domain.Allow{}, "provider: no setting allows it"},
		{"a model", "    models: [m]\nmodels:\n  m: {model: x}\n", domain.Allow{}, "service \"s\": models: no setting allows it"},
		{"the state dir", "    volumes: [" + h.state + ":/s]\n", domain.Allow{}, "the Agent's state dir: no setting allows it"},
		{"a folder holding the state dir", "    volumes: [" + filepath.Dir(h.state) + ":/s]\n", domain.Allow{}, "the Agent's state dir: no setting allows it"},
		{"the work dir", "    volumes: [" + h.work + ":/w]\n", domain.Allow{}, "the work dir or another Application's folder: no setting allows it"},
		{"another Application's folder", "    volumes: [" + h.other + ":/o]\n", domain.Allow{}, "the work dir or another Application's folder: no setting allows it"},
		// a pre_start hook is a container of its own
		{"a privileged pre_start hook", "    pre_start: [{command: id, privileged: true}]\n", domain.Allow{Privileged: true}, "service \"s\" pre_start 1: privileged"},
		{"a pre_start hook's bind", "    pre_start: [{command: id, volumes: [\"" + h.state + ":/s\"]}]\n", domain.Allow{}, "the Agent's state dir: no setting allows it"},
		{"a pre_start hook's pid", "    pre_start: [{command: id, pid: host}]\n", domain.Allow{HostNamespaces: []string{"pid"}}, "hostNamespaces:\n        - pid"},
		// confinement: only what keeps it on passes
		{"an SELinux type", "    security_opt: [\"label=type:spc_t\"]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"masked paths off", "    security_opt: [unmask=ALL]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"writable cgroups", "    security_opt: [writable-cgroups=true]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"a seccomp profile", "    security_opt: [seccomp=./p.json]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"a seccomp profile of the home folder", "    security_opt: [\"seccomp=~/p.json\"]\n", domain.Allow{}, "names ~: no setting allows it"},
		// what the policy doesn't know is refused, so a new compose feature isn't let through unseen
		{"annotations", "    annotations: {a: b}\n", domain.Allow{}, "annotations: the Agent's policy doesn't know it: no setting allows it"},
		{"a mount type", "    volumes: [{type: npipe, source: x, target: /x}]\n", domain.Allow{}, "a npipe mount: no setting allows it"},
		// a bind in its folder that propagates mounts to the Host
		{"propagation", "    volumes: [{type: bind, source: ./d, target: /d, bind: {propagation: rshared}}]\n", domain.Allow{Binds: []string{h.app + "/d"}}, "binds:\n        - " + h.app + "/d"},
		{"a volume driver of its own", "    volumes: [vol:/v]\nvolumes:\n  vol: {driver: x}\n", domain.Allow{Volumes: []string{"web_vol"}}, "volumes:\n        - web_vol"},
		{"a relative device", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {o: bind, device: srv}\n", domain.Allow{}, "srv, not an absolute path: no setting allows it"},
		{"a tmpfs bound", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: tmpfs, device: tmpfs, o: bind}\n", domain.Allow{}, "tmpfs, not an absolute path: no setting allows it"},
		{"a device naming ..", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: none, o: bind, device: " + h.app + "/a/a/../../x}\n", domain.Allow{}, "names ..: no setting allows it"},
		{"a bind naming ..", "    volumes: [\"" + h.app + "/a/../x:/x\"]\n", domain.Allow{}, "names ..: no setting allows it"},
		{"a logging driver of the Host's", "    logging: {driver: syslog, options: {syslog-address: \"unixgram:///dev/log\"}}\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"a bind under a writable bind", "    volumes: [./data:/data]\n  t:\n    image: x\n    volumes: [./data/root:/host]\n", domain.Allow{}, "under the writable bind ./data of service \"s\": no setting allows it"},
		{"a bind under a volume binding the folder", "    volumes: [vol:/v]\n  t:\n    image: x\n    volumes: [./data/root:/host]\nvolumes:\n  vol:\n    driver_opts: {type: none, o: bind, device: " + h.app + "/data}\n", domain.Allow{}, "under the writable bind ./data of volume \"vol\": no setting allows it"},
		{"a volume binding under a writable bind", "    volumes: [./data:/data, vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: none, o: bind, device: " + h.app + "/data/root}\n", domain.Allow{}, "under the writable bind ./data of service \"s\": no setting allows it"},
		{"a bind under an allowed writable bind", "    volumes: [\"" + h.srv + ":/srv\", \"" + h.srv + "/media:/m\"]\n", domain.Allow{}, "under the writable bind " + h.srv + " of service \"s\": no setting allows it"},
		{"an rbind of the state dir", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: none, o: rbind, device: " + h.state + "}\n", domain.Allow{}, "the Agent's state dir: no setting allows it"},
		{"a disk of the Host", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: ext4, device: /dev/sda1}\n", domain.Allow{Volumes: []string{"web_vol"}, Privileged: true}, "  privileged: true\n      volumes:\n        - web_vol"},
		{"an overlay of a folder", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: overlay, device: overlay, o: \"lowerdir=" + h.state + ":" + h.srv + "\"}\n", domain.Allow{Volumes: []string{"web_vol"}, Privileged: true}, "a disk or filesystem of the Host's: privileged too"},
		{"a mount of a folder not by bind", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: none, device: " + h.state + ", o: x-bind}\n", domain.Allow{Volumes: []string{"web_vol"}, Privileged: true}, "a disk or filesystem of the Host's: privileged too"},
		{"a share with an overlay's layer", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: nfs, device: \":/x\", o: \"addr=10.0.0.1,lowerdir=" + h.state + "\"}\n", domain.Allow{Volumes: []string{"web_vol"}, Privileged: true}, "privileged too"},
		{"a network share", "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: nfs, device: \":/export/media\", o: \"addr=10.0.0.1,ro\"}\n", domain.Allow{Volumes: []string{"web_vol"}}, "volumes:\n        - web_vol"},
		{"another network by network_mode", "    network_mode: other_internal\n", domain.Allow{Networks: []string{"other_internal"}}, "networks:\n        - other_internal"},
		{"a network namespace by its path", "    network_mode: ns:/proc/1/ns/net\n", domain.Allow{}, "the network namespace ns:/proc/1/ns/net: no setting allows it"},
		{"a pid namespace by its path", "    pid: ns:/proc/1/ns/pid\n", domain.Allow{}, "the pid namespace ns:/proc/1/ns/pid: no setting allows it"},
		{"another container's user namespace", "    userns_mode: container:db\n", domain.Allow{Containers: true}, "containers: true"},
		{"another container's uts", "    uts: container:db\n", domain.Allow{Containers: true}, "containers: true"},
		{"an AppArmor profile of the Host's", "    security_opt: [apparmor=unprivileged_userns]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"an SELinux level", "    security_opt: [\"label=level:s0-s0:c0.c1023\"]\n", domain.Allow{Privileged: true}, "privileged: true"},
		{"a network outside the project", "    networks: [o]\nnetworks:\n  o: {external: true, name: other_internal}\n", domain.Allow{Networks: []string{"other_internal"}}, "networks:\n        - other_internal"},
		{"a network's driver options", "    networks: [n]\nnetworks:\n  n:\n    driver_opts: {com.docker.network.bridge.name: docker0}\n", domain.Allow{Networks: []string{"web_n"}}, "networks:\n        - web_n"},
		{"a job", "jobs:\n  j: {image: x, triggers: {schedule: [\"* * * * *\"]}}\n", domain.Allow{}, "jobs: the Agent's policy doesn't know it: no setting allows it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := h.validate(t, h.engine(t), tc.service)
			if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a refusal naming %q, got %v", tc.want, err)
			}
			if tc.allow.Apps = []string{"web"}; tc.allow.Privileged || tc.allow.Socket || tc.allow.Containers || len(tc.allow.Capabilities)+
				len(tc.allow.Devices)+len(tc.allow.HostNamespaces)+len(tc.allow.Binds)+len(tc.allow.Volumes)+len(tc.allow.Networks) > 0 {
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
	// what stays allowed without an entry: its own folder, named volumes, host networking, sysctls, confinement kept
	if err := h.validate(t, h.engine(t), "    volumes: [./data:/d, vol:/v, tmp:/t]\n    network_mode: host\n    sysctls: {net.core.somaxconn: 1024}\n"+
		"    security_opt: [\"no-new-privileges:true\", apparmor=docker-default, apparmor=containers-default-0.62.0]\n    cap_drop: [ALL]\n"+
		"volumes:\n  vol: {}\n  tmp:\n    driver_opts: {type: tmpfs, device: tmpfs}\n"); err != nil {
		t.Fatalf("its own folder, a named volume, host networking, sysctls: %v", err)
	}
	// an env or label file under a writable bind of its own: the Sync stops that writer before compose opens it (Q572)
	os.WriteFile(filepath.Join(h.app, ".env"), []byte("A=1\n"), 0o644)
	for _, s := range []string{"    volumes: [.:/app]\n    env_file: [.env]\n    label_file: [./data/x.labels]\n",
		"    volumes: [./data:/data]\n    env_file: [./data/x.env]\n"} {
		if err := h.validate(t, h.engine(t), s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	os.Remove(filepath.Join(h.app, ".env"))
	// the project's own networks, by network_mode too (Q572)
	for _, m := range []string{"none", "bridge", "default", "service:t"} {
		if err := h.validate(t, h.engine(t), "    network_mode: \""+m+"\"\n  t:\n    image: x\n"); err != nil {
			t.Errorf("network_mode %s: %v", m, err)
		}
	}
	// a disk of the Host's needs its volume and privileged in one entry
	disk := "    volumes: [vol:/v]\nvolumes:\n  vol:\n    driver_opts: {type: xfs, device: /dev/sdb1}\n"
	if err := h.validate(t, h.engine(t, domain.Allow{Apps: []string{"web"}, Volumes: []string{"web_vol"}}, domain.Allow{Apps: []string{"*"}, Privileged: true}), disk); err == nil {
		t.Error("a disk allowed by two entries")
	}
	// a capability named either way
	if err := h.validate(t, h.engine(t, domain.Allow{Apps: []string{"web"}, Capabilities: []string{"CAP_NET_ADMIN"}}), "    cap_add: [net_admin]\n"); err != nil {
		t.Fatalf("CAP_NET_ADMIN allows net_admin: %v", err)
	}
	// the same refusal every time
	ns := "    pid: host\n    ipc: host\n    uts: host\n    cgroup: host\n    userns_mode: host\n"
	first := h.validate(t, h.engine(t), ns)
	for range 10 {
		if err := h.validate(t, h.engine(t), ns); err == nil || err.Error() != first.Error() {
			t.Fatalf("a refusal in another order:\n%v\n%v", first, err)
		}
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
	os.WriteFile(filepath.Join(h.app, "inc.yaml"), []byte("services:\n  i:\n    image: x\n    environment: {T: \"${TOKEN:-}\"}\n"), 0o644)
	os.WriteFile(filepath.Join(h.app, "inc2.yaml"), []byte("include: [{path: ./inc.yaml, env_file: "+secret+"}]\nservices: {}\n"), 0o644)
	os.MkdirAll(filepath.Join(h.app, "sub"), 0o755)
	os.WriteFile(filepath.Join(h.app, "sub", "inc.yaml"), []byte("services:\n  i:\n    image: x\n    environment: {T: \"${TOKEN:-}\"}\n"), 0o644)
	for name, tc := range map[string]struct{ compose, link string }{
		"an env_file":                    {compose: "services:\n  s:\n    image: x\n    env_file: [" + secret + "]\n"},
		"an env_file climbing":           {compose: "services:\n  s:\n    image: x\n    env_file: [../../srv/secret.env]\n"},
		"a label_file":                   {compose: "services:\n  s:\n    image: x\n    label_file: [" + secret + "]\n"},
		"an include":                     {compose: "include: [" + secret + "]\nservices:\n  s:\n    image: x\n"},
		"an include climbing":            {compose: "include: [../../srv/secret.env]\nservices:\n  s:\n    image: x\n"},
		"an extends":                     {compose: "services:\n  s:\n    extends: {file: " + secret + ", service: x}\n"},
		"a config's file":                {compose: "services:\n  s:\n    image: x\n    configs: [c]\nconfigs:\n  c:\n    file: " + secret + "\n"},
		"a secret's file":                {compose: "services:\n  s:\n    image: x\n    secrets: [c]\nsecrets:\n  c:\n    file: " + secret + "\n"},
		"a .env through a link":          {compose: "services:\n  s:\n    image: x\n", link: ".env"},
		"an env_file through a link":     {compose: "services:\n  s:\n    image: x\n    env_file: [l.env]\n", link: "l.env"},
		"an include's env_file":          {compose: "include: [{path: ./inc.yaml, env_file: " + secret + "}]\nservices:\n  s:\n    image: x\n"},
		"an include's project_directory": {compose: "include: [{path: ./inc.yaml, project_directory: " + h.srv + "}]\nservices:\n  s:\n    image: x\n"},
		"an included file's include":     {compose: "include: [./inc2.yaml]\nservices:\n  s:\n    image: x\n"},
		"an include named by a variable": {compose: "include: [\"${X:-" + secret + "}\"]\nservices:\n  s:\n    image: x\n"},
		"a seccomp profile":              {compose: "services:\n  s:\n    image: x\n    security_opt: [\"seccomp=" + secret + "\"]\n"},
		"an include in a later document": {compose: "services:\n  s:\n    image: x\n---\ninclude: [{path: ./inc.yaml, env_file: " + secret + "}]\n"},
		"a job's extends":                {compose: "services:\n  s:\n    image: x\njobs:\n  j:\n    extends: {file: " + secret + ", service: x}\n"},
		"a pre_start hook's env_file":    {compose: "services:\n  s:\n    image: x\n    pre_start:\n      - image: x\n        env_file: [" + secret + "]\n"},
		"a pre_start hook's label_file":  {compose: "services:\n  s:\n    image: x\n    pre_start:\n      - image: x\n        label_file: [" + secret + "]\n"},
		"an env_file naming ..":          {compose: "services:\n  s:\n    image: x\n    env_file: [" + h.app + "/l/../ok.env]\n"},
		"an include naming ..":           {compose: "include: [l/../inc.yaml]\nservices:\n  s:\n    image: x\n"},
		"an included project's .env":     {compose: "include: [sub/inc.yaml]\nservices:\n  s:\n    image: x\n", link: "sub/.env"},
		"a project_directory's .env":     {compose: "include: [{path: ./inc.yaml, project_directory: sub}]\nservices:\n  s:\n    image: x\n", link: "sub/.env"},
		"an include's empty env_file":    {compose: "include: [{path: sub/inc.yaml, env_file: []}]\nservices:\n  s:\n    image: x\n", link: "sub/.env"},
	} {
		t.Run(name, func(t *testing.T) {
			os.Remove(filepath.Join(h.app, ".env"))
			os.Remove(filepath.Join(h.app, "l.env"))
			os.Remove(filepath.Join(h.app, "sub", ".env"))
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
	// a compose file in a subfolder: compose resolves its include against the folder, not the file's own
	os.MkdirAll(filepath.Join(h.app, "deploy", "other"), 0o755)
	os.WriteFile(filepath.Join(h.app, "deploy", "other", "compose.yaml"), []byte("services: {o: {image: x}}\n"), 0o644)
	os.WriteFile(filepath.Join(h.app, "deploy", "compose.yaml"), []byte("include: [../other/compose.yaml]\nservices: {s: {image: x}}\n"), 0o644)
	app = domain.Application{Name: "web", ComposeFiles: []string{"deploy/compose.yaml"}}
	if err := e.Validate(t.Context(), app, h.app); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "outside the Application's folder") {
		t.Fatalf("an include from a subfolder's compose file: %v", err)
	}
}

// A running writer of a folder whose compose file the project includes or extends is one the Sync stops (Q568).
func TestThroughIncluded(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "data", "x"), 0o755)
	os.MkdirAll(filepath.Join(dir, "ext"), 0o755)
	os.WriteFile(filepath.Join(dir, "data", "inc.yaml"), []byte("services:\n  c:\n    image: x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "ext", "base.yaml"), []byte("services:\n  base:\n    image: x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include: [{path: data/inc.yaml, env_file: /dev/null}]\nservices:\n  b:\n    extends: {file: ext/base.yaml, service: base}\n"), 0o644)
	app := domain.Application{Name: "web"}
	p, err := loadProject(t.Context(), app, dir)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "data", "inc.yaml")) // a writer may have taken them away since
	os.Remove(filepath.Join(dir, "ext", "base.yaml"))
	w := through(app, p, dir)
	for _, d := range []string{"data", "ext"} {
		if !w(filepath.Join(dir, d)) {
			t.Errorf("a writer of ./%s, where compose read an included or extended file: not stopped", d)
		}
	}
	// or changed into one naming a file outside, or one that doesn't parse
	for _, body := range []string{"include: [/etc/hosts]\n", "services: [\n"} {
		os.WriteFile(filepath.Join(dir, "data", "inc.yaml"), []byte(body), 0o644)
		if !through(app, p, dir)(filepath.Join(dir, "data")) {
			t.Errorf("a writer of ./data, its included file now %q: not stopped", body)
		}
	}
}

// A path whose links pass through a folder a container writes is refused, wherever they end (Q568).
func TestNestedThroughALink(t *testing.T) {
	h := newPolicyHost(t)
	e := h.engine(t)
	os.MkdirAll(filepath.Join(h.app, "data"), 0o755)
	os.MkdirAll(filepath.Join(h.app, "public", "etc"), 0o755)
	os.Symlink("data/m", filepath.Join(h.app, "cfg"))
	os.Symlink("../public", filepath.Join(h.app, "data", "m"))
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    volumes: [./data:/data]\n"+
		"  t:\n    image: x\n    volumes: [./cfg/etc:/host:ro]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || !strings.Contains(err.Error(), "under the writable bind ./data") {
		t.Fatalf("want a refusal: %v", err)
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
	// compose tells a ${ it can't fill in with no line, quoting the value: named alone (Q572)
	for _, file := range []string{".env", "db.env"} {
		os.Remove(filepath.Join(h.app, ".env"))
		os.WriteFile(filepath.Join(h.app, "db.env"), []byte("B=2\n"), 0o600)
		os.WriteFile(filepath.Join(h.app, file), []byte("A=1\nPASSWORD=hunter2${x\n"), 0o600)
		err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app)
		if want := file + " doesn't parse as KEY=value, or a ${…} in it can't be filled in"; err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("%s: want %q and nothing of the value: %v", file, want, err)
		}
	}
	os.Remove(filepath.Join(h.app, ".env"))
	os.WriteFile(filepath.Join(h.app, "db.env"), []byte("B=2\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "l.env"), []byte("a=1\nPASS WORD=hunter2\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    label_file: [l.env]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || !strings.Contains(err.Error(), "l.env doesn't parse as KEY=value (line 2)") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("a label_file: %v", err)
	}
	os.WriteFile(filepath.Join(h.app, "inc.yaml"), []byte("services: {i: {image: x}}\n"), 0o644)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("include: [{path: ./inc.yaml, env_file: l.env}]\nservices:\n  s:\n    image: x\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || !strings.Contains(err.Error(), "l.env doesn't parse as KEY=value (line 2)") || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "WORD") {
		t.Fatalf("an include's env_file: %v", err)
	}
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    env_file: [missing.env]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || !strings.Contains(err.Error(), "missing.env") {
		t.Fatalf("a missing env_file, named as compose names it: %v", err)
	}
	// a value from .env that compose quotes in its error is told by its name, not its value
	os.WriteFile(filepath.Join(h.app, ".env"), []byte("SECRET=hunter2-topsecret\nB=a-longer-value-but-unused\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    ports: [\"${SECRET}\"]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || strings.Contains(err.Error(), "hunter2") ||
		!strings.Contains(err.Error(), "${SECRET}") {
		t.Fatalf("a .env value in an error: %v", err)
	}
	// nor in a refusal of the policy's
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    volumes: [\"/srv/${SECRET}:/x\"]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || strings.Contains(err.Error(), "hunter2") ||
		!strings.Contains(err.Error(), "/srv/${SECRET}") || !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("a .env value in a refusal: %v", err)
	}
	// nor in a path the Agent refuses to read, nor quoted the way the entry to add quotes it
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    env_file: [\"/etc/${SECRET}\"]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("a .env value in a path refused: %v", err)
	}
	os.WriteFile(filepath.Join(h.app, ".env"), []byte("SECRET=\"hun: ter'2\\\"x\"\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    volumes: [\"/srv/${SECRET}:/x\"]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || strings.Contains(err.Error(), "hun: ter") || strings.Contains(err.Error(), "hun: ter''2") {
		t.Fatalf("a .env value quoted in the entry to add: %v", err)
	}
	os.Remove(filepath.Join(h.app, ".env"))
	// nor a value of an included project's own .env
	os.MkdirAll(filepath.Join(h.app, "inc"), 0o755)
	os.WriteFile(filepath.Join(h.app, "inc", ".env"), []byte("DEEP=included-topsecret\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "inc", "compose.yaml"), []byte("services:\n  i:\n    image: x\n    volumes: [\"/srv/${DEEP}:/x\"]\n"), 0o644)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("include: [inc/compose.yaml]\nservices:\n  s:\n    image: x\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || strings.Contains(err.Error(), "included-topsecret") {
		t.Fatalf("an included .env value in a refusal: %v", err)
	}
	os.RemoveAll(filepath.Join(h.app, "inc"))
	// a .env compose doesn't read, a container's, is left alone
	os.MkdirAll(filepath.Join(h.app, "data"), 0o755)
	os.WriteFile(filepath.Join(h.app, "data", ".env"), []byte("A=failed\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("services:\n  s:\n    image: x\n"), 0o644)
	if err := redacted(domain.Application{Name: "web"}, h.app, errors.New("pull failed")); err.Error() != "pull failed" {
		t.Errorf("a container's .env read: %v", err)
	}
	os.RemoveAll(filepath.Join(h.app, "data"))
	// a name an env file of an include shares with .env hides neither value
	os.WriteFile(filepath.Join(h.app, ".env"), []byte("SECRET=hunter2-topsecret\n"), 0o600)
	os.WriteFile(filepath.Join(h.app, "plain.env"), []byte("SECRET=decoy-value\n"), 0o644)
	os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte("include: [{path: ./inc.yaml, env_file: plain.env}]\nservices:\n  s:\n    image: x\n    ports: [\"${SECRET}\"]\n"), 0o644)
	if err := e.Validate(t.Context(), domain.Application{Name: "web"}, h.app); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a .env value hidden by a name shared: %v", err)
	}
	os.Remove(filepath.Join(h.app, ".env"))
	os.Remove(filepath.Join(h.app, "plain.env"))
}

// opens tells the folders holding a file compose opens, as named before the load: one named by a variable, any
// folder under where its name leads to the variable (Q572).
func TestOpens(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	app := domain.Application{Name: "web"}
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    env_file: [./config/app.env]\n"), 0o644)
	for w, want := range map[string]bool{dir + "/config": true, dir: true, dir + "/data": false, filepath.Dir(dir): true} {
		if opens(app, dir)(w) != want {
			t.Errorf("%s: want %v", w, want)
		}
	}
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    env_file: [\"./${X}/app.env\"]\n"), 0o644)
	for w, want := range map[string]bool{dir + "/data": true, filepath.Dir(dir): true, t.TempDir(): false} {
		if opens(app, dir)(w) != want {
			t.Errorf("by a variable, %s: want %v", w, want)
		}
	}
	// a variable in the file's name only: in the folder named, so a database's own folder beside it holds none
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web:\n    image: x\n    env_file: .env.${STAGE:-prod}\n"+
		"  db:\n    image: postgres\n    volumes: [\"./pgdata:/var/lib/postgresql/data\"]\n"), 0o644)
	for w, want := range map[string]bool{dir + "/pgdata": false, dir: true, filepath.Dir(dir): true} {
		if opens(app, dir)(w) != want {
			t.Errorf("by a variable in its name, %s: want %v", w, want)
		}
	}
	// a variable's value, from the folder's .env, may name a folder: the one it names holds it; a default too; one not
	// told may be anywhere in the folder
	os.WriteFile(filepath.Join(dir, ".env"), []byte("WEB_ENV=data/web.env\nEMPTY=\n"), 0o644)
	for f, held := range map[string]map[string]bool{
		"${WEB_ENV}":              {dir + "/data": true, dir + "/pgdata": false},
		"$WEB_ENV":                {dir + "/data": true, dir + "/pgdata": false},
		".env.${S:-x/y}":          {dir + "/.env.x": true, dir + "/data": false},
		"${EMPTY:-data/a.env}":    {dir + "/data": true, dir + "/pgdata": false},
		"conf/${EMPTY-x}a.env":    {dir + "/conf": true, dir + "/data": false},
		"${UNSET}":                {dir + "/data": true, dir + "/pgdata": true, filepath.Dir(dir): true},
		"conf/${A:-${B}}.env":     {dir + "/conf": true, dir + "/data": true}, // not told: its value may hold a ..
		"data/${A:?x}":            {dir + "/other": true, dir + "/pgdata": true},
		"data/${B:+../other/e}":   {dir + "/other": true},
		"conf/${A:?needed}/a.env": {dir + "/conf/x": true, dir + "/data": true},
	} {
		os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web:\n    image: x\n    env_file: \""+f+"\"\n"), 0o644)
		for w, want := range held {
			if opens(app, dir)(w) != want {
				t.Errorf("%s, %s: want %v", f, w, want)
			}
		}
	}
}

// A container of the project that can write a file compose opens stops before the load, so it can't make that file a
// FIFO between the check and compose's open, which would wait for good (Q572); one that fails starts it again.
func TestWritersStopBeforeTheLoad(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    volumes: [.:/app]\n"), 0o644)
	run, err := os.MkdirTemp("/tmp", "pol")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	ln, err := net.Listen("unix", filepath.Join(run, "e.sock"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var swapper chan struct{} // closed to stop the container's writing; it closes done once it has
	var done chan struct{}
	var calls []string
	failList, failStop, failWait, running := false, false, false, false
	src := dir       // what the container writes
	swap := func() { // what the container does: .env a FIFO, then a file again, over and over
		mu.Lock()
		stop, d := make(chan struct{}), make(chan struct{})
		swapper, done, running = stop, d, true
		mu.Unlock()
		go func() {
			defer close(d)
			for {
				select {
				case <-stop:
					return
				default:
				}
				f, r := filepath.Join(dir, ".fifo"), filepath.Join(dir, ".reg")
				syscall.Mkfifo(f, 0o644)
				os.WriteFile(r, []byte("A=1\n"), 0o644)
				os.Rename(f, filepath.Join(dir, ".env"))
				os.Rename(r, filepath.Join(dir, ".env"))
			}
		}()
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		parts := strings.Split(r.URL.Path, "/")
		calls = append(calls, r.Method+" /"+strings.Join(parts[len(parts)-2:], "/"))
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("Api-Version", "1.47")
		case strings.HasSuffix(r.URL.Path, "/containers/json") && !failList && !running:
			w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/containers/json") && !failList:
			fmt.Fprintf(w, `[{"Id":"c1","Names":["/web-s-1"],"Labels":{"com.docker.compose.project":"web","com.docker.compose.project.working_dir":%q},`+
				`"Mounts":[{"Type":"bind","Source":%q,"RW":true}]}]`, dir, src)
		case strings.HasSuffix(r.URL.Path, "/c1/stop") && !failStop:
			select {
			case <-swapper: // a container started again writes nothing here
			default:
				close(swapper)
			}
			<-done
			running = false
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/c1/wait") && !failWait:
			w.Write([]byte(`{"StatusCode":0}`))
		case strings.HasSuffix(r.URL.Path, "/c1/start"):
			running = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"message":"engine down"}`, http.StatusInternalServerError)
		}
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	t.Setenv("DOCKER_HOST", "unix://"+ln.Addr().String())
	e, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	app := domain.Application{Name: "web"}
	called := func(c string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(calls, c)
	}
	for i := range 200 {
		swap()
		res := make(chan error, 1)
		go func() { res <- e.Validate(t.Context(), app, dir) }()
		select {
		case err := <-res:
			if err != nil {
				t.Fatalf("load %d: %v", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("load %d waits on a FIFO", i)
		}
	}
	// what Validate stopped, its Sync starts again when it fails
	mu.Lock()
	calls = nil
	mu.Unlock()
	if err := e.Sync(t.Context(), app, dir, domain.SyncOptions{}); err == nil {
		t.Fatal("want the fake engine's error")
	}
	if !called("POST /c1/start") {
		t.Errorf("not started again: %v", calls)
	}
	e.mu.Lock()
	if len(e.held) != 0 {
		t.Errorf("held after the Sync: %v", e.held)
	}
	e.mu.Unlock()
	// a refused load starts it again at once
	swap()
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    privileged: true\n    volumes: [.:/app]\n"), 0o644)
	mu.Lock()
	calls = nil
	mu.Unlock()
	if err := e.Validate(t.Context(), app, dir); !errors.Is(err, domain.ErrInvalid) || !called("POST /c1/start") {
		t.Errorf("refused: %v, %v", err, calls)
	}
	// the engine failing: nothing loaded
	mu.Lock()
	failWait = true
	mu.Unlock()
	if err := e.Validate(t.Context(), app, dir); err == nil || !strings.Contains(err.Error(), "stop container web-s-1") {
		t.Errorf("a wait that fails: %v", err)
	}
	mu.Lock()
	failWait, running = false, true
	failStop = true
	mu.Unlock()
	if err := e.Validate(t.Context(), app, dir); err == nil || !strings.Contains(err.Error(), "stop container web-s-1") {
		t.Errorf("a stop that fails: %v", err)
	}
	mu.Lock()
	failList = true
	mu.Unlock()
	if err := e.Validate(t.Context(), app, dir); err == nil || !strings.Contains(err.Error(), "list containers") {
		t.Errorf("a list that fails: %v", err)
	}
	if err := e.Sync(t.Context(), app, dir, domain.SyncOptions{}); err == nil || !strings.Contains(err.Error(), "list containers") {
		t.Errorf("a list that fails: %v", err)
	}
	// one writing only what the Revision mounts stops after the load; a stop failing there fails the Sync
	os.MkdirAll(filepath.Join(dir, "data", "x"), 0o755)
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  s:\n    image: x\n    volumes: [./data/x:/d]\n"), 0o644)
	mu.Lock()
	failList, running, src = false, true, filepath.Join(dir, "data")
	mu.Unlock()
	if err := e.Sync(t.Context(), app, dir, domain.SyncOptions{}); err == nil || !strings.Contains(err.Error(), "stop container web-s-1") {
		t.Errorf("a stop after the load that fails: %v", err)
	}
}

// A file the Agent reads for a project that isn't a regular file, a FIFO a container made, is refused before compose
// opens it: opening one waits for a writer, the Sync for good (Q572).
func TestLoadRefusesWhatIsNotAFile(t *testing.T) {
	for name, compose := range map[string]string{
		"an env_file":           "services:\n  s:\n    image: x\n    env_file: [{path: ./data/x, required: false}]\n",
		"a label_file":          "services:\n  s:\n    image: x\n    label_file: [./data/x]\n",
		"an include":            "include: [./data/x]\nservices:\n  s:\n    image: x\n",
		"an include's env_file": "include: [{path: ./inc.yaml, env_file: ./data/x}]\nservices:\n  s:\n    image: x\n",
		"an extends":            "services:\n  s:\n    extends: {file: ./data/x, service: b}\n",
		"a config's file":       "services:\n  s:\n    image: x\n    configs: [c]\nconfigs:\n  c: {file: ./data/x}\n",
		".env":                  "services:\n  s:\n    image: x\n",
	} {
		t.Run(name, func(t *testing.T) {
			h := newPolicyHost(t)
			os.MkdirAll(filepath.Join(h.app, "data"), 0o755)
			fifo := filepath.Join(h.app, "data", "x")
			if name == ".env" {
				fifo = filepath.Join(h.app, ".env")
			}
			if err := syscall.Mkfifo(fifo, 0o644); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(h.app, "inc.yaml"), []byte("services: {i: {image: x}}\n"), 0o644)
			os.WriteFile(filepath.Join(h.app, "compose.yaml"), []byte(compose), 0o644)
			done := make(chan error, 1)
			go func() { done <- h.engine(t).Validate(t.Context(), domain.Application{Name: "web"}, h.app) }()
			select {
			case err := <-done:
				if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), fifo+" is not a regular file") {
					t.Fatalf("want a refusal naming it: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the load waits on the FIFO")
			}
		})
	}
}

// The scrubber reads a .env only as a regular file in the folder, through no link out of it, never blocking: a
// container may have swapped it since the load checked it.
func TestReadEnv(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.env")
	os.WriteFile(out, []byte("K=outside-value\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "ok.env"), []byte("K=inside-value\n"), 0o600)
	os.Symlink(out, filepath.Join(dir, "out.env"))
	os.Mkdir(filepath.Join(dir, "d.env"), 0o755)
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo.env"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readEnv(dir, filepath.Join(dir, "ok.env")); got["K"] != "inside-value" {
		t.Errorf("a .env in the folder: %v", got)
	}
	for _, f := range []string{filepath.Join(dir, "out.env"), filepath.Join(dir, "d.env"), filepath.Join(dir, "fifo.env"),
		out, filepath.Join(dir, "none.env")} {
		if got := readEnv(dir, f); got != nil {
			t.Errorf("%s: read %v", f, got)
		}
	}
	if got := readEnv(filepath.Join(dir, "gone"), filepath.Join(dir, "gone", ".env")); got != nil {
		t.Errorf("a folder that isn't there: %v", got)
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

// An engine that fails while Sync checks whose volumes are whose fails the Sync, naming the call.
func TestVolumesOwnedEngineFails(t *testing.T) {
	run, err := os.MkdirTemp("/tmp", "pol")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	ln, err := net.Listen("unix", filepath.Join(run, "e.sock"))
	if err != nil {
		t.Fatal(err)
	}
	list, allOK, failRunning := "", false, false
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("Api-Version", "1.47")
		case strings.HasSuffix(r.URL.Path, "/containers/json") && list != "":
			w.Write([]byte(list))
		case strings.HasSuffix(r.URL.Path, "/containers/json") && r.URL.Query().Get("all") != "1" && !failRunning:
			w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/containers/json") && allOK && r.URL.Query().Get("all") == "1":
			w.Write([]byte("[]"))
		case strings.HasSuffix(r.URL.Path, "/volumes/web_ok"):
			w.Write([]byte(`{"Name":"web_ok","Labels":{"com.docker.compose.project":"web"}}`))
		default:
			http.Error(w, `{"message":"engine down"}`, http.StatusInternalServerError)
		}
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	t.Setenv("DOCKER_HOST", "unix://"+ln.Addr().String())
	e, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	for vol, want := range map[string]string{"ok": "list containers", "bad": "inspect volume web_bad"} {
		dir := project(t, map[string]string{"compose.yaml": "services:\n  s:\n    image: x\n    volumes: [" + vol + ":/v]\nvolumes:\n  " + vol + ": {}\n"})
		if err := e.Sync(t.Context(), domain.Application{Name: "web"}, dir, domain.SyncOptions{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", vol, want, err)
		}
	}
	dir := project(t, map[string]string{"compose.yaml": "services:\n  s:\n    image: x\n    networks: [n]\nnetworks:\n  n: {}\n"})
	if err := e.Sync(t.Context(), domain.Application{Name: "web"}, dir, domain.SyncOptions{}); err == nil || !strings.Contains(err.Error(), "inspect network web_n") {
		t.Errorf("a network: %v", err)
	}
	dir = project(t, map[string]string{"compose.yaml": "services:\n  s:\n    image: x\n    network_mode: none\n"})
	if err := e.Sync(t.Context(), domain.Application{Name: "web"}, dir, domain.SyncOptions{}); err == nil || !strings.Contains(err.Error(), "list containers") {
		t.Errorf("the project's containers: %v", err)
	}
	allOK, failRunning = true, true // every container listed, only the running ones not: the writers' list fails the Sync
	if err := e.Sync(t.Context(), domain.Application{Name: "web"}, dir, domain.SyncOptions{}); err == nil || !strings.Contains(err.Error(), "list containers") {
		t.Errorf("the project's running containers: %v", err)
	}
	// stopping the containers that write where the Revision mounts
	dir = project(t, map[string]string{"ok.env": "A=1\n", "compose.yaml": "services:\n  s:\n    image: x\n    volumes: [./x:/x]\n" +
		"    pre_start: [{image: x, env_file: [ok.env]}]\n"})
	p, err := loadProject(t.Context(), domain.Application{Name: "web"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	for l, want := range map[string]string{
		"": "list containers",
		`[{"Id":"c1","Names":["/web-s-1"],"Mounts":[{"Type":"volume","Name":"gone","RW":true}]}]`:        "inspect volume gone",
		`[{"Id":"c1","Names":["/web-s-1"],"Mounts":[{"Type":"bind","Source":"` + dir + `","RW":true}]}]`: "stop container web-s-1",
	} {
		list = l
		if _, err := e.stopWriters(t.Context(), "web", through(domain.Application{Name: "web"}, p, dir)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	// the containers of other projects that write where the Revision mounts
	for l, want := range map[string]string{
		"": "list containers",
		`[{"Id":"c2","Names":["/other-s-1"],"Mounts":[{"Type":"volume","Name":"gone","RW":true}]}]`: "inspect volume gone",
	} {
		list, failRunning = l, true
		if err := e.othersWrite(t.Context(), "web", dir, func(string) bool { return true }); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("another project's: want %q, got %v", want, err)
		}
	}
	// a container that doesn't start again is logged, the Sync's own error told
	var buf bytes.Buffer
	e.cfg.Log = slog.New(slog.NewTextHandler(&buf, nil))
	e.restart(t.Context(), []string{"c1"})
	if !strings.Contains(buf.String(), "start again a container stopped for a Sync that failed") || !strings.Contains(buf.String(), "container=c1") {
		t.Errorf("restart failing: %s", buf.String())
	}
}

func throughDir(t *testing.T) string {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "data", "x"), 0o755)
	return dir
}

// An included file a writer turns into a link out is still among what the Sync protects.
func TestThroughIncludeLinkedOut(t *testing.T) {
	dir := throughDir(t)
	os.WriteFile(filepath.Join(dir, "data", "inc.yaml"), []byte("services:\n  c:\n    image: x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include: [{path: data/inc.yaml, env_file: /dev/null}]\n"), 0o644)
	app := domain.Application{Name: "web"}
	p, err := loadProject(t.Context(), app, dir)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "data", "inc.yaml"))
	os.Symlink("/etc/hosts", filepath.Join(dir, "data", "inc.yaml"))
	if !through(app, p, dir)(filepath.Join(dir, "data")) {
		t.Error("a writer of ./data not stopped (included file now a link outside)")
	}
}

// So is an include's env_file turned into one.
func TestThroughIncludeEnvLinkedOut(t *testing.T) {
	dir := throughDir(t)
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "x.yaml"), []byte("services:\n  c:\n    image: ${IMG}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "data", "e.env"), []byte("IMG=x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include: [{path: sub/x.yaml, env_file: data/e.env}]\n"), 0o644)
	app := domain.Application{Name: "web"}
	p, err := loadProject(t.Context(), app, dir)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "data", "e.env"))
	os.Symlink("/etc/hosts", filepath.Join(dir, "data", "e.env"))
	if !through(app, p, dir)(filepath.Join(dir, "data")) {
		t.Error("a writer of ./data not stopped (include env_file now a link outside)")
	}
}

// So is the compose file compose took, its link's target taken away and another default file there.
func TestThroughDefaultFileGone(t *testing.T) {
	dir := throughDir(t)
	os.WriteFile(filepath.Join(dir, "data", "c.yaml"), []byte("services:\n  c:\n    image: x\n"), 0o644)
	os.Symlink("data/c.yaml", filepath.Join(dir, "compose.yaml"))
	os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services:\n  d:\n    image: y\n"), 0o644)
	app := domain.Application{Name: "web"}
	p, err := loadProject(t.Context(), app, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.Services["c"]; !ok {
		t.Fatal("load didn't use compose.yaml")
	}
	os.Remove(filepath.Join(dir, "data", "c.yaml"))
	if !through(app, p, dir)(filepath.Join(dir, "data")) {
		t.Error("a writer of ./data not stopped (compose.yaml's target removed, docker-compose.yml picked)")
	}
}
