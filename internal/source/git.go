// Package source is the Source Server (Q5, Q12): it reads Repositories with go-git, keeping one bare clone per
// Repository, and renders Desired States from them.
package source

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	neturl "net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/logging"
)

type Git struct {
	// FetchCooldown: Resolve skips fetching a Repository fetched successfully less than this long ago.
	FetchCooldown time.Duration
	// KnownHostsFile verifies SSH host keys (OpenSSH known_hosts format). SSH is refused without it.
	KnownHostsFile string
	Log            *slog.Logger // New sets one that logs nothing

	cacheDir string
	creds    func(ctx context.Context) ([]domain.RepoCredential, error)
	mu       sync.Mutex
	repos    map[string]*repo
}

type repo struct {
	mu        sync.Mutex
	dir       string
	r         *git.Repository
	lastFetch time.Time
}

// damaged is err from reading the repo cache, naming its folder (Q139): one the Source Server repairs by cloning the
// Repository again (Q348), and if it persists, returns.
func (e *repo) damaged(err error) error {
	return damagedErr{fmt.Errorf("%w (if this persists, the repo cache %s may be damaged: delete it, the next fetch clones the Repository again)", err, e.dir)}
}

// damagedErr is a read of the repo cache that failed (Q348).
type damagedErr struct{ error }

func (d damagedErr) Unwrap() error { return d.error }

// repairing runs read on the repo cache for url and, when it fails because the cache is damaged, clones the
// Repository again and runs it once more (Q348). The caller holds e's lock.
func (g *Git) repairing(ctx context.Context, e *repo, url string, read func() error) error {
	err := read()
	// a read cut short (cancelled, timed out: go-git says so in errors of its own) says nothing about the cache
	if !errors.As(err, new(damagedErr)) || ctx.Err() != nil {
		return err
	}
	g.Log.WarnContext(ctx, "the repo cache is damaged: cloning the Repository again", "dir", e.dir, "repo", redact(url), "err", err)
	if rerr := g.reclone(ctx, e, url); rerr != nil {
		g.Log.WarnContext(ctx, "the repo cache couldn't be cloned again", "dir", e.dir, "repo", redact(url), "err", rerr)
		return err
	}
	return read()
}

// reclone deletes e's folder and clones url into it again. The caller holds e's lock.
func (g *Git) reclone(ctx context.Context, e *repo, url string) error {
	if err := os.RemoveAll(e.dir); err != nil {
		return err
	}
	r, err := initCache(e.dir, url)
	if err != nil { // coverage: unreachable, its folder just removed: its parent is writable
		return err
	}
	e.r, e.lastFetch = r, time.Time{}
	return g.fetch(ctx, e, url)
}

// initCache makes an empty bare repository in dir whose origin is url.
func initCache(dir, url string) (*git.Repository, error) {
	r, err := git.PlainInit(dir, true)
	if err == nil {
		_, err = r.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{url}})
	}
	return r, err
}

func New(cacheDir string, creds func(ctx context.Context) ([]domain.RepoCredential, error)) *Git {
	return &Git{FetchCooldown: 5 * time.Second, Log: logging.Discard, cacheDir: cacheDir, creds: creds, repos: map[string]*repo{}}
}

// open returns the locked cache entry for url, creating the bare clone if needed. Call unlock when done.
func (g *Git) open(url string) (*repo, func(), error) {
	sum := sha256.Sum256([]byte(NormalizeURL(url)))
	key := hex.EncodeToString(sum[:])
	g.mu.Lock()
	e, ok := g.repos[key]
	if !ok {
		e = &repo{dir: filepath.Join(g.cacheDir, key)}
		g.repos[key] = e
	}
	g.mu.Unlock()
	e.mu.Lock()
	if e.r == nil {
		r, err := git.PlainOpen(e.dir)
		if err != nil && !errors.Is(err, git.ErrRepositoryNotExists) { // damaged (Q348): started over, fetched again
			g.Log.Warn("the repo cache can't be opened: cloning the Repository again", "dir", e.dir, "repo", redact(url), "err", err)
			if err = os.RemoveAll(e.dir); err == nil {
				err = git.ErrRepositoryNotExists
			}
		}
		if errors.Is(err, git.ErrRepositoryNotExists) {
			r, err = initCache(e.dir, url)
		}
		if err != nil {
			e.mu.Unlock()
			return nil, nil, fmt.Errorf("open repo cache %s for %s: %w", e.dir, redact(url), err)
		}
		e.r = r
	}
	return e, e.mu.Unlock, nil
}

func (g *Git) fetch(ctx context.Context, e *repo, url string) error {
	auth, err := g.auth(ctx, url)
	if err != nil {
		return err
	}
	err = e.r.FetchContext(ctx, &git.FetchOptions{
		RemoteURL: url,
		RefSpecs:  []config.RefSpec{"+refs/heads/*:refs/remotes/origin/*", "+refs/tags/*:refs/tags/*"},
		Tags:      git.NoTags,
		Force:     true,
		Prune:     true,
		Auth:      auth,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return hide(url, fmt.Errorf("fetch %s: %w", url, err))
	}
	g.Log.DebugContext(ctx, "fetched", "repo", redact(url), "changed", err == nil, "auth", auth != nil)
	e.lastFetch = time.Now()
	return nil
}

// MatchCredential returns the RepoCredential with the longest URLPrefix that url starts with, or nil.
func MatchCredential(creds []domain.RepoCredential, url string) *domain.RepoCredential {
	var best *domain.RepoCredential
	for i, c := range creds {
		if strings.HasPrefix(url, c.URLPrefix) && (best == nil || len(c.URLPrefix) > len(best.URLPrefix)) {
			best = &creds[i]
		}
	}
	return best
}

func (g *Git) credential(ctx context.Context, url string) (*domain.RepoCredential, error) {
	if g.creds == nil {
		return nil, nil
	}
	creds, err := g.creds(ctx)
	if err != nil {
		return nil, fmt.Errorf("load repo credentials: %w", err)
	}
	return MatchCredential(creds, url), nil
}

func (g *Git) auth(ctx context.Context, url string) (transport.AuthMethod, error) {
	best, err := g.credential(ctx, url)
	if err != nil || best == nil {
		return nil, err
	}
	return g.authFor(best, url)
}

// authFor is nil when best holds no secret usable for url's scheme.
func (g *Git) authFor(best *domain.RepoCredential, url string) (transport.AuthMethod, error) {
	user := cmp.Or(best.Username, "git")
	switch {
	case strings.HasPrefix(url, "http://"), strings.HasPrefix(url, "https://"):
		if best.Password == "" {
			return nil, nil
		}
		return &githttp.BasicAuth{Username: user, Password: best.Password}, nil
	case best.SSHPrivateKey != "":
		keys, err := gitssh.NewPublicKeys(user, []byte(best.SSHPrivateKey), "")
		if err != nil {
			return nil, fmt.Errorf("ssh key for %s: %w", best.URLPrefix, err)
		}
		if g.KnownHostsFile == "" {
			return nil, fmt.Errorf("ssh to %s: no known_hosts file configured (OMEGACD_SSH_KNOWN_HOSTS)", redact(url))
		}
		// go-git's own error for a missing file names SSH_KNOWN_HOSTS, a variable OmegaCD doesn't read (Q368)
		if _, err := os.ReadFile(g.KnownHostsFile); errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("ssh to %s: no known_hosts file at %s (OMEGACD_SSH_KNOWN_HOSTS): add the Git host's key, see README → Git access",
				redact(url), g.KnownHostsFile)
		} else if err != nil {
			return nil, fmt.Errorf("ssh to %s: can't read the known_hosts file (OMEGACD_SSH_KNOWN_HOSTS): %w", redact(url), err)
		}
		if keys.HostKeyCallback, err = gitssh.NewKnownHostsCallback(g.KnownHostsFile); err != nil {
			return nil, fmt.Errorf("ssh to %s: known_hosts file %s: %w", redact(url), g.KnownHostsFile, err)
		}
		return keys, nil
	}
	return nil, nil
}

// CheckAccess lists the remote's refs (no clone, no cache) to tell whether, and how, repoURL can be read.
func (g *Git) CheckAccess(ctx context.Context, repoURL string) (domain.RepoAccess, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cred, err := g.credential(ctx, repoURL)
	if err != nil {
		return domain.RepoAccess{}, err
	}
	clean := func(err error) string {
		var ue *neturl.Error
		if errors.As(err, &ue) { // drop the `Get "<url>":` wrapper
			err = ue.Err
		}
		msg := err.Error()
		if u, perr := neturl.Parse(repoURL); perr == nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				msg = strings.ReplaceAll(msg, pw, "***")
			}
		}
		if cred != nil && cred.Password != "" {
			msg = strings.ReplaceAll(msg, cred.Password, "***")
		}
		return msg
	}
	ep, err := transport.NewEndpoint(repoURL)
	if err != nil {
		return domain.RepoAccess{Access: "error", Message: clean(err)}, nil
	}
	if ep.Protocol != "ssh" { // ssh always needs a key, so an anonymous attempt is pointless
		branch, err := listHead(ctx, repoURL, nil)
		switch {
		case err == nil:
			return domain.RepoAccess{Access: "public", DefaultBranch: branch}, nil
		case ep.Protocol == "file" || !isAuthErr(err):
			return domain.RepoAccess{Access: "error", Message: clean(err)}, nil
		}
		if cred == nil {
			return domain.RepoAccess{Access: "denied", Message: deniedReason(err) + "; no repository credential matches this URL"}, nil
		}
	} else if cred == nil {
		return domain.RepoAccess{Access: "denied", Message: "SSH needs a repository credential with a private key; none matches this URL"}, nil
	}
	auth, err := g.authFor(cred, repoURL)
	if err != nil {
		return domain.RepoAccess{Access: "error", Message: clean(err)}, nil
	}
	if auth == nil {
		return domain.RepoAccess{Access: "denied", Message: fmt.Sprintf("credential %s has no password/token or SSH key for this URL", cred.URLPrefix)}, nil
	}
	branch, err := listHead(ctx, repoURL, auth)
	switch {
	case err == nil:
		return domain.RepoAccess{Access: "credential", CredentialPrefix: cred.URLPrefix, DefaultBranch: branch}, nil
	case isAuthErr(err):
		return domain.RepoAccess{Access: "denied", Message: fmt.Sprintf("%s with credential %s — check the token and its permissions", deniedReason(err), cred.URLPrefix)}, nil
	}
	return domain.RepoAccess{Access: "error", Message: clean(err)}, nil
}

// listHead lists the remote's refs and returns the branch HEAD points to ("" if unknown or the repository is empty).
func listHead(ctx context.Context, url string, auth transport.AuthMethod) (string, error) {
	rem := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{url}})
	refs, err := rem.ListContext(ctx, &git.ListOptions{Auth: auth})
	if errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, r := range refs {
		if r.Name() == plumbing.HEAD && r.Type() == plumbing.SymbolicReference {
			return r.Target().Short(), nil
		}
	}
	return "", nil
}

func isAuthErr(err error) bool {
	return errors.Is(err, transport.ErrAuthenticationRequired) || errors.Is(err, transport.ErrAuthorizationFailed) || errors.Is(err, transport.ErrRepositoryNotFound)
}

func deniedReason(err error) string {
	switch {
	case errors.Is(err, transport.ErrRepositoryNotFound), strings.Contains(strings.ToLower(err.Error()), "not found"):
		// GitHub answers "not found" for private repositories it will not show you
		return "Repository not found or private"
	case errors.Is(err, transport.ErrAuthorizationFailed):
		return "Authorization failed"
	}
	return "Authentication required"
}

func (g *Git) Invalidate(repoURL string) {
	sum := sha256.Sum256([]byte(NormalizeURL(repoURL)))
	g.mu.Lock()
	e, ok := g.repos[hex.EncodeToString(sum[:])]
	g.mu.Unlock()
	if ok {
		e.mu.Lock()
		e.lastFetch = time.Time{}
		e.mu.Unlock()
	}
}

func (g *Git) Resolve(ctx context.Context, repoURL, rev string) (string, error) {
	e, unlock, err := g.open(repoURL)
	if err != nil {
		return "", err
	}
	defer unlock()
	if since := time.Since(e.lastFetch); since >= g.FetchCooldown {
		if err := g.fetch(ctx, e, repoURL); err != nil {
			return "", err
		}
	} else {
		g.Log.DebugContext(ctx, "not fetched: fetched recently", "repo", redact(repoURL), "ago", since.Round(time.Millisecond))
	}
	// Branches first (origin/<rev>), then ResolveRevision covers tags (peeled) and full/short SHAs.
	for _, candidate := range []string{"origin/" + rev, rev} {
		if h, err := e.r.ResolveRevision(plumbing.Revision(candidate)); err == nil {
			g.Log.DebugContext(ctx, "resolved", "repo", redact(repoURL), "rev", rev, "as", candidate, "sha", h.String())
			return h.String(), nil
		}
	}
	return "", fmt.Errorf("revision %q in %s: %w", rev, redact(repoURL), domain.ErrNotFound)
}

// commit returns the commit, fetching once if it is not in the cache yet.
func (g *Git) commit(ctx context.Context, e *repo, url, sha string) (*object.Commit, error) {
	if sha == "" {
		return nil, fmt.Errorf("empty commit sha: %w", domain.ErrInvalid)
	}
	c, err := e.r.CommitObject(plumbing.NewHash(sha))
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		if err := g.fetch(ctx, e, url); err != nil {
			return nil, err
		}
		c, err = e.r.CommitObject(plumbing.NewHash(sha))
	}
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		return nil, fmt.Errorf("commit %s: %w", sha, domain.ErrNotFound)
	}
	if err != nil {
		return nil, e.damaged(fmt.Errorf("commit %s: %w", sha, err))
	}
	return c, nil
}

func cleanPath(p string) string {
	return path.Clean("/" + p)[1:]
}

// subtree returns the tree at p, or nil if it does not exist.
func subtree(c *object.Commit, p string) (*object.Tree, error) {
	t, err := c.Tree()
	if err != nil || p == "" {
		return t, err
	}
	t, err = t.Tree(p)
	if errors.Is(err, object.ErrDirectoryNotFound) || errors.Is(err, object.ErrEntryNotFound) {
		return nil, nil
	}
	return t, err
}

// tree is every file under p at sha, nil if p does not exist there; a damaged repo cache is cloned again (Q348).
func (g *Git) tree(ctx context.Context, repoURL, sha, p string) ([]treeFile, error) {
	e, unlock, err := g.open(repoURL)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var files []treeFile
	err = g.repairing(ctx, e, repoURL, func() (err error) { files, err = g.readTree(ctx, e, repoURL, sha, p); return err })
	return files, err
}

// readTree is tree from the open repo cache e.
func (g *Git) readTree(ctx context.Context, e *repo, repoURL, sha, p string) ([]treeFile, error) {
	c, err := g.commit(ctx, e, repoURL, sha)
	if err != nil {
		return nil, err
	}
	t, err := subtree(c, cleanPath(p))
	if err != nil {
		return nil, hide(repoURL, e.damaged(fmt.Errorf("read %s@%s:%s: %w", repoURL, sha, p, err)))
	}
	if t == nil {
		return nil, nil
	}
	var files []treeFile
	err = t.Files().ForEach(func(f *object.File) error {
		content, err := f.Contents()
		if err != nil { // coverage: unreachable, the iterator just read the blob (a missing one fails there)
			return err
		}
		mode := fs.FileMode(0o644)
		switch f.Mode {
		case filemode.Executable:
			mode = 0o755
		case filemode.Symlink:
			mode = fs.ModeSymlink | 0o777
		}
		files = append(files, treeFile{f.Name, mode, []byte(content)})
		return nil
	})
	if err != nil {
		return nil, hide(repoURL, e.damaged(fmt.Errorf("read %s@%s:%s: %w", repoURL, sha, p, err)))
	}
	return files, nil
}

type treeFile struct {
	path    string
	mode    fs.FileMode
	content []byte
}

// Diff is the unified diff of p between two commits; a damaged repo cache is cloned again (Q348).
func (g *Git) Diff(ctx context.Context, repoURL, fromSHA, toSHA, p string) (string, error) {
	e, unlock, err := g.open(repoURL)
	if err != nil {
		return "", err
	}
	defer unlock()
	var out string
	err = g.repairing(ctx, e, repoURL, func() (err error) { out, err = g.diff(ctx, e, repoURL, fromSHA, toSHA, p); return err })
	return out, err
}

// diff is Diff from the open repo cache e.
func (g *Git) diff(ctx context.Context, e *repo, repoURL, fromSHA, toSHA, p string) (string, error) {
	fail := func(err error) (string, error) {
		return "", hide(repoURL, e.damaged(fmt.Errorf("diff %s %s..%s: %w", repoURL, fromSHA, toSHA, err)))
	}
	var from *object.Tree
	if fromSHA != "" {
		c, err := g.commit(ctx, e, repoURL, fromSHA)
		if err != nil {
			return "", err
		}
		if from, err = c.Tree(); err != nil {
			return fail(err)
		}
	}
	c, err := g.commit(ctx, e, repoURL, toSHA)
	if err != nil {
		return "", err
	}
	to, err := c.Tree()
	if err != nil {
		return fail(err)
	}
	changes, err := object.DiffTreeWithOptions(ctx, from, to, nil)
	if err != nil {
		return fail(err)
	}
	prefix := cleanPath(p)
	under := func(name string) bool {
		return name != "" && (prefix == "" || name == prefix || strings.HasPrefix(name, prefix+"/"))
	}
	changes = slices.DeleteFunc(changes, func(ch *object.Change) bool {
		return !under(ch.From.Name) && !under(ch.To.Name)
	})
	patch, err := changes.PatchContext(ctx)
	if err != nil {
		return fail(err)
	}
	return patch.String(), nil
}

// NormalizeURL reduces a clone URL to "host/org/repo" so different spellings of one Repository compare equal.
func NormalizeURL(u string) string {
	u = strings.TrimSpace(u)
	scheme := false
	if i := strings.Index(u, "://"); i >= 0 {
		u, scheme = u[i+3:], true
	}
	slash := strings.Index(u+"/", "/")
	if i := strings.LastIndex(u[:slash], "@"); i >= 0 {
		u = u[i+1:]
		slash -= i + 1
	}
	if !scheme {
		if i := strings.Index(u[:slash], ":"); i >= 0 {
			u = u[:i] + "/" + strings.TrimPrefix(u[i+1:], "/")
			slash = i
		}
	}
	u = strings.ToLower(u[:slash]) + u[slash:]
	u = strings.TrimSuffix(u, "/")
	u = strings.TrimSuffix(u, ".git")
	return strings.TrimSuffix(u, "/")
}

// userinfo is the user and password of an http(s) URL, which may hold a token (https://token@host/…); nil for others
// (ssh://git@host names no secret).
func userinfo(raw string) *neturl.Userinfo {
	if u, err := neturl.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		return u.User
	}
	return nil
}

// Redact is a Repository URL without its user and password, for logs and errors.
func Redact(raw string) string { return redact(raw) }

// redact is raw without its user and password, for logs and errors.
func redact(raw string) string {
	if userinfo(raw) == nil {
		return raw
	}
	u, _ := neturl.Parse(raw)
	u.User = nil
	return strings.Replace(u.String(), "://", "://***@", 1)
}

// hide takes the user and password of url out of err's message, as written in the URL or masked by net/http
// (user:***@): errors reach Sync messages, logs and the UI.
func hide(url string, err error) error {
	ui := userinfo(url)
	if err == nil || ui == nil {
		return err
	}
	msg := strings.ReplaceAll(err.Error(), ui.String()+"@", "***@")
	msg = strings.ReplaceAll(msg, ui.Username()+":***@", "***@")
	if pw, ok := ui.Password(); ok && pw != "" {
		msg = strings.ReplaceAll(msg, pw, "***")
	}
	return hidden{msg, err}
}

type hidden struct {
	msg string
	err error
}

func (e hidden) Error() string { return e.msg }
func (e hidden) Unwrap() error { return e.err }
