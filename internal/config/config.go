// Package config reads omegacd.yaml, OmegaCD's settings in one file (Q389–Q392): a section each for the Control
// Plane, the Source Server and the Agent, each key an environment variable's (pollInterval ↔ OMEGACD_POLL_INTERVAL),
// which overrides it. The processes keep reading their settings from the environment: Apply fills in what the file
// sets and the environment doesn't.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"

	"gopkg.in/yaml.v3"
)

// Setting is one key of a section and the environment variable it stands for.
type Setting struct {
	Key, Env, Default string
	Secret            bool // shown as ••••; the only keys omegacd import encrypts (Q394)
}

// Section is a process's part of the file.
type Section struct {
	Name     string
	Settings []Setting
}

// Sections are the file's: each process reads its own (Q389). The key is the variable's name without OMEGACD_ (and
// the section's own AGENT_ or SOURCE_), in camelCase.
var Sections = []Section{
	{"controlPlane", []Setting{
		{Key: "addr", Env: "OMEGACD_ADDR", Default: ":8080"},
		{Key: "data", Env: "OMEGACD_DATA", Default: "/data"},
		{Key: "ageKeyFile", Env: "OMEGACD_AGE_KEY_FILE", Default: "/etc/omegacd/age.key"},
		{Key: "pollInterval", Env: "OMEGACD_POLL_INTERVAL", Default: "3m"},
		{Key: "webhookSecret", Env: "OMEGACD_WEBHOOK_SECRET", Secret: true},
		{Key: "trustedProxies", Env: "OMEGACD_TRUSTED_PROXIES"},
		{Key: "historyKeep", Env: "OMEGACD_HISTORY_KEEP", Default: "(all)"},
		{Key: "historyMaxAge", Env: "OMEGACD_HISTORY_MAX_AGE", Default: "(forever)"},
		{Key: "sshKnownHosts", Env: "OMEGACD_SSH_KNOWN_HOSTS", Default: "/etc/omegacd/known_hosts"},
		{Key: "sourceServer", Env: "OMEGACD_SOURCE_SERVER", Default: "(in-process)"},
		{Key: "sourceTlsDir", Env: "OMEGACD_SOURCE_TLS_DIR", Default: "/etc/omegacd/source-tls"},
		{Key: "logLevel", Env: "OMEGACD_LOG_LEVEL", Default: "info"},
		{Key: "logFormat", Env: "OMEGACD_LOG_FORMAT", Default: "text"},
	}},
	{"sourceServer", []Setting{
		{Key: "addr", Env: "OMEGACD_SOURCE_ADDR", Default: ":9090"},
		{Key: "data", Env: "OMEGACD_DATA", Default: "/data"},
		{Key: "tlsDir", Env: "OMEGACD_SOURCE_TLS_DIR", Default: "/etc/omegacd/source-tls"},
		{Key: "sshKnownHosts", Env: "OMEGACD_SSH_KNOWN_HOSTS", Default: "/etc/omegacd/known_hosts"},
		{Key: "logLevel", Env: "OMEGACD_LOG_LEVEL", Default: "info"},
		{Key: "logFormat", Env: "OMEGACD_LOG_FORMAT", Default: "text"},
	}},
	{"agent", []Setting{
		{Key: "controlPlane", Env: "OMEGACD_AGENT_CONTROL_PLANE", Default: "(none: on its own)"},
		{Key: "invite", Env: "OMEGACD_AGENT_INVITE", Secret: true},
		{Key: "caFile", Env: "OMEGACD_AGENT_CA_FILE", Default: "(the system's certificates)"},
		{Key: "stateDir", Env: "OMEGACD_AGENT_STATE_DIR", Default: "$STATE_DIRECTORY, else ~/.local/share/omegacd-agent"},
		{Key: "workDir", Env: "OMEGACD_AGENT_WORKDIR", Default: "$XDG_RUNTIME_DIR/omegacd, else /run/omegacd"},
		{Key: "workDirAllow", Env: "OMEGACD_AGENT_WORKDIR_ALLOW"},
		{Key: "cacheRevisions", Env: "OMEGACD_AGENT_CACHE_REVISIONS", Default: "10"},
		{Key: "secretGroup", Env: "OMEGACD_AGENT_SECRET_GROUP", Default: "(none: decrypted files 0600)"},
		{Key: "allowRoot", Env: "OMEGACD_AGENT_ALLOW_ROOT", Default: "false"},
		{Key: "dockerHost", Env: "DOCKER_HOST", Default: "(the first engine socket found)"},
		{Key: "machineIdFile", Env: "OMEGACD_AGENT_MACHINE_ID_FILE", Default: "/etc/machine-id"},
		{Key: "logLevel", Env: "OMEGACD_LOG_LEVEL", Default: "info"},
		{Key: "logFormat", Env: "OMEGACD_LOG_FORMAT", Default: "text"},
	}},
}

// System is the file of a system install (the .deb, Q389); a user's own, ~/.config/omegacd/omegacd.yaml, comes first.
const System = "/etc/omegacd/omegacd.yaml"

// SecretKeys matches the secret keys' names, for SOPS's encrypted_regex (Q394).
var SecretKeys = func() string {
	var keys []string
	for _, s := range Sections {
		for _, k := range s.Settings {
			if k.Secret {
				keys = append(keys, regexp.QuoteMeta(k.Key))
			}
		}
	}
	return "^(" + strings.Join(keys, "|") + ")$"
}()

// File is what omegacd.yaml sets: section → key → value.
type File struct {
	Path   string // "" when there is none
	Values map[string]map[string]string
}

// Path is the file to read: OMEGACD_CONFIG (explicit), else the user's own where there is one, else System.
func Path(getenv func(string) string) (path string, explicit bool) {
	if p := getenv("OMEGACD_CONFIG"); p != "" {
		return p, true
	}
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" && getenv("HOME") != "" {
		dir = filepath.Join(getenv("HOME"), ".config")
	}
	if dir != "" {
		p := filepath.Join(dir, "omegacd", "omegacd.yaml")
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) { // one there but unreadable is said by Load
			return p, false
		}
	}
	return System, false
}

// Load reads the file Path names. None there is fine (defaults and the environment), unless OMEGACD_CONFIG names it;
// one there must be the owner's and its group's alone (Q391) and hold known keys only (Q392).
func Load(getenv func(string) string) (*File, error) {
	path, explicit := Path(getenv)
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !explicit:
		return &File{}, nil
	case err != nil:
		return nil, fmt.Errorf("settings file: %w", err)
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("settings file %s is not a file (Docker makes a missing bind-mount source a folder: "+
			"create omegacd.yaml, README → Configuration)", path)
	case fi.Mode().Perm()&0o037 != 0:
		return nil, fmt.Errorf("settings file %s is mode %04o: it may hold secrets, so only its owner may write it and "+
			"only its owner and group read it: chmod 600 %s (or 640 for its group) (Q391)", path, fi.Mode().Perm(), path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("settings file: %w", err)
	}
	values, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("settings file %s: %w", path, err)
	}
	return &File{Path: path, Values: values}, nil
}

// Parse reads omegacd.yaml's content: sections of scalar values (a list is joined with commas, as the variables
// take it); an unknown section or key is an error naming the nearest known one (Q392).
func Parse(b []byte) (map[string]map[string]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	values := map[string]map[string]string{}
	if len(doc.Content) == 0 || null(doc.Content[0]) {
		return values, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: want the sections controlPlane:, sourceServer:, agent:", root.Line)
	}
	var names []string
	for _, s := range Sections {
		names = append(names, s.Name)
	}
	for i := 0; i < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		sec := section(k.Value)
		if sec == nil {
			return nil, fmt.Errorf("line %d: %s: no such section; did you mean %s?", k.Line, k.Value, nearest(k.Value, names))
		}
		if values[sec.Name] != nil {
			return nil, fmt.Errorf("line %d: %s: the section is there twice", k.Line, k.Value)
		}
		values[sec.Name] = map[string]string{}
		if null(v) {
			continue
		}
		if v.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("line %d: %s: want its settings, key: value", v.Line, k.Value)
		}
		var keys []string
		for _, s := range sec.Settings {
			keys = append(keys, s.Key)
		}
		for j := 0; j < len(v.Content); j += 2 {
			kk, vv := v.Content[j], v.Content[j+1]
			if setting(sec, kk.Value) == nil {
				return nil, fmt.Errorf("line %d: %s.%s: no such setting; did you mean %s?", kk.Line, k.Value, kk.Value, nearest(kk.Value, keys))
			}
			if _, twice := values[sec.Name][kk.Value]; twice {
				return nil, fmt.Errorf("line %d: %s.%s: set twice", kk.Line, k.Value, kk.Value)
			}
			val, ok := scalar(vv)
			if !ok {
				return nil, fmt.Errorf("line %d: %s.%s: want a value, or a list of values", vv.Line, k.Value, kk.Value)
			}
			if !null(vv) {
				values[sec.Name][kk.Value] = val
			}
		}
	}
	return values, nil
}

func null(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

// scalar is n's value: a scalar's text, a list's items joined with commas.
func scalar(n *yaml.Node) (string, bool) {
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value, true
	case yaml.SequenceNode:
		var items []string
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode {
				return "", false
			}
			items = append(items, c.Value)
		}
		return strings.Join(items, ","), true
	}
	return "", false
}

func section(name string) *Section {
	for i := range Sections {
		if Sections[i].Name == name {
			return &Sections[i]
		}
	}
	return nil
}

func setting(s *Section, key string) *Setting {
	for i := range s.Settings {
		if s.Settings[i].Key == key {
			return &s.Settings[i]
		}
	}
	return nil
}

// Key is the key of the variable env in section, for the Agent's --help.
func Key(sectionName, env string) string {
	for _, s := range section(sectionName).Settings {
		if s.Env == env {
			return s.Key
		}
	}
	return ""
}

// nearest is the candidate closest to s by edit distance, ignoring case.
func nearest(s string, candidates []string) string {
	best, bestD := "", -1
	for _, c := range candidates {
		if d := distance(strings.ToLower(s), strings.ToLower(c)); bestD < 0 || d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

// distance is the Levenshtein distance between a and b.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// Apply sets the variables of section's keys the file sets and the environment doesn't: the environment wins (Q390),
// an empty variable counting as unset, as the processes have always read them. It returns the keys it set.
func (f *File) Apply(sectionName string, getenv func(string) string, setenv func(string, string) error) ([]string, error) {
	var set []string
	for _, s := range section(sectionName).Settings {
		v, ok := f.Values[sectionName][s.Key]
		if !ok || getenv(s.Env) != "" {
			continue
		}
		if err := setenv(s.Env, v); err != nil {
			return set, fmt.Errorf("%s: %w", s.Env, err)
		}
		set = append(set, s.Key)
	}
	return set, nil
}

// Show writes the settings in effect of the sections named (all when none), each with where it comes from; secrets
// as •••• (Q392).
func (f *File) Show(w io.Writer, getenv func(string) string, only string) error {
	if only != "" && section(only) == nil {
		var names []string
		for _, s := range Sections {
			names = append(names, s.Name)
		}
		return fmt.Errorf("no section %s; did you mean %s?", only, nearest(only, names))
	}
	var b bytes.Buffer
	if f.Path == "" {
		fmt.Fprintln(&b, "# no settings file: defaults and environment")
	} else {
		fmt.Fprintf(&b, "# %s\n", f.Path)
	}
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	for _, s := range Sections {
		if only != "" && s.Name != only {
			continue
		}
		fmt.Fprintf(tw, "%s:\n", s.Name)
		for _, k := range s.Settings {
			v, from := k.Default, "default"
			if fv, ok := f.Values[s.Name][k.Key]; ok {
				v, from = fv, "file"
			}
			if ev := getenv(k.Env); ev != "" {
				v, from = ev, "environment "+k.Env
			}
			switch {
			case v == "":
				v = "(none)"
			case k.Secret:
				v = "••••"
			}
			fmt.Fprintf(tw, "  %s:\t%s\t# %s\n", k.Key, v, from)
		}
	}
	tw.Flush()
	_, err := w.Write(b.Bytes())
	return err
}
