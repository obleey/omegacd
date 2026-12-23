package cli

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
)

// omegacd --help lists every command it dispatches.
func TestUsageListsEveryCommand(t *testing.T) {
	var out bytes.Buffer
	(&CLI{Stderr: &out}).usage()
	for name, c := range commands {
		if !strings.Contains(out.String(), c.usage) {
			t.Errorf("omegacd --help leaves out %s", name)
		}
	}
}

// Q542: README → CLI → All commands names every command and each of its flags, so the table can't drift from the code.
func TestReadmeCommands(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(readme)
	i := strings.Index(s, "### All commands\n")
	if i < 0 {
		t.Fatal("README.md has no ### All commands")
	}
	section, _, _ := strings.Cut(s[i+len("### All commands\n"):], "\n#")
	flag := regexp.MustCompile(`--[a-z][a-z-]*`)
	for name, c := range commands {
		var cells string // the rows whose first cell names the command
		for _, r := range strings.Split(section, "\n") {
			first, _, ok := strings.Cut(strings.TrimPrefix(r, "| "), " | ")
			if ok && strings.HasPrefix(r, "| ") && (strings.Contains(first, "`"+name+" ") || strings.Contains(first, "`"+name+"`")) {
				cells += r
			}
		}
		if cells == "" {
			t.Errorf("%s: no row in README → All commands", name)
			continue
		}
		for _, f := range flag.FindAllString(c.usage, -1) {
			if !strings.Contains(cells, f) {
				t.Errorf("%s: %s not in its README row", name, f)
			}
		}
	}
}
