package importer

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The helper image is pinned by digest, and renovate.json's custom manager finds it in this file and updates its tag
// and digest together (Q572).
func TestHelperImagePinnedForRenovate(t *testing.T) {
	if !regexp.MustCompile(`^busybox:[0-9.]+@sha256:[0-9a-f]{64}$`).MatchString(helperImage) {
		t.Fatalf("helperImage %q isn't busybox:<version>@sha256:<digest>", helperImage)
	}
	raw, err := os.ReadFile("../../renovate.json")
	if err != nil {
		t.Fatal(err)
	}
	var conf struct {
		CustomManagers []struct {
			Description         string
			ManagerFilePatterns []string
			MatchStrings        []string
		}
	}
	if err := json.Unmarshal(raw, &conf); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("docker.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range conf.CustomManagers {
		if !strings.Contains(m.Description, "busybox") {
			continue
		}
		file := false
		for _, p := range m.ManagerFilePatterns { // Renovate's /regex/ form
			file = file || regexp.MustCompile(strings.Trim(p, "/")).MatchString("internal/importer/docker.go")
		}
		if !file {
			t.Fatalf("%q: no managerFilePatterns matches internal/importer/docker.go: %q", m.Description, m.ManagerFilePatterns)
		}
		for _, s := range m.MatchStrings {
			re := regexp.MustCompile(s)
			got := re.FindSubmatch(src)
			if got == nil {
				continue
			}
			dep := string(got[re.SubexpIndex("depName")]) + ":" + string(got[re.SubexpIndex("currentValue")])
			if i := re.SubexpIndex("currentDigest"); i < 0 || dep+"@"+string(got[i]) != helperImage {
				t.Fatalf("%q finds %q in docker.go, not its tag and digest %q", s, got[0], helperImage)
			}
			return
		}
		t.Fatalf("%q: no matchStrings finds helperImage in docker.go", m.Description)
	}
	t.Fatal("renovate.json has no custom manager for the busybox helper image")
}
