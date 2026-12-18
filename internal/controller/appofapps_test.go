package controller

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/obleey/omegacd/internal/domain"
)

func parentApp(name string) domain.Application {
	a := app(name)
	a.Kind = domain.KindApps
	return a
}

// syncNow runs a manual Sync to completion and returns its finished Sync Operation.
func (r rig) syncNow(t *testing.T, name string) domain.SyncOperation {
	t.Helper()
	id, err := r.c.Sync(t.Context(), name, domain.SyncRequest{})
	if err != nil {
		t.Fatal(err)
	}
	r.waitIdle(t, name)
	op, _ := r.st.GetOp(t.Context(), id)
	return op
}

func (r rig) mustSync(t *testing.T, name string) domain.SyncOperation {
	t.Helper()
	op := r.syncNow(t, name)
	if op.Phase != domain.OpSucceeded {
		t.Fatalf("sync %s: %s %q", name, op.Phase, op.Message)
	}
	return op
}

// childrenSynced waits for the Syncs an App of Apps' Sync started for its children: they run in the background,
// and may not have started yet when the parent's operation finished.
func (r rig) childrenSynced(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		r.waitOp(t, n, triggerParent)
		r.waitIdle(t, n)
	}
}

func TestAppOfAppsCreatesUpdatesAndKeepsChildren(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	p := parentApp("root")
	p.ComposeFiles, p.Host = []string{"x.yaml"}, "elsewhere"
	if v, err := r.c.CreateApp(ctx, p); err != nil || v.ComposeFiles != nil || v.Host != "" {
		t.Fatalf("create parent: %+v %v", v.Application, err)
	}
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: edge\n---\nname: api\nrepoURL: x\nhost: edge\nprofiles: [prod]\n")
	if op := r.mustSync(t, "root"); op.Message != "synced to aaaaaaa; created api, web" { // Q376: what it did to them
		t.Fatalf("message %q", op.Message)
	}

	web, err := r.st.GetApp(ctx, "web")
	if err != nil || web.Parent != "root" || web.Kind != domain.KindCompose || web.ComposeFiles != nil {
		t.Fatalf("web: %+v %v", web, err)
	}
	if v, _ := r.c.Refresh(ctx, "root"); v.SyncStatus != domain.Synced {
		t.Fatalf("parent: %s %q", v.SyncStatus, v.SyncMessage)
	}

	r.g.define("bbbbbbbb", "name: web\nrepoURL: x\nhost: edge\ntargetRevision: v2\n")
	d, err := r.c.Diff(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.ServiceDiff{{Service: "web", Change: "changed", Fields: []string{"targetRevision"}}, {Service: "api", Change: "removed"}}
	if len(d.Services) != 2 || !slices.ContainsFunc(d.Services, func(s domain.ServiceDiff) bool { return s.Service == "api" && s.Change == "removed" }) ||
		!slices.ContainsFunc(d.Services, func(s domain.ServiceDiff) bool { return s.Service == "web" && slices.Equal(s.Fields, want[0].Fields) }) {
		t.Fatalf("diff: %+v", d.Services)
	}

	if op := r.mustSync(t, "root"); op.Message != "synced to bbbbbbb; updated web; api not in Git (Prune off)" {
		t.Fatalf("message %q", op.Message)
	}
	got, _ := r.st.GetApp(ctx, "web")
	if got.TargetRevision != "v2" || !got.CreatedAt.Equal(web.CreatedAt) {
		t.Fatalf("web not updated: %+v", got)
	}
	api, err := r.st.GetApp(ctx, "api")
	if err != nil || !api.NotInGit {
		t.Fatalf("api without Prune should stay, marked NotInGit: %+v %v", api, err)
	}
	if v, _ := r.c.Refresh(ctx, "root"); v.SyncStatus != domain.OutOfSync || v.SyncMessage != "not in Git: api" {
		t.Fatalf("parent: %s %q", v.SyncStatus, v.SyncMessage)
	}

	r.g.define("cccccccc", "name: web\nrepoURL: x\nhost: edge\ntargetRevision: v2\n---\nname: api\nrepoURL: x\nhost: edge\nprofiles: [prod]\n")
	r.mustSync(t, "root")
	if api, _ = r.st.GetApp(ctx, "api"); api.NotInGit {
		t.Fatal("re-declared child still NotInGit")
	}
}

func TestAppOfAppsPrunesChildren(t *testing.T) {
	r := newRig(t)
	p := parentApp("root")
	p.Prune = true
	r.c.CreateApp(t.Context(), p)
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: edge\n---\nname: api\nrepoURL: x\nhost: edge\n")
	r.mustSync(t, "root")
	r.childrenSynced(t, "web", "api")
	r.g.define("bbbbbbbb", "name: web\nrepoURL: x\nhost: edge\n")
	if op := r.mustSync(t, "root"); op.Message != "synced to bbbbbbb; pruned api (volumes kept)" {
		t.Fatalf("message %q", op.Message)
	}
	if op := r.mustSync(t, "root"); op.Message != "synced to bbbbbbb" {
		t.Fatalf("nothing changed: %q", op.Message)
	}
	if _, err := r.st.GetApp(t.Context(), "api"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("pruned child still stored: %v", err)
	}
	if !slices.Equal(r.ag.removed, []string{"api false false"}) {
		t.Fatalf("the Agent was asked %v", r.ag.removed)
	}
}

func TestAppOfAppsRejectsInvalidDefinitionsAndAppliesNothing(t *testing.T) {
	for _, tc := range []struct{ name, defs, msg string }{
		{"not owned", "name: api\nrepoURL: x\nhost: edge\n---\nname: web\nrepoURL: x\nhost: edge\n", `"web" already exists and is not managed by "root"`},
		{"nested", "name: api\nrepoURL: x\nhost: edge\n---\nname: sub\nkind: apps\nrepoURL: x\n", "nested App of Apps is not supported"},
		{"unknown host", "name: api\nrepoURL: x\nhost: edge\n---\nname: db\nrepoURL: x\nhost: nope\n", `host "nope" does not exist`},
		{"no host", "name: api\nrepoURL: x\nhost: edge\n---\nname: db\nrepoURL: x\n", `"db" has no host:`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.c.CreateApp(t.Context(), app("web"))
			r.c.CreateApp(t.Context(), parentApp("root"))
			r.g.define("aaaaaaaa", tc.defs)
			if op := r.syncNow(t, "root"); op.Phase != domain.OpFailed || !strings.Contains(op.Message, tc.msg) {
				t.Fatalf("op %s %q", op.Phase, op.Message)
			}
			if _, err := r.st.GetApp(t.Context(), "api"); !errors.Is(err, domain.ErrNotFound) {
				t.Fatal("a child was created by a failed sync")
			}
		})
	}
}

func TestChildIsOwnedByGit(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.c.CreateApp(ctx, parentApp("root"))
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: edge\n")
	r.mustSync(t, "root")
	r.childrenSynced(t, "web")
	r.g.mu.Lock()
	r.g.files = nil // the child's path holds a compose.yaml; background reconciles read it
	r.g.mu.Unlock()
	r.mustSync(t, "web") // manual Sync of a child is allowed

	web, _ := r.st.GetApp(ctx, "web")
	web.TargetRevision = "v9"
	// where to change it instead: its App of Apps' definitions, named (Q423)
	if _, err := r.c.UpdateApp(ctx, web); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), `managed by App of Apps "root"; change it in the definitions in `) {
		t.Fatalf("update child: %v", err)
	}
	if err := r.c.DeleteApp(ctx, "web", true, false); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("delete child: %v", err)
	}
	// nor forgotten: its App of Apps would create it again at its next Sync (M7-04 finding 75, Q480)
	if err := r.c.ForgetApp(ctx, "web"); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "remove it from Git") {
		t.Fatalf("forget child: %v", err)
	}
	r.g.define("bbbbbbbb", "")
	r.mustSync(t, "root")
	if err := r.c.DeleteApp(ctx, "web", true, false); err != nil {
		t.Fatalf("delete NotInGit child: %v", err)
	}

	p, _ := r.st.GetApp(ctx, "root")
	p.Kind = domain.KindCompose
	if _, err := r.c.UpdateApp(ctx, p); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("kind change: %v", err)
	}
}

func TestAppOfAppsHealthIsWorstChild(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if v, _ := r.c.CreateApp(ctx, parentApp("root")); v.Health != domain.Missing {
		t.Fatalf("no children: %s", v.Health)
	}
	r.st.setStatus("web", domain.AgentStatus{Health: domain.Healthy})
	r.st.setStatus("api", domain.AgentStatus{Health: domain.Degraded})
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: edge\n---\nname: api\nrepoURL: x\nhost: edge\n")
	r.mustSync(t, "root")
	if v, _ := r.c.Refresh(ctx, "root"); v.Health != domain.Degraded {
		t.Fatalf("health %s", v.Health)
	}

	r.st.setStatus("api", domain.AgentStatus{Health: domain.Healthy})
	r.c.Refresh(ctx, "api") // a child change alone refreshes the parent
	if v, _ := r.c.GetApp(ctx, "root"); v.Health != domain.Healthy {
		t.Fatalf("health after child recovered: %s", v.Health)
	}
	if l, err := r.c.Resources(ctx, "root"); err != nil || len(l.Containers) != 0 || l.Health != domain.Healthy {
		t.Fatalf("resources: %+v %v", l, err)
	}
}

func TestDeleteAppOfApps(t *testing.T) {
	for _, cascade := range []bool{true, false} {
		r := newRig(t)
		ctx := t.Context()
		r.c.CreateApp(ctx, parentApp("root"))
		r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: edge\n")
		r.mustSync(t, "root")
		r.childrenSynced(t, "web") // deleting during a child's Sync is refused
		if err := r.c.DeleteApp(ctx, "root", cascade, false); err != nil {
			t.Fatal(err)
		}
		web, err := r.st.GetApp(ctx, "web")
		switch {
		case cascade && (!errors.Is(err, domain.ErrNotFound) || !slices.Equal(r.ag.removed, []string{"web false false"})):
			t.Fatalf("cascade: child %v, the Agent was asked %v", err, r.ag.removed)
		case !cascade && (err != nil || web.Parent != "" || len(r.ag.removed) != 0):
			t.Fatalf("orphan: %+v %v, the Agent was asked %v", web, err, r.ag.removed)
		}
	}
}

// waitOp waits until app has a finished Sync Operation with the given trigger.
func (r rig) waitOp(t *testing.T, app, trigger string) domain.SyncOperation {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		ops, _ := r.st.ListOps(t.Context(), app)
		if len(ops) > 0 && ops[0].Trigger == trigger && ops[0].Phase != domain.OpRunning {
			return ops[0]
		}
	}
	t.Fatalf("%s: no finished %q Sync Operation", app, trigger)
	return domain.SyncOperation{}
}

func TestManualParentSyncDeploysPendingChildren(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.c.CreateApp(ctx, parentApp("root"))
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: edge\n---\nname: api\nrepoURL: x\nhost: edge\n")

	// first manual Sync: both children are new (never synced) and get deployed
	r.mustSync(t, "root")
	for _, n := range []string{"web", "api"} {
		if op := r.waitOp(t, n, triggerParent); op.Phase != domain.OpSucceeded {
			t.Fatalf("%s: %+v", n, op)
		}
	}

	// web's next Sync fails (say, a dependency is missing); api stays Synced
	r.failDeploys(errors.New("network web declared as external, but could not be found"))
	r.c.Sync(ctx, "web", domain.SyncRequest{})
	r.waitIdle(t, "web")
	r.failDeploys(nil)
	apiOps, _ := r.st.ListOps(ctx, "api")

	// a manual Sync of the parent retries web, and leaves the Synced api alone
	r.mustSync(t, "root")
	if op := r.waitOp(t, "web", triggerParent); op.Phase != domain.OpSucceeded {
		t.Fatalf("web was not re-synced by the parent: %+v", op)
	}
	if again, _ := r.st.ListOps(ctx, "api"); len(again) != len(apiOps) {
		t.Fatal("a Synced child was synced again")
	}
}

func TestDeleteAppOfAppsWithVolumes(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.c.CreateApp(ctx, parentApp("root"))
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: edge\n---\nname: api\nrepoURL: x\nhost: edge\n")
	r.mustSync(t, "root")
	r.childrenSynced(t, "web", "api") // deleting during a child's Sync is refused
	if err := r.c.DeleteApp(ctx, "root", true, true); err != nil {
		t.Fatal(err)
	}
	if slices.Sort(r.ag.removed); !slices.Equal(r.ag.removed, []string{"api true false", "web true false"}) {
		t.Fatalf("the Agent was asked %v", r.ag.removed)
	}
}

func TestRefreshAppOfAppsRefreshesChildren(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.c.CreateApp(ctx, parentApp("root")); err != nil {
		t.Fatal(err)
	}
	r.g.define("aaaaaaaa", "name: web\nrepoURL: https://example.com/r.git\nhost: edge\n---\nname: api\nrepoURL: https://example.com/other.git\nhost: edge\n")
	r.mustSync(t, "root")
	r.childrenSynced(t, "web", "api")
	r.mustSync(t, "web")
	r.mustSync(t, "api")

	// the Git token stops working: a child's own reconcile says why
	r.g.mu.Lock()
	r.g.err = errors.New("fetch https://example.com/r.git: authentication required")
	r.g.mu.Unlock()
	if v, _ := r.c.Refresh(ctx, "web"); v.SyncStatus != domain.Unknown || !strings.Contains(v.SyncMessage, "authentication required") {
		t.Fatalf("web: %s %q", v.SyncStatus, v.SyncMessage)
	}
	// a new token: refreshing the App of Apps brings its children back right away, no poll needed
	r.g.mu.Lock()
	r.g.err = nil
	r.g.mu.Unlock()
	if v, _ := r.c.Refresh(ctx, "root"); v.SyncStatus != domain.Synced {
		t.Fatalf("root: %s %q", v.SyncStatus, v.SyncMessage)
	}
	for _, name := range []string{"web", "api"} {
		if v, _ := r.c.GetApp(ctx, name); v.SyncStatus != domain.Synced {
			t.Fatalf("%s after refreshing the App of Apps: %s %q", name, v.SyncStatus, v.SyncMessage)
		}
	}
}

func TestAppOfAppsChildrenOnHosts(t *testing.T) {
	ctx := t.Context()
	r := newRig(t)
	r.st.mu.Lock()
	r.st.hosts["prod"] = domain.Host{Name: "prod"}
	r.st.mu.Unlock()
	// with or without a host given: an App of Apps deploys nothing and runs on no Host
	for name, h := range map[string]string{"root": "", "other": "prod"} {
		p := parentApp(name)
		p.Host = h
		if _, err := r.c.CreateApp(ctx, p); err != nil {
			t.Fatalf("create App of Apps with host %q: %v", h, err)
		}
	}
	// its children may each deploy to a different Host
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: prod\n---\nname: cdn\nrepoURL: x\nhost: edge\n---\nname: api\nrepoURL: x\nhost: prod\n")
	r.mustSync(t, "root")
	web, err := r.st.GetApp(ctx, "web")
	if err != nil || web.Parent != "root" || web.Host != "prod" {
		t.Fatalf("child: %+v %v", web, err)
	}
	// the parent's Hosts follow its children's reconcile, a moment after the Sync Operation ends
	var v domain.AppView
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if v, err = r.c.GetApp(ctx, "root"); err == nil && slices.Equal(v.Hosts, []string{"edge", "prod"}) {
			break
		}
	}
	if err != nil || v.Host != "" || !slices.Equal(v.Hosts, []string{"edge", "prod"}) {
		t.Fatalf("parent shows host %q, hosts %v: %v", v.Host, v.Hosts, err)
	}
	// it runs on no Host: not listed among a Host's Applications
	hosts, _ := r.c.ListHosts(ctx)
	for _, h := range hosts {
		if slices.Contains(h.Apps, "root") || slices.Contains(h.Apps, "other") {
			t.Fatalf("Host %s lists an App of Apps: %v", h.Name, h.Apps)
		}
	}
	// a child without host: in Git fails the Sync, pointing at the definition
	r.g.define("bbbbbbbb", "name: web\nrepoURL: x\nhost: prod\n---\nname: nohost\nrepoURL: x\n")
	if op := r.syncNow(t, "root"); op.Phase != domain.OpFailed || !strings.Contains(op.Message, `"nohost" has no host:`) {
		t.Fatalf("child without host: %s %q", op.Phase, op.Message)
	}
	// nor may a Compose Application created by hand: there is no default Host (Q104)
	api := app("api")
	api.Host = ""
	if _, err := r.c.CreateApp(ctx, api); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "host is required") {
		t.Fatalf("compose app without a Host: %v", err)
	}
}

func TestAppOfAppsDiffShowsChildHosts(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.st.mu.Lock()
	r.st.hosts["prod"] = domain.Host{Name: "prod"}
	r.st.mu.Unlock()
	r.c.CreateApp(ctx, parentApp("root"))
	r.g.define("aaaaaaaa", "name: web\nrepoURL: x\nhost: prod\n---\nname: api\nrepoURL: x\nhost: edge\n")
	// before the first Sync, the children are pending: added in the Diff, with the Host from Git
	d, err := r.c.Diff(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	hosts := map[string]string{}
	for _, s := range d.Services {
		if s.Change == "added" {
			hosts[s.Service] = s.Host
		}
	}
	if hosts["web"] != "prod" || hosts["api"] != "edge" {
		t.Fatalf("pending children and their Hosts: %+v", d.Services)
	}
}

// The status of an App of Apps with a new Revision says what a Sync would do to its children, not just that the
// commit is new: that commit may not have touched the definitions at all.
func TestAppOfAppsPendingMessage(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.c.CreateApp(ctx, parentApp("root"))
	defs := "name: web\nrepoURL: x\nhost: edge\n---\nname: api\nrepoURL: x\nhost: edge\n"
	r.g.define("aaaaaaaa", defs)
	r.mustSync(t, "root")
	r.childrenSynced(t, "web", "api")

	r.g.define("bbbbbbbb", "name: web\nrepoURL: x\nhost: edge\ntargetRevision: v2\n---\nname: alloy\nrepoURL: x\nhost: edge\n")
	want := "1 Child Application to create (alloy), 1 to update (web), 1 not in Git (api)"
	if v, _ := r.c.Refresh(ctx, "root"); v.SyncStatus != domain.OutOfSync || v.SyncMessage != want {
		t.Fatalf("got %s %q, want %q", v.SyncStatus, v.SyncMessage, want)
	}
	renders := func() int { r.g.mu.Lock(); defer r.g.mu.Unlock(); return r.g.renders }
	before := renders()
	// the Source Server caches renders; the pending children are computed once per tree on top
	if v, _ := r.c.Refresh(ctx, "root"); v.SyncMessage != want || renders() != before+1 {
		t.Fatalf("second reconcile: %q, %d renders; want the same message, only target's render", v.SyncMessage, renders()-before)
	}

	r.g.define("cccccccc", defs) // a commit that doesn't change the children
	if v, _ := r.c.Refresh(ctx, "root"); v.SyncStatus != domain.OutOfSync || v.SyncMessage != "new revision ccccccc" {
		t.Fatalf("got %s %q", v.SyncStatus, v.SyncMessage)
	}
}

func TestDescribeChildren(t *testing.T) {
	got := describeChildren([]domain.ServiceDiff{{Service: "web", Change: "changed"}, {Service: "api", Change: "changed"}})
	if got != "2 Child Applications to update (web, api)" {
		t.Fatalf("got %q", got)
	}
	if got := describeChildren(nil); got != "" {
		t.Fatalf("nothing pending: %q", got)
	}
}
