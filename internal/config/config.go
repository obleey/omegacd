// Package config reads omegacd.yaml, OmegaCD's settings in one file (Q389–Q392): a section each for the Control
// Plane, the Source Server and the Agent, each key an environment variable's (pollInterval ↔ OMEGACD_POLL_INTERVAL),
// which overrides it. The processes keep reading their settings from the environment: Apply fills in what the file
// sets and the environment doesn't.
package config

import (
	"bytes"
	"cmp"
	"encoding/json"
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

	"github.com/obleey/omegacd/internal/domain"
)

// Setting is one key of a section and the environment variable it stands for: the one table the file's check,
// config show, config example, the Agent's --help and README → Configuration are made from (Q396).
type Setting struct {
	Key, Env string
	Default  string // the value it has unset, as the file takes it; "" when there is none, or it depends (Unset)
	Unset    string // what it is unset when Default can't say it
	Help     string // one line
	Secret   bool   // shown as ••••; the only keys omegacd import encrypts (Q394)
	Entries  bool   // a list of entries (agent.allow), set in the file only: its variable carries it to the process as JSON
}

// Section is a process's part of the file.
type Section struct {
	Name, Process string
	Settings      []Setting
}

// Sections are the file's: each process reads its own (Q389). The key is the variable's name without OMEGACD_ (and
// the section's own AGENT_ or SOURCE_), in camelCase.
var Sections = []Section{
	{"controlPlane", "omegacd server, and omegacd reset-admin-password", []Setting{
		{Key: "addr", Env: "OMEGACD_ADDR", Default: ":8080", Help: "listen address"},
		{Key: "publicURL", Env: "OMEGACD_PUBLIC_URL", Unset: "the browser's address",
			Help: "where Hosts and people reach OmegaCD, e.g. https://omegacd.example.com: Add Host's default"},
		{Key: "data", Env: "OMEGACD_DATA", Default: "/data", Help: "database, Git cache and rendered files"},
		{Key: "ageKeyFile", Env: "OMEGACD_AGE_KEY_FILE", Default: "/etc/omegacd/age.key",
			Help: "the Master Key, made at the first start: back it up apart from the data"},
		{Key: "pollInterval", Env: "OMEGACD_POLL_INTERVAL", Default: "3m", Help: "how often Git is polled (a Go duration); 0: webhooks only"},
		{Key: "webhookSecret", Env: "OMEGACD_WEBHOOK_SECRET", Unset: "none, anyone may call the webhooks",
			Help: "the webhooks' shared secret, the same in your Git host's", Secret: true},
		{Key: "trustedProxies", Env: "OMEGACD_TRUSTED_PROXIES", Unset: "none",
			Help: "reverse proxies (IPs, CIDRs, a list) whose X-Forwarded-For is believed"},
		{Key: "bindPublic", Env: "OMEGACD_BIND_PUBLIC", Unset: "no",
			Help: "a listen address not on loopback must be a private one, where it serves plain http; yes: a public one too"},
		{Key: "caFingerprint", Env: "OMEGACD_CA_FINGERPRINT", Unset: "a public CA's certificate",
			Help: "SHA-256 fingerprint of the private CA OmegaCD's certificate is from (ca.pem): Add Host then has the Host's Agent trust it"},
		{Key: "caFile", Env: "OMEGACD_CA_FILE", Unset: "none",
			Help: "that private CA's ca.pem, served for omegacd login to trust once its fingerprint is checked; must match caFingerprint"},
		{Key: "historyKeep", Env: "OMEGACD_HISTORY_KEEP", Unset: "all", Help: "Sync Operations kept per Application, the deployed one always"},
		{Key: "historyMaxAge", Env: "OMEGACD_HISTORY_MAX_AGE", Unset: "forever", Help: "older Sync Operations are deleted (a Go duration, e.g. 720h)"},
		{Key: "sessionIdle", Env: "OMEGACD_SESSION_IDLE", Default: "30m", Help: "a UI session ends after so long without a user action; the UI's polling doesn't count"},
		{Key: "sessionMax", Env: "OMEGACD_SESSION_MAX", Default: "12h", Help: "a UI session ends so long after its login, active or not; API tokens don't expire, they last until deleted"},
		{Key: "sshKnownHosts", Env: "OMEGACD_SSH_KNOWN_HOSTS", Default: "/etc/omegacd/known_hosts",
			Help: "Git servers' host keys, for Git over SSH (in-process Source Server)"},
		{Key: "sourceServer", Env: "OMEGACD_SOURCE_SERVER", Unset: "in-process", Help: "https://host:port of a standalone Source Server"},
		{Key: "sourceTlsDir", Env: "OMEGACD_SOURCE_TLS_DIR", Default: "/etc/omegacd/source-tls",
			Help: "ca.pem, client.pem, client.key from omegacd source-certs"},
		{Key: "logLevel", Env: "OMEGACD_LOG_LEVEL", Default: "info", Help: "debug, info, warn or error"},
		{Key: "logFormat", Env: "OMEGACD_LOG_FORMAT", Default: "text", Help: "text, or json: one object per line"},
	}},
	{"sourceServer", "omegacd source-server", []Setting{
		{Key: "addr", Env: "OMEGACD_SOURCE_ADDR", Default: ":9090", Help: "listen address"},
		{Key: "data", Env: "OMEGACD_DATA", Default: "/data", Help: "Git credentials and clones"},
		{Key: "tlsDir", Env: "OMEGACD_SOURCE_TLS_DIR", Default: "/etc/omegacd/source-tls",
			Help: "ca.pem, server.pem, server.key from omegacd source-certs"},
		{Key: "sshKnownHosts", Env: "OMEGACD_SSH_KNOWN_HOSTS", Default: "/etc/omegacd/known_hosts", Help: "Git servers' host keys, for Git over SSH"},
		{Key: "logLevel", Env: "OMEGACD_LOG_LEVEL", Default: "info", Help: "debug, info, warn or error"},
		{Key: "logFormat", Env: "OMEGACD_LOG_FORMAT", Default: "text", Help: "text, or json: one object per line"},
	}},
	{"agent", "omegacd agent, its restore --files and rollback", []Setting{
		{Key: "controlPlane", Env: "OMEGACD_AGENT_CONTROL_PLANE", Unset: "none, the Agent works on its own",
			Help: "the Control Plane's URL, https:// (http:// on this machine only)"},
		{Key: "invite", Env: "OMEGACD_AGENT_INVITE", Help: "single-use, from Add Host, for the first connection; spent once the Host is approved, it may stay (Q497)", Secret: true},
		{Key: "caFile", Env: "OMEGACD_AGENT_CA_FILE", Unset: "the system's certificates",
			Help: "PEM CA certificates to trust for the Control Plane, for a private one"},
		{Key: "stateDir", Env: "OMEGACD_AGENT_STATE_DIR", Unset: "$STATE_DIRECTORY, else ~/.local/share/omegacd-agent",
			Help: "keys, database and cache: back up its signing.key and host.key"},
		{Key: "workDir", Env: "OMEGACD_AGENT_WORKDIR", Unset: "$XDG_RUNTIME_DIR/omegacd, else /run/omegacd",
			Help: "the Applications' files, decrypted secrets too: keep it in RAM"},
		{Key: "workDirAllow", Env: "OMEGACD_AGENT_WORKDIR_ALLOW", Unset: "none",
			Help: "further absolute paths an Application may name as its workDir (a list)"},
		{Key: "cacheRevisions", Env: "OMEGACD_AGENT_CACHE_REVISIONS", Default: "10", Help: "Revisions kept per Application for restore and rollback"},
		{Key: "secretGroup", Env: "OMEGACD_AGENT_SECRET_GROUP", Unset: "none, decrypted files 0600",
			Help: "a group (name or gid) decrypted files belong to, 0640, for containers joining it"},
		{Key: "allowRoot", Env: "OMEGACD_AGENT_ALLOW_ROOT", Default: "false", Help: "true runs the Agent as root"},
		{Key: "allow", Env: "OMEGACD_AGENT_ALLOW", Unset: "none: only their own folders", Entries: true,
			Help: "what Applications may use beyond their own folders ([a list of entries](#what-an-application-may-use))"},
		{Key: "import", Env: "OMEGACD_AGENT_IMPORT", Default: "false",
			Help: "true lets omegacd import read this Host's running Compose stacks, their secrets too: remove it once imported"},
		{Key: "adopt", Env: "OMEGACD_AGENT_ADOPT", Default: "false",
			Help: "true lets an Application's adopt: true take over a Compose project OmegaCD didn't start; remove it once adopted"},
		{Key: "dockerHost", Env: "DOCKER_HOST", Unset: "the first engine socket found",
			Help: "the Docker or Podman socket, e.g. unix:///run/user/1000/podman/podman.sock"},
		{Key: "machineIdFile", Env: "OMEGACD_AGENT_MACHINE_ID_FILE", Default: "/etc/machine-id", Help: "the machine's ID: one Agent per machine"},
		{Key: "logLevel", Env: "OMEGACD_LOG_LEVEL", Default: "info", Help: "debug, info, warn or error"},
		{Key: "logFormat", Env: "OMEGACD_LOG_FORMAT", Default: "text", Help: "text, or json: one object per line"},
	}},
}

// Variable is the environment variable that sets it, for the docs: none for agent.allow, the file's alone (Q568).
func (s Setting) Variable() string {
	if s.Entries {
		return "omegacd.yaml only"
	}
	return s.Env
}

// Shown is what it is unset, said for people.
func (s Setting) Shown() string {
	if s.Default != "" {
		return s.Default
	}
	return "(" + cmp.Or(s.Unset, "none") + ")"
}

// System is the file of a system install (the .deb, Q389); a user's own, ~/.config/omegacd/omegacd.yaml, comes first.
// Tests move it.
var System = "/etc/omegacd/omegacd.yaml"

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
	if dir := userDir(getenv); dir != "" {
		p := filepath.Join(dir, "omegacd.yaml")
		if exists(p) { // a home it can't look into (sudo -u keeping root's HOME) has none
			return p, false
		}
	}
	return System, false
}

// userDir is the user's own settings folder, ~/.config/omegacd; "" without a home.
func userDir(getenv func(string) string) string {
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" && getenv("HOME") != "" {
		dir = filepath.Join(getenv("HOME"), ".config")
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "omegacd")
}

// Load reads the file Path names. None there is fine (defaults and the environment), unless OMEGACD_CONFIG names it;
// one there must be the owner's and its group's alone (Q391) and hold known keys only (Q392).
func Load(getenv func(string) string) (*File, error) {
	// the env files before it are no longer read (Q395): refused, so their settings aren't lost without a word
	for _, dir := range []string{filepath.Dir(System), userDir(getenv)} {
		for _, f := range []string{"agent.env", "omegacd.env"} {
			if p := filepath.Join(dir, f); dir != "" && exists(p) {
				return nil, fmt.Errorf("%s is no longer read (Q395): run install.sh again, or upgrade the package, which "+
					"moves its settings into omegacd.yaml; or move them yourself and delete it (README → Configuration)", p)
			}
		}
	}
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

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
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
			if setting(sec, kk.Value).Entries {
				val, err := entries(vv)
				if err != nil {
					return nil, fmt.Errorf("line %d: %s.%s: %w", vv.Line, k.Value, kk.Value, err)
				}
				values[sec.Name][kk.Value] = val
				continue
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

var unknownField = regexp.MustCompile(`field (\S+) not found`)

// entries is n, a list of agent.allow's entries, as JSON: each key known, so a typo doesn't allow less than meant
// without a word.
func entries(n *yaml.Node) (string, error) {
	if n.Kind != yaml.SequenceNode {
		return "", errors.New("want a list of entries, each with apps:")
	}
	var list []domain.Allow
	for _, e := range n.Content {
		b, _ := yaml.Marshal(e) // a node just parsed marshals
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		var a domain.Allow
		if err := dec.Decode(&a); err != nil {
			if m := unknownField.FindStringSubmatch(err.Error()); m != nil {
				return "", fmt.Errorf("field %s not found; an entry takes apps, socket, privileged, containers, capabilities, "+
					"devices, hostNamespaces, binds, volumes and networks", m[1])
			}
			return "", fmt.Errorf("an entry: %w", err)
		}
		list = append(list, a)
	}
	b, _ := json.Marshal(list) // strings and bools always marshal
	return string(b), nil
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
		if s.Entries && getenv(s.Env) != "" { // the file's alone (Q568): its variable only carries it to the process
			return set, fmt.Errorf("%s.%s is set in omegacd.yaml only: unset %s", sectionName, s.Key, s.Env)
		}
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
			v, from := k.Shown(), "default"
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
