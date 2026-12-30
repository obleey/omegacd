package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/obleey/omegacd/internal/importer"
	"github.com/obleey/omegacd/internal/secrets"
)

// listFlag collects a repeatable flag.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// importStacks writes the Compose stacks running on a Host into this Git checkout as Applications: the Host's Agent
// reads them and returns the files, every secret encrypted there (M6-05, Q230); this writes them.
func (c *CLI) importStacks(ctx context.Context, args []string) error {
	var o opts
	fs := c.flags("import", &o)
	hostName := fs.String("host", "", "the Host in OmegaCD whose Agent runs these stacks (required)")
	var recipients listFlag
	fs.Var(&recipients, "recipient", "age public key to encrypt secrets for, instead of the Host Key and the people's keys covering the Host (looked up on your OmegaCD); repeatable")
	hostOnly := fs.Bool("host-only", false, "encrypt for the Host alone when no person's key covers it: nobody can edit the files again")
	accept := acceptFlag(fs)
	appsDir := fs.String("apps-dir", "apps", "folder for the stacks, relative to the repository root")
	defs := fs.String("definitions", "platform/apps.yaml", "App of Apps file to add the definitions to, relative to the repository root")
	repoURL := fs.String("repo-url", "", "repository URL for the definitions (default: the one the definitions file uses, else the origin remote)")
	force := fs.Bool("force", false, "overwrite an existing apps/<name>")
	dryRun := fs.Bool("dry-run", false, "only report what would be imported")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long to wait for the Agent's answer")
	only, err := parse(fs, args, 0, 1<<20)
	if err != nil {
		return err
	}
	if *hostName == "" { // every Application names its Host (Q104)
		return errors.New("import needs --host NAME: the Host in OmegaCD whose Agent runs the stacks, on its Hosts page")
	}
	if *hostOnly && len(recipients) > 0 { // --host-only is the Host Key alone, looked up; a key given is a person's
		return errors.New("--host-only and --recipient: pass one; --host-only encrypts for the Host Key alone")
	}

	root, err := checkoutRoot(ctx, "import")
	if err != nil {
		return err
	}
	if *repoURL, err = c.importRepoURL(ctx, *repoURL, filepath.Join(root, filepath.FromSlash(*defs))); err != nil {
		return err
	}
	revision, _ := git(ctx, "branch", "--show-current") // a detached HEAD prints nothing, and that is all that goes wrong here
	if revision == "" {
		revision = "main"
		fmt.Fprintln(c.Stderr, "no current branch (a detached HEAD?): the Applications follow main; check targetRevision")
	}
	defined, err := importer.ExistingNames(filepath.Join(root, filepath.FromSlash(*defs)))
	if err != nil { // coverage: unreachable, importRepoURL just read the same file; only one changed in between
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	req := importer.Request{AppsDir: *appsDir, RepoURL: *repoURL, Revision: revision, HostName: *hostName, Only: only,
		Defined: defined, Recipients: recipients}
	if len(recipients) == 0 {
		if req.Recipients, req.Refuse, err = c.hostRecipients(ctx, cl, root, *hostName, *hostOnly, accept.keys()); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	var results []importer.Result
	if err := cl.do(ctx, "POST", "/api/settings/hosts/"+url.PathEscape(*hostName)+"/import", req, &results); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("the Agent on %s didn't answer within %s (--timeout)", *hostName, *timeout)
		}
		return err
	}
	return importer.Write(importer.Options{Repo: root, AppsDir: *appsDir, Definitions: *defs, Force: *force, DryRun: *dryRun,
		Out: c.Stdout, Host: *hostName, Recipients: req.Recipients, HostOnly: *hostOnly, Request: req}, results)
}

// importRepoURL is the repoURL the new definitions get (Q385): the one given, else the one the definitions file's
// entries all use (the URL OmegaCD has a credential for, which the checkout's origin may not be: HTTPS beside an SSH
// deploy key), else the origin remote. Where the origin differs from the file's, it says which it took.
func (c *CLI) importRepoURL(ctx context.Context, given, defs string) (string, error) {
	if given != "" {
		return given, nil
	}
	used, err := importer.RepoURLs(defs)
	if err != nil {
		return "", err
	}
	if len(used) != 1 {
		if len(used) > 1 {
			fmt.Fprintf(c.Stderr, "%s's definitions use several repoURLs (%s): took the origin remote; --repo-url sets another\n",
				filepath.Base(defs), strings.Join(used, ", "))
		}
		return repoURLOf(ctx, "")
	}
	if origin, err := git(ctx, "remote", "get-url", "origin"); err == nil && origin != used[0] { // the same repository over HTTPS is still another URL to OmegaCD
		fmt.Fprintf(c.Stderr, "the origin remote is %s, but %s's definitions use %s: took %s, as OmegaCD reads it; --repo-url sets another\n",
			origin, filepath.Base(defs), used[0], used[0])
	}
	return used[0], nil
}

// hostRecipients are the Host Key and the people's keys covering the Host (Q194), on the OmegaCD the CLI is logged in
// to, once a person accepted those new to root's .sops.yaml (Q555): the Agent encrypts for them and its answer comes
// back through the Control Plane, dry run or not. refuse says why they may not be used, a Host-only set without
// --host-only (Q201), which only a stack with secrets is refused for (Q320).
func (c *CLI) hostRecipients(ctx context.Context, cl *client, root, host string, hostOnly bool, accepted []string) (recipients []string, refuse string, err error) {
	k, err := c.keyring(ctx, cl)
	if err != nil {
		return nil, "", fmt.Errorf("look up the keys of %s: %w (or pass --recipient)", host, err)
	}
	if recipients, err = k.recipients(host, true); err != nil {
		return nil, "", err
	}
	old, err := secrets.SOPS{}.Rules(root)
	if err != nil {
		return nil, "", err
	}
	if err := c.approve(cl, k, old, []secrets.Rule{{Host: host, Recipients: recipients}}, accepted); err != nil {
		return nil, "", err
	}
	for _, r := range old { // --host-only keeps the Agent's data key: only for a key the repository gives the Host alone
		if r.Host == host && hostOnly && len(recipients) == 1 && slices.ContainsFunc(r.Recipients, func(k string) bool { return k != recipients[0] }) {
			return nil, "", fmt.Errorf("--host-only: .sops.yaml lists more keys for Host %s than the one your OmegaCD gives, %s: "+
				"import without --host-only, or check the keys on your OmegaCD", host, recipients[0])
		}
	}
	if _, err := k.recipients(host, hostOnly); err != nil {
		refuse = err.Error() + " (or pass --recipient)"
	}
	return recipients, refuse, nil
}

func git(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	return strings.TrimSpace(string(out)), err
}
