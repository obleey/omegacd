package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/obleey/omegacd/internal/appdef"
	"github.com/obleey/omegacd/internal/domain"
)

func (c *CLI) appList(ctx context.Context, args []string) error {
	var o opts
	if _, err := parse(c.flags("app list", &o), args, 0, 0); err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var apps []domain.AppView
	if err := cl.do(ctx, "GET", "/api/apps", nil, &apps); err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(apps)
	}
	slices.SortFunc(apps, func(a, b domain.AppView) int { return strings.Compare(a.Name, b.Name) })
	names := map[string]bool{}
	for _, a := range apps {
		names[a.Name] = true
	}
	var rows [][]string
	var add func(a domain.AppView, indent string)
	add = func(a domain.AppView, indent string) {
		lastOp := "-"
		if op := a.LastOperation; op != nil {
			lastOp = string(op.Phase) + " " + ago(cmpTime(op.FinishedAt, op.StartedAt))
		}
		rev := a.TargetRevision
		if a.DeployedSHA != "" {
			rev += " (" + shortSHA(a.DeployedSHA) + ")"
		}
		health := string(a.Health)
		if a.HostOffline { // its last known Health (Q185), not what runs now (Q428)
			health += " (offline)"
		}
		sync := string(a.SyncStatus)
		if a.Deleting != "" { // waiting for its Host's Agent to remove it (Q83), as the UI shows it (M7-04 finding 73)
			sync = "Deleting"
		}
		rows = append(rows, []string{indent + a.Name, a.Kind, hostsOf(a, ","), sync, health, rev, lastOp})
		for _, ch := range apps {
			if ch.Parent == a.Name {
				add(ch, indent+"  ")
			}
		}
	}
	for _, a := range apps {
		if a.Parent == "" || !names[a.Parent] {
			add(a, "")
		}
	}
	c.table([]string{"NAME", "KIND", "HOST", "SYNC", "HEALTH", "REVISION", "LAST-OP"}, rows, 3, 4)
	return nil
}

func cmpTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	return a
}

func (c *CLI) getApp(ctx context.Context, cl *client, name string) (domain.AppView, error) {
	var v domain.AppView
	err := cl.do(ctx, "GET", appPath(name), nil, &v)
	return v, err
}

func (c *CLI) appGet(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("app get", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	v, err := c.getApp(ctx, cl, pos[0])
	if err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(v)
	}
	c.printApp(v)
	return nil
}

// appSet changes a hand-made Application's Sync Policy, only the flags given (M7-11, Q421–Q425); the server refuses a
// Child Application (its policy is in Git) and a policy the UI doesn't allow.
func (c *CLI) appSet(ctx context.Context, args []string) error {
	var o opts
	fs := c.flags("app set", &o)
	autoSync := fs.Bool("auto-sync", false, "Auto-Sync: each new revision synced by itself")
	selfHeal := fs.Bool("self-heal", false, "Self-Heal: changes made on the Host undone (needs Auto-Sync)")
	prune := fs.Bool("prune", false, "Prune: what Git no longer declares removed")
	pruneVolumes := fs.Bool("prune-volumes", false, "with Prune, its undeclared volumes too")
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if !given["auto-sync"] && !given["self-heal"] && !given["prune"] && !given["prune-volumes"] {
		return errors.New("app set changes the Sync Policy: give --auto-sync, --self-heal, --prune or --prune-volumes (=false turns one off)")
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	v, err := c.getApp(ctx, cl, pos[0])
	if err != nil {
		return err
	}
	a := v.Application
	// a sub-option goes off with its option, as in the UI (Q479): unless given itself, which the server then refuses
	var also []string
	if given["auto-sync"] && !*autoSync && !given["self-heal"] && a.SelfHeal {
		a.SelfHeal, also = false, append(also, "Self-Heal off with Auto-Sync")
	}
	if given["prune"] && !*prune && !given["prune-volumes"] && a.PruneVolumes {
		a.PruneVolumes, also = false, append(also, "Prune volumes off with Prune")
	}
	for name, set := range map[string]struct {
		to *bool
		v  bool
	}{"auto-sync": {&a.AutoSync, *autoSync}, "self-heal": {&a.SelfHeal, *selfHeal}, "prune": {&a.Prune, *prune}, "prune-volumes": {&a.PruneVolumes, *pruneVolumes}} {
		if given[name] {
			*set.to = set.v
		}
	}
	if err := cl.do(ctx, "PUT", appPath(pos[0]), a, &v); err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(v)
	}
	fmt.Fprintf(c.Stdout, "%s: Sync policy %s\n", v.Name, policyOf(v.Application))
	if len(also) > 0 {
		fmt.Fprintf(c.Stdout, "(%s)\n", strings.Join(also, "; "))
	}
	return nil
}

// policyOf is an Application's Sync Policy in words (Q425): "auto-sync, self-heal, prune (volumes no)", or "manual".
func policyOf(a domain.Application) string {
	var policy []string
	if a.AutoSync {
		policy = append(policy, "auto-sync")
	}
	if a.SelfHeal {
		policy = append(policy, "self-heal")
	}
	if a.Prune {
		policy = append(policy, "prune (volumes "+map[bool]string{true: "yes", false: "no"}[a.PruneVolumes]+")")
	}
	if len(policy) == 0 {
		return "manual (no Auto-Sync, Self-Heal or Prune)"
	}
	return strings.Join(policy, ", ")
}

func (c *CLI) printApp(v domain.AppView) {
	sync := c.paint(statusColor(string(v.SyncStatus)), string(v.SyncStatus))
	if v.SyncMessage != "" {
		sync += " (" + v.SyncMessage + ")"
	}
	if v.Deleting != "" { // M7-04 finding 73
		sync = c.paint(statusColor("Deleting"), "Deleting") + " (waiting for Host " + hostsOf(v, ", ") + " to remove it)"
	}
	lines := [][2]string{
		{"Name", v.Name}, {"Kind", v.Kind}, {"Parent", v.Parent}, {"Repository", v.RepoURL}, {"Path", v.Path},
		{"Target revision", v.TargetRevision}, {"Compose files", cmp.Or(strings.Join(v.ComposeFiles, ", "), "auto ("+strings.Join(domain.DefaultComposeFiles, ", ")+")")},
		{"Profiles", strings.Join(v.Profiles, ", ")}, {hostsLabel(v), hostsOf(v, ", ")}, {"Work dir", v.WorkDir}, {"Sync policy", policyOf(v.Application)},
		{"Sync status", sync}, {"Health", c.paint(statusColor(string(v.Health)), string(v.Health))},
		{"Target SHA", shortSHA(v.TargetSHA)}, {"Deployed SHA", shortSHA(v.DeployedSHA)},
	}
	if v.NotInGit {
		lines = append(lines, [2]string{"Note", "no longer declared by " + v.Parent})
	}
	if v.HostOffline { // in this computer's time (Q184)
		note := "Host " + v.Host + " offline"
		if !v.HostOfflineSince.IsZero() {
			note += " since " + v.HostOfflineSince.Local().Format(time.DateTime)
		}
		if !v.StateAt.IsZero() {
			note += "; last known state from " + v.StateAt.Local().Format(time.DateTime)
		}
		lines = append(lines, [2]string{"Offline", note})
	}
	if op := v.LastOperation; op != nil {
		lines = append(lines, [2]string{"Last operation", fmt.Sprintf("#%d %s (%s, %s): %s",
			op.ID, c.paint(statusColor(string(op.Phase)), string(op.Phase)), op.Trigger, ago(cmpTime(op.FinishedAt, op.StartedAt)), op.Message)})
	}
	for _, l := range lines {
		if l[1] != "" {
			fmt.Fprintf(c.Stdout, "%-16s %s\n", l[0]+":", l[1])
		}
	}
}

func (c *CLI) appCreate(ctx context.Context, args []string) error {
	var o opts
	var a domain.Application
	var files, profiles multiFlag
	var file string
	fs := c.flags("app create", &o)
	fs.StringVar(&file, "f", "", "create the Applications defined in this YAML file (- for stdin)")
	fs.StringVar(&a.RepoURL, "repo", "", "Repository URL")
	fs.StringVar(&a.Path, "path", "", "path inside the Repository")
	fs.StringVar(&a.TargetRevision, "revision", "", "branch, tag or commit (default main)")
	fs.Var(&files, "file", "compose file, relative to --path (repeatable)")
	fs.Var(&profiles, "profile", "Compose profile (repeatable)")
	fs.StringVar(&a.Host, "host", "", "Host to deploy to, through its Agent (required, except for an App of Apps)")
	fs.StringVar(&a.Kind, "kind", "", "compose (default) or apps (an App of Apps)")
	fs.BoolVar(&a.AutoSync, "auto-sync", false, "Sync automatically when the Repository changes")
	fs.BoolVar(&a.SelfHeal, "self-heal", false, "Sync automatically when the Live State drifts")
	fs.BoolVar(&a.Prune, "prune", false, "remove containers and networks no longer declared")
	fs.BoolVar(&a.PruneVolumes, "prune-volumes", false, "with --prune, also delete volumes no longer declared (their data is lost)")
	fs.BoolVar(&a.Adopt, "adopt", false, "take over an existing unmanaged Compose project")
	fs.StringVar(&a.WorkDir, "work-dir", "", "absolute root for its folder on the Host, under one its Agent allows (default the Host's work dir)")
	pos, err := parse(fs, args, 0, 1)
	if err != nil {
		return err
	}
	var apps []domain.Application
	switch {
	case file != "" && len(pos) == 0:
		var b []byte
		if file == "-" {
			b, err = io.ReadAll(c.Stdin)
		} else {
			b, err = os.ReadFile(file)
		}
		if err != nil {
			return err
		}
		if apps, err = appdef.Decode(file, b); err != nil {
			return err
		}
		if len(apps) == 0 {
			return fmt.Errorf("%s defines no Applications", file)
		}
	case file == "" && len(pos) == 1:
		if a.RepoURL == "" {
			return errors.New("--repo is required")
		}
		if a.PruneVolumes && !a.Prune {
			return errors.New("--prune-volumes requires --prune")
		}
		a.Name, a.ComposeFiles, a.Profiles = pos[0], files, profiles
		apps = []domain.Application{a}
	default:
		fs.Usage()
		return flag.ErrHelp
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var created []domain.AppView
	for _, a := range apps {
		var v domain.AppView
		if err := cl.do(ctx, "POST", "/api/apps", a, &v); err != nil {
			return fmt.Errorf("application %s: %w", a.Name, err)
		}
		created = append(created, v)
		if o.output != "json" {
			fmt.Fprintf(c.Stdout, "application %s created\n", v.Name)
		}
	}
	if o.output == "json" {
		return c.printJSON(created)
	}
	return nil
}

func (c *CLI) appDelete(ctx context.Context, args []string) error {
	var o opts
	cascade, volumes, yes, forget := true, false, false, false
	fs := c.flags("app delete", &o)
	fs.BoolVar(&forget, "forget", false, "remove it from OmegaCD only, asking no Agent: for an Application whose Host is gone for good; any containers are left as they are")
	fs.BoolVar(&cascade, "cascade", true, "also remove the Application's containers and networks (volumes are kept)")
	fs.BoolVar(&volumes, "volumes", false, "with --cascade, also delete the Application's volumes and all their data")
	fs.BoolVar(&yes, "yes", false, "do not ask for confirmation")
	fs.BoolVar(&yes, "y", false, "shorthand for --yes")
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	name := pos[0]
	if volumes && !cascade {
		return errors.New("--volumes requires --cascade")
	}
	if forget && (volumes || !cascade) {
		return errors.New("--forget asks no Agent: it can't take --volumes or --cascade=false")
	}
	// a script must say --yes explicitly: deleting by accident in CI would tear down running services
	if !yes && !c.StdinTTY {
		return &exitError{1, "refusing to delete without confirmation: pass --yes when not running in a terminal"}
	}
	if !yes {
		what := "Application " + name
		switch {
		case forget:
			what += " from OmegaCD only (its Host is not asked: any containers keep running there)"
		case volumes:
			what += " and its containers, networks and volumes (all volume data is permanently lost)"
		case cascade:
			what += " and its containers and networks"
		}
		fmt.Fprintf(c.Stderr, "Delete %s? [y/N] ", what)
		ans, _ := bufio.NewReader(c.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
			return &exitError{1, "aborted"}
		}
	}
	q := "?cascade=" + strconv.FormatBool(cascade)
	if volumes {
		q += "&volumes=true"
	}
	if forget {
		q = "?forget=true"
	}
	var waiting struct {
		Message string `json:"message"`
	}
	if err := cl.do(ctx, "DELETE", appPath(name)+q, nil, &waiting); err != nil {
		return err
	}
	if waiting.Message != "" { // 202: its Host's Agent is offline (Q83)
		fmt.Fprintf(c.Stdout, "application %s: deleting, %s\n", name, waiting.Message)
		return nil
	}
	fmt.Fprintf(c.Stdout, "application %s deleted\n", name)
	return nil
}

type waitOpts struct {
	wait, noHealth bool
	timeout        time.Duration
}

func waitFlags(fs interface {
	BoolVar(*bool, string, bool, string)
	DurationVar(*time.Duration, string, time.Duration, string)
}, w *waitOpts) {
	fs.BoolVar(&w.wait, "wait", false, "wait until the Sync Operation finishes and the Application is Healthy")
	fs.BoolVar(&w.noHealth, "no-health", false, "with --wait, do not wait for Health")
	fs.DurationVar(&w.timeout, "timeout", 10*time.Minute, "with --wait, give up after this long")
}

func (c *CLI) appSync(ctx context.Context, args []string) error {
	var o opts
	var w waitOpts
	fs := c.flags("app sync", &o)
	waitFlags(fs, &w)
	prune := fs.Bool("prune", false, "also delete containers of services no longer declared, for this Sync only (volumes are kept unless the Application prunes volumes)")
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var body any
	if *prune {
		body = domain.SyncRequest{Prune: prune}
	}
	return c.startOp(ctx, cl, pos[0], "sync", body, w)
}

func (c *CLI) appCancel(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("app cancel", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var ops []domain.SyncOperation
	if err := cl.do(ctx, "GET", appPath(pos[0], "history"), nil, &ops); err != nil {
		return err
	}
	i := slices.IndexFunc(ops, func(op domain.SyncOperation) bool { return op.Phase == domain.OpWaiting })
	if i < 0 {
		return fmt.Errorf("no Sync of %s waits for its Host", pos[0])
	}
	if err := cl.do(ctx, "POST", appPath(pos[0], fmt.Sprintf("syncs/%d/cancel", ops[i].ID)), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "Sync Operation #%d of %s cancelled: it won't run when the Host is back\n", ops[i].ID, pos[0])
	return nil
}

func (c *CLI) appRollback(ctx context.Context, args []string) error {
	var o opts
	var w waitOpts
	fs := c.flags("app rollback", &o)
	waitFlags(fs, &w)
	pos, err := parse(fs, args, 2, 2)
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(pos[1], 10, 64)
	if err != nil {
		return fmt.Errorf("OP_ID %q is not a number (see omegacd app history %s)", pos[1], pos[0])
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	return c.startOp(ctx, cl, pos[0], "rollback", map[string]int64{"opID": id}, w)
}

func (c *CLI) startOp(ctx context.Context, cl *client, name, action string, body any, w waitOpts) error {
	var res struct {
		OpID int64 `json:"opID"`
	}
	if err := cl.do(ctx, "POST", appPath(name, action), body, &res); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "%s: Sync Operation #%d started\n", name, res.OpID)
	if !w.wait {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	return c.timeout(ctx, w.timeout, c.waitOp(ctx, cl, name, res.OpID, !w.noHealth))
}

// timeout turns a deadline error into a readable one, saying what was still waited for (Q439).
func (c *CLI) timeout(ctx context.Context, d time.Duration, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if w, ok := errors.AsType[waitingFor](err); ok {
			return fmt.Errorf("timed out after %s, waiting for %s", d, w.what)
		}
		return fmt.Errorf("timed out after %s", d)
	}
	return err
}

// waitingFor is a wait cut short, with what it still waited for.
type waitingFor struct {
	what string
	err  error
}

func (w waitingFor) Error() string { return w.err.Error() }

// childrenHealth is how an App of Apps' children are, but those that won't sync by themselves (Auto-Sync off, never
// synced: import makes them so), which are skipped (Q439); waiting are the others not Healthy yet.
func childrenHealth(apps []domain.AppView, parent string) (h domain.HealthStatus, waiting, skipped []string) {
	h = domain.Healthy
	for _, a := range apps {
		switch {
		case a.Parent != parent:
		case !a.AutoSync && a.LastOperation == nil:
			skipped = append(skipped, a.Name)
		case a.Health == domain.Degraded:
			h, waiting = domain.Degraded, append(waiting, a.Name)
		case a.Health != domain.Healthy:
			waiting = append(waiting, a.Name)
			if h != domain.Degraded {
				h = domain.Progressing
			}
		}
	}
	return h, waiting, skipped
}

// waitOp waits until Sync Operation id is Succeeded or Failed, then (if health) until the Application,
// reconciled after the operation, is Healthy or Degraded.
func (c *CLI) waitOp(ctx context.Context, cl *client, name string, id int64, health bool) error {
	var op domain.SyncOperation
	var last string
	// what it waits for goes with any error, the deadline hitting during a request as during the sleep (Q439)
	what := fmt.Sprintf("Sync Operation #%d to end", id)
	for {
		var ops []domain.SyncOperation
		if err := cl.do(ctx, "GET", appPath(name, "history"), nil, &ops); err != nil {
			return waitingFor{what, err}
		}
		if i := slices.IndexFunc(ops, func(o domain.SyncOperation) bool { return o.ID == id }); i >= 0 {
			op = ops[i]
			if p := string(op.Phase); p != last {
				fmt.Fprintf(c.Stdout, "%s: Sync Operation #%d %s\n", name, id, c.paint(statusColor(p), p))
				last = p
			}
			if op.Phase != domain.OpRunning {
				break
			}
		}
		if err := c.sleep(ctx); err != nil {
			return waitingFor{what, err}
		}
	}
	switch op.Phase {
	case domain.OpFailed:
		return errors.New(op.Message)
	case domain.OpWaiting, domain.OpSuperseded, domain.OpUnknown: // nothing finishes it now: don't wait for that
		return fmt.Errorf("Sync Operation #%d %s: %s", id, op.Phase, op.Message)
	}
	if !health {
		return nil
	}
	last = ""
	what = name + " to be Healthy"
	told := map[string]bool{}
	for {
		v, err := c.getApp(ctx, cl, name)
		if err != nil {
			return waitingFor{what, err}
		}
		if !v.ReconciledAt.Before(op.FinishedAt) { // health computed after the sync, not before it
			health := v.Health
			if v.Kind == domain.KindApps { // its children's, but those that won't sync by themselves (Q439)
				var apps []domain.AppView
				if err := cl.do(ctx, "GET", "/api/apps", nil, &apps); err != nil {
					return waitingFor{what, err}
				}
				var waiting, skipped []string
				health, waiting, skipped = childrenHealth(apps, name)
				for _, s := range skipped {
					if !told[s] {
						fmt.Fprintf(c.Stdout, "%s: Auto-Sync off and never synced, not waited for: Sync it yourself\n", s)
						told[s] = true
					}
				}
				what = strings.Join(waiting, ", ") + " to be Healthy"
			}
			if h := string(health); h != last {
				fmt.Fprintf(c.Stdout, "%s: %s\n", name, c.paint(statusColor(h), h))
				last = h
			}
			switch health {
			case domain.Healthy:
				return nil
			case domain.Degraded:
				return fmt.Errorf("%s is Degraded after Sync Operation #%d", name, id)
			}
		}
		if err := c.sleep(ctx); err != nil {
			return waitingFor{what, err}
		}
	}
}

func (c *CLI) sleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.Poll):
		return nil
	}
}

func (c *CLI) appWait(ctx context.Context, args []string) error {
	var o opts
	var sync, health bool
	var timeout time.Duration
	fs := c.flags("app wait", &o)
	fs.BoolVar(&sync, "sync", false, "wait until Synced")
	fs.BoolVar(&health, "health", false, "wait until Healthy")
	fs.DurationVar(&timeout, "timeout", 10*time.Minute, "give up after this long")
	pos, err := parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	if !sync && !health {
		sync, health = true, true
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	err = func() error {
		for {
			v, err := c.getApp(ctx, cl, pos[0])
			if err != nil {
				return err
			}
			if s := string(v.SyncStatus) + " " + string(v.Health); s != last {
				fmt.Fprintf(c.Stdout, "%s: %s, %s\n", v.Name, c.paint(statusColor(string(v.SyncStatus)), string(v.SyncStatus)),
					c.paint(statusColor(string(v.Health)), string(v.Health)))
				last = s
			}
			if (!sync || v.SyncStatus == domain.Synced) && (!health || v.Health == domain.Healthy) {
				return nil
			}
			if err := c.sleep(ctx); err != nil {
				return err
			}
		}
	}()
	return c.timeout(ctx, timeout, err)
}

func (c *CLI) appRefresh(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("app refresh", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var v domain.AppView
	if err := cl.do(ctx, "POST", appPath(pos[0], "refresh"), nil, &v); err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(v)
	}
	c.printApp(v)
	return nil
}

func (c *CLI) appDiff(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("app diff", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var d domain.DiffView
	if err := cl.do(ctx, "GET", appPath(pos[0], "diff"), nil, &d); err != nil {
		return &exitError{2, err.Error()} // like diff(1): 2 means trouble
	}
	// undeclared networks and volumes (Kind set) are shown but, like in Sync Status, are not a difference
	differs := slices.ContainsFunc(d.Services, func(s domain.ServiceDiff) bool { return s.Kind == "" }) || strings.TrimSpace(d.GitDiff) != ""
	if o.output == "json" {
		if err := c.printJSON(d); err != nil {
			return err
		}
	} else {
		for _, w := range d.Warnings { // e.g. a Diff its offline Host's Agent computed earlier: say so first
			fmt.Fprintln(c.Stderr, c.paint(yellow, "warning: "+w))
		}
		for _, s := range d.Services {
			mark, code := "~", yellow
			switch s.Change {
			case "added":
				mark, code = "+", green
			case "removed":
				mark, code = "-", red
			}
			line := mark + " " + strings.TrimLeft(s.Kind+" "+s.Service, " ")
			if len(s.Fields) > 0 {
				line += ": " + strings.Join(s.Fields, ", ")
			}
			fmt.Fprintln(c.Stdout, c.paint(code, line))
		}
		if d.GitDiff != "" {
			if len(d.Services) > 0 {
				fmt.Fprintln(c.Stdout)
			}
			fmt.Fprintln(c.Stdout, c.paint(grey, fmt.Sprintf("git diff %s..%s", cmp.Or(shortSHA(d.FromSHA), "(nothing deployed)"), shortSHA(d.ToSHA))))
			for _, l := range strings.Split(strings.TrimRight(d.GitDiff, "\n"), "\n") {
				code := ""
				switch {
				case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"), strings.HasPrefix(l, "diff "):
				case strings.HasPrefix(l, "+"):
					code = green
				case strings.HasPrefix(l, "-"):
					code = red
				case strings.HasPrefix(l, "@@"):
					code = cyan
				}
				fmt.Fprintln(c.Stdout, c.paint(code, l))
			}
		}
		if !differs {
			fmt.Fprintln(c.Stdout, "no differences")
		}
	}
	if differs {
		return &exitError{code: 1}
	}
	return nil
}

func (c *CLI) appHistory(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("app history", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var ops []domain.SyncOperation
	if err := cl.do(ctx, "GET", appPath(pos[0], "history"), nil, &ops); err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(ops)
	}
	var rows [][]string
	for _, op := range ops {
		dur := "-"
		if !op.FinishedAt.IsZero() {
			dur = op.FinishedAt.Sub(op.StartedAt).Round(time.Second).String()
		}
		rows = append(rows, []string{strconv.FormatInt(op.ID, 10), shortSHA(op.Revision), string(op.Phase), op.Trigger,
			ago(op.StartedAt), dur, strings.ReplaceAll(op.Message, "\n", " ")})
	}
	c.table([]string{"ID", "REVISION", "PHASE", "TRIGGER", "STARTED", "DURATION", "MESSAGE"}, rows, 2)
	return nil
}

func (c *CLI) appLogs(ctx context.Context, args []string) error {
	var o opts
	var follow bool
	tail := 200
	fs := c.flags("app logs", &o)
	fs.BoolVar(&follow, "f", false, "follow the log")
	fs.BoolVar(&follow, "follow", false, "follow the log")
	fs.IntVar(&tail, "tail", 200, "lines from the end of the log to show")
	pos, err := parse(fs, args, 1, 2)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var live domain.LiveState
	if err := cl.do(ctx, "GET", appPath(pos[0], "resources"), nil, &live); err != nil {
		return err
	}
	var names []string
	for _, ct := range live.Containers {
		names = append(names, ct.Name)
	}
	var ct *domain.Container
	switch {
	case len(pos) == 2:
		// exact container name or ID first, then the first container of a service
		for _, match := range []func(domain.Container) bool{
			func(x domain.Container) bool { return x.Name == pos[1] || x.ID == pos[1] },
			func(x domain.Container) bool { return x.Service == pos[1] },
		} {
			if i := slices.IndexFunc(live.Containers, match); i >= 0 && ct == nil {
				ct = &live.Containers[i]
			}
		}
		if ct == nil {
			return fmt.Errorf("no container or service %q in %s (containers: %s)", pos[1], pos[0], strings.Join(names, ", "))
		}
	case len(live.Containers) == 1:
		ct = &live.Containers[0]
	case len(live.Containers) == 0:
		return fmt.Errorf("%s has no containers", pos[0])
	default:
		return fmt.Errorf("%s has several containers; name one: %s", pos[0], strings.Join(names, ", "))
	}
	q := url.Values{"tail": {strconv.Itoa(tail)}, "follow": {strconv.FormatBool(follow)}}
	resp, err := cl.request(ctx, "GET", appPath(pos[0], "logs", url.PathEscape(ct.ID))+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var streamErr error
	err = sse(resp.Body, func(event, data string) bool {
		switch event {
		case "log":
			fmt.Fprintln(c.Stdout, data)
		case "error":
			streamErr = errors.New(data)
		case "end":
			return false
		}
		return true
	})
	if ctx.Err() != nil {
		return nil // interrupted while following
	}
	if streamErr != nil {
		return streamErr
	}
	return err
}

func (c *CLI) appExport(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("app export", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	resp, err := cl.request(ctx, "GET", appPath(pos[0], "export"), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(c.Stdout, resp.Body)
	return err
}

func (c *CLI) hostList(ctx context.Context, args []string) error {
	var o opts
	if _, err := parse(c.flags("host list", &o), args, 0, 0); err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var hosts []domain.HostView
	if err := cl.do(ctx, "GET", "/api/settings/hosts", nil, &hosts); err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(hosts)
	}
	var rows [][]string
	for _, h := range hosts {
		var agent string
		switch {
		case h.Fingerprint == "" && strings.Contains(h.Refused, "one Agent per machine"):
			agent = "invited, REFUSED: " + h.Refused
		case h.Fingerprint == "" && h.Refused != "": // the reason in full: -o json
			agent = "invited, REFUSED: its Agent belongs to another OmegaCD"
		case h.Fingerprint == "":
			agent = "invited"
		case len(h.Locked) > 0:
			var at []string
			for _, c := range h.Locked {
				at = append(at, c.Address)
			}
			agent = "LOCKED: two connections (" + strings.Join(at, ", ") + ")"
		case h.Approved:
			agent = "approved " + h.Fingerprint
		default:
			agent = "to approve " + h.Fingerprint
		}
		version := h.Status.ServerVersion
		if a := h.Agent; a != nil {
			version = "agent " + a.Version
			if a.Outdated {
				version += " (outdated)"
			}
			if a.Refused != "" { // the reason in full: -o json
				agent = "REFUSED: Agent " + a.Version
			}
			if strings.Contains(a.Refused, "one Agent per machine") {
				agent = "REFUSED: " + a.Refused
			}
		}
		if len(h.AllowIPs) > 0 {
			agent += ", only from " + strings.Join(h.AllowIPs, " ")
		}
		rows = append(rows, []string{h.Name, strconv.FormatBool(h.Status.Connected), version,
			cmp.Or(h.AgeRecipient, "(none)"), agent, strings.Join(h.Apps, ", "), strings.Join(h.Unmanaged, ", ")})
	}
	c.table([]string{"NAME", "CONNECTED", "VERSION", "HOST KEY", "AGENT", "APPS", "NOT MANAGED"}, rows, 1)
	return nil
}

func (c *CLI) hostAdd(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("host add", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var res struct {
		Invite        string    `json:"invite"`
		ExpiresAt     time.Time `json:"expiresAt"`
		CAFingerprint string    `json:"caFingerprint,omitempty"`
	}
	if err := cl.do(ctx, "POST", "/api/settings/hosts/"+url.PathEscape(pos[0])+"/invite", nil, &res); err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(res)
	}
	ca := ""
	if res.CAFingerprint != "" { // a private CA: the Agent must be given its certificate, copied by hand (Q482)
		fmt.Fprintf(c.Stdout, "OmegaCD's certificate is from a private CA: first copy ca.pem from OmegaCD's folder to the Host as "+
			"%s, and check it is the one with this SHA-256 fingerprint:\n\n  %s\n\n", agentCAFile, res.CAFingerprint)
		ca = "OMEGACD_AGENT_CA_FILE=" + agentCAFile + " "
	}
	fmt.Fprintf(c.Stdout, "Host %s: run its Agent with this invite, once, before %s:\n\n"+
		"  %sOMEGACD_AGENT_CONTROL_PLANE=%s OMEGACD_AGENT_INVITE=%s omegacd agent\n\n"+
		"Then approve it, after comparing the fingerprint the Agent prints with the one omegacd host list shows:\n\n"+
		"  omegacd host approve %s SHA256:…\n", pos[0], res.ExpiresAt.Local().Format("2006-01-02 15:04"), ca, cl.server, res.Invite, pos[0])
	return nil
}

// agentCAFile is where Add Host's commands have the Host keep a private CA's certificate (Q482)
const agentCAFile = "/etc/omegacd/ca.pem"

// hostAction runs a host command that POSTs to /api/settings/hosts/NAME/action (or DELETEs, action "") and says done.
func (c *CLI) hostAction(ctx context.Context, cmd, method, action string, args []string, done func(host, fingerprint string) string) error {
	var o opts
	pos, err := parse(c.flags(cmd, &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var res map[string]string
	p := "/api/settings/hosts/" + url.PathEscape(pos[0])
	if action != "" {
		p += "/" + action
	}
	if err := cl.do(ctx, method, p, nil, &res); err != nil {
		return err
	}
	fmt.Fprintln(c.Stdout, done(pos[0], res["fingerprint"]))
	return nil
}

func (c *CLI) hostAllow(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("host allow", &o), args, 1, 1<<20)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var res struct {
		AllowIPs []string `json:"allowIPs"`
	}
	if err := cl.do(ctx, "PUT", "/api/settings/hosts/"+url.PathEscape(pos[0])+"/allow-ips",
		map[string][]string{"allowIPs": pos[1:]}, &res); err != nil {
		return err
	}
	if len(res.AllowIPs) == 0 {
		fmt.Fprintf(c.Stdout, "Host %s: its Agent may connect from anywhere\n", pos[0])
	} else {
		fmt.Fprintf(c.Stdout, "Host %s: its Agent may connect only from %s\n", pos[0], strings.Join(res.AllowIPs, ", "))
	}
	return nil
}

func (c *CLI) hostRotate(ctx context.Context, args []string) error {
	return c.hostAction(ctx, "host rotate", "POST", "rotate", args, func(h, fp string) string {
		return "Host " + h + ": its Agent's new key is " + fp
	})
}

func (c *CLI) hostUnlock(ctx context.Context, args []string) error {
	return c.hostAction(ctx, "host unlock", "POST", "unlock", args, func(h, _ string) string {
		return "Host " + h + " unlocked: its Agent can connect again"
	})
}

func (c *CLI) hostRename(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("host rename", &o), args, 2, 2)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	if err := cl.do(ctx, "POST", "/api/settings/hosts/"+url.PathEscape(pos[0])+"/rename", map[string]string{"name": pos[1]}, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "Host %s renamed %s\n", pos[0], pos[1])
	return nil
}

func (c *CLI) hostDelete(ctx context.Context, args []string) error {
	return c.hostAction(ctx, "host delete", "DELETE", "", args, func(h, _ string) string {
		return "Host " + h + " deleted: its Agent's key is revoked"
	})
}

func (c *CLI) hostApprove(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("host approve", &o), args, 2, 2)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	if err := cl.do(ctx, "POST", "/api/settings/hosts/"+url.PathEscape(pos[0])+"/approve", map[string]string{"fingerprint": pos[1]}, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "Host %s approved\n", pos[0])
	return nil
}

func hostKeysPath(host string) string { return "/api/settings/hosts/" + url.PathEscape(host) + "/keys" }

func (c *CLI) hostKeyShow(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("host key show", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	var keys []domain.HostKey
	if err := cl.do(ctx, "GET", hostKeysPath(pos[0]), nil, &keys); err != nil {
		return err
	}
	if o.output == "json" {
		return c.printJSON(keys)
	}
	if len(keys) == 0 {
		return fmt.Errorf("Host %q has no Host Key yet: its Agent makes one when it enrolls (omegacd host add %s)", pos[0], pos[0])
	}
	for _, k := range keys {
		fmt.Fprintln(c.Stdout, k.Recipient)
	}
	return nil
}

// hostsLabel names hostsOf for app get.
func hostsLabel(v domain.AppView) string {
	if v.Kind == domain.KindApps {
		return "Hosts"
	}
	return "Host"
}

// hostsOf is where an Application deploys: its Host, or for an App of Apps its children's Hosts ("-" without any).
func hostsOf(v domain.AppView, sep string) string {
	if v.Kind == domain.KindApps {
		return cmp.Or(strings.Join(v.Hosts, sep), "-")
	}
	return v.Host
}
