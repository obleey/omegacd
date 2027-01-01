package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/obleey/omegacd/internal/domain"
)

const (
	adminUser     = "admin"
	sessionCookie = "omegacd_session"
	// activeHeader marks a request the UI makes while someone uses it (Q429): only those slide a session, the UI's
	// background polling doesn't
	activeHeader = "X-Omegacd-Active"
	maxBackoff   = 5 * time.Minute
	maxLogins    = 10000 // tracked client IPs
	maxPassword  = 72    // bcrypt reads no more (Q148)
)

// InitialPasswordFile is the file in the data dir that holds the admin's generated first password until it is
// changed (Q300).
const InitialPasswordFile = "initial-admin-password"

// EnsureAdmin makes the admin account at the first start: a generated password, written to file (mode 0600) and never
// logged, to be changed at the first login (Q298, Q300). While file is there, every start says where it is (Q312).
func EnsureAdmin(ctx context.Context, store domain.Store, file string, log *slog.Logger) error {
	_, _, err := store.AdminPasswordHash(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		err = newAdminPassword(ctx, store, file)
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(file); err != nil {
		log.Debug("no initial admin password file: the admin's password was set", "path", file, "err", err)
		return nil
	}
	log.Warn("the initial admin password is in this file: log in as admin and change it", "username", adminUser, "path", file)
	return nil
}

// ResetAdminPassword writes a new generated password to file and requires it changed at the next login, ending every
// session; API tokens keep working (Q311).
func ResetAdminPassword(ctx context.Context, store domain.Store, file string) error {
	if err := newAdminPassword(ctx, store, file); err != nil {
		return err
	}
	return store.DeleteSessionsExcept(ctx, "")
}

func newAdminPassword(ctx context.Context, store domain.Store, file string) error {
	password := rand.Text()[:20]
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil { // coverage: unreachable, bcrypt refuses only a password over its 72 bytes, and this has 20
		return err
	}
	// the file first: a password in the database that nobody can read would lock the admin out
	if err := os.WriteFile(file, []byte(password+"\n"), 0o600); err != nil {
		return fmt.Errorf("write the initial admin password: %w", err)
	}
	if err := os.Chmod(file, 0o600); err != nil { // coverage: unreachable, the file was just written by this user
		return err
	}
	return store.SetAdminPassword(ctx, string(hash), true)
}

type loginState struct {
	fails  int
	until  time.Time
	logged bool // the refusals of this backoff are logged (once, Q372)
	busy   bool // a login of this client is being checked: another waits for its outcome, so a burst counts one by one
}

// loginKey is whom a login's backoff counts against: the client's address, an IPv6 one's /64 (a client gets a
// whole one, so a new address isn't a new client).
func loginKey(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil {
		if a = a.Unmap(); a.Is6() {
			return netip.PrefixFrom(a, 64).Masked().String()
		}
		return a.String()
	}
	return ip
}

// ParseTrustedProxies parses a comma-separated list of CIDRs or bare IPs.
func ParseTrustedProxies(v string) ([]netip.Prefix, error) {
	return domain.ParsePrefixes(strings.Split(v, ","))
}

func (s *server) trusted(a netip.Addr) bool {
	for _, p := range s.TrustedProxies {
		if p.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

// https reports whether the client reached this Control Plane over https (always through a proxy: it serves plain
// http): a trusted proxy saying so, or the request naming the https public URL's host (a proxy that sends no
// X-Forwarded-Proto). Any other client's X-Forwarded-Proto is its own claim, and a visit by address over plain http
// stays plain: a Secure cookie there would never come back.
func (s *server) https(r *http.Request) bool {
	if u, err := url.Parse(s.PublicURL); err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, r.Host) {
		return true
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && s.trusted(ap.Addr().Unmap()) && r.Header.Get("X-Forwarded-Proto") == "https"
}

// clientIP is RemoteAddr, or behind a trusted proxy the rightmost untrusted X-Forwarded-For entry.
func (s *server) clientIP(r *http.Request) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	remote := ap.Addr().Unmap()
	if !s.trusted(remote) {
		// a proxy not in trustedProxies: every client then looks like the proxy, for login throttling and host allow
		// alike; said once, naming the address (Q415)
		if r.Header.Get("X-Forwarded-For") != "" && s.xffWarned.CompareAndSwap(false, true) {
			s.Log.Warn("X-Forwarded-For from an address not in trustedProxies, ignored: if it is your reverse proxy, "+
				"add it to controlPlane.trustedProxies (OMEGACD_TRUSTED_PROXIES)", "from", remote.String())
		}
		return remote.String()
	}
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break // garbage from the client side of the chain; don't trust anything left of it
		}
		if !s.trusted(a) {
			return a.Unmap().String()
		}
	}
	return remote.String()
}

func sessionHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *server) auth(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// by the route the mux serves, never by the request's path: a path parameter decides nothing
		_, p := mux.Handler(r)
		if _, after, ok := strings.Cut(p, " "); ok {
			p = after
		}
		if p == "/" || p == "" { // the UI, or no route at all: by the path, as no API handler runs
			p = path.Clean(r.URL.Path)
		}
		if isPublic(p) {
			mux.ServeHTTP(w, r)
			return
		}
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			if _, err := s.Store.VerifyToken(r.Context(), tok); err != nil {
				writeStatus(w, http.StatusUnauthorized, "invalid token")
				return
			}
			mux.ServeHTTP(w, r)
			return
		}
		c, err := r.Cookie(sessionCookie)
		if err != nil || !s.touchSession(r.Context(), c.Value, r.Header.Get(activeHeader) != "") {
			writeStatus(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Requested-With") != "omegacd" {
			writeStatus(w, http.StatusForbidden, "missing X-Requested-With header")
			return
		}
		if !strings.HasPrefix(p, "/api/auth/") {
			_, mustChange, err := s.Store.AdminPasswordHash(r.Context())
			if err != nil {
				writeError(w, err)
				return
			}
			if mustChange {
				writeStatus(w, http.StatusForbidden, "password change required")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// touchSession reports whether token is a live session, and on a user's request (active) slides its expiry to
// sessionIdle from now, never past its end (the store's), writing at most once a minute, or a tenth of sessionIdle
// when that is shorter (Q429, Q430).
func (s *server) touchSession(ctx context.Context, token string, active bool) bool {
	h := sessionHash(token)
	exp, err := s.Store.GetSession(ctx, h)
	if err != nil {
		if !errors.Is(err, domain.ErrNotFound) {
			s.Log.ErrorContext(ctx, "get session", "err", err)
		}
		return false
	}
	if next := time.Now().Add(s.SessionIdle); active && next.Sub(exp) >= min(time.Minute, s.SessionIdle/10) {
		if err := s.Store.ExtendSession(ctx, h, next); err != nil {
			s.Log.ErrorContext(ctx, "extend session", "err", err)
		}
	}
	return true
}

// sessionCheck is how often a stream checks its UI session or API token is still live; tests shorten it.
var sessionCheck = 15 * time.Second

// sessionWatch cancels a stream when its UI session ends (Q429, Q430) or its API token is deleted (Q572): one opened
// while logged in, or by a token, doesn't outlive it. Checked every sessionCheck, never sliding a session.
func (s *server) sessionWatch(ctx context.Context, r *http.Request, cancel context.CancelFunc) {
	var live func() bool
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok { // as auth decides: a token first
		live = func() bool {
			_, err := s.Store.VerifyToken(ctx, tok)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				s.Log.ErrorContext(ctx, "verify token", "err", err)
			}
			return err == nil
		}
	} else if c, err := r.Cookie(sessionCookie); err == nil {
		live = func() bool { return s.touchSession(ctx, c.Value, false) }
	} else {
		return
	}
	go func() {
		t := time.NewTicker(sessionCheck)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if !live() {
					s.Log.InfoContext(ctx, "stream ended: its session or API token is no longer valid", "path", r.URL.Path)
					cancel()
					return
				}
			}
		}
	}()
}

// recordFailure bumps ip's backoff and drops entries idle longer than maxBackoff, so escalation survives
// between attempts while memory stays bounded.
func (s *server) recordFailure(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Sub(s.lastSweep) > time.Minute || len(s.logins) >= maxLogins {
		for k, v := range s.logins {
			if !v.busy && now.After(v.until.Add(maxBackoff)) {
				delete(s.logins, k)
			}
		}
		s.lastSweep = now
	}
	st, ok := s.logins[ip]
	if !ok && len(s.logins) >= maxLogins {
		return
	}
	st.fails++
	st.until = now.Add(min(time.Second<<min(st.fails, 9), maxBackoff))
	st.logged, st.busy = false, false
	s.logins[ip] = st
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var req struct{ Username, Password string }
	if err := decode(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	ip := s.clientIP(r)
	key := loginKey(ip)
	s.mu.Lock()
	st, tracked := s.logins[key]
	tracked = tracked || len(s.logins) < maxLogins
	throttled := tracked && (time.Now().Before(st.until) || st.busy)
	first := throttled && !st.logged && !st.busy
	if first {
		st.logged = true
	}
	if tracked && !throttled {
		st.busy = true
	}
	if tracked {
		s.logins[key] = st
	}
	s.mu.Unlock()
	if !tracked && s.loginsFullWarned.CompareAndSwap(false, true) {
		// a memory bound, not a lockout: past it, new clients are checked unthrottled, bcrypt's cost their only limit
		s.Log.WarnContext(r.Context(), "login throttling is tracking as many clients as it keeps: new ones go untracked until old ones expire",
			"clients", maxLogins, "client", ip)
	}
	if throttled {
		if first { // once per backoff, not per request: a flood doesn't flood the log
			s.Log.WarnContext(r.Context(), "login refused: too many failed attempts", "client", ip, "failures", st.fails,
				"until", st.until.Format(time.RFC3339))
		} else if st.busy {
			s.Log.DebugContext(r.Context(), "login refused: another of the client's is being checked", "client", ip)
		}
		writeStatus(w, http.StatusTooManyRequests, "too many login attempts, retry later")
		return
	}
	defer func() { // a failure has recorded its backoff by now; any way out frees the client for its next login
		s.mu.Lock()
		if st, ok := s.logins[key]; ok {
			st.busy = false
			s.logins[key] = st
		}
		s.mu.Unlock()
	}()
	hash, mustChange, err := s.Store.AdminPasswordHash(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	userOK := subtle.ConstantTimeCompare([]byte(req.Username), []byte(adminUser)) == 1
	passOK := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) == nil
	if !userOK || !passOK {
		// the client as clientIP resolves it behind trusted proxies, and the name tried; never the password (Q62, Q372)
		s.Log.WarnContext(r.Context(), "login failed", "client", ip, "username", req.Username[:min(len(req.Username), 64)])
		s.recordFailure(key)
		writeStatus(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	now := time.Now()
	if err := s.Store.CreateSession(r.Context(), sessionHash(token), now.Add(s.SessionIdle), now.Add(s.SessionMax)); err != nil {
		writeError(w, err)
		return
	}
	s.mu.Lock()
	delete(s.logins, key)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.https(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"mustChangePassword": mustChange})
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := s.Store.DeleteSession(r.Context(), sessionHash(c.Value)); err != nil {
			writeError(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) me(w http.ResponseWriter, r *http.Request) {
	_, mustChange, err := s.Store.AdminPasswordHash(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"username": adminUser, "mustChangePassword": mustChange})
}

func (s *server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct{ CurrentPassword, NewPassword string }
	if err := decode(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if len(req.NewPassword) < 8 || req.NewPassword == req.CurrentPassword {
		writeError(w, fmt.Errorf("%w: new password must be at least 8 characters and differ from the current one", domain.ErrInvalid))
		return
	}
	if len(req.NewPassword) > maxPassword { // Q148
		writeError(w, fmt.Errorf("%w: new password must be at most %d bytes", domain.ErrInvalid, maxPassword))
		return
	}
	hash, _, err := s.Store.AdminPasswordHash(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.CurrentPassword)) != nil {
		writeStatus(w, http.StatusBadRequest, "current password is wrong")
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil { // coverage: unreachable, bcrypt refuses only a password over its 72 bytes, checked above
		writeError(w, err)
		return
	}
	if err := s.Store.SetAdminPassword(r.Context(), string(newHash), false); err != nil {
		writeError(w, err)
		return
	}
	if s.InitialPasswordFile != "" { // the first password is no use any more (Q300); the change counts anyway (Q313)
		if err := os.Remove(s.InitialPasswordFile); err == nil {
			s.Log.InfoContext(r.Context(), "admin password changed: the initial password file is deleted", "path", s.InitialPasswordFile)
		} else if !errors.Is(err, fs.ErrNotExist) {
			s.Log.ErrorContext(r.Context(), "admin password changed, but the initial password file is left: delete it", "path", s.InitialPasswordFile, "err", err)
		}
	}
	keep := ""
	if c, err := r.Cookie(sessionCookie); err == nil {
		keep = sessionHash(c.Value)
	}
	if err := s.Store.DeleteSessionsExcept(r.Context(), keep); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
