// Package cli is the omegacd command-line client. It talks to a omegacd server over its HTTP API
// with an API token.
package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"github.com/obleey/omegacd/internal/crypto"
	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/logging"
	"github.com/obleey/omegacd/internal/source"
	"github.com/obleey/omegacd/internal/version"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"filippo.io/age"
	"golang.org/x/term"
)

// CLI holds the process environment, so tests can fake it.
type CLI struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	StdoutTTY      bool                   // colors, colorized diffs
	StdinTTY       bool                   // confirmation prompts
	ReadHidden     func() ([]byte, error) // a line from the terminal, not echoed: login's token
	Poll           time.Duration          // --wait polling interval
	cl             *client                // the server the command talks to, named under its tables (Q387)
}

// Main runs the CLI with the real process environment and returns the exit code.
func Main(args []string) int {
	c := &CLI{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv,
		StdoutTTY: isTerminal(os.Stdout), StdinTTY: isTerminal(os.Stdin), Poll: 2 * time.Second,
		ReadHidden: func() ([]byte, error) { return readHidden(os.Stdin) },
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return c.Run(ctx, args)
}

// readHidden reads a line from the terminal f without echoing it.
func readHidden(f *os.File) ([]byte, error) { return term.ReadPassword(int(f.Fd())) }

// isTerminal: a person at a terminal, not just a character device (/dev/null is one: a script's stdin)
func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// exitError carries a non-1 exit code, or a silent exit (msg "").
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

var errUnauthorized = errors.New("not logged in or token invalid — run omegacd login")

type command struct {
	usage string
	run   func(c *CLI, ctx context.Context, args []string) error
}

var commands map[string]command

func init() { // init breaks the cycle commands → run funcs → flags → commands
	commands = map[string]command{
		"login":              {"login [URL] [--token TOKEN] [--ca-fingerprint SHA256]   (no token: asked for on the terminal without echo, or read from stdin; never in your shell's history; a private CA: its fingerprint shown to check, or given)", (*CLI).login},
		"logout":             {"logout", (*CLI).logout},
		"version":            {"version   (this CLI's, and the server's it talks to)", (*CLI).version},
		"backup":             {"backup FILE", (*CLI).backup},
		"keygen":             {"keygen [--out FILE]   (a new age key like age-keygen; the public key also goes to stderr)", (*CLI).keygen},
		"source-certs":       {"source-certs [--out DIR] [--host NAME]...   (mTLS certificates for a standalone Source Server; --host: the names the Control Plane dials it by)", (*CLI).sourceCerts},
		"import":             {"import --host NAME [STACK]... [--recipient age1…] [--host-only] [--apps-dir apps] [--definitions platform/apps.yaml] [--repo-url URL] [--dry-run] [--force] [--timeout 5m]\n    (run in your repository's checkout: Host NAME's Agent reads the Compose stacks running there and writes them into it as Applications)", (*CLI).importStacks},
		"app list":           {"app list", (*CLI).appList},
		"app get":            {"app get NAME", (*CLI).appGet},
		"app create":         {"app create NAME --repo URL [--path P] [--revision R] [--file F]... [--profile P]... [--host H] [--kind apps] [--auto-sync] [--self-heal] [--prune [--prune-volumes]] [--adopt] [--work-dir PATH]\n  app create -f app.yaml", (*CLI).appCreate},
		"app delete":         {"app delete NAME [--cascade=false | --volumes | --forget] [--yes]", (*CLI).appDelete},
		"app sync":           {"app sync NAME [--prune] [--wait] [--no-health] [--timeout 10m]", (*CLI).appSync},
		"app set":            {"app set NAME [--auto-sync[=false]] [--self-heal[=false]] [--prune[=false]] [--prune-volumes[=false]]   (an Application made by hand: a Child's policy is in Git)", (*CLI).appSet},
		"app refresh":        {"app refresh NAME", (*CLI).appRefresh},
		"app diff":           {"app diff NAME", (*CLI).appDiff},
		"app history":        {"app history NAME", (*CLI).appHistory},
		"app cancel":         {"app cancel NAME   (the Sync waiting for its offline Host: it won't run when the Host is back)", (*CLI).appCancel},
		"app rollback":       {"app rollback NAME OP_ID [--wait] [--no-health] [--timeout 10m]", (*CLI).appRollback},
		"app wait":           {"app wait NAME [--sync] [--health] [--timeout 10m]", (*CLI).appWait},
		"app logs":           {"app logs NAME [CONTAINER_OR_SERVICE] [-f] [--tail N]", (*CLI).appLogs},
		"app export":         {"app export NAME", (*CLI).appExport},
		"host list":          {"host list", (*CLI).hostList},
		"host add":           {"host add NAME   (a Host reached through an Agent: prints the command that enrolls it, with a single-use invite valid an hour; again: a new invite)", (*CLI).hostAdd},
		"host approve":       {"host approve NAME FINGERPRINT   (after comparing it with the fingerprint the Agent printed)", (*CLI).hostApprove},
		"host rotate":        {"host rotate NAME   (the Host's connected Agent makes a new signing key; prints its fingerprint)", (*CLI).hostRotate},
		"host allow":         {"host allow NAME [CIDR]...   (the addresses its Agent may connect from, e.g. 203.0.113.7 or 10.0.0.0/8; none: anywhere)", (*CLI).hostAllow},
		"host rename":        {"host rename NAME NEW   (only while no Application uses it; its Agent reconnects under the new name)", (*CLI).hostRename},
		"host unlock":        {"host unlock NAME   (a Host locked by two connections with its key: when the second had a harmless cause)", (*CLI).hostUnlock},
		"host delete":        {"host delete NAME   (revokes its Agent's key and closes its connection; a key that may be stolen: delete, then add the Host again)", (*CLI).hostDelete},
		"host key show":      {"host key show HOST", (*CLI).hostKeyShow},
		"secrets init":       {"secrets init --host NAME [--path DIR]... [--repo-url URL] [--host-only] [--source sops]\n    (in your repository checkout: a .sops.yaml rule per Application of the Host, for its Host Key and the people's keys covering it)", (*CLI).secretsInit},
		"secrets rekey":      {"secrets rekey [--host-only] [--source sops]   (in your checkout: the rules OmegaCD wrote refreshed from the current keys, every secret file rekeyed with your key)", (*CLI).secretsRekey},
		"secrets key add":    {"secrets key add NAME age1… [--host H]...   (a person's public key the Hosts' secrets are encrypted for; no --host: all Hosts; an existing NAME: changed)", (*CLI).secretsKeyAdd},
		"secrets key list":   {"secrets key list", (*CLI).secretsKeyList},
		"secrets key remove": {"secrets key remove NAME   (then omegacd secrets rekey, and change the secrets it could read)", (*CLI).secretsKeyRemove},
	}
}

var order = []string{"login", "logout", "version", "backup", "keygen", "source-certs", "import", "app list", "app get", "app create", "app set", "app delete", "app sync", "app refresh",
	"app diff", "app history", "app cancel", "app rollback", "app wait", "app logs", "app export", "host list", "host add", "host approve", "host rotate", "host allow", "host unlock", "host rename", "host delete",
	"host key show", "secrets init", "secrets rekey", "secrets key add", "secrets key list", "secrets key remove"}

func (c *CLI) usage() {
	fmt.Fprintln(c.Stderr, "Usage: omegacd [server]        run the server\n       omegacd source-server  run a standalone Source Server\n       omegacd agent          run the Agent on this Host (omegacd agent --help: its settings)\n       omegacd config show    the settings in effect here: omegacd.yaml, environment, defaults\n       omegacd COMMAND        talk to a server\n\nCommands:")
	for _, k := range order {
		fmt.Fprintln(c.Stderr, "  "+commands[k].usage)
	}
	fmt.Fprintln(c.Stderr, "\nEvery command takes --server URL, --token TOKEN (or OMEGACD_SERVER, OMEGACD_TOKEN) and -o table|json.")
}

// Run runs one CLI command and returns the exit code.
func (c *CLI) Run(ctx context.Context, args []string) int {
	name, rest := "", args
	if len(args) > 0 {
		name, rest = args[0], args[1:]
		if (name == "app" || name == "host" || name == "secrets") && len(rest) > 0 {
			name, rest = name+" "+rest[0], rest[1:]
		}
		if (name == "host key" || name == "secrets key") && len(rest) > 0 {
			name, rest = name+" "+rest[0], rest[1:]
		}
	}
	cmd, ok := commands[name]
	if !ok {
		c.usage()
		if name == "help" || name == "-h" || name == "--help" {
			return 0
		}
		if name != "" {
			fmt.Fprintf(c.Stderr, "\nunknown command %q\n", strings.Join(args[:min(len(args), 2)], " "))
		}
		return 2
	}
	err := cmd.run(c, ctx, rest)
	var ee *exitError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 2
	case errors.As(err, &ee):
		if ee.msg != "" {
			fmt.Fprintln(c.Stderr, "error: "+ee.msg)
		}
		return ee.code
	}
	fmt.Fprintln(c.Stderr, "error: "+err.Error())
	return 1
}

// ---- flags ----

type opts struct {
	server, token, output string
}

func (c *CLI) flags(name string, o *opts) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.Stderr)
	fs.Usage = func() { fmt.Fprintln(c.Stderr, "Usage: omegacd "+commands[name].usage); fs.PrintDefaults() }
	fs.StringVar(&o.server, "server", "", "omegacd server URL")
	fs.StringVar(&o.token, "token", "", "API token")
	fs.StringVar(&o.output, "output", "table", "output format: table or json")
	fs.StringVar(&o.output, "o", "table", "shorthand for --output")
	return fs
}

// parse parses flags anywhere among the positional args and checks the positional count.
func parse(fs *flag.FlagSet, args []string, minPos, maxPos int) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if args = fs.Args(); len(args) == 0 {
			break
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	if len(pos) < minPos || len(pos) > maxPos {
		fs.Usage()
		return nil, flag.ErrHelp
	}
	if o := fs.Lookup("output").Value.String(); o != "table" && o != "json" {
		return nil, fmt.Errorf("unknown output format %q (want table or json)", o)
	}
	return pos, nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// ---- config ----

type config struct {
	Server string `json:"server"`
	Token  string `json:"token"`
	CA     string `json:"ca,omitempty"` // Server's private CA, trusted at login by its fingerprint (Q499)
}

func (c *CLI) configPath() (string, error) {
	dir := c.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home := c.Getenv("HOME")
		if home == "" {
			var err error
			if home, err = os.UserHomeDir(); err != nil {
				return "", err
			}
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "omegacd", "config.json"), nil
}

// client resolves server and token: flag, then environment, then the config file.
func (c *CLI) client(o opts) (*client, error) {
	var cfg config
	if p, err := c.configPath(); err == nil { // without a home folder, flags and environment alone
		b, err := os.ReadFile(p)
		switch {
		case errors.Is(err, fs.ErrNotExist): // not logged in
		case err != nil:
			return nil, fmt.Errorf("%s: %w", p, err)
		default:
			if err := json.Unmarshal(b, &cfg); err != nil {
				return nil, fmt.Errorf("%s: %v", p, err)
			}
		}
	}
	server := first(o.server, c.Getenv("OMEGACD_SERVER"), cfg.Server)
	token := first(o.token, c.Getenv("OMEGACD_TOKEN"), cfg.Token)
	if server == "" || token == "" {
		return nil, errUnauthorized
	}
	// warn unless asked: the CLI talks to people, its output is what they read
	log, err := logging.New(c.Stderr, cmp.Or(c.Getenv("OMEGACD_LOG_LEVEL"), "warn"), c.Getenv("OMEGACD_LOG_FORMAT"))
	if err != nil {
		return nil, err
	}
	c.cl = &client{server: strings.TrimRight(server, "/"), token: token, log: log.With("component", "cli"), http: http.DefaultClient}
	if cfg.CA != "" && c.cl.server == strings.TrimRight(cfg.Server, "/") { // the CA is that server's only
		if err := c.cl.trust(cfg.CA); err != nil {
			return nil, err
		}
	} else if cfg.CA != "" {
		c.cl.log.Debug("the saved private CA is another server's: not trusted here", "saved", cfg.Server, "server", c.cl.server)
	}
	return c.cl, nil
}

func first(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func (c *CLI) login(ctx context.Context, args []string) error {
	var o opts
	var caFingerprint string
	fs := c.flags("login", &o)
	fs.StringVar(&caFingerprint, "ca-fingerprint", "", "trust OmegaCD's private CA if its SHA-256 fingerprint is this one (install.sh printed it)")
	pos, err := parse(fs, args, 0, 1)
	if err != nil {
		return err
	}
	if len(pos) == 1 && o.server == "" {
		o.server = pos[0]
	}
	// the token asked for, not typed on the command line, where the shell's history keeps it (M7-04 finding 54)
	if o.server != "" && o.token == "" && c.Getenv("OMEGACD_TOKEN") == "" {
		if o.token, err = c.readToken(); err != nil {
			return err
		}
	}
	cl, err := c.client(o)
	if errors.Is(err, errUnauthorized) {
		return errors.New("login needs OmegaCD's URL: omegacd login https://omegacd.example.com")
	}
	if err != nil {
		return err
	}
	var me struct {
		Username string `json:"username"`
	}
	err = cl.do(ctx, "GET", "/api/auth/me", nil, &me)
	if errors.As(err, new(x509.UnknownAuthorityError)) { // a private CA: trusted once its fingerprint is checked (Q499)
		if err = c.trustCA(ctx, cl, err, caFingerprint); err == nil {
			err = cl.do(ctx, "GET", "/api/auth/me", nil, &me)
		}
	}
	if err != nil {
		return err
	}
	p, err := c.configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(config{cl.server, cl.token, cl.ca}, "", "  ")
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(p, 0o600); err != nil { // coverage: unreachable, the file was just written by this user; WriteFile keeps the mode of an existing file
		return err
	}
	fmt.Fprintf(c.Stdout, "Logged in to %s as %s; saved to %s\n", cl.server, me.Username, p)
	return nil
}

// trustCA has cl trust the private CA cl's server serves at /api/ca.pem, once its fingerprint is the one given or a
// person said yes to it on the terminal (Q499); untrusted is the TLS error that sent login here.
func (c *CLI) trustCA(ctx context.Context, cl *client, untrusted error, want string) error {
	// fetched without checking the server: nothing in it is trusted until its fingerprint is
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	req, _ := http.NewRequestWithContext(ctx, "GET", cl.server+"/api/ca.pem", nil)
	resp, err := insecure.Do(req)
	if err != nil {
		return fmt.Errorf("%w; and %s/api/ca.pem: %v", untrusted, cl.server, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	block, _ := pem.Decode(b)
	if resp.StatusCode != http.StatusOK || block == nil || block.Type != "CERTIFICATE" {
		return fmt.Errorf("%w; and %s serves no private CA (%s): give this computer the CA OmegaCD's certificate is from",
			untrusted, cl.server, resp.Status)
	}
	fp := domain.CertFingerprint(block.Bytes)
	switch {
	case want != "":
		if !strings.EqualFold(want, fp) {
			return fmt.Errorf("%s's private CA has SHA-256 fingerprint %s, not --ca-fingerprint's %s: not trusted", cl.server, fp, want)
		}
	case c.StdinTTY:
		fmt.Fprintf(c.Stderr, "%s's certificate is from a private CA, SHA-256 fingerprint:\n\n  %s\n\n"+
			"Compare it with the one install.sh printed (Add Host shows it too). Trust it? [y/N] ", cl.server, fp)
		ans, _ := bufio.NewReader(c.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
			return &exitError{1, "not trusted"}
		}
	default:
		return fmt.Errorf("%s's certificate is from a private CA with SHA-256 fingerprint %s: if it is the one install.sh "+
			"printed, log in again with --ca-fingerprint %s", cl.server, fp, fp)
	}
	cl.log.Debug("trusting the private CA", "server", cl.server, "fingerprint", fp)
	return cl.trust(string(pem.EncodeToMemory(block)))
}

// readToken is the API token, asked for on a terminal without echo, else the first line of stdin.
func (c *CLI) readToken() (string, error) {
	if c.StdinTTY {
		fmt.Fprint(c.Stderr, "API token (OmegaCD → Settings → API tokens): ")
		b, err := c.ReadHidden()
		fmt.Fprintln(c.Stderr)
		return strings.TrimSpace(string(b)), err
	}
	line, _ := bufio.NewReader(c.Stdin).ReadString('\n')
	if line = strings.TrimSpace(line); line == "" {
		return "", errors.New("no API token: type it when asked, or pipe it in (omegacd login URL < token-file)")
	}
	return line, nil
}

func (c *CLI) logout(ctx context.Context, args []string) error {
	var o opts
	if _, err := parse(c.flags("logout", &o), args, 0, 0); err != nil {
		return err
	}
	p, err := c.configPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Fprintln(c.Stdout, "Logged out")
	return nil
}

// version prints this CLI's version and, when one is configured, the server it talks to and that one's (Q387).
func (c *CLI) version(ctx context.Context, args []string) error {
	var o opts
	if _, err := parse(c.flags("version", &o), args, 0, 0); err != nil {
		return err
	}
	fmt.Fprintln(c.Stdout, "omegacd "+version.String())
	cl, err := c.client(o)
	if errors.Is(err, errUnauthorized) {
		fmt.Fprintln(c.Stdout, "server: none configured (omegacd login, or OMEGACD_SERVER and OMEGACD_TOKEN)")
		return nil
	}
	if err != nil { // a saved login it can't read
		return err
	}
	v, err := cl.serverVersion(ctx)
	if err != nil {
		fmt.Fprintf(c.Stdout, "server %s: %v\n", cl.server, err)
		return nil
	}
	fmt.Fprintf(c.Stdout, "server %s: omegacd %s\n", cl.server, v)
	return nil
}

// keygen writes a new age identity in age-keygen's format, so installing OmegaCD needs no age tools. By default it
// goes where sops reads keys (Q290): a person's key, for the files the Hosts' secrets are in. It works offline and
// never overwrites a file: losing a key loses what only it can open.
func (c *CLI) keygen(ctx context.Context, args []string) error {
	var o opts
	fs := c.flags("keygen", &o)
	out := fs.String("out", "", "write the key to FILE (mode 0600), - for stdout (default: sops's keys file, $XDG_CONFIG_HOME or your config dir + sops/age/keys.txt)")
	if _, err := parse(fs, args, 0, 0); err != nil {
		return err
	}
	path := *out
	if path == "" {
		var err error
		if path, err = sopsKeysFile(c.Getenv); err != nil {
			return fmt.Errorf("find sops's keys file: %w (or pass --out FILE)", err)
		}
		if id, err := crypto.LoadIdentity(path); err == nil {
			fmt.Fprintf(c.Stderr, "%s holds a key already: no new one (--out FILE for another).\nPublic key: %s\n", path, id.Recipient())
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
	}
	id, err := age.GenerateX25519Identity()
	if err != nil { // coverage: unreachable, generating reads the system's randomness, which doesn't fail
		return err
	}
	key := fmt.Sprintf("# created: %s\n# public key: %s\n%s\n", time.Now().Format(time.RFC3339), id.Recipient(), id)
	if path == "-" {
		_, err = io.WriteString(c.Stdout, key)
	} else {
		var f *os.File
		if f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return err
		}
		if _, err = f.WriteString(key); err == nil {
			err = f.Close()
		} else { // coverage: unreachable, writing a few bytes to a file just created
			f.Close()
		}
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(c.Stderr, "Public key: "+id.Recipient().String())
	if *out == "" {
		fmt.Fprintf(c.Stderr, "Written to %s, where sops reads it. Your OmegaCD's admin adds the public key: omegacd secrets key add NAME %s\n", path, id.Recipient())
	}
	return nil
}

// sopsKeysFile is where sops reads age keys by default: $XDG_CONFIG_HOME, which it honors on macOS too, else the
// user's config dir (~/.config, ~/Library/Application Support), then sops/age/keys.txt.
func sopsKeysFile(getenv func(string) string) (string, error) {
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" {
		var err error
		if dir, err = os.UserConfigDir(); err != nil {
			return "", err
		}
	}
	return filepath.Join(dir, "sops", "age", "keys.txt"), nil
}

// sourceCerts writes the CA, server and client certificates for omegacd source-server and the Control Plane.
func (c *CLI) sourceCerts(ctx context.Context, args []string) error {
	var o opts
	var hosts multiFlag
	fs := c.flags("source-certs", &o)
	out := fs.String("out", ".", "directory to write ca.pem, server.pem/.key and client.pem/.key into")
	fs.Var(&hosts, "host", "a name or address the Source Server is reached by (repeatable; default localhost and 127.0.0.1)")
	if _, err := parse(fs, args, 0, 0); err != nil {
		return err
	}
	if len(hosts) == 0 {
		hosts = multiFlag{"localhost", "127.0.0.1"}
	}
	if err := source.GenerateCerts(*out, hosts); err != nil {
		return err
	}
	fmt.Fprintf(c.Stderr, "Wrote %s: give the Source Server ca.pem, server.pem and server.key; the Control Plane ca.pem, client.pem and client.key (OMEGACD_SOURCE_TLS_DIR on both)\n", *out)
	return nil
}

// ---- HTTP client ----

type client struct {
	server, token string
	ca            string // the server's private CA, PEM, when trusted (Q499)
	log           *slog.Logger
	http          *http.Client
}

// trust has cl trust the private CA ca (PEM) besides the system's.
func (cl *client) trust(ca string) error {
	pool, err := x509.SystemCertPool()
	if err != nil { // coverage: unreachable, on Linux and macOS it returns an empty pool rather than fail
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		return errors.New("the saved private CA holds no certificate: omegacd login again")
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	cl.ca, cl.http = ca, &http.Client{Transport: t}
	return nil
}

func (cl *client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil { // coverage: unreachable, the CLI's bodies are its own plain structs and maps
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, cl.server+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cl.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	start := time.Now()
	resp, err := cl.http.Do(req)
	if err != nil {
		return nil, err
	}
	cl.log.DebugContext(ctx, "api", "method", method, "path", path, "status", resp.StatusCode, "duration", time.Since(start))
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errUnauthorized
	}
	if resp.StatusCode == http.StatusNotFound && path != versionPath {
		// a v0.1 server answers a v0.2 call with a bare "not found": say what it is instead (Q387)
		if v, err := cl.serverVersion(ctx); err == nil && strings.HasPrefix(v, "v0.1") {
			return nil, fmt.Errorf("%s runs OmegaCD %s: this CLI is %s; log in to a v0.2 OmegaCD (omegacd login), or use a v0.1 CLI with it",
				cl.server, v, version.String())
		}
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return nil, errors.New(e.Error)
	}
	return nil, fmt.Errorf("%s %s: %s", method, path, resp.Status)
}

const versionPath = "/api/version"

// serverVersion is the version the server reports (public, like on its login page).
func (cl *client) serverVersion(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	if err := cl.do(ctx, "GET", versionPath, nil, &v); err != nil {
		return "", err
	}
	return v.Version, nil
}

// do sends body as JSON and decodes the response into out (if not nil).
func (cl *client) do(ctx context.Context, method, path string, body, out any) error {
	resp, err := cl.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func appPath(name string, rest ...string) string {
	return "/api/apps/" + strings.Join(append([]string{url.PathEscape(name)}, rest...), "/")
}

// sse calls fn for each event of the stream until it ends or fn returns false.
func sse(r io.Reader, fn func(event, data string) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 2<<20)
	var event string
	var data []string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if event != "" || data != nil {
				if !fn(cmp.Or(event, "message"), strings.Join(data, "\n")) {
					return nil
				}
			}
			event, data = "", nil
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			d := strings.TrimPrefix(line, "data:")
			data = append(data, strings.TrimPrefix(d, " "))
		}
	}
	return sc.Err()
}

// ---- output ----

const (
	red    = "31"
	green  = "32"
	yellow = "33"
	cyan   = "36"
	grey   = "90"
)

func (c *CLI) color() bool { return c.StdoutTTY && c.Getenv("NO_COLOR") == "" }

func (c *CLI) paint(code, s string) string {
	if !c.color() || code == "" || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func statusColor(s string) string {
	switch s {
	case "Synced", "Healthy", "Succeeded", "true":
		return green
	case "OutOfSync", "Progressing", "Running", "Deleting":
		return yellow
	case "Degraded", "Failed", "Missing", "false":
		return red
	}
	return ""
}

// table prints rows with aligned columns; cells are colored after padding so escapes don't break alignment.
func (c *CLI) table(header []string, rows [][]string, colorCols ...int) {
	widths := make([]int, len(header))
	for _, r := range append([][]string{header}, rows...) {
		for i, cell := range r {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	colored := map[int]bool{}
	for _, i := range colorCols {
		colored[i] = true
	}
	for n, r := range append([][]string{header}, rows...) {
		var b strings.Builder
		for i, cell := range r {
			pad := ""
			if i < len(r)-1 {
				pad = strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell)+2)
			}
			if n > 0 && colored[i] {
				cell = c.paint(statusColor(cell), cell)
			}
			b.WriteString(cell + pad)
		}
		fmt.Fprintln(c.Stdout, strings.TrimRight(b.String(), " "))
	}
	if c.cl != nil { // which server this was, on stderr: the table stays the output (Q387)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		v, err := c.cl.serverVersion(ctx)
		if err != nil {
			v = "version unknown: " + err.Error()
		}
		fmt.Fprintf(c.Stderr, "server %s (%s)\n", c.cl.server, v)
	}
}

func (c *CLI) printJSON(v any) error {
	enc := json.NewEncoder(c.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func shortSHA(s string) string { return s[:min(len(s), 7)] }

func ago(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}
