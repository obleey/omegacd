package engine

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/compose/v5/pkg/api"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"gopkg.in/yaml.v3"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/infolder"
)

// checkPolicy refuses what p uses beyond app's folder dir unless the Host's own settings allow it for app (Q552, Q556,
// Q568): a Control Plane, or whoever can push to an Application's repository, gets no more of the Host than that.
// The refusal names every use and the entry that would allow them all; some things no entry allows.
func (e *Engine) checkPolicy(ctx context.Context, app string, p *types.Project, dir string) error {
	c := e.newPolicy(app, infolder.Physical(dir))
	c.services = p.Services
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		s, who := p.Services[name], fmt.Sprintf("service %q", name)
		c.unknown(who, reflect.ValueOf(s))
		if s.Provider != nil {
			c.never = append(c.never, who+": provider: no setting allows it")
		}
		if slices.ContainsFunc(append(slices.Clone(s.PostStart), s.PreStop...), func(h types.ServiceHook) bool { return h.Privileged }) {
			c.use(who, "a privileged hook", func(a domain.Allow) bool { return a.Privileged }, func() { c.need.Privileged = true })
		}
		c.spec(who, s.ContainerSpec)
		for i, h := range s.PreStart { // a container of its own
			c.spec(fmt.Sprintf("%s pre_start %d", who, i+1), h.ContainerSpec)
		}
		if s.Deploy != nil && s.Deploy.Resources.Reservations != nil && len(s.Deploy.Resources.Reservations.Devices) > 0 {
			c.device(who, "gpus", "gpu")
		}
	}
	if len(p.Models) > 0 {
		c.never = append(c.never, "models: no setting allows it")
	}
	for _, name := range slices.Sorted(maps.Keys(p.Volumes)) {
		v, who := p.Volumes[name], fmt.Sprintf("volume %q", name)
		opts := v.DriverOpts
		mount := c.add(&c.need.Volumes, v.Name)
		switch o := strings.Split(opts["o"], ","); {
		case len(opts) == 0:
		case slices.Contains(o, "bind") || slices.Contains(o, "rbind"): // before tmpfs: with it, the device is a path
			if dev := opts["device"]; !filepath.IsAbs(dev) {
				c.never = append(c.never, who+": "+dev+", not an absolute path: no setting allows it")
			} else {
				c.bind(who, dev, false)
			}
		case opts["type"] == "tmpfs" && opts["device"] == "tmpfs":
		case v.Driver != "" && v.Driver != "local", netShare(opts["type"], o): // a plugin's options, or a share: by the volume's name
			c.use(who, "the volume "+v.Name+", mounting "+cmp.Or(opts["device"], opts["type"]),
				func(a domain.Allow) bool { return slices.Contains(a.Volumes, v.Name) }, mount)
		default: // a disk or a filesystem of the Host's (an overlay of any folder): its name and privileged (Q572)
			c.use(who, "the volume "+v.Name+", mounting "+cmp.Or(opts["device"], opts["type"])+", a disk or filesystem of the Host's: "+
				"privileged too", func(a domain.Allow) bool { return a.Privileged && slices.Contains(a.Volumes, v.Name) },
				func() { mount(); c.need.Privileged = true })
		}
		if bool(v.External) || v.Name != p.Name+"_"+name || v.Driver != "" && v.Driver != "local" {
			c.use(who, "the volume "+v.Name+", outside the project or of driver "+cmp.Or(v.Driver, "local"),
				func(a domain.Allow) bool { return slices.Contains(a.Volumes, v.Name) }, mount)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Networks)) {
		n, who := p.Networks[name], fmt.Sprintf("network %q", name)
		if bool(n.External) || n.Name != p.Name+"_"+name || len(n.DriverOpts) > 0 {
			c.use(who, "the network "+n.Name+", outside the project or with driver options",
				func(a domain.Allow) bool { return slices.Contains(a.Networks, n.Name) }, c.add(&c.need.Networks, n.Name))
		}
	}
	if len(p.Jobs) > 0 { // scheduled containers of their own: refused until the policy checks them
		c.never = append(c.never, "jobs: the Agent's policy doesn't know it: no setting allows it")
	}
	c.nested(p)
	if len(c.uses)+len(c.never) == 0 {
		e.cfg.Log.DebugContext(ctx, "the Host's policy allows the project", "app", app, "allowed", c.allowed)
		return nil
	}
	return c.refusal()
}

// netShare is whether a local volume's options mount a network share, nfs or cifs, with no folder of the Host's as
// an overlay's layer.
func netShare(typ string, o []string) bool {
	return slices.Contains([]string{"nfs", "nfs4", "cifs", "smb3"}, typ) && !slices.ContainsFunc(o, func(o string) bool {
		k, _, _ := strings.Cut(o, "=")
		return slices.Contains([]string{"lowerdir", "upperdir", "workdir"}, k)
	})
}

// refusal names every use no entry allows and the entry that would allow them all.
func (c *policy) refusal() error {
	var b strings.Builder
	fmt.Fprintf(&b, "Application %s uses what this Host's Agent doesn't allow it (Q568):", c.app)
	for _, u := range append(c.never, c.uses...) {
		b.WriteString("\n  " + u)
	}
	if len(c.uses) > 0 {
		var y bytes.Buffer
		enc := yaml.NewEncoder(&y)
		enc.SetIndent(2)
		if err := enc.Encode(map[string]any{"agent": map[string]any{"allow": []domain.Allow{c.need}}}); err != nil {
			return err // coverage: unreachable, a struct of strings and bools always encodes
		}
		b.WriteString("\nto allow it, add to the Agent's omegacd.yaml and restart the Agent:\n" + y.String())
	}
	return fmt.Errorf("%w: %s", domain.ErrInvalid, strings.TrimRight(b.String(), "\n"))
}

// owned refuses, before Compose uses them, p's volumes and networks that exist already and aren't app's (Q568):
// another project's by Compose's label, or a volume a container of another project uses. Names can meet (app web's x_data is
// app web_x's data), so the engine's record decides, not the name; the Host may allow one by its name.
func (e *Engine) owned(ctx context.Context, app string, p *types.Project, dir string) error {
	c := e.newPolicy(app, infolder.Physical(dir))
	cl := e.hc.cli.Client()
	for _, name := range slices.Sorted(maps.Keys(p.Volumes)) {
		v := p.Volumes[name]
		if bool(v.External) { // checkPolicy refuses it unless allowed by name
			continue
		}
		res, err := cl.VolumeInspect(ctx, v.Name, client.VolumeInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect volume %s: %w", v.Name, err)
		}
		why := ""
		if proj := res.Volume.Labels[api.ProjectLabel]; proj != p.Name {
			why = "exists for another project (" + cmp.Or(proj, "none") + ")"
		} else {
			ctrs, err := cl.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("volume", v.Name)})
			if err != nil {
				return fmt.Errorf("list containers: %w", err)
			}
			for _, ct := range ctrs.Items {
				if ct.Labels[api.ProjectLabel] != p.Name { // the project's own are the claim's to judge (adopt)
					why = "is used by container " + canonicalName(ct)
					break
				}
			}
		}
		if why != "" {
			c.use(fmt.Sprintf("volume %q", name), "volume "+v.Name+" "+why, func(a domain.Allow) bool { return slices.Contains(a.Volumes, v.Name) },
				c.add(&c.need.Volumes, v.Name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Networks)) {
		n := p.Networks[name]
		if bool(n.External) { // checkPolicy refuses it unless allowed by name
			continue
		}
		res, err := cl.NetworkInspect(ctx, n.Name, client.NetworkInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect network %s: %w", n.Name, err)
		}
		if proj := res.Network.Labels[api.ProjectLabel]; proj != p.Name {
			c.use(fmt.Sprintf("network %q", name), "network "+n.Name+" exists for another project ("+cmp.Or(proj, "none")+")",
				func(a domain.Allow) bool { return slices.Contains(a.Networks, n.Name) }, c.add(&c.need.Networks, n.Name))
		}
	}
	if len(c.uses) == 0 {
		e.cfg.Log.DebugContext(ctx, "the project's volumes and networks are its own, or allowed", "app", app, "allowed", c.allowed)
		return nil
	}
	return c.refusal()
}

// policy is one project's check: what its Host allows app, what it uses beyond that, and what no entry allows.
type policy struct {
	e                    *Engine
	app, dir             string
	services             types.Services // the project's: a network_mode of service: names one
	have                 []domain.Allow
	need                 domain.Allow
	uses, never, allowed []string
}

// bindUse is a bind a container of the project makes: who, of what, whether it can write there.
type bindUse struct {
	who, src, raw string // raw: the path as Compose names it, before links
	rw            bool
}

// nested refuses a bind, or a config's or secret's file, under a folder of the Application's that a container can
// write: what is there when the engine mounts it, a link to anywhere among it, is the container's to choose.
func (c *policy) nested(p *types.Project) {
	paths := projectPaths(p)
	for _, b := range paths {
		dirs := infolder.Dirs(b.raw)
		for _, w := range paths {
			// a link there may lead anywhere, an allowed root's too
			if w.rw && b.src != w.src && slices.ContainsFunc(dirs, func(d string) bool { return infolder.Within(d, w.src) }) {
				c.never = append(c.never, fmt.Sprintf("%s: %s is under the writable bind %s of %s: no setting allows it; bind the "+
					"outer folder alone, or that bind read-only", b.who, b.src, c.at(w.src), w.who))
				break
			}
		}
	}
}

// at is p as the Application's folder names it, ./x, or as it is when it's elsewhere.
func (c *policy) at(p string) string {
	if rel, err := filepath.Rel(c.dir, p); err == nil && filepath.IsLocal(rel) {
		return "./" + strings.TrimPrefix(rel, ".")
	}
	return p
}

// stopWriters stops every running container of project whose writable bind (or volume binding a folder) writes
// reports true for: one left from the last Revision could otherwise swap a link in, or a file compose reads, once the
// Agent checked it. It returns what it stopped, for a Sync that fails to start again: Compose replaces or settles
// each of them when it doesn't.
func (e *Engine) stopWriters(ctx context.Context, project string, writes func(folder string) bool) ([]string, error) {
	cl := e.hc.cli.Client()
	ctrs, err := cl.ContainerList(ctx, client.ContainerListOptions{Filters: projectFilter(project)}) // running, paused, restarting
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var stopped []string
	for _, ct := range ctrs.Items {
		folders, err := e.rwFolders(ctx, ct)
		if err != nil {
			return stopped, err
		}
		for _, w := range folders {
			if !writes(w) {
				continue
			}
			e.cfg.Log.InfoContext(ctx, "stop a container that can write what the Revision reads or mounts, before Compose does",
				"project", project, "container", canonicalName(ct), "writes", w)
			if _, err := cl.ContainerStop(ctx, ct.ID, client.ContainerStopOptions{}); err != nil {
				return stopped, fmt.Errorf("stop container %s: %w", canonicalName(ct), err)
			}
			// Docker 26 can answer the stop before the container is down: wait, or the load runs beside it
			wait := cl.ContainerWait(ctx, ct.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
			select {
			case err := <-wait.Error:
				return stopped, fmt.Errorf("stop container %s: %w", canonicalName(ct), err)
			case <-wait.Result:
			}
			stopped = append(stopped, ct.ID)
			break
		}
	}
	if len(stopped) == 0 {
		e.cfg.Log.DebugContext(ctx, "no container of the project writes what the Revision reads or mounts", "project", project)
	}
	return stopped, nil
}

// rwFolders is every folder of the Host's ct can write: its writable binds, its volumes binding a folder.
func (e *Engine) rwFolders(ctx context.Context, ct container.Summary) ([]string, error) {
	var folders []string
	for _, m := range ct.Mounts {
		if !m.RW {
			continue
		}
		src := m.Source
		if string(m.Type) == "volume" { // a volume binding a folder is told by its mount point, not the folder
			res, err := e.hc.cli.Client().VolumeInspect(ctx, m.Name, client.VolumeInspectOptions{})
			if err != nil {
				return nil, fmt.Errorf("inspect volume %s: %w", m.Name, err)
			}
			if !slices.ContainsFunc(strings.Split(res.Volume.Options["o"], ","), func(o string) bool { return o == "bind" || o == "rbind" }) {
				continue
			}
			src = res.Volume.Options["device"]
		} else if string(m.Type) != "bind" {
			continue
		}
		folders = append(folders, infolder.Physical(src))
	}
	return folders, nil
}

// othersWrite refuses what project mounts or reads through a folder a running container of another project can write,
// unless that folder holds the Application's own (an Agent in a container binds its work dir; no Application may):
// the Sync stops only its own project's writers, so another's could swap a link there between the check and the
// mount (Q572). Nested folders the Host allows two Applications are refused so, naming the other project.
func (e *Engine) othersWrite(ctx context.Context, project, dir string, writes func(folder string) bool) error {
	ctrs, err := e.hc.cli.Client().ContainerList(ctx, client.ContainerListOptions{}) // running, paused, restarting
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	c := e.newPolicy(project, infolder.Physical(dir))
	for _, ct := range ctrs.Items {
		if ct.Labels[api.ProjectLabel] == project {
			continue
		}
		folders, err := e.rwFolders(ctx, ct)
		if err != nil {
			return err
		}
		for _, w := range folders {
			if writes(w) && !infolder.Within(c.dir, w) {
				c.never = append(c.never, fmt.Sprintf("%s, which container %s of project %s can write, holds a path the project mounts or reads: "+
					"no setting allows it; don't nest a folder the Host allows one Application in one another binds writable", w, canonicalName(ct),
					cmp.Or(ct.Labels[api.ProjectLabel], "none")))
			}
		}
	}
	if len(c.never) == 0 {
		e.cfg.Log.DebugContext(ctx, "no container of another project writes what the Revision reads or mounts", "project", project)
		return nil
	}
	return c.refusal()
}

// through reports whether a folder holds one that resolving a path of p's reads, or a file compose read for it:
// each parent's own resolution, which only a writer above that parent could change.
func through(app domain.Application, p *types.Project, dir string) func(string) bool {
	var paths []string
	for _, b := range projectPaths(p) {
		paths = append(paths, b.raw)
	}
	return holds(append(paths, readFiles(app, p, dir)...))
}

// opens reports whether a folder holds a file compose opens for app's project in dir, as the files name them before
// the load: a writer there could make one a FIFO once the Agent checked it, and compose's open would wait for good
// (Q572). A name holding variables is interpolated as compose does, from the folder's .env alone; one it can't tell
// (a variable unset without a default, a default naming another, a form it doesn't read) may be anywhere in the folder:
// its value may hold a .. or a /.
func opens(app domain.Application, dir string) func(string) bool {
	vals := readEnv(dir, filepath.Join(dir, ".env"))
	var files, under []string
	for _, f := range composeReads(app, dir) {
		if strings.Contains(f, "$") {
			r, ok := interpolate(f, vals)
			if !ok {
				under = append(under, infolder.Physical(dir))
				continue
			}
			f = filepath.Clean(r)
		}
		files = append(files, f)
	}
	held := holds(files)
	return func(w string) bool {
		return held(w) || slices.ContainsFunc(under, func(u string) bool { return infolder.Within(w, u) || infolder.Within(u, w) })
	}
}

// variable is one in a path: ${NAME}, ${NAME-default} or ${NAME:-default} with no variable in the default, or $NAME.
var variable = regexp.MustCompile(`\$\{(\w+)(?:(:?-)([^}$]*))?\}|\$(\w+)`)

// interpolate is p with its variables from vals, as compose interpolates a path; false when one isn't set and has no
// default, or it holds a form it doesn't know.
func interpolate(p string, vals map[string]string) (string, bool) {
	ok := true
	out := variable.ReplaceAllStringFunc(p, func(m string) string {
		s := variable.FindStringSubmatch(m)
		if v, set := vals[s[1]+s[4]]; set && (v != "" || s[2] != ":-") {
			return v
		}
		if s[2] != "" {
			return s[3]
		}
		ok = false
		return ""
	})
	return out, ok && !strings.Contains(out, "$")
}

// holds reports whether a folder holds one that resolving a path of paths reads.
func holds(paths []string) func(string) bool {
	var dirs []string
	for _, f := range paths {
		dirs = append(dirs, infolder.Dirs(f)...)
	}
	return func(w string) bool {
		return slices.ContainsFunc(dirs, func(d string) bool { return infolder.Within(d, w) })
	}
}

// readFiles is every file compose read for p from dir: composeReads, and its containers' env and label files as
// interpolated.
func readFiles(app domain.Application, p *types.Project, dir string) []string {
	files := composeReads(app, dir)
	for _, s := range p.Services {
		specs := []types.ContainerSpec{s.ContainerSpec}
		for _, h := range s.PreStart {
			specs = append(specs, h.ContainerSpec)
		}
		for _, c := range specs {
			for _, f := range c.EnvFiles {
				files = append(files, f.Path)
			}
			files = append(files, c.LabelFiles...)
		}
	}
	return files
}

// composeReads is every file compose may open for app's project in dir, as its files name them: its compose files,
// those they include or extend, .env and the env files of its includes, its services' env and label files.
func composeReads(app domain.Application, dir string) []string {
	files := []string{filepath.Join(dir, ".env")}
	var top []string
	for _, f := range app.ComposeFilesIn(dir) {
		top = append(top, filepath.Join(dir, f))
	}
	envs, walked, _ := infolder.Files(dir, top) // refused or not: what a writer changed since the load counts
	files = append(append(append(files, top...), envs...), walked...)
	if len(app.ComposeFiles) == 0 { // which one compose took depends on which are there: one a writer took away too
		for _, f := range domain.DefaultComposeFiles {
			files = append(files, filepath.Join(dir, f))
		}
	}
	return files
}

// restart starts again the containers stopWriters stopped for a Sync that failed before Compose's up did: the app
// runs as it did, the Agent shutting down or not.
func (e *Engine) restart(ctx context.Context, ids []string) {
	ctx = context.WithoutCancel(ctx)
	for _, id := range ids {
		if _, err := e.hc.cli.Client().ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
			e.cfg.Log.WarnContext(ctx, "start again a container stopped for a Sync that failed", "container", id, "err", err)
			continue
		}
		e.cfg.Log.InfoContext(ctx, "started again a container stopped for a Sync that failed", "container", id)
	}
}

// projectPaths is every path of the Host's p mounts: its containers' binds, its volumes binding a folder, its configs'
// and secrets' files.
func projectPaths(p *types.Project) []bindUse {
	var paths []bindUse
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		s := p.Services[name]
		specs := []types.ContainerSpec{s.ContainerSpec}
		for _, h := range s.PreStart {
			specs = append(specs, h.ContainerSpec)
		}
		for _, sp := range specs {
			for _, v := range sp.Volumes {
				if v.Type == types.VolumeTypeBind {
					paths = append(paths, bindUse{fmt.Sprintf("service %q", name), infolder.Physical(v.Source), filepath.Clean(v.Source), !v.ReadOnly})
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Volumes)) {
		if dev := p.Volumes[name].DriverOpts["device"]; filepath.IsAbs(dev) {
			paths = append(paths, bindUse{fmt.Sprintf("volume %q", name), infolder.Physical(dev), filepath.Clean(dev), true})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Configs)) {
		if f := p.Configs[name].File; f != "" {
			paths = append(paths, bindUse{fmt.Sprintf("config %q", name), infolder.Physical(f), filepath.Clean(f), false})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Secrets)) {
		if f := p.Secrets[name].File; f != "" {
			paths = append(paths, bindUse{fmt.Sprintf("secret %q", name), infolder.Physical(f), filepath.Clean(f), false})
		}
	}
	return paths
}

func (e *Engine) newPolicy(app, dir string) *policy {
	c := &policy{e: e, app: app, dir: dir, need: domain.Allow{Apps: []string{app}}}
	for _, a := range e.cfg.Allow {
		if slices.Contains(a.Apps, app) || slices.Contains(a.Apps, "*") {
			c.have = append(c.have, a)
		}
	}
	return c
}

// use records who using what: allowed when an entry of the Host's says so, else the refusal names it and add puts it
// in the entry that would allow it.
func (c *policy) use(who, what string, ok func(domain.Allow) bool, add func()) {
	if slices.ContainsFunc(c.have, ok) {
		c.allowed = append(c.allowed, who+": "+what)
		return
	}
	add()
	c.uses = append(c.uses, who+": "+what)
}

func (c *policy) add(list *[]string, v string) func() {
	return func() {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
}

// safeOpt is the security_opt that keeps a container confined as the runtime does: anything else (an SELinux label,
// seccomp or AppArmor off or another profile, the Host's or the project's, masked paths or cgroups opened) is
// privileged's to allow (Q572).
var safeOpt = regexp.MustCompile(`^(no-new-privileges([:=]true)?|apparmor[:=](docker-default|containers-default-[0-9.]+))$`)

// spec checks a container's specification: a service's, or a pre_start hook's.
func (c *policy) spec(who string, s types.ContainerSpec) {
	privileged := func(a domain.Allow) bool { return a.Privileged }
	driver := s.LogDriver
	if s.Logging != nil {
		driver = cmp.Or(s.Logging.Driver, driver)
	}
	if !slices.Contains([]string{"", "json-file", "local", "journald", "none"}, driver) { // the daemon's, with the Host's files and sockets
		c.use(who, "the logging driver "+driver, privileged, func() { c.need.Privileged = true })
	}
	if s.Privileged || s.Runtime != "" || s.CgroupParent != "" || slices.ContainsFunc(s.SecurityOpt, func(o string) bool {
		return !safeOpt.MatchString(o) || strings.Contains(o, "unconfined")
	}) {
		c.use(who, "privileged, another runtime or cgroup parent, or confinement off or changed", privileged, func() { c.need.Privileged = true })
	}
	for _, o := range s.SecurityOpt {
		if f, ok := strings.CutPrefix(strings.Replace(o, ":", "=", 1), "seccomp="); ok && f != "unconfined" {
			if strings.HasPrefix(f, "~") { // compose reads it from the home folder
				c.never = append(c.never, who+": "+f+" names ~: no setting allows it; name it in the folder")
				continue
			}
			if !filepath.IsAbs(f) {
				f = filepath.Join(c.dir, f)
			}
			if err := infolder.Check(c.dir, f); err != nil { // compose reads the profile on the Host
				c.never = append(c.never, who+": "+err.Error())
			}
		}
	}
	for _, cp := range s.CapAdd {
		cp = capName(cp)
		c.use(who, "cap_add "+cp, func(a domain.Allow) bool {
			return slices.ContainsFunc(a.Capabilities, func(h string) bool { return capName(h) == cp })
		}, c.add(&c.need.Capabilities, cp))
	}
	for _, d := range s.Devices {
		c.device(who, "device "+d.Source, d.Source)
	}
	if len(s.DeviceCgroupRules) > 0 {
		c.device(who, "device_cgroup_rules", "*")
	}
	if len(s.Gpus) > 0 {
		c.device(who, "gpus", "gpu")
	}
	namespaces := [][2]string{{"network", s.NetworkMode}, {"pid", s.Pid}, {"ipc", s.Ipc}, {"uts", s.Uts}, {"userns", s.UserNSMode}, {"cgroup", s.Cgroup}}
	for _, ns := range namespaces[1:] {
		if ns[1] == "host" {
			c.use(who, "the host's "+ns[0]+" namespace", func(a domain.Allow) bool { return slices.Contains(a.HostNamespaces, ns[0]) },
				c.add(&c.need.HostNamespaces, ns[0]))
		}
	}
	for _, ns := range namespaces {
		if strings.HasPrefix(ns[1], "ns:") { // Podman's: a namespace by its path, the Host's or any process's (Q572)
			c.never = append(c.never, who+": the "+ns[0]+" namespace "+ns[1]+": no setting allows it")
		}
	}
	if slices.ContainsFunc(namespaces, func(ns [2]string) bool { return strings.HasPrefix(ns[1], "container:") }) ||
		slices.ContainsFunc(s.VolumesFrom, func(v string) bool { return strings.HasPrefix(v, "container:") }) {
		c.use(who, "another container's namespaces or volumes", func(a domain.Allow) bool { return a.Containers }, func() { c.need.Containers = true })
	}
	// a network by its name is the networks entry's, as networks: is: joined, it reaches what is on it (Q572)
	m := s.NetworkMode
	svc, isSvc := strings.CutPrefix(m, "service:")
	if _, ok := c.services[svc]; !(isSvc && ok) && !slices.Contains([]string{"", "none", "host", "bridge", "default"}, m) &&
		!strings.HasPrefix(m, "container:") && !strings.HasPrefix(m, "ns:") {
		c.use(who, "network_mode "+m+", a network outside the project", func(a domain.Allow) bool { return slices.Contains(a.Networks, m) },
			c.add(&c.need.Networks, m))
	}
	if s.UseAPISocket {
		c.use(who, "use_api_socket", func(a domain.Allow) bool { return a.Socket }, func() { c.need.Socket = true })
	}
	if len(s.Models) > 0 {
		c.never = append(c.never, who+": models: no setting allows it")
	}
	for _, v := range s.Volumes {
		switch v.Type {
		case types.VolumeTypeBind:
			c.bind(who, v.Source, v.Bind != nil && !slices.Contains([]string{"", "private", "rprivate"}, v.Bind.Propagation))
		case types.VolumeTypeVolume, types.VolumeTypeTmpfs, types.VolumeTypeImage:
		default:
			c.never = append(c.never, fmt.Sprintf("%s: a %s mount: no setting allows it", who, v.Type))
		}
	}
}

func (c *policy) device(who, what, v string) {
	c.use(who, what, func(a domain.Allow) bool { return slices.Contains(a.Devices, v) || slices.Contains(a.Devices, "*") }, c.add(&c.need.Devices, v))
}

// bind checks a bind of src; one in the Application's folder is its own, unless it propagates mounts to the Host.
func (c *policy) bind(who, src string, propagates bool) {
	if infolder.DotDot(src) { // the engine may take it after a link: what it reads is not what it mounts
		c.never = append(c.never, who+": "+src+" names ..: no setting allows it; name it without")
		return
	}
	src = infolder.Physical(src)
	state, sock := c.e.cfg.StateDir, c.e.socket()
	overlaps := func(r string) bool {
		r = infolder.Physical(r)
		return infolder.Within(src, r) || infolder.Within(r, src)
	}
	switch {
	case infolder.Within(src, c.dir) && !propagates:
	case state != "" && overlaps(state):
		c.never = append(c.never, who+": "+src+", the Agent's state dir: no setting allows it")
	case !infolder.Within(src, c.dir) && slices.ContainsFunc(c.e.cfg.WorkRoots, overlaps):
		c.never = append(c.never, who+": "+src+", the work dir or another Application's folder: no setting allows it")
	default:
		if sock != "" && infolder.Within(sock, src) {
			c.use(who, src+", the engine's socket or a folder holding it", func(a domain.Allow) bool { return a.Socket }, func() { c.need.Socket = true })
			if src == sock {
				return
			}
		}
		what := src
		if propagates {
			what += ", propagating mounts"
		}
		c.use(who, what, func(a domain.Allow) bool {
			return slices.ContainsFunc(a.Binds, func(r string) bool { return infolder.Within(src, infolder.Physical(r)) })
		}, c.add(&c.need.Binds, src))
	}
}

// capName is a capability as the engine knows it, whichever way it is written.
func capName(c string) string { return strings.TrimPrefix(strings.ToUpper(c), "CAP_") }

// reviewed are the compose fields this policy has looked at: checked above, or giving nothing of the Host. One it
// doesn't know (a later compose's) is refused until it is reviewed, rather than let through unseen.
var reviewed = map[string]bool{}

func init() {
	for _, f := range strings.Fields(`blkio_config cap_add cap_drop cgroup_parent cgroup cpu_count cpu_percent cpu_period
		cpu_quota cpu_rt_period cpu_rt_runtime cpus cpuset cpu_shares command configs device_cgroup_rules devices dns dns_opt
		dns_search domainname entrypoint environment env_file extra_hosts group_add gpus hostname image init ipc isolation
		labels label_file logging log_driver log_opt mem_limit mem_reservation memswap_limit mem_swappiness mac_address
		models network_mode networks oom_kill_disable oom_score_adj pid pids_limit platform privileged pull_policy
		pull_refresh_after read_only runtime secrets security_opt shm_size stop_grace_period stop_signal storage_opt sysctls
		tmpfs ulimits umask use_api_socket user userns_mode uts volumes volumes_from working_dir
		build depends_on dockerfile expose healthcheck ports stdin_open tty
		name profiles deploy develop restart scale attach container_name provider extends pre_start post_start pre_stop
		per_replica`) {
		reviewed[f] = true
	}
}

// unknown refuses every top-level field of v, a service or a pre_start hook, that is set and not reviewed; what is
// inside one (deploy, a volume's options) is checked above field by field, or gives nothing of the Host.
func (c *policy) unknown(who string, v reflect.Value) {
	for i := range v.NumField() {
		f, tag := v.Type().Field(i), strings.Split(v.Type().Field(i).Tag.Get("yaml"), ",")
		switch {
		case f.Anonymous:
			c.unknown(who, v.Field(i))
		case tag[0] == "-" || strings.HasPrefix(tag[0], "#") || v.Field(i).IsZero() || reviewed[tag[0]]:
		default:
			c.never = append(c.never, who+": "+tag[0]+": the Agent's policy doesn't know it: no setting allows it")
		}
	}
	if s, ok := v.Interface().(types.ServiceConfig); ok {
		for i, h := range s.PreStart {
			c.unknown(fmt.Sprintf("%s pre_start %d", who, i+1), reflect.ValueOf(h))
		}
	}
}

// socket is the engine's socket on this machine, "" when it isn't one.
func (e *Engine) socket() string {
	if h, ok := strings.CutPrefix(e.hc.cli.DockerEndpoint().Host, "unix://"); ok {
		return infolder.Physical(h)
	}
	return ""
}
