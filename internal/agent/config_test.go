package agent

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/obleey/omegacd/internal/config"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigDefaults(t *testing.T) {
	for name, tc := range map[string]struct {
		env              map[string]string
		euid             int
		rootless         bool
		state, work, err string
	}{
		"user session": {
			env:   map[string]string{"HOME": "/home/ana", "XDG_RUNTIME_DIR": "/run/user/1000"},
			euid:  1000,
			state: "/home/ana/.local/share/omegacd-agent", work: "/run/user/1000/omegacd",
		},
		"user with XDG_DATA_HOME": {
			env:   map[string]string{"HOME": "/home/ana", "XDG_DATA_HOME": "/data/ana", "XDG_RUNTIME_DIR": "/run/user/1000"},
			euid:  1000,
			state: "/data/ana/omegacd-agent", work: "/run/user/1000/omegacd",
		},
		"system service (systemd StateDirectory, docker-group user)": {
			env:   map[string]string{"HOME": "/home/omegacd", "STATE_DIRECTORY": "/var/lib/omegacd-agent"},
			euid:  998,
			state: "/var/lib/omegacd-agent", work: "/run/omegacd",
		},
		"explicit dirs win": {
			env: map[string]string{"HOME": "/home/ana", "STATE_DIRECTORY": "/var/lib/omegacd-agent", "XDG_RUNTIME_DIR": "/run/user/1000",
				"OMEGACD_AGENT_STATE_DIR": "/srv/agent", "OMEGACD_AGENT_WORKDIR": "/opt/services"},
			euid:  1000,
			state: "/srv/agent", work: "/opt/services",
		},
		"dirs cleaned": {
			env:   map[string]string{"HOME": "/h", "OMEGACD_AGENT_STATE_DIR": "/srv//agent/", "OMEGACD_AGENT_WORKDIR": "/opt/services/"},
			euid:  1000,
			state: "/srv/agent", work: "/opt/services",
		},
		"root refused": {
			env: map[string]string{"HOME": "/root"}, euid: 0, err: "OMEGACD_AGENT_ALLOW_ROOT=true",
		},
		"root in a rootless engine's container (Q240)": {
			env: map[string]string{"HOME": "/root"}, rootless: true, state: "/root/.local/share/omegacd-agent", work: "/run/omegacd",
		},
		"root allowed": {
			env:   map[string]string{"HOME": "/root", "OMEGACD_AGENT_ALLOW_ROOT": "true"},
			state: "/root/.local/share/omegacd-agent", work: "/run/omegacd",
		},
		"no home": {env: map[string]string{}, euid: 1000, err: "OMEGACD_AGENT_STATE_DIR"},
		"relative work dir": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_WORKDIR": "work"}, euid: 1000, err: "absolute",
		},
		"bad control plane": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_CONTROL_PLANE": "omegacd.example.com"}, euid: 1000, err: "https://",
		},
		"http to another machine (Q95)": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_CONTROL_PLANE": "http://cp.example.com"}, euid: 1000,
			err: "https only, except to its own machine",
		},
		"http to an address on the network": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_CONTROL_PLANE": "http://10.0.0.5:8080"}, euid: 1000, err: "https only",
		},
		"http to loopback": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_CONTROL_PLANE": "http://127.0.0.1:8080"}, euid: 1000,
			state: "/h/.local/share/omegacd-agent", work: "/run/omegacd",
		},
		"http to ::1": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_CONTROL_PLANE": "http://[::1]:8080"}, euid: 1000,
			state: "/h/.local/share/omegacd-agent", work: "/run/omegacd",
		},
		"http to localhost": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_CONTROL_PLANE": "http://localhost:8080"}, euid: 1000,
			state: "/h/.local/share/omegacd-agent", work: "/run/omegacd",
		},
		"bad secret group": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_SECRET_GROUP": "no-such-group-xyz"}, euid: 1000, err: "no such group",
		},
		"bad cache size": {
			env: map[string]string{"HOME": "/h", "OMEGACD_AGENT_CACHE_REVISIONS": "0"}, euid: 1000, err: "at least 1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := LoadConfig(env(tc.env), tc.euid, tc.rootless)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one mentioning %q", err, tc.err)
				}
				return
			}
			if err != nil || c.StateDir != tc.state || c.WorkDir != tc.work || c.CacheRevisions != 10 {
				t.Fatalf("got %+v, %v; want state %s, work %s, 10 Revisions", c, err, tc.state, tc.work)
			}
		})
	}
}

func TestConfigSettings(t *testing.T) {
	c, err := LoadConfig(env(map[string]string{"HOME": "/h", "OMEGACD_AGENT_CONTROL_PLANE": "https://cp.example.com",
		"OMEGACD_AGENT_INVITE": " inv-123 ", "DOCKER_HOST": "unix:///run/user/1000/docker.sock", "OMEGACD_AGENT_CACHE_REVISIONS": "25",
		"OMEGACD_AGENT_IMPORT": "true", "OMEGACD_AGENT_ADOPT": "true"}), 1000, false)
	if err != nil || c.SecretGroup != -1 || c.ControlPlane != "https://cp.example.com" || c.Invite != "inv-123" ||
		c.DockerHost != "unix:///run/user/1000/docker.sock" || c.CacheRevisions != 25 || !c.Import || !c.Adopt {
		t.Fatalf("got %+v, %v", c, err)
	}
	if c, _ := LoadConfig(env(map[string]string{"HOME": "/h"}), 1000, false); c.Import || c.Adopt {
		t.Fatal("import allowed by default")
	}
}

// --help documents every OMEGACD_ and DOCKER_ variable LoadConfig reads.
func TestUsageDocumentsEverySetting(t *testing.T) {
	var buf bytes.Buffer
	Usage(&buf)
	read := map[string]bool{}
	LoadConfig(func(k string) string { read[k] = true; return map[string]string{"HOME": "/h"}[k] }, 1000, false)
	for k := range read {
		if (strings.HasPrefix(k, "OMEGACD_") || strings.HasPrefix(k, "DOCKER_")) && !strings.Contains(buf.String(), k) {
			t.Errorf("%s is read but not in --help", k)
		}
		if (strings.HasPrefix(k, "OMEGACD_") || strings.HasPrefix(k, "DOCKER_")) && config.Key("agent", k) == "" {
			t.Errorf("%s is read but has no key in omegacd.yaml's agent: section", k)
		}
	}
	if !read["OMEGACD_AGENT_CACHE_REVISIONS"] {
		t.Fatal("the probe missed settings")
	}
}

func TestConfigSecretGroup(t *testing.T) {
	for v, want := range map[string]int{"1234": 1234, " 0 ": 0} {
		c, err := LoadConfig(env(map[string]string{"HOME": "/h", "OMEGACD_AGENT_SECRET_GROUP": v}), 1000, false)
		if err != nil || c.SecretGroup != want {
			t.Errorf("%q: %d, %v; want %d", v, c.SecretGroup, err, want)
		}
	}
}

func TestConfigWorkDirAllow(t *testing.T) {
	c, err := LoadConfig(env(map[string]string{"HOME": "/h", "OMEGACD_AGENT_WORKDIR_ALLOW": " /srv/apps/ ,, /opt/data"}), 1000, false)
	if err != nil || !slices.Equal(c.WorkDirAllow, []string{"/srv/apps", "/opt/data"}) {
		t.Fatalf("got %q, %v", c.WorkDirAllow, err)
	}
	for _, bad := range []string{"srv/apps", "/srv,data", "/"} {
		if _, err := LoadConfig(env(map[string]string{"HOME": "/h", "OMEGACD_AGENT_WORKDIR_ALLOW": bad}), 1000, false); err == nil ||
			!strings.Contains(err.Error(), "OMEGACD_AGENT_WORKDIR_ALLOW") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}

// Q568: what Applications may use beyond their folders, from the Host's own settings; an entry naming no Application,
// or a bind root that isn't absolute, is refused at start.
func TestConfigAllow(t *testing.T) {
	c, err := LoadConfig(env(map[string]string{"HOME": "/h", "OMEGACD_AGENT_ALLOW": `[{"apps":["traefik"],"socket":true},{"apps":["*"],"binds":["/srv/"]}]`}), 1000, false)
	if err != nil || len(c.Allow) != 2 || !c.Allow[0].Socket || c.Allow[1].Apps[0] != "*" || c.Allow[1].Binds[0] != "/srv" {
		t.Fatalf("got %+v, %v", c.Allow, err)
	}
	for _, bad := range []string{`{`, `[{"socket":true}]`, `[{"apps":["web"],"binds":["srv"]}]`, `[{"apps":["web"],"sokcet":true}]`} {
		if _, err := LoadConfig(env(map[string]string{"HOME": "/h", "OMEGACD_AGENT_ALLOW": bad}), 1000, false); err == nil ||
			!strings.Contains(err.Error(), "agent.allow") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}
