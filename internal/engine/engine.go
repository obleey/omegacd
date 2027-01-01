// Package engine implements domain.Engine with the Docker Compose v5 SDK.
package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/docker/cli/cli/command"
	"github.com/docker/cli/cli/config/configfile"
	"github.com/docker/cli/cli/config/credentials"
	clitypes "github.com/docker/cli/cli/config/types"
	"github.com/docker/cli/cli/flags"
	"github.com/docker/compose/v5/pkg/api"
	"github.com/docker/compose/v5/pkg/compose"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/infolder"
	"github.com/obleey/omegacd/internal/logging"
)

var _ domain.Engine = (*Engine)(nil)

type Config struct {
	Log *slog.Logger // nil: nothing logged
	// What the Host's own settings let Applications use beyond their folders (Q568), and the paths no Application may
	// bind: the Agent's state dir and its work dirs (another Application's folder is in one).
	Allow     []domain.Allow
	StateDir  string
	WorkRoots []string
}

// hostConn is a Docker CLI and Compose service bound to this machine's engine.
type hostConn struct {
	cli     command.Cli
	compose api.Compose
}

// Engine is the container engine of the Agent's own Host (Q107).
type Engine struct {
	cfg Config
	hc  *hostConn

	mu      sync.Mutex
	desired map[string][]string // app name -> service names of the last loaded project
	syncing map[string]bool     // apps whose Sync runs: their containers only created are being started
	held    map[string][]string // app name -> containers its Validate stopped, for its Sync to start again if it fails
}

// New connects to the engine the way the docker CLI does (DOCKER_HOST, contexts).
func New(cfg Config) (*Engine, error) {
	cfg.Log = cmp.Or(cfg.Log, logging.Discard)
	dcli, err := command.NewDockerCli()
	if err != nil { // coverage: unreachable, without options it only sets defaults
		return nil, fmt.Errorf("docker cli: %w", err)
	}
	if err := dcli.Initialize(&flags.ClientOptions{}); err != nil { // coverage: unreachable, fails only on options it isn't given (hosts and a context together)
		return nil, fmt.Errorf("docker cli: %w", err)
	}
	svc, err := newCompose(dcli, nil)
	if err != nil { // coverage: unreachable, newCompose's options (prompt, event processor) never fail
		return nil, err
	}
	return &Engine{cfg: cfg, hc: &hostConn{cli: dcli, compose: svc}, desired: map[string][]string{}, syncing: map[string]bool{}, held: map[string][]string{}}, nil
}

func (e *Engine) Close() error { return e.hc.cli.Client().Close() }

func newCompose(c command.Cli, progress func(domain.ProgressEvent)) (api.Compose, error) {
	return compose.NewComposeService(c,
		compose.WithPrompt(compose.AlwaysOkPrompt()),
		compose.WithEventProcessor(&progressSink{fn: progress}))
}

func (e *Engine) load(ctx context.Context, app domain.Application, dir string) (*types.Project, error) {
	p, err := loadProject(ctx, app, dir)
	if err != nil {
		return nil, redacted(app, dir, err) // a path refused, interpolated
	}
	if err := e.checkPolicy(ctx, app.Name, p, dir); err != nil {
		return nil, redacted(app, dir, err) // the refusal quotes what it refuses, interpolated
	}
	// Same labels compose's own LoadProject sets, plus ours. CustomLabels are not hashed.
	for name, s := range p.Services {
		s.CustomLabels = map[string]string{
			api.ProjectLabel:      p.Name,
			api.ServiceLabel:      name,
			api.VersionLabel:      api.ComposeVersion,
			api.WorkingDirLabel:   p.WorkingDir,
			api.ConfigFilesLabel:  strings.Join(p.ComposeFiles, ","),
			api.OneoffLabel:       "False",
			domain.ManagedLabel:   app.Name,
			domain.ManagedByLabel: domain.ManagedByValue,
		}
		if app.Owner != "" {
			s.CustomLabels[domain.OwnerLabel] = app.Owner
		}
		p.Services[name] = s
	}
	// the volumes and networks Compose creates carry the owner too (Q335); like the services' labels, it isn't hashed,
	// so labelling never recreates one
	if app.Owner != "" {
		for name, v := range p.Volumes {
			if !bool(v.External) {
				v.CustomLabels = v.CustomLabels.Add(domain.OwnerLabel, app.Owner)
				p.Volumes[name] = v
			}
		}
		for name, n := range p.Networks {
			if !bool(n.External) {
				n.CustomLabels = n.CustomLabels.Add(domain.OwnerLabel, app.Owner)
				p.Networks[name] = n
			}
		}
	}
	if err := addContentHashes(p); err != nil {
		return nil, err
	}
	return p, nil
}

func loadProject(ctx context.Context, app domain.Application, dir string) (*types.Project, error) {
	files := app.ComposeFilesIn(dir)
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = filepath.Join(dir, f)
	}
	// Q556: every file read for the project is in its folder; these are read before anything else, .env with the options
	for _, p := range append(slices.Clone(paths), filepath.Join(dir, ".env")) {
		if err := infolder.Check(dir, p); err != nil {
			return nil, err
		}
	}
	envs, walked, err := infolder.Files(dir, paths)
	if err != nil {
		return nil, err
	}
	// nor a FIFO, before compose opens them: a container of the last Revision may have made one (Q572)
	for _, f := range slices.Concat(paths, []string{filepath.Join(dir, ".env")}, envs, walked) {
		if err := infolder.Regular(f); err != nil {
			return nil, err
		}
	}
	// Interpolation sees dir/.env only, never omegacd's process env (unlike compose's
	// default WithOsEnv): the Desired State must come from Git alone, and our env holds secrets.
	opts, err := cli.NewProjectOptions(paths,
		cli.WithWorkingDirectory(dir),
		cli.WithEnvFiles(),
		cli.WithDotEnv,
		cli.WithProfiles(app.Profiles),
		cli.WithName(app.Name),
		cli.WithResolvedPaths(true),
		// env_file and label_file are read once their paths are checked, below; include and extends are checked above
		cli.WithLoadOptions(func(o *loader.Options) {
			o.SkipResolveEnvironment, o.SkipResolveLabels = true, true
		}))
	if err != nil {
		return nil, unquoted(app, dir, err)
	}
	p, err := opts.LoadProject(ctx)
	if err != nil {
		return nil, unquoted(app, dir, err)
	}
	for _, s := range p.Services {
		specs := []types.ContainerSpec{s.ContainerSpec}
		for _, h := range s.PreStart { // a hook's files are read alike
			specs = append(specs, h.ContainerSpec)
		}
		for _, c := range specs {
			for _, f := range c.EnvFiles {
				if err := cmp.Or(infolder.Check(dir, f.Path), infolder.Regular(f.Path)); err != nil {
					return nil, err
				}
			}
			for _, f := range c.LabelFiles {
				if err := cmp.Or(infolder.Check(dir, f), infolder.Regular(f)); err != nil {
					return nil, err
				}
			}
		}
	}
	var objFiles []string
	for _, o := range p.Configs {
		objFiles = append(objFiles, o.File)
	}
	for _, o := range p.Secrets {
		objFiles = append(objFiles, o.File)
	}
	for _, f := range objFiles {
		if f != "" {
			if err := cmp.Or(infolder.Check(dir, f), infolder.Regular(f)); err != nil {
				return nil, err
			}
		}
	}
	if p, err = p.WithServicesEnvironmentResolved(false); err != nil {
		return nil, unquoted(app, dir, err)
	}
	if p, err = p.WithServicesLabelsResolved(false); err != nil {
		return nil, unquoted(app, dir, err)
	}
	return p.WithoutUnnecessaryResources(), nil
}

// dotenvLine is how compose tells a .env or env_file it can't parse: the file, then what the parser says, a line's
// number first when it has one, and the line's content or a value (an unclosed ${, Q572).
var dotenvLine = regexp.MustCompile(`failed to read (.+?): (?:line (\d+))?`)

// unquoted is err without what compose quotes of a .env or env_file (C4): the file may be decrypted, so only its name
// and line go to the Control Plane, and nowhere else.
func unquoted(app domain.Application, dir string, err error) error {
	m := dotenvLine.FindStringSubmatch(err.Error())
	if m == nil {
		return redacted(app, dir, err)
	}
	name, _ := filepath.Rel(dir, m[1]) // inside: what the Agent reads is checked first
	if m[2] == "" {
		return fmt.Errorf("%w: %s doesn't parse as KEY=value, or a ${…} in it can't be filled in", domain.ErrInvalid, name)
	}
	return fmt.Errorf("%w: %s doesn't parse as KEY=value (line %s)", domain.ErrInvalid, name, m[2])
}

// redacted is err with every value of dir's .env compose quotes in it (an interpolated port, an image) told as the
// variable it came from: .env may be decrypted, and the error goes to the Control Plane.
func redacted(app domain.Application, dir string, err error) error {
	if err == nil {
		return nil
	}
	if msg := scrubber(app, dir)(err.Error()); msg != err.Error() {
		return redactedError{msg, err}
	}
	return err
}

// scrubber tells a text without the values of the .env files compose reads for app's project in dir (its folder's,
// an include's), as they are written or as Go, JSON and YAML quote them; a value Compose or the engine changes first
// (an image told without its tag) it doesn't know. Others, a container's, it leaves alone: they'd garble the message.
func scrubber(app domain.Application, dir string) func(string) string {
	var paths []string
	for _, f := range app.ComposeFilesIn(dir) {
		paths = append(paths, filepath.Join(dir, f))
	}
	envs, _, _ := infolder.Files(dir, paths) // one refused: the load said so; its files aren't read
	type pair struct{ k, v string }
	var env []pair // every file's, a name in two told by each value
	for _, f := range append([]string{filepath.Join(dir, ".env")}, envs...) {
		for k, v := range readEnv(dir, f) {
			env = append(env, pair{k, v})
		}
	}
	slices.SortFunc(env, func(a, b pair) int { return cmp.Or(len(b.v)-len(a.v), strings.Compare(a.k, b.k)) })
	return func(msg string) string {
		for _, e := range env {
			k, v := e.k, e.v
			if len(v) < 3 { // shorter ones would garble the message more than they tell
				continue
			}
			q, _ := json.Marshal(v)
			for _, form := range []string{v, strconv.Quote(v)[1 : len(strconv.Quote(v))-1], string(q[1 : len(q)-1]), strings.ReplaceAll(v, "'", "''")} {
				msg = strings.ReplaceAll(msg, form, "${"+k+"}")
			}
		}
		return msg
	}
}

// readEnv is the values of the env file f, read only as a regular file in dir and through no link out of it, a MiB
// at most: a container may have put anything there since the load checked it. None when it isn't, or doesn't parse.
func readEnv(dir, f string) map[string]string {
	rel, err := filepath.Rel(dir, f)
	if err != nil || !filepath.IsLocal(rel) {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	r, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a FIFO doesn't hold it
	if err != nil {
		return nil
	}
	defer r.Close()
	if fi, err := r.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	vals, _ := dotenv.Parse(io.LimitReader(r, 1<<20)) // one that doesn't parse: unquoted told that
	return vals
}

// redactedError is an error told without .env's values, still what it was for errors.Is.
type redactedError struct {
	msg string
	err error
}

func (r redactedError) Error() string { return r.msg }
func (r redactedError) Unwrap() error { return r.err }

// contentHashLabel carries a hash of the files a service reads but compose does not hash:
// file-based configs and secrets, and bind-mounted regular files inside the project dir.
// Labels are part of the config hash, so a content change recreates the container.
const contentHashLabel = "dev.omegacd.content-hash"

func addContentHashes(p *types.Project) error {
	for name, s := range p.Services {
		h := sha256.New()
		n := 0
		add := func(kind, id, file, content string) error {
			if file != "" {
				b, err := readRegular(file)
				if err != nil {
					return fmt.Errorf("service %q %s %q: %w", name, kind, id, err)
				}
				content = string(b)
			}
			fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s", kind, id, len(content), content)
			n++
			return nil
		}
		for _, c := range s.Configs {
			if obj, ok := p.Configs[c.Source]; ok && (obj.File != "" || obj.Content != "") {
				if err := add("config", c.Source+":"+c.Target, obj.File, obj.Content); err != nil {
					return err
				}
			}
		}
		for _, c := range s.Secrets {
			if obj, ok := p.Secrets[c.Source]; ok && (obj.File != "" || obj.Content != "") {
				if err := add("secret", c.Source+":"+c.Target, obj.File, obj.Content); err != nil {
					return err
				}
			}
		}
		for _, v := range s.Volumes {
			if v.Type != types.VolumeTypeBind || !insideDir(p.WorkingDir, v.Source) {
				continue
			}
			// only regular files: a bind-mounted directory may hold runtime data that changes constantly
			if fi, err := os.Stat(v.Source); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			if err := add("bind", v.Target, v.Source, ""); err != nil {
				return err
			}
		}
		if n == 0 {
			continue // no label at all, so services without such files keep compose's plain hash
		}
		if s.Labels == nil {
			s.Labels = types.Labels{}
		}
		s.Labels[contentHashLabel] = hex.EncodeToString(h.Sum(nil))
		p.Services[name] = s
	}
	return nil
}

// readRegular reads file, refusing one that isn't a regular file without waiting on it: a FIFO a container made after
// the load checked it (Q572).
func readRegular(file string) ([]byte, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", domain.ErrInvalid, file)
	}
	return io.ReadAll(f)
}

func insideDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// remember caches the deployed project's services so Status can report Missing ones.
func (e *Engine) remember(app domain.Application, p *types.Project) {
	e.mu.Lock()
	e.desired[app.Name] = slices.Sorted(maps.Keys(p.Services))
	e.mu.Unlock()
}

// Validate loads the project as Sync would: the final render, with secrets decrypted. What can be refused
// without them, the Source Server's Render refuses. The project's containers that can write a file compose opens stop
// first, as for its Sync, which starts them again if it fails; a refusal starts them again at once (Q572).
func (e *Engine) Validate(ctx context.Context, app domain.Application, dir string) error {
	// only where its containers run from: a Diff's staged copy no Sync follows
	live, err := e.hc.cli.Client().ContainerList(ctx, client.ContainerListOptions{Filters: projectFilter(app.Name).Add("label", api.WorkingDirLabel+"="+dir)})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	var stopped []string
	if len(live.Items) > 0 {
		stopped, err = e.stopWriters(ctx, app.Name, opens(app, dir))
	}
	if err != nil {
		e.restart(ctx, stopped)
		return err
	}
	if _, err := e.load(ctx, app, dir); err != nil {
		e.restart(ctx, stopped)
		if errors.Is(err, domain.ErrInvalid) {
			return err
		}
		return fmt.Errorf("%w: %v", domain.ErrInvalid, err)
	}
	e.mu.Lock()
	e.held[app.Name] = append(e.held[app.Name], stopped...)
	e.mu.Unlock()
	return nil
}

// rebase rewrites path fields of a project loaded from dir from as if it had been loaded from dir to:
// a staging dir to the app's working dir, or the local working dir to the app dir on a remote Host.
func rebase(p *types.Project, from, to string) {
	re := func(path string) string {
		if rel, err := filepath.Rel(from, path); err == nil && filepath.IsLocal(rel) {
			return filepath.Join(to, rel)
		}
		return path
	}
	p.WorkingDir = re(p.WorkingDir)
	for i := range p.ComposeFiles {
		p.ComposeFiles[i] = re(p.ComposeFiles[i])
	}
	for name, s := range p.Services {
		if s.CustomLabels != nil { // set by load: the paths a person on the Host sees in docker inspect
			s.CustomLabels[api.WorkingDirLabel] = p.WorkingDir
			s.CustomLabels[api.ConfigFilesLabel] = strings.Join(p.ComposeFiles, ",")
		}
		for i := range s.EnvFiles {
			s.EnvFiles[i].Path = re(s.EnvFiles[i].Path)
		}
		for i := range s.Volumes {
			if s.Volumes[i].Type == types.VolumeTypeBind {
				s.Volumes[i].Source = re(s.Volumes[i].Source)
			}
		}
		p.Services[name] = s
	}
	for name, c := range p.Configs {
		if c.File != "" {
			c.File = re(c.File)
			p.Configs[name] = c
		}
	}
	for name, c := range p.Secrets {
		if c.File != "" {
			c.File = re(c.File)
			p.Secrets[name] = c
		}
	}
}

// checkNoBuild guards Sync: the Source Server's Render refuses build: already, but nothing may build on a Host.
func checkNoBuild(p *types.Project) error {
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		if p.Services[name].Build != nil {
			return fmt.Errorf("%w: service %q uses build:, only pre-built images are supported", domain.ErrInvalid, name)
		}
	}
	return nil
}

func (e *Engine) Diff(ctx context.Context, app domain.Application, dir, asDir string) ([]domain.ServiceDiff, error) {
	return e.diff(ctx, app, dir, asDir, false)
}

// Drift is Diff of the deployed Revision staged in stage, as if in dir, the files its containers mount (bound,
// configs, secrets) hashed where they run, in dir: one a container rewrote is drift, as a Diff of dir itself told
// (Q572). They are read without waiting: a FIFO there is an error.
func (e *Engine) Drift(ctx context.Context, app domain.Application, stage, dir string) ([]domain.ServiceDiff, error) {
	return e.diff(ctx, app, stage, dir, true)
}

func (e *Engine) diff(ctx context.Context, app domain.Application, dir, asDir string, deployed bool) ([]domain.ServiceDiff, error) {
	hc := e.hc
	p, err := e.load(ctx, app, dir)
	if err != nil {
		return nil, err
	}
	if asDir == "" || deployed {
		e.remember(app, p)
	}
	if asDir != "" { // content hashes were computed from the staged files already: a Diff's are the new Revision's
		rebase(p, dir, asDir)
	}
	if deployed { // those of the files in asDir, where the containers mount them
		for name, s := range p.Services {
			delete(s.Labels, contentHashLabel)
			p.Services[name] = s
		}
		if err := addContentHashes(p); err != nil {
			return nil, err
		}
	}
	ctrs, err := containers(ctx, hc.cli.Client(), app.Name)
	if err != nil {
		return nil, err
	}
	byService := map[string][]container.Summary{}
	for _, c := range ctrs {
		s := c.Labels[api.ServiceLabel]
		byService[s] = append(byService[s], c)
	}
	var diffs []domain.ServiceDiff
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		svc := p.Services[name]
		live, ok := byService[name]
		if !ok {
			diffs = append(diffs, domain.ServiceDiff{Service: name, Change: "added"})
			continue
		}
		// shortcut: use_api_socket is hashed after compose adds a socket mount and, given registry credentials Diff does not see, a config; such services always show as changed.
		resolved, ok := resolveRefs(svc, byService)
		if !ok { // referenced service has no container: compose will recreate this one
			diffs = append(diffs, domain.ServiceDiff{Service: name, Change: "changed", Fields: []string{"config"}})
			continue
		}
		hash, err := serviceHash(resolved)
		if err != nil { // coverage: unreachable, a service loaded from YAML always encodes as JSON
			return nil, fmt.Errorf("hash service %q: %w", name, err)
		}
		if keepsRunning(svc.Restart) && slices.ContainsFunc(live, func(c container.Summary) bool { return c.State != "running" }) {
			diffs = append(diffs, domain.ServiceDiff{Service: name, Change: "stopped"})
			continue
		}
		for _, c := range live {
			if c.Labels[api.ConfigHashLabel] == hash {
				continue
			}
			field := "config"
			if c.Image != svc.Image {
				field = "image"
			}
			diffs = append(diffs, domain.ServiceDiff{Service: name, Change: "changed", Fields: []string{field}})
			break
		}
	}
	for _, name := range slices.Sorted(maps.Keys(byService)) {
		if _, ok := p.Services[name]; !ok {
			d := domain.ServiceDiff{Service: name, Change: "removed"}
			// already stopped by a Sync without Prune: only Prune has anything left to do
			if !slices.ContainsFunc(byService[name], func(c container.Summary) bool { return c.State == "running" || c.State == "restarting" }) {
				d.Fields = []string{domain.FieldStopped}
			}
			diffs = append(diffs, d)
		}
	}
	nets, vols, err := undeclared(ctx, hc.cli.Client(), p, app.Owner)
	if err != nil {
		return nil, err
	}
	for _, n := range nets {
		diffs = append(diffs, domain.ServiceDiff{Kind: "network", Service: n.Name, Change: "removed"})
	}
	for _, v := range vols {
		diffs = append(diffs, domain.ServiceDiff{Kind: "volume", Service: v.Name, Change: "removed"})
	}
	return diffs, nil
}

// resolveRefs mirrors compose's resolveServiceReferences (pkg/compose/service_containers.go), applied before
// it hashes a service: service:x in volumes_from, network_mode, ipc and pid points at x's first container.
func resolveRefs(s types.ServiceConfig, byService map[string][]container.Summary) (types.ServiceConfig, bool) {
	first := func(name string) (string, bool) {
		if len(byService[name]) == 0 {
			return "", false
		}
		return slices.MinFunc(byService[name], func(a, b container.Summary) int {
			return strings.Compare(canonicalName(a), canonicalName(b))
		}).ID, true
	}
	s.VolumesFrom = slices.Clone(s.VolumesFrom)
	for i, v := range s.VolumesFrom {
		spec := strings.Split(v, ":")
		if spec[0] == "container" && len(spec) > 1 {
			s.VolumesFrom[i] = spec[1]
			continue
		}
		id, ok := first(spec[0])
		if !ok {
			return s, false
		}
		s.VolumesFrom[i] = id
	}
	for _, mode := range []*string{&s.NetworkMode, &s.Ipc, &s.Pid} {
		if name, found := strings.CutPrefix(*mode, types.NetworkModeServicePrefix); found {
			id, ok := first(name)
			if !ok {
				return s, false
			}
			*mode = types.ContainerPrefix + id
		}
	}
	return s, true
}

// canonicalName copies compose's internal naming.CanonicalContainerName: the name without slash or link aliases.
func canonicalName(c container.Summary) string {
	if len(c.Names) == 0 {
		return c.ID[:12]
	}
	for _, n := range c.Names {
		if strings.LastIndex(n, "/") == 0 {
			return n[1:]
		}
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// Sync deploys app from dir; its error and what it streams on the way, which go to the Control Plane, tell no value of
// dir's .env (C4).
func (e *Engine) Sync(ctx context.Context, app domain.Application, dir string, opts domain.SyncOptions) error {
	if progress := opts.Progress; progress != nil {
		scrub := scrubber(app, dir)
		opts.Progress = func(ev domain.ProgressEvent) {
			ev.Resource, ev.Status, ev.Text = scrub(ev.Resource), scrub(ev.Status), scrub(ev.Text)
			progress(ev)
		}
	}
	return redacted(app, dir, e.sync(ctx, app, dir, opts))
}

// afterLoad runs between a Sync's first load and its look for writers; tests change the folder there.
var afterLoad = func() {}

func (e *Engine) sync(ctx context.Context, app domain.Application, dir string, opts domain.SyncOptions) (err error) {
	hc := e.hc
	// what the load read, a container of the last Revision that can write it may have swapped since the Agent checked
	// it (Q568): such containers stop before anything of the project leaves the Agent, and it is loaded again, until
	// what it reads and mounts no running one writes. A load that fails starts them again: a broken Revision keeps the app.
	// what a load opens, the project's containers that can write it stop first (or its Validate stopped them), so none
	// makes one a FIFO compose's open would wait on for good (Q572)
	e.mu.Lock()
	stopped := e.held[app.Name]
	delete(e.held, app.Name)
	e.mu.Unlock()
	upDone := false
	defer func() {
		if err != nil && !upDone && len(stopped) > 0 { // M2-11: a Sync that fails leaves the app as it ran
			e.restart(ctx, stopped)
		}
	}()
	more, err := e.stopWriters(ctx, app.Name, opens(app, dir))
	stopped = append(stopped, more...)
	if err != nil {
		return err
	}
	p, err := e.load(ctx, app, dir)
	if err != nil {
		return fmt.Errorf("load compose project: %w", err)
	}
	afterLoad()
	for {
		more, err := e.stopWriters(ctx, app.Name, through(app, p, dir))
		stopped = append(stopped, more...)
		if err != nil {
			return err
		}
		if len(more) == 0 {
			break
		}
		if p, err = e.load(ctx, app, dir); err != nil {
			return fmt.Errorf("load compose project: %w\n  (a container of its last Revision changed where a path leads once its Agent had checked it)", err)
		}
	}
	if err := checkNoBuild(p); err != nil {
		return err
	}
	if err := e.othersWrite(ctx, app.Name, dir, through(app, p, dir)); err != nil {
		return err
	}
	if err := e.owned(ctx, app.Name, p, dir); err != nil {
		return err
	}
	e.remember(app, p)
	e.mu.Lock()
	e.syncing[app.Name] = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.syncing, app.Name)
		e.mu.Unlock()
	}()
	if opts.Auth != nil {
		creds, err := opts.Auth(ctx, registries(p))
		if err != nil {
			return fmt.Errorf("registry credentials: %w", err)
		}
		opts.Registries = append(slices.Clip(opts.Registries), creds...)
	}
	svc, err := newCompose(authCLI{Cli: hc.cli, cf: registryConfig(opts.Registries)}, opts.Progress)
	if err != nil { // coverage: unreachable, newCompose's options (prompt, event processor) never fail
		return err
	}
	// Up pulls by each service's pull_policy (default: only missing images), so a registry outage
	// doesn't fail Syncs and Self-Heals whose images are already present.
	create := api.CreateOptions{RemoveOrphans: opts.Prune, Recreate: api.RecreateDiverged, RecreateDependencies: api.RecreateDiverged}
	if opts.ForceRecreate {
		create.Recreate = api.RecreateForce
	} else {
		// containers Compose would recreate only for an image label written another way are kept: the services left out
		// of the targets follow RecreateDependencies
		keep, err := unchanged(ctx, e.cfg.Log, hc.cli.Client(), p)
		if err != nil {
			return err
		}
		if len(keep) > 0 {
			create.RecreateDependencies = api.RecreateNever
			for name := range p.Services {
				if !slices.Contains(keep, name) {
					create.Services = append(create.Services, name)
				}
			}
			if len(create.Services) == 0 {
				create.Recreate = api.RecreateNever
			}
			slices.Sort(create.Services)
		}
	}
	// the one-shots others wait for (migrations) run first, with what they need: only once they completed is the rest
	// touched. Compose's up recreates every changed container before it starts any, so a failing migration would leave
	// the app's new container created but never started, and its old one gone (M2-11)
	up := p
	if inits := initServices(p); len(inits) > 0 {
		if err := e.runInits(ctx, svc, hc.cli.Client(), p, inits, create, opts.Registries); err != nil {
			return err
		}
		// they completed: the rest comes up without them, or Compose would run each once more. Its config hash leaves
		// depends_on out, so dropping theirs recreates nothing; disabled, their containers aren't orphans
		up = p.WithServicesDisabled(inits...)
		if len(create.Services) > 0 {
			create.Services = slices.DeleteFunc(slices.Clone(create.Services), func(s string) bool { return slices.Contains(inits, s) })
			if len(create.Services) == 0 { // only init services were to be recreated: the rest is kept
				create.Recreate = api.RecreateNever
			}
		}
	}
	e.cfg.Log.DebugContext(ctx, "compose up", "dir", dir, "recreate", create.Recreate,
		"services", create.Services, "dependencies", create.RecreateDependencies, "removeOrphans", create.RemoveOrphans)
	err = svc.Up(ctx, up, api.UpOptions{Create: create})
	if err != nil {
		return fmt.Errorf("compose up: %w", pullRefused(ctx, hc.cli.Client(), up, opts.Registries, err))
	}
	upDone = true // what it stopped Compose replaced, or settles now
	if err := settleUndeclared(ctx, e.cfg.Log, hc.cli.Client(), p, opts.Prune); err != nil {
		return err
	}
	if !opts.Prune {
		return nil
	}
	return pruneUndeclared(ctx, e.cfg.Log, hc.cli.Client(), p, app.Owner, opts.PruneVolumes)
}

// settleUndeclared handles containers of services the project no longer declares (removed from
// the compose files, or their profile switched off): with prune they are deleted, otherwise
// stopped. Compose itself keeps profile-disabled services even with RemoveOrphans.
func settleUndeclared(ctx context.Context, log *slog.Logger, c client.APIClient, p *types.Project, prune bool) error {
	res, err := c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: projectFilter(p.Name).Add("label", api.OneoffLabel+"=False")})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	var errs []error
	for _, ct := range res.Items {
		svc := ct.Labels[api.ServiceLabel]
		if _, ok := p.Services[svc]; ok {
			continue
		}
		switch {
		case prune:
			log.DebugContext(ctx, "remove container of an undeclared service (prune)", "service", svc, "container", ct.ID[:12])
			if _, err := c.ContainerRemove(ctx, ct.ID, client.ContainerRemoveOptions{Force: true}); err != nil {
				errs = append(errs, fmt.Errorf("prune service %s: %w", svc, err))
			}
		case ct.State == "running" || ct.State == "restarting":
			log.DebugContext(ctx, "stop container of an undeclared service (no prune)", "service", svc, "container", ct.ID[:12])
			if _, err := c.ContainerStop(ctx, ct.ID, client.ContainerStopOptions{}); err != nil {
				errs = append(errs, fmt.Errorf("stop undeclared service %s: %w", svc, err))
			}
		}
	}
	return errors.Join(errs...)
}

// undeclared lists the networks and volumes labelled with the project that it no longer declares.
// Volumes of profile-disabled services still count as declared: switching a profile off keeps their data.
func undeclared(ctx context.Context, c client.APIClient, p *types.Project, owner string) ([]network.Summary, []volume.Volume, error) {
	nets, err := c.NetworkList(ctx, client.NetworkListOptions{Filters: projectFilter(p.Name)})
	if err != nil {
		return nil, nil, fmt.Errorf("list networks: %w", err)
	}
	vols, err := c.VolumeList(ctx, client.VolumeListOptions{Filters: projectFilter(p.Name)})
	if err != nil {
		return nil, nil, fmt.Errorf("list volumes: %w", err)
	}
	declared := map[string]bool{}
	for k := range p.Volumes {
		declared[k] = true
	}
	for _, s := range p.DisabledServices {
		for _, v := range s.Volumes {
			if v.Type == types.VolumeTypeVolume {
				declared[v.Source] = true
			}
		}
	}
	// a resource without its compose key label was not created by compose for this project, and one with another
	// owner by another OmegaCD (Q336): never ours to delete
	var rn []network.Summary
	for _, n := range nets.Items {
		if k := n.Labels[api.NetworkLabel]; k != "" && !foreign(n.Labels, owner) {
			if _, ok := p.Networks[k]; !ok {
				rn = append(rn, n)
			}
		}
	}
	var rv []volume.Volume
	for _, v := range vols.Items {
		if k := v.Labels[api.VolumeLabel]; k != "" && !declared[k] && !foreign(v.Labels, owner) {
			rv = append(rv, v)
		}
	}
	slices.SortFunc(rn, func(a, b network.Summary) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(rv, func(a, b volume.Volume) int { return strings.Compare(a.Name, b.Name) })
	return rn, rv, nil
}

// pruneUndeclared deletes the project's undeclared networks, and with volumes its undeclared volumes,
// that no container of any project (stopped ones included) uses; those in use stay, prune pending.
// Compose up only prunes containers. Bind mounts are not volumes, so no host path is ever touched.
func pruneUndeclared(ctx context.Context, log *slog.Logger, c client.APIClient, p *types.Project, owner string, volumes bool) error {
	nets, vols, err := undeclared(ctx, c, p, owner)
	if err != nil {
		return err
	}
	inUse := func(filter, value string) (bool, error) {
		res, err := c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add(filter, value)})
		return len(res.Items) > 0, err
	}
	var errs []error
	for _, n := range nets {
		used, err := inUse("network", n.ID)
		log.DebugContext(ctx, "prune undeclared network", "network", n.Name, "inUse", used)
		if err == nil && !used {
			_, err = c.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("prune network %s: %w", n.Name, err))
		}
	}
	if !volumes {
		vols = nil
	}
	for _, v := range vols {
		used, err := inUse("volume", v.Name)
		log.DebugContext(ctx, "prune undeclared volume", "volume", v.Name, "inUse", used)
		if err == nil && !used {
			// not forced: a container created meanwhile makes this fail instead of losing its data
			_, err = c.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("prune volume %s: %w", v.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Remove deletes the project's containers and networks. With volumes, compose deletes the volumes labelled
// with the project (it skips ones it did not create) and the containers' anonymous volumes.
func (e *Engine) Remove(ctx context.Context, app domain.Application, volumes bool) error {
	hc := e.hc
	c := hc.cli.Client()
	var keep []string // another OmegaCD's volumes in the project (Q336): compose down -v would take them too
	var ours []volume.Volume
	if volumes {
		vols, err := c.VolumeList(ctx, client.VolumeListOptions{Filters: projectFilter(app.Name)})
		if err != nil {
			return fmt.Errorf("list volumes: %w", err)
		}
		for _, v := range vols.Items {
			if foreign(v.Labels, app.Owner) {
				keep = append(keep, v.Name)
			} else {
				ours = append(ours, v)
			}
		}
	}
	if err := hc.compose.Down(ctx, app.Name, api.DownOptions{RemoveOrphans: true, Volumes: volumes && len(keep) == 0}); err != nil {
		return fmt.Errorf("compose down: %w", err)
	}
	if len(keep) > 0 {
		e.cfg.Log.WarnContext(ctx, "volumes of another OmegaCD in the project kept", "app", app.Name, "volumes", keep)
		for _, v := range ours {
			if _, err := c.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{}); err != nil {
				return fmt.Errorf("remove volume %s: %w", v.Name, err)
			}
		}
	}
	e.mu.Lock()
	delete(e.desired, app.Name)
	e.mu.Unlock()
	return nil
}

// Status derives the desired services from the project last loaded for app (Sync, ProjectFiles, a Diff of its folder).
// Until one was loaded in this process, it falls back to the services seen on containers, so Missing cannot show.
func (e *Engine) Status(ctx context.Context, app domain.Application) (domain.LiveState, error) {
	hc := e.hc
	c := hc.cli.Client()
	ctrs, err := containers(ctx, c, app.Name)
	if err != nil {
		return domain.LiveState{}, err
	}
	ls := domain.LiveState{Containers: []domain.Container{}, Resources: []domain.Resource{}, Health: domain.Healthy}
	e.mu.Lock()
	syncing := e.syncing[app.Name]
	e.mu.Unlock()
	seen := map[string]bool{}
	usedBy := map[string][]string{} // "volume/x" or "network/x" -> services
	use := func(key, svc string) {
		if !slices.Contains(usedBy[key], svc) {
			usedBy[key] = append(usedBy[key], svc)
			slices.Sort(usedBy[key])
		}
	}
	for _, ct := range ctrs {
		insp, err := c.ContainerInspect(ctx, ct.ID, client.ContainerInspectOptions{})
		if cerrdefs.IsNotFound(err) { // Q146: Compose replaced it meanwhile; the next change reads its successor
			e.cfg.Log.DebugContext(ctx, "container gone while reading the project: being replaced", "app", app.Name, "container", ct.ID[:12])
			continue
		}
		if err != nil {
			return domain.LiveState{}, fmt.Errorf("inspect container %s: %w", ct.ID, err)
		}
		for _, m := range ct.Mounts {
			if m.Name != "" {
				use("volume/"+m.Name, ct.Labels[api.ServiceLabel])
			}
		}
		if ct.NetworkSettings != nil {
			for n := range ct.NetworkSettings.Networks {
				use("network/"+n, ct.Labels[api.ServiceLabel])
			}
		}
		st := insp.Container.State
		health := ""
		if st.Health != nil {
			health = string(st.Health.Status)
		}
		dc := domain.Container{
			ID:         ct.ID,
			Name:       strings.TrimPrefix(insp.Container.Name, "/"),
			Service:    ct.Labels[api.ServiceLabel],
			Image:      ct.Image,
			State:      string(st.Status),
			Status:     ct.Status,
			ExitCode:   st.ExitCode,
			Health:     containerHealth(string(st.Status), health, st.ExitCode, insp.Container.RestartCount, keepsRunning(string(insp.Container.HostConfig.RestartPolicy.Name)), syncing),
			StartedAt:  dockerTime(st.StartedAt),
			FinishedAt: dockerTime(st.FinishedAt),
		}
		ls.Containers = append(ls.Containers, dc)
		seen[dc.Service] = true
	}
	e.mu.Lock()
	ls.Services = e.desired[app.Name]
	e.mu.Unlock()
	if ls.Services == nil {
		ls.Services = slices.Sorted(maps.Keys(seen))
	}
	// only declared services count: undeclared ones are stopped on purpose (prune pending), not broken
	for _, c := range ls.Containers {
		if slices.Contains(ls.Services, c.Service) {
			ls.Health = worst(ls.Health, c.Health)
		}
	}
	for _, s := range ls.Services {
		if !seen[s] {
			ls.Health = worst(ls.Health, domain.Missing)
		}
	}
	if len(ctrs) == 0 {
		ls.Health = domain.Missing
	}

	nets, err := c.NetworkList(ctx, client.NetworkListOptions{Filters: projectFilter(app.Name)})
	if err != nil {
		return domain.LiveState{}, fmt.Errorf("list networks: %w", err)
	}
	for _, n := range nets.Items {
		ls.Resources = append(ls.Resources, domain.Resource{Kind: "network", Name: n.Name, Services: usedBy["network/"+n.Name]})
	}
	vols, err := c.VolumeList(ctx, client.VolumeListOptions{Filters: projectFilter(app.Name)})
	if err != nil {
		return domain.LiveState{}, fmt.Errorf("list volumes: %w", err)
	}
	for _, v := range vols.Items {
		ls.Resources = append(ls.Resources, domain.Resource{Kind: "volume", Name: v.Name, Services: usedBy["volume/"+v.Name]})
	}
	return ls, nil
}

// keepsRunning reports whether a restart policy marks the service as long-running rather than a one-shot.
func keepsRunning(restartPolicy string) bool {
	return restartPolicy != "" && restartPolicy != "no"
}

// containerHealth maps docker container state to a Health Status. An exited 0 one-shot is Healthy,
// but a long-running service (one with a restart policy) that is not running is Degraded. Podman says "stopped" for a
// container that exited until it cleaned up after it: the same as "exited". A container only created is Progressing
// while a Sync of its Application runs (syncing), else Degraded: Podman leaves the ones that ran so after a reboot,
// and nothing is starting them (Q369).
func containerHealth(state, health string, exitCode, restartCount int, longRunning, syncing bool) domain.HealthStatus {
	switch state {
	case "running":
		switch health {
		case "starting":
			return domain.Progressing
		case "unhealthy":
			return domain.Degraded
		}
		return domain.Healthy
	case "created":
		if syncing {
			return domain.Progressing
		}
	case "removing":
		return domain.Progressing
	case "restarting":
		if restartCount == 0 {
			return domain.Progressing
		}
		return domain.Degraded
	case "exited", "stopped":
		if exitCode == 0 && !longRunning {
			return domain.Healthy
		}
	}
	return domain.Degraded // exited != 0, dead, paused, created outside a Sync
}

var healthRank = map[domain.HealthStatus]int{domain.Healthy: 0, domain.Progressing: 1, domain.Missing: 2, domain.Degraded: 3}

func worst(a, b domain.HealthStatus) domain.HealthStatus {
	if healthRank[b] > healthRank[a] {
		return b
	}
	return a
}

func (e *Engine) Project(ctx context.Context, name string) (domain.ProjectState, error) {
	ctrs, err := containers(ctx, e.hc.cli.Client(), name)
	if err != nil {
		return domain.ProjectState{}, err
	}
	st := domain.ProjectState{Exists: len(ctrs) > 0}
	for _, c := range ctrs {
		if _, ok := c.Labels[domain.ManagedLabel]; ok {
			st.Managed = true
		}
		o := c.Labels[domain.OwnerLabel]
		st.Unowned = st.Unowned || o == ""
		if o != "" && !slices.Contains(st.Owners, o) {
			st.Owners = append(st.Owners, o)
		}
		if d := c.Labels[api.WorkingDirLabel]; d != "" && !slices.Contains(st.Dirs[o], d) { // "": containers without an owner
			if st.Dirs == nil {
				st.Dirs = map[string][]string{}
			}
			st.Dirs[o] = append(st.Dirs[o], d)
		}
	}
	slices.Sort(st.Owners)
	return st, nil
}

func (e *Engine) Logs(ctx context.Context, app domain.Application, containerID string, follow bool, tail int, w io.Writer) error {
	hc := e.hc
	c := hc.cli.Client()
	insp, err := c.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) || err == nil && (insp.Container.Config == nil || insp.Container.Config.Labels[api.ProjectLabel] != app.Name) {
		return fmt.Errorf("container %q: %w", containerID, domain.ErrNotFound)
	}
	if err != nil {
		return err
	}
	t := "all"
	if tail > 0 {
		t = strconv.Itoa(tail)
	}
	rc, err := c.ContainerLogs(ctx, containerID, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Timestamps: true, Follow: follow, Tail: t,
	})
	if err != nil {
		return logsHint(err)
	}
	defer rc.Close()
	if insp.Container.Config.Tty {
		_, err = io.Copy(w, rc)
	} else {
		_, err = stdcopy.StdCopy(w, w, rc)
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// containers lists the project's service containers, stopped ones included, one-off `run` containers excluded.
func containers(ctx context.Context, c client.APIClient, project string) ([]container.Summary, error) {
	res, err := c.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: projectFilter(project).Add("label", api.OneoffLabel+"=False"),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	return res.Items, nil
}

func projectFilter(project string) client.Filters {
	return make(client.Filters).Add("label", api.ProjectLabel+"="+project)
}

// authCLI hands compose a config file holding only omegacd's registry credentials.
type authCLI struct {
	command.Cli
	cf *configfile.ConfigFile
}

func (c authCLI) ConfigFile() *configfile.ConfigFile { return c.cf }

// logsHint says what to change when Podman can't follow logs: its containers log to journald while its events go to
// a file, which the Agent's Self-Heal needs; logs in files too fix it.
func logsHint(err error) error {
	if strings.Contains(err.Error(), "using --follow with the journald --log-driver") {
		return fmt.Errorf("%w (on this Host's Podman: set log_driver = \"k8s-file\" under [containers] in containers.conf, "+
			"next to events_logger = \"file\" under [engine], which Self-Heal needs; new containers then log to files)", err)
	}
	return err
}

// registries are the registries the project's images come from, as the docker CLI names them (docker.io for Docker
// Hub), each once.
func registries(p *types.Project) []string {
	var out []string
	for _, svc := range p.Services {
		ref, err := reference.ParseNormalizedNamed(svc.Image)
		if err != nil {
			continue // Validate refused it already, or the engine will say why
		}
		if d := reference.Domain(ref); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// registryConfig keys credentials the way the docker CLI config looks them up per image domain.
func registryConfig(regs []domain.RegistryCredential) *configfile.ConfigFile {
	cf := configfile.New("")
	for _, r := range regs {
		key := credentials.ConvertToHostname(r.Registry)
		if key == "docker.io" || key == "index.docker.io" || key == "registry-1.docker.io" {
			key = "https://index.docker.io/v1/"
		}
		cf.AuthConfigs[key] = clitypes.AuthConfig{Username: r.Username, Password: r.Password, ServerAddress: key}
	}
	return cf
}

type progressSink struct {
	mu sync.Mutex
	fn func(domain.ProgressEvent)
}

func (p *progressSink) Start(context.Context, string) {}
func (p *progressSink) Done(string, bool)             {}

func (p *progressSink) On(events ...api.Resource) {
	if p.fn == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ev := range events {
		if ev.ParentID != "" { // per-layer pull progress
			continue
		}
		status := ev.Text
		if status == "" {
			status = ev.StatusText()
		}
		p.fn(domain.ProgressEvent{Resource: ev.ID, Status: status, Text: ev.Details})
	}
}

// initServices names the services another waits for to complete (depends_on with service_completed_successfully):
// one-shots such as a database migration. One whose profile is off (depends_on with required: false) isn't run,
// as Compose doesn't.
func initServices(p *types.Project) []string {
	var names []string
	for _, s := range p.Services {
		for dep, d := range s.DependsOn {
			_, enabled := p.Services[dep]
			if enabled && d.Condition == types.ServiceConditionCompletedSuccessfully && !slices.Contains(names, dep) {
				names = append(names, dep)
			}
		}
	}
	slices.Sort(names)
	return names
}

// runInits brings up the init services and what they depend on, leaving every other container as it is, and waits
// for each to exit: one that fails stops the Sync with its last log lines, before anything else changed.
func (e *Engine) runInits(ctx context.Context, svc api.Compose, c client.APIClient, p *types.Project, inits []string, create api.CreateOptions, regs []domain.RegistryCredential) error {
	pre, err := p.WithSelectedServices(inits)
	if err != nil { // coverage: unreachable, initServices names only services of the project
		return err
	}
	create.RemoveOrphans = false // the rest of the project is not orphaned, only not touched yet
	if len(create.Services) > 0 {
		create.Services = slices.DeleteFunc(slices.Clone(create.Services), func(s string) bool { _, ok := pre.Services[s]; return !ok })
	}
	e.cfg.Log.DebugContext(ctx, "compose up: init services first", "inits", inits, "services", slices.Sorted(maps.Keys(pre.Services)))
	if err := svc.Up(ctx, pre, api.UpOptions{Create: create}); err != nil {
		return fmt.Errorf("compose up (init services %s): %w", strings.Join(inits, ", "), pullRefused(ctx, c, pre, regs, err))
	}
	for _, name := range inits {
		res, err := c.ContainerList(ctx, client.ContainerListOptions{All: true,
			Filters: projectFilter(p.Name).Add("label", api.ServiceLabel+"="+name).Add("label", api.OneoffLabel+"=False")})
		if err != nil {
			return fmt.Errorf("list init service %s: %w", name, err)
		}
		for _, ct := range res.Items {
			wait := c.ContainerWait(ctx, ct.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
			select {
			case err := <-wait.Error:
				return fmt.Errorf("init service %s: %w", name, err)
			case r := <-wait.Result:
				if r.StatusCode != 0 {
					return fmt.Errorf("init service %s exited %d, the rest of the project is left as it was: %s",
						name, r.StatusCode, lastLines(ctx, c, ct.ID, 10))
				}
				e.cfg.Log.DebugContext(ctx, "init service completed", "service", name, "container", ct.ID[:12])
			}
		}
	}
	return nil
}

// lastLines is the end of a container's output, for an error message.
func lastLines(ctx context.Context, c client.APIClient, id string, n int) string {
	r, err := c.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(n)})
	if err != nil {
		return "(no logs: " + err.Error() + ")"
	}
	defer r.Close()
	var out strings.Builder
	stdcopy.StdCopy(&out, &out, r)
	return strings.TrimSpace(out.String())
}

// dockerTime reads a container's start or finish time (Q179). Zero is "not known": never started or stopped (Docker's
// 0001-01-01), or a format it can't read; the UI then shows the engine's status line as it is.
func dockerTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() <= 1 {
		return time.Time{}
	}
	return t
}

// foreign reports whether labels name an owner other than owner (Q336): another OmegaCD's. None is no one's.
func foreign(labels map[string]string, owner string) bool {
	o := labels[domain.OwnerLabel]
	return o != "" && o != owner
}
