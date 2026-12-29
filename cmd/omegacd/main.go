// Command omegacd is GitOps continuous delivery for Docker Compose.
package main

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/obleey/omegacd/internal/agent"
	"github.com/obleey/omegacd/internal/agents"
	"github.com/obleey/omegacd/internal/api"
	"github.com/obleey/omegacd/internal/blob"
	"github.com/obleey/omegacd/internal/cli"
	"github.com/obleey/omegacd/internal/config"
	"github.com/obleey/omegacd/internal/controller"
	"github.com/obleey/omegacd/internal/crypto"
	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/engine"
	"github.com/obleey/omegacd/internal/logging"
	"github.com/obleey/omegacd/internal/source"
	"github.com/obleey/omegacd/internal/store"
	"github.com/obleey/omegacd/internal/version"
	"github.com/obleey/omegacd/web"
)

func main() {
	// no args or "server" runs the server, "source-server" the standalone Source Server, "agent" the Agent,
	// "reset-admin-password" resets the server's admin password from its machine, "config show" prints the settings
	// in effect; anything else is a CLI command
	run, section := run, "controlPlane" // the process's section of omegacd.yaml (Q389)
	var cfg *config.File
	switch {
	case len(os.Args) > 1 && os.Args[1] == "reset-admin-password":
		run = func(*slog.Logger) error { return resetAdminPassword(context.Background(), os.Stdout) }
	case len(os.Args) > 1 && os.Args[1] == "source-server":
		run, section = runSourceServer, "sourceServer"
	case len(os.Args) > 1 && os.Args[1] == "agent":
		if len(os.Args) > 2 && slices.Contains([]string{"-h", "--help", "help"}, os.Args[2]) {
			agent.Usage(os.Stdout)
			return
		}
		run, section = runAgent, "agent"
	case len(os.Args) > 2 && os.Args[1] == "config" && os.Args[2] == "example": // reads no settings file
		if err := configExample(os.Stdin, os.Stdout, os.Stderr, os.Args[3:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	case len(os.Args) > 1 && os.Args[1] == "config":
		run, section = func(*slog.Logger) error { return showConfig(os.Stdout, cfg, os.Getenv, os.Args[2:]) }, ""
	case len(os.Args) > 1 && os.Args[1] != "server":
		os.Exit(cli.Main(os.Args[1:]))
	}
	cfg, cerr := config.Load(os.Getenv)
	var set []string
	if cerr == nil && section != "" {
		set, cerr = cfg.Apply(section, os.Getenv, os.Setenv) // before anything reads the environment
	}
	log, err := logging.New(os.Stderr, os.Getenv("OMEGACD_LOG_LEVEL"), os.Getenv("OMEGACD_LOG_FORMAT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if cerr == nil {
		cerr = run(logSettings(log, cfg, section, set))
	}
	if cerr != nil {
		log.Error("fatal", "err", cerr)
		os.Exit(1)
	}
}

// logSettings says which settings file the process read, and the keys it took from it (never a value), and returns log.
func logSettings(log *slog.Logger, cfg *config.File, section string, set []string) *slog.Logger {
	switch {
	case section == "": // config show prints it
	case cfg.Path != "":
		log.Info("settings", "file", cfg.Path, "section", section, "fromFile", set)
	default:
		path, _ := config.Path(os.Getenv)
		log.Debug("no settings file: defaults and environment", "looked", path)
	}
	return log
}

// configExample is omegacd config example [--update FILE|-] [--env-file FILE]... [--set NAME=VALUE]... [--default
// NAME=VALUE]... [--section NAME,…] (Q396): a whole commented omegacd.yaml, or FILE with what it lacks added; the
// values of the env files and --set (variable names) set in the sections named, --default's where FILE doesn't set them. install.sh writes and converts the files with it (Q395).
func configExample(stdin io.Reader, stdout, stderr io.Writer, args []string) error {
	flags := flag.NewFlagSet("config example", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	update := flags.String("update", "", "")
	section := flags.String("section", "", "")
	var envFiles []string
	values, defaults := map[string]string{}, map[string]string{}
	flags.Func("env-file", "", func(v string) error { envFiles = append(envFiles, v); return nil })
	flags.Func("set", "", func(v string) error { return pair(values, v) })
	flags.Func("default", "", func(v string) error { return pair(defaults, v) })
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
		return fmt.Errorf("%v: usage: omegacd config example [--update FILE|-] [--env-file FILE]... [--set NAME=VALUE]... "+
			"[--default NAME=VALUE]... [--section NAME,…]", cmp.Or(err, errors.New("too many arguments")))
	}
	env := map[string]string{} // the env files' values, under --set's
	for _, f := range envFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		m, err := dotenv.UnmarshalWithLookup(string(b), nil)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		maps.Copy(env, m)
	}
	maps.Copy(env, values)
	var old []byte
	var err error
	switch *update {
	case "":
	case "-":
		old, err = io.ReadAll(stdin)
	default:
		if old, err = os.ReadFile(*update); errors.Is(err, fs.ErrNotExist) {
			err = nil // a first install: the whole example
		}
	}
	if err != nil {
		return err
	}
	var only []string
	if *section != "" {
		only = strings.Split(*section, ",")
	}
	out, report := config.Update(old, env, defaults, only, cmp.Or(version.Version, "dev"))
	for _, r := range report {
		fmt.Fprintln(stderr, "omegacd.yaml:", r)
	}
	_, err = stdout.Write(out)
	return err
}

// pair adds NAME=VALUE, a line of an env file (quoted as Compose's .env may be), to m.
func pair(m map[string]string, kv string) error {
	p, err := dotenv.UnmarshalWithLookup(kv, nil)
	if err != nil || len(p) != 1 {
		return errors.New("want NAME=VALUE")
	}
	maps.Copy(m, p)
	return nil
}

// showConfig is omegacd config show [--section NAME]: the settings in effect, secrets as ••••, each with where it
// comes from (Q392).
func showConfig(w io.Writer, cfg *config.File, getenv func(string) string, args []string) error {
	fs := flag.NewFlagSet("config show", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	section := fs.String("section", "", "")
	if len(args) == 0 || args[0] != "show" || fs.Parse(args[1:]) != nil || fs.NArg() > 0 {
		return errors.New("usage: omegacd config show [--section controlPlane|sourceServer|agent]")
	}
	return cfg.Show(w, getenv, *section)
}

func run(log *slog.Logger) error {
	var (
		addr       = cmp.Or(os.Getenv("OMEGACD_ADDR"), ":8080")
		dataDir    = cmp.Or(os.Getenv("OMEGACD_DATA"), "/data")
		ageKeyFile = cmp.Or(os.Getenv("OMEGACD_AGE_KEY_FILE"), "/etc/omegacd/age.key")
	)
	poll, err := pollInterval(os.Getenv("OMEGACD_POLL_INTERVAL"))
	if err != nil {
		return err
	}
	keep, maxAge, err := historySettings(os.Getenv("OMEGACD_HISTORY_KEEP"), os.Getenv("OMEGACD_HISTORY_MAX_AGE"))
	if err != nil {
		return err
	}
	sessionIdle, err := positiveDuration("OMEGACD_SESSION_IDLE", "30m")
	if err != nil {
		return err
	}
	sessionMax, err := positiveDuration("OMEGACD_SESSION_MAX", "12h")
	if err != nil {
		return err
	}
	msg, level, err := listenCheck(addr, os.Getenv("OMEGACD_BIND"), strings.ToLower(strings.TrimSpace(os.Getenv("OMEGACD_BIND_PUBLIC"))),
		inContainer("/.dockerenv", "/run/.containerenv"))
	if err != nil {
		return err
	}
	if msg != "" {
		log.Log(context.Background(), level, msg)
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return fmt.Errorf("data dir: %w (set OMEGACD_DATA to a folder this user owns or can create)", err)
	}

	ctx, stop := stopOnSignal(log)
	defer stop()

	id, created, err := crypto.LoadOrCreateIdentity(ageKeyFile)
	if err != nil {
		return fmt.Errorf("master key: %w (OMEGACD_AGE_KEY_FILE)", err)
	}
	if created { // Q115
		log.Warn("created the Master Key: back it up apart from omegacd backup's files; losing it means entering the "+
			"registry credentials again", "path", ageKeyFile, "recipient", id.Recipient().String())
	}
	st, err := store.Open(filepath.Join(dataDir, "omegacd.db"), crypto.NewSealer(id))
	if err != nil {
		return err
	}
	defer st.Close()
	knownHosts := cmp.Or(os.Getenv("OMEGACD_SSH_KNOWN_HOSTS"), "/etc/omegacd/known_hosts") // Git over SSH (Q106)
	var src domain.Source
	var backupFiles []string // a standalone Source Server's credentials are backed up with it
	if u := os.Getenv("OMEGACD_SOURCE_SERVER"); u != "" {
		c, err := source.Dial(u, sourceTLSDir(), log.With("component", "source"))
		if err != nil {
			return err
		}
		defer c.Close()
		src = c
		log.Info("using the standalone source server", "url", u)
	} else {
		s, err := source.NewServer(dataDir)
		if err != nil {
			return err
		}
		s.KnownHostsFile = knownHosts
		s.Log = log.With("component", "source")
		go s.CollectBlobs(ctx)
		src = s
		backupFiles = []string{filepath.Join(dataDir, "credentials.age")}
	}

	// the files delivered, kept apart from an in-process Source Server's blobs, which it collects as a cache (Q121)
	payloads, err := blob.Open(filepath.Join(dataDir, "payloads"))
	if err != nil {
		return fmt.Errorf("data dir: %w (OMEGACD_DATA)", err)
	}
	hub := agents.New(st, log.With("component", "agents"))
	ctl := controller.New(controller.Config{
		Agents: hub, Store: st, Source: src, Blobs: payloads, PollInterval: poll,
		NormalizeURL: source.NormalizeURL,
		ObserveSync:  api.ObserveSync,
		Log:          log.With("component", "controller"),
	})
	if c, ok := src.(*source.Client); ok { // a standalone Source Server back: what it left Unknown at once (Q381)
		c.OnBack = func() { ctl.SourceBack(ctx) }
	}
	hub.Blob = ctl.Blob // the files as rendered, secrets still encrypted: only the Agent decrypts (Q19)
	hub.SyncFile = ctl.SyncFile
	hub.Reported, hub.Resynced, hub.Removed, hub.Progress, hub.Status, hub.HostChanged = ctl.AgentReported, ctl.Resynced,
		ctl.AgentRemoved, ctl.AgentProgress, ctl.AgentStatusChanged, ctl.HostChanged

	passwordFile := filepath.Join(dataDir, api.InitialPasswordFile)
	if err := api.EnsureAdmin(ctx, st, passwordFile, log.With("component", "api")); err != nil {
		return err
	}
	proxies, err := api.ParseTrustedProxies(os.Getenv("OMEGACD_TRUSTED_PROXIES"))
	if err != nil {
		return err
	}
	caFingerprint := strings.TrimSpace(os.Getenv("OMEGACD_CA_FINGERPRINT"))
	caFile := strings.TrimSpace(os.Getenv("OMEGACD_CA_FILE"))
	ca, err := loadCA(caFile, caFingerprint)
	if err != nil {
		return err
	}
	if ca != nil {
		log.Info("serving the private CA at /api/ca.pem, for omegacd login to trust once its fingerprint is checked", "fingerprint", caFingerprint)
	} else if caFile != "" {
		log.Info("no private CA to serve yet: controlPlane.caFile is empty until install.sh has Caddy's CA", "file", caFile)
	}
	if os.Getenv("OMEGACD_WEBHOOK_SECRET") == "" { // Q134
		log.Warn("OMEGACD_WEBHOOK_SECRET is unset: anyone who can reach /api/webhooks/ can make OmegaCD fetch Git and " +
			"reconcile; set a secret, and the same one in your Git host's webhooks")
	}
	ui, err := fs.Sub(web.Build, "build")
	if err != nil { // coverage: unreachable, Sub fails only on an invalid path, and "build" is one
		return err
	}
	srv := &http.Server{
		Addr: addr,
		Handler: api.New(api.Config{
			Controller: ctl,
			Store:      st,
			Agents:     hub,
			Backup: func(ctx context.Context, w io.Writer) error {
				return writeBackup(ctx, st, backupFiles, w)
			},
			Source:              src,
			SourceURL:           os.Getenv("OMEGACD_SOURCE_SERVER"),
			PublicURL:           os.Getenv("OMEGACD_PUBLIC_URL"),
			CAFingerprint:       caFingerprint,
			CA:                  ca,
			ListenPort:          listenPort(addr),
			WebhookSecret:       os.Getenv("OMEGACD_WEBHOOK_SECRET"),
			WebhookParse:        source.ParseWebhook,
			TrustedProxies:      proxies,
			UI:                  ui,
			InitialPasswordFile: passwordFile,
			SessionIdle:         sessionIdle,
			SessionMax:          sessionMax,
			Log:                 log.With("component", "api"),
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go ctl.Run(ctx)
	go prune(ctx, log.With("component", "history"), st, payloads, keep, maxAge, time.Hour)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Info("omegacd listening", "addr", addr, "data", dataDir, "poll", poll)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	hub.Close() // the Agents' sessions end before the store closes: each records its Agent leaving
	return nil
}

func sourceTLSDir() string {
	return cmp.Or(os.Getenv("OMEGACD_SOURCE_TLS_DIR"), "/etc/omegacd/source-tls")
}

// runSourceServer serves the Source Server over gRPC with mutual TLS: only the Control Plane, holding the client
// certificate from omegacd source-certs, gets in (Q15, Q45).
func runSourceServer(log *slog.Logger) error {
	var (
		addr    = cmp.Or(os.Getenv("OMEGACD_SOURCE_ADDR"), ":9090")
		dataDir = cmp.Or(os.Getenv("OMEGACD_DATA"), "/data")
	)
	cfg, err := source.ServerTLS(sourceTLSDir())
	if err != nil {
		return fmt.Errorf("source server certificates (omegacd source-certs makes them): %w", err)
	}
	src, err := source.NewServer(dataDir)
	if err != nil {
		return err
	}
	src.KnownHostsFile = cmp.Or(os.Getenv("OMEGACD_SSH_KNOWN_HOSTS"), "/etc/omegacd/known_hosts")
	src.Log = log.With("component", "source")
	g := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)),
		grpc.ChainUnaryInterceptor(source.ReceiveTrail), grpc.ChainStreamInterceptor(source.ReceiveTrailStream))
	source.Serve(g, src, src.Log)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	ctx, stop := stopOnSignal(log)
	defer stop()
	go src.CollectBlobs(ctx)
	go func() {
		<-ctx.Done()
		g.GracefulStop()
	}()
	log.Info("omegacd source server listening", "addr", addr, "data", dataDir)
	return g.Serve(l)
}

// runAgent runs the Agent on this Host (Q3, Q10) until it is stopped. "omegacd agent restore --files" only writes
// the deployed Applications' files back from the cache, without any engine: before Docker starts at boot (Q59).
// "omegacd agent rollback [APP [REVISION]]" lists the cached Revisions, or deploys one again from the cache (Q25).
func runAgent(log *slog.Logger) error {
	args := os.Args[2:]
	filesOnly := len(args) == 2 && args[0] == "restore" && args[1] == "--files"
	rollback := len(args) >= 1 && len(args) <= 3 && args[0] == "rollback"
	if len(args) > 0 && !filesOnly && !rollback {
		return fmt.Errorf("usage: omegacd agent [restore --files | rollback [APP [REVISION]]] (omegacd agent --help: its settings)")
	}
	if err := useDockerHost(log, os.Getenv, isSocket); err != nil {
		return err
	}
	rootless := os.Geteuid() == 0 && agent.RootlessContainer(context.Background(), log)
	if rootless {
		log.Info("running as root in a rootless engine's container: that is the unprivileged user on the host (Q240)")
	}
	cfg, err := agent.LoadConfig(os.Getenv, os.Geteuid(), rootless)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil { // keys live here: owner-only
		return fmt.Errorf("state dir: %w (set OMEGACD_AGENT_STATE_DIR to a folder the Agent's user owns)", err)
	}
	if err := agent.CheckStateDir(cfg.StateDir); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o750); err != nil {
		return fmt.Errorf("work dir: %w (set OMEGACD_AGENT_WORKDIR to a folder the Agent's user owns, "+
			"or give it this one, e.g. RuntimeDirectory=omegacd in its systemd unit)", err)
	}
	ctx, stop := stopOnSignal(log)
	defer stop()
	if !filesOnly && !(rollback && len(args) < 3) { // listing touches no container
		for _, root := range append([]string{cfg.WorkDir}, cfg.WorkDirAllow...) { // every root: Docker resolves binds there (Q57)
			if err := agent.CheckPathParity(ctx, root); err != nil {
				return err
			}
		}
		if err := agent.OwnWorkDir(ctx, cfg.WorkDir, log.With("component", "agent")); err != nil {
			return fmt.Errorf("work dir %s: %w", cfg.WorkDir, err)
		}
	}
	db, err := agent.OpenDB(filepath.Join(cfg.StateDir, "agent.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	cache, err := agent.OpenCache(db, filepath.Join(cfg.StateDir, "cache"), cfg.CacheRevisions)
	if err != nil {
		return err
	}
	hostKey, err := agent.HostKey(cfg.StateDir)
	if err != nil {
		return err
	}
	signingKey, err := agent.SigningKey(cfg.StateDir)
	if err != nil {
		return err
	}
	secrets := agent.NewSecrets(cfg.SecretGroup, agent.SOPS{HostKey: hostKey})
	work := agent.NewWorkDir(cfg.WorkDir, db, cache, log.With("component", "agent"))
	work.Allow = cfg.WorkDirAllow
	if filesOnly {
		return agent.New(db, cache, work, secrets, nil, log.With("component", "agent")).RestoreFiles(ctx)
	}
	if rollback && len(args) < 3 {
		return listCached(ctx, os.Stdout, agent.New(db, cache, work, secrets, nil, log.With("component", "agent")), db, args[1:])
	}
	if rollback {
		eng, err := engine.New(engineConfig(cfg, log))
		if err != nil { // coverage: unreachable, engine.New only builds clients, which can't fail
			return err
		}
		defer eng.Close()
		if err := agent.New(db, cache, work, secrets, eng, log.With("component", "agent")).Rollback(ctx, args[1], args[2]); err != nil {
			return err
		}
		fmt.Printf("%s rolled back to %s on this Host; the Control Plane shows it rolled back, its Auto-Sync off\n", args[1], args[2])
		return nil
	}
	warnPlatform(log, runtime.GOOS)
	for _, root := range append([]string{cfg.WorkDir}, cfg.WorkDirAllow...) {
		if agent.WorkDirOnDisk(root) {
			log.Warn("a work dir is not in RAM: decrypted secrets written there stay on disk, also across reboots; "+
				"keep work dirs on a tmpfs (such as /run/omegacd) to keep them off disk", "workdir", root)
		}
	}
	apps, err := db.ListApps(ctx)
	if err != nil {
		return fmt.Errorf("the Agent's database %s: %w", filepath.Join(cfg.StateDir, "agent.db"), err)
	}
	detected, err := agent.DetectEngine(ctx)
	switch {
	case ctx.Err() != nil: // stopped while asking: the stopping line says so, not a missing engine (M7-04 finding 46, Q434)
		return nil
	case err != nil:
		log.Warn("no container engine reachable (DOCKER_HOST or the default socket)", "err", err)
	default:
		log.Info("container engine", "engine", detected.Name, "version", detected.Version, "rootless", detected.Rootless,
			"os", detected.OS, "arch", detected.Arch)
	}
	eng, err := engine.New(engineConfig(cfg, log))
	if err != nil { // coverage: unreachable, engine.New only builds clients, which can't fail
		return err
	}
	defer eng.Close()
	log.Info("omegacd agent", "state", cfg.StateDir, "workdir", cfg.WorkDir, "controlPlane", cfg.ControlPlane,
		"cacheRevisions", cfg.CacheRevisions, "apps", len(apps), "hostKey", hostKey.Recipient().String(),
		"fingerprint", domain.Fingerprint(signingKey.Public().(ed25519.PublicKey)), "allow", cfg.Allow)
	log.Info("omegacd agent running")
	ag := agent.New(db, cache, work, secrets, eng, log.With("component", "agent"))
	ag.AllowImport = cfg.Import
	if cfg.Import {
		log.Warn("import allowed: the Control Plane can read this Host's stacks and their secrets; remove OMEGACD_AGENT_IMPORT once they are imported")
	}
	ag.AllowAdopt = cfg.Adopt
	if cfg.Adopt {
		log.Warn("adopting projects OmegaCD didn't start allowed: remove OMEGACD_AGENT_ADOPT once they are adopted")
	}
	if cfg.ControlPlane != "" {
		var client *http.Client
		if cfg.CAFile != "" {
			if client, err = agent.TrustCA(cfg.CAFile); err != nil {
				return err
			}
		}
		go ag.Connect(ctx, agent.Connection{HTTPClient: client, URL: cfg.ControlPlane, Invite: cfg.Invite, Key: signingKey,
			WorkDir: cfg.WorkDir, WorkDirAllow: cfg.WorkDirAllow,
			KeyPath: filepath.Join(cfg.StateDir, "signing.key"), Engine: detected,
			AgeRecipient: hostKey.Recipient().String(), HostKey: hostKey, Machine: agent.Machine(log, os.Getenv("OMEGACD_AGENT_MACHINE_ID_FILE"))})
	}
	return ag.Run(ctx)
}

// pollInterval reads OMEGACD_POLL_INTERVAL (default 3m); 0 turns polling off, leaving webhooks and Refresh.
func pollInterval(v string) (time.Duration, error) {
	d, err := time.ParseDuration(cmp.Or(strings.TrimSpace(v), "3m"))
	if err != nil || d < 0 {
		return 0, fmt.Errorf("OMEGACD_POLL_INTERVAL must be a duration like 3m, or 0 to turn polling off, not %q", v)
	}
	return d, nil
}

// positiveDuration reads the environment variable name, a Go duration above 0 (def when unset): the UI sessions'
// limits (Q429, Q430).
func positiveDuration(name, def string) (time.Duration, error) {
	v := os.Getenv(name)
	d, err := time.ParseDuration(cmp.Or(strings.TrimSpace(v), def))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a duration above 0 like %s, not %q", name, def, v)
	}
	return d, nil
}

// cgnat is 100.64.0.0/10, a provider's shared address space (Tailscale's too): private to Q418's rule
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// inContainer: one of the files Docker (/.dockerenv) and Podman (/run/.containerenv) put in a container exists, so a
// listen address is on the container's own network
func inContainer(markers ...string) bool {
	for _, f := range markers {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

// listenCheck is Q427's rule for where the Control Plane is reached over plain http: bind, the address Compose
// publishes its port on (OMEGACD_BIND, Q481), else addr's host. Loopback: fine. A private address: a warning to log,
// at every start. A public one, or every address of the machine: refused unless public is "yes", then a warning. In a
// container without bind, an address of every interface is the container's own: -p decides, said at info.
func listenCheck(addr, bind, public string, container bool) (msg string, level slog.Level, err error) {
	host, name, value := bind, "OMEGACD_BIND", bind
	if host == "" {
		h, _, err := net.SplitHostPort(addr)
		if err != nil {
			return "", 0, fmt.Errorf("OMEGACD_ADDR %q: %w", addr, err)
		}
		host, name, value = h, "OMEGACD_ADDR", addr
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return "", 0, nil
	}
	a := netip.IPv4Unspecified()
	if host != "" {
		if a, err = netip.ParseAddr(host); err != nil {
			return "", 0, fmt.Errorf("%s %q: an IP address, or localhost", name, host)
		}
	}
	a = a.Unmap()
	switch {
	case a.IsLoopback():
		return "", 0, nil
	case a.IsUnspecified() && container && bind == "":
		return "listening on every address of this container: where it is reached is the published port's (docker run -p), " +
			"plain http; publish it on 127.0.0.1 and put a TLS proxy in front (README → Reverse proxy)", slog.LevelInfo, nil
	}
	plain := fmt.Sprintf("serving plain http on %s (%s): logins, tokens and the Agents' traffic travel unencrypted on that "+
		"network; put a TLS proxy in front, or Caddy with OMEGACD_TLS=internal (README → Reverse proxy)", value, name)
	if a.IsPrivate() || cgnat.Contains(a) {
		return plain, slog.LevelWarn, nil
	}
	if public == "yes" {
		return plain + "; on a public address too (OMEGACD_BIND_PUBLIC=yes)", slog.LevelWarn, nil
	}
	what := "is a public address"
	if a.IsUnspecified() {
		what = "listens on every address of this machine, public ones too"
	}
	return "", 0, fmt.Errorf("%s=%s %s: OmegaCD would serve plain http on the internet. Listen on 127.0.0.1 or a private "+
		"address with a TLS proxy in front (README → Reverse proxy), or set OMEGACD_BIND_PUBLIC=yes to do it anyway (Q427)", name, value, what)
}

// listenPort is addr's port (":8080" → "8080"), for Add Host (Q403); "" when addr names none.
func listenPort(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return port
}

// loadCA is the private CA's root that `omegacd login` is given (controlPlane.caFile, Q499), refused unless its
// fingerprint is controlPlane.caFingerprint, the one install.sh printed and Add Host shows; nil without a file.
func loadCA(file, fingerprint string) ([]byte, error) {
	if file == "" {
		return nil, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("controlPlane.caFile: %w", err)
	}
	if len(b) == 0 && fingerprint == "" { // internal's, before Caddy made its CA: install.sh writes both once it did
		return nil, nil
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("controlPlane.caFile %s holds no PEM certificate", file)
	}
	if got := domain.CertFingerprint(block.Bytes); !strings.EqualFold(got, fingerprint) {
		return nil, fmt.Errorf("controlPlane.caFile %s has SHA-256 fingerprint %s, not controlPlane.caFingerprint's %s: "+
			"run install.sh again, which writes both", file, got, cmp.Or(fingerprint, "(unset)"))
	}
	return b, nil
}

// warnPlatform says at the Agent's start that goos is for development only, on macOS (Q61, Q149).
func warnPlatform(log *slog.Logger, goos string) {
	if goos == "darwin" {
		log.Warn("macOS is for development only (Q61): Docker Desktop and OrbStack share folders ignoring owners and " +
			"modes, so any container can read decrypted secrets, and there is no systemd; run Agents on Linux")
	}
}

// listCached prints to w the cached Revisions of the Applications named (all when none), newest first, the deployed
// one marked: what omegacd agent rollback can go back to.
func listCached(ctx context.Context, w io.Writer, ag *agent.Agent, db *agent.DB, names []string) error {
	if len(names) == 0 {
		apps, err := db.ListApps(ctx)
		if err != nil {
			return err
		}
		for _, a := range apps {
			names = append(names, a.Name)
		}
		if len(names) == 0 {
			fmt.Fprintln(w, "no Applications deployed on this Host")
		}
	}
	for _, name := range names {
		revs, deployed, err := ag.Cached(ctx, name)
		if err != nil {
			return err
		}
		fmt.Fprintln(w, name)
		for _, r := range revs {
			mark := ""
			if r.Revision == deployed {
				mark = "  (deployed)"
			}
			fmt.Fprintf(w, "  %s  %s%s\n", r.Revision, r.AddedAt.Local().Format("2006-01-02 15:04"), mark)
		}
	}
	return nil
}

// useDockerHost settles the container engine before anything talks to it (M4-04): DOCKER_HOST checked, or the engine's
// socket found and set, the choice logged.
func useDockerHost(log *slog.Logger, getenv func(string) string, isSocket func(string) bool) error {
	host, others, err := engine.DockerHost(getenv, isSocket)
	switch {
	case err != nil:
		return err
	case getenv("DOCKER_HOST") != "":
		log.Info("container engine", "dockerHost", host, "from", "DOCKER_HOST")
		return nil
	case host == "":
		log.Warn("no container engine socket found (rootful or rootless Docker, Podman): trying the default; set DOCKER_HOST if the engine listens elsewhere")
		return nil
	}
	if len(others) > 0 {
		log.Info("container engine socket found, others too: set DOCKER_HOST to use another", "dockerHost", host, "others", others)
	} else {
		log.Info("container engine socket found", "dockerHost", host)
	}
	return os.Setenv("DOCKER_HOST", host)
}

func isSocket(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode()&fs.ModeSocket != 0
}

// stopOnSignal is a context cancelled by SIGINT or SIGTERM, saying so in the log first: a process stopped is never
// silent (M7-04 finding 42). stop cancels it without a word, and returns once the line is written.
func stopOnSignal(log *slog.Logger) (context.Context, context.CancelFunc) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	logged := make(chan struct{})
	go func() {
		<-ctx.Done()
		if err := context.Cause(ctx); err != context.Canceled {
			log.Info("stopping", "reason", err.Error())
		}
		close(logged)
	}()
	return ctx, func() { cancel(); <-logged }
}

// engineConfig is the Agent's engine with what its Host allows Applications beyond their folders (Q568).
func engineConfig(cfg agent.Config, log *slog.Logger) engine.Config {
	return engine.Config{Log: log.With("component", "engine"), Allow: cfg.Allow, StateDir: cfg.StateDir,
		WorkRoots: append([]string{cfg.WorkDir}, cfg.WorkDirAllow...)}
}
