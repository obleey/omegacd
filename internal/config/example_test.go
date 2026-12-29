package config

import (
	"crypto/rand"
	"flag"
	"os"
	"strings"
	"testing"
)

var updateReadme = flag.Bool("update", false, "write README → Configuration's tables from the code's")

// Q396: the example sets nothing until a line is uncommented; values given are set; every key is in it, once.
func TestExample(t *testing.T) {
	b, report := Update(nil, nil, nil, nil, "v1")
	v, err := Parse(b)
	if err != nil || len(v["controlPlane"])+len(v["sourceServer"])+len(v["agent"]) != 0 || len(report) != 0 {
		t.Fatalf("the example sets something: %v %v %v\n%s", v, err, report, b)
	}
	for _, sec := range Sections {
		for _, s := range sec.Settings {
			if !strings.Contains(string(b), "  # "+s.Key+":") || !strings.Contains(string(b), "("+s.Variable()+")") {
				t.Errorf("%s.%s not in the example", sec.Name, s.Key)
			}
		}
	}
	if strings.Contains(string(b), "new in") || !strings.HasPrefix(string(b), "# OmegaCD's settings") {
		t.Errorf("a new file has its header, no marker:\n%s", b)
	}
	secret := rand.Text()
	b, report = Update(nil, map[string]string{"OMEGACD_WEBHOOK_SECRET": secret, "OMEGACD_POLL_INTERVAL": "0", "OMEGACD_ADDR": "a: b",
		"OMEGACD_LOG_LEVEL": "debug", "OMEGACD_PORT": "1"}, nil, []string{"controlPlane"}, "v1")
	v, err = Parse(b)
	if err != nil || v["controlPlane"]["webhookSecret"] != secret || v["controlPlane"]["pollInterval"] != "0" || v["controlPlane"]["addr"] != "a: b" ||
		v["controlPlane"]["logLevel"] != "debug" || v["agent"]["logLevel"] != "" {
		t.Fatalf("values set in controlPlane alone: %v %v\n%s", v, err, b)
	}
	if r := strings.Join(report, "\n"); strings.Contains(r, secret) || !strings.Contains(r, "controlPlane.webhookSecret from OMEGACD_WEBHOOK_SECRET") ||
		!strings.Contains(r, "OMEGACD_PORT left out: not a setting of controlPlane") {
		t.Errorf("report: %s", r)
	}
	if _, report = Update(nil, map[string]string{"X": "1"}, nil, nil, "v1"); report[0] != "X left out: not a setting of omegacd.yaml" {
		t.Errorf("report: %v", report)
	}
}

// Q396: a rerun keeps the user's lines and values, sets the values given where their keys are, and appends what's new.
func TestUpdate(t *testing.T) {
	old := "# mine\ncontrolPlane:\n  pollInterval: 1m # every minute\n  # addr: :8080\n  # logLevel: info\n  logLevel: warn\n\n# the Agent\nagent:\n  invite: x\n"
	b, _ := Update([]byte(old), map[string]string{"OMEGACD_ADDR": ":1", "OMEGACD_LOG_LEVEL": "debug", "OMEGACD_AGENT_INVITE": "y"},
		map[string]string{"OMEGACD_POLL_INTERVAL": "9m", "OMEGACD_DATA": "/d"}, []string{"controlPlane"}, "v2")
	s := string(b)
	for _, want := range []string{"# mine\ncontrolPlane:\n  pollInterval: 1m # every minute\n  addr: :1 # listen address (OMEGACD_ADDR)\n  # logLevel: info\n  logLevel: debug ",
		"  # new in v2\n  # publicURL: # ", "\n  data: /d # database", "# the Agent\nagent:\n  invite: x\n  # new in v2\n  # controlPlane:", "\n# new in v2\n\nsourceServer: # omegacd source-server\n  # addr: :9090"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if v, err := Parse(b); err != nil || v["agent"]["invite"] != "x" {
		t.Errorf("%v %v", v, err)
	}
	if again, _ := Update(b, nil, nil, nil, "v3"); string(again) != s {
		t.Errorf("nothing new, nothing changed:\n%s", again)
	}
	if twice, _ := Update([]byte("agent:\n  invite: x\nagent:\n"), map[string]string{"OMEGACD_AGENT_INVITE": "y"}, nil, nil, "v2"); !strings.Contains(string(twice), "  invite: y ") {
		t.Errorf("a section twice: its first set:\n%s", twice)
	}
}

// Q396: README → Configuration's tables are the code's; go test ./internal/config -update writes them.
func TestReadmeTables(t *testing.T) {
	const begin, end = "<!-- config tables: go test ./internal/config -update -->\n", "<!-- /config tables -->"
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(readme)
	i, j := strings.Index(s, begin), strings.Index(s, end)
	if i < 0 || j < i {
		t.Fatalf("README.md has no %q … %q", begin, end)
	}
	if want := Markdown(); s[i+len(begin):j] != want {
		if *updateReadme {
			os.WriteFile("../../README.md", []byte(s[:i+len(begin)]+want+s[j:]), 0o644)
			return
		}
		t.Errorf("README → Configuration's tables differ from the code's: go test ./internal/config -update")
	}
}
