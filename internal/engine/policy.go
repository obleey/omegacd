package engine

import (
	"bytes"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"gopkg.in/yaml.v3"

	"github.com/obleey/omegacd/internal/domain"
)

// checkPolicy refuses what p uses beyond app's folder dir unless the Host's own settings allow it for app (Q552, Q556,
// Q568): a Control Plane, or whoever can push to an Application's repository, gets no more of the Host than that.
// The refusal names every use and the entry that would allow them all; some things no entry allows.
func (e *Engine) checkPolicy(app string, p *types.Project, dir string) error {
	have := domain.Allow{}
	for _, a := range e.cfg.Allow {
		if slices.Contains(a.Apps, app) || slices.Contains(a.Apps, "*") {
			have.Socket, have.Privileged, have.Containers = have.Socket || a.Socket, have.Privileged || a.Privileged, have.Containers || a.Containers
			have.Capabilities = append(have.Capabilities, a.Capabilities...)
			have.Devices = append(have.Devices, a.Devices...)
			have.HostNamespaces = append(have.HostNamespaces, a.HostNamespaces...)
			have.Binds = append(have.Binds, a.Binds...)
			have.Volumes = append(have.Volumes, a.Volumes...)
		}
	}
	need := domain.Allow{Apps: []string{app}}
	var uses, never []string
	use := func(who, what string, ok bool, add func()) {
		if !ok {
			add()
			uses = append(uses, who+": "+what)
		}
	}
	add := func(list *[]string, v string) func() {
		return func() {
			if !slices.Contains(*list, v) {
				*list = append(*list, v)
			}
		}
	}
	appDir := physical(dir)
	bind := func(who, src string) {
		src = physical(src)
		switch {
		case within(src, appDir):
		case e.cfg.StateDir != "" && (within(src, physical(e.cfg.StateDir)) || within(physical(e.cfg.StateDir), src)):
			never = append(never, who+": "+src+", the Agent's state dir: no setting allows it")
		case slices.ContainsFunc(e.cfg.WorkRoots, func(r string) bool { return within(src, physical(r)) || within(physical(r), src) }):
			never = append(never, who+": "+src+", the work dir or another Application's folder: no setting allows it")
		case src == e.socket():
			use(who, "the engine's socket", have.Socket, func() { need.Socket = true })
		default:
			if e.socket() != "" && within(e.socket(), src) {
				use(who, src+", holding the engine's socket", have.Socket, func() { need.Socket = true })
			}
			use(who, src, slices.ContainsFunc(have.Binds, func(r string) bool { return within(src, physical(r)) }), add(&need.Binds, src))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		s, who := p.Services[name], fmt.Sprintf("service %q", name)
		if s.Provider != nil {
			never = append(never, who+": provider: no setting allows it")
		}
		if len(s.Models) > 0 {
			never = append(never, who+": models: no setting allows it")
		}
		privileged := s.Privileged || s.Runtime != "" || s.CgroupParent != "" ||
			slices.ContainsFunc(append(slices.Clone(s.PostStart), s.PreStop...), func(h types.ServiceHook) bool { return h.Privileged }) ||
			slices.ContainsFunc(s.SecurityOpt, func(o string) bool {
				return strings.Contains(o, "unconfined") || o == "label=disable" || o == "label:disable"
			})
		use(who, "privileged, another runtime or cgroup parent, or confinement off", !privileged || have.Privileged, func() { need.Privileged = true })
		for _, c := range s.CapAdd {
			c = strings.ToUpper(strings.TrimPrefix(strings.ToUpper(c), "CAP_"))
			use(who, "cap_add "+c, slices.ContainsFunc(have.Capabilities, func(h string) bool { return strings.EqualFold(h, c) }), add(&need.Capabilities, c))
		}
		device := func(what, v string) {
			use(who, what, slices.Contains(have.Devices, v) || slices.Contains(have.Devices, "*"), add(&need.Devices, v))
		}
		for _, d := range s.Devices {
			device("device "+d.Source, d.Source)
		}
		if len(s.DeviceCgroupRules) > 0 {
			device("device_cgroup_rules", "*")
		}
		if len(s.Gpus) > 0 || s.Deploy != nil && s.Deploy.Resources.Reservations != nil && len(s.Deploy.Resources.Reservations.Devices) > 0 {
			device("gpus", "gpu")
		}
		for ns, mode := range map[string]string{"pid": s.Pid, "ipc": s.Ipc, "uts": s.Uts, "userns": s.UserNSMode, "cgroup": s.Cgroup} {
			if mode == "host" {
				use(who, "the host's "+ns+" namespace", slices.Contains(have.HostNamespaces, ns), add(&need.HostNamespaces, ns))
			}
		}
		if slices.ContainsFunc([]string{s.NetworkMode, s.Pid, s.Ipc}, func(m string) bool { return strings.HasPrefix(m, "container:") }) ||
			slices.ContainsFunc(s.VolumesFrom, func(v string) bool { return strings.HasPrefix(v, "container:") }) {
			use(who, "another container's namespaces or volumes", have.Containers, func() { need.Containers = true })
		}
		if s.UseAPISocket {
			use(who, "use_api_socket", have.Socket, func() { need.Socket = true })
		}
		for _, v := range s.Volumes {
			if v.Type == types.VolumeTypeBind {
				bind(who, v.Source)
			}
		}
	}
	if len(p.Models) > 0 {
		never = append(never, "models: no setting allows it")
	}
	for _, name := range slices.Sorted(maps.Keys(p.Volumes)) {
		v, who := p.Volumes[name], fmt.Sprintf("volume %q", name)
		if dev := v.DriverOpts["device"]; dev != "" {
			bind(who, dev)
		}
		if bool(v.External) || v.Name != p.Name+"_"+name {
			use(who, "the volume "+v.Name+", outside the project", slices.Contains(have.Volumes, v.Name), add(&need.Volumes, v.Name))
		}
	}
	if len(uses)+len(never) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Application %s uses what this Host's Agent doesn't allow it (Q568):", app)
	for _, u := range append(never, uses...) {
		b.WriteString("\n  " + u)
	}
	if len(uses) > 0 {
		var y bytes.Buffer
		enc := yaml.NewEncoder(&y)
		enc.SetIndent(2)
		enc.Encode(map[string]any{"agent": map[string]any{"allow": []domain.Allow{need}}}) // coverage: unreachable, a struct of strings and bools always encodes
		b.WriteString("\nto allow it, add to the Agent's omegacd.yaml and restart the Agent:\n" + y.String())
	}
	return fmt.Errorf("%w: %s", domain.ErrInvalid, strings.TrimRight(b.String(), "\n"))
}

// socket is the engine's socket on this machine, "" when it isn't one.
func (e *Engine) socket() string {
	if e.cfg.Socket != "" {
		return physical(e.cfg.Socket)
	}
	if h, ok := strings.CutPrefix(e.hc.cli.DockerEndpoint().Host, "unix://"); ok {
		return physical(h)
	}
	return ""
}

// physical is p with its links resolved, as far as it exists: a bind's source may not, yet.
func physical(p string) string {
	p = filepath.Clean(p)
	for q := p; ; q = filepath.Dir(q) {
		if r, err := filepath.EvalSymlinks(q); err == nil {
			rest, _ := filepath.Rel(q, p)
			return filepath.Join(r, rest)
		}
		if q == filepath.Dir(q) {
			return p // coverage: unreachable, / always exists
		}
	}
}

// within is whether p is root or under it.
func within(p, root string) bool {
	return p == root || root == "/" || strings.HasPrefix(p, root+string(filepath.Separator))
}
