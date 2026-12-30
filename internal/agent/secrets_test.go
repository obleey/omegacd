package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"filippo.io/age"

	"github.com/obleey/omegacd/internal/secrets"
)

const (
	plainDB  = "plaintext-database-password-value"
	plainTLS = "plaintext-tls-private-key-value"
)

// appWithSecrets makes an app folder holding Encrypted Secrets for key, as written from the cache.
func appWithSecrets(t *testing.T, key *age.X25519Identity) string {
	dir := filepath.Join(t.TempDir(), "work", "web")
	os.MkdirAll(filepath.Join(dir, "tls"), 0o755)
	for name, plain := range map[string]string{
		".sops.env":           "DB_PASSWORD=" + plainDB + "\nexport DB_USER=app\n# a comment\n",
		"tls/server.sops.pem": plainTLS + "\n",
	} {
		enc, err := secrets.Encrypt([]byte(plain), filepath.Base(name), []string{key.Recipient().String()})
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, name), enc, 0o644)
	}
	return dir
}

func TestDecryptOnlyIntoTheAppFolder(t *testing.T) {
	state := t.TempDir()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp) // a temp file anywhere would land here
	key, err := HostKey(state)
	if err != nil {
		t.Fatal(err)
	}
	dir := appWithSecrets(t, key)
	ds, err := NewSecrets(-1, SOPS{HostKey: key}).Decrypt(dir)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(ds, func(a, b Decrypted) int { return strings.Compare(a.Path, b.Path) })
	if len(ds) != 2 || ds[0].Path != ".env" || ds[1].Path != "tls/server.pem" {
		t.Fatalf("decrypted %+v", ds)
	}
	for _, d := range ds {
		fi, err := os.Stat(filepath.Join(dir, d.Path))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want 0600", d.Path, fi.Mode(), err)
		}
	}
	// plaintext is in the app folder and nowhere else: not the state dir, not a temp dir
	for _, root := range []string{filepath.Dir(dir), state, tmp} {
		filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			b, _ := os.ReadFile(p)
			has := strings.Contains(string(b), plainDB) || strings.Contains(string(b), plainTLS)
			if want := strings.HasPrefix(p, dir+"/") && !strings.Contains(p, ".sops."); has && !want {
				t.Errorf("plaintext in %s", p)
			}
			return nil
		})
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "tls/server.pem")); string(b) != plainTLS+"\n" {
		t.Fatalf("server.pem = %q", b)
	}
}

func TestDecryptWithAGroup(t *testing.T) {
	key, _ := HostKey(t.TempDir())
	dir := appWithSecrets(t, key)
	gid := os.Getgid() // a group the test's user is in, as the Agent's user must be
	if _, err := NewSecrets(gid, SOPS{HostKey: key}).Decrypt(dir); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(dir, ".env"))
	if fi.Mode().Perm() != 0o640 || int(fi.Sys().(*syscall.Stat_t).Gid) != gid {
		t.Fatalf(".env: %v gid %d, want 0640 and gid %d", fi.Mode(), fi.Sys().(*syscall.Stat_t).Gid, gid)
	}
}

func TestDecryptWithTheWrongKey(t *testing.T) {
	key, _ := HostKey(t.TempDir())
	other, _ := HostKey(t.TempDir())
	dir := appWithSecrets(t, key)
	_, err := NewSecrets(-1, SOPS{HostKey: other}).Decrypt(dir)
	if err == nil {
		t.Fatal("decrypted with another Host's key")
	}
	// Q215, Q216: which file, the key it's for shortened, this Host's in full, the fix; no secret
	encFor := key.Recipient().String()
	for _, want := range []string{"can't be decrypted on this Host: it's encrypted for " + encFor[:8] + "…" + encFor[len(encFor)-4:],
		"not for this Host's key " + other.Recipient().String(), "Add that key to the file's rule in .sops.yaml and run sops updatekeys on it"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "AGE-SECRET-KEY") || strings.Contains(err.Error(), encFor) {
		t.Errorf("a private key, or the file's key in full: %v", err)
	}
}

// Q215, Q219: another source's reason reaches the Sync's message the same way, through the same error.
type refusing struct{}

func (refusing) Decrypt(string) ([]Decrypted, error) {
	return nil, errors.New("vault: no access to entry db/password")
}

func TestASecondSourcesReason(t *testing.T) {
	key, _ := HostKey(t.TempDir())
	dir := appWithSecrets(t, key)
	if _, err := NewSecrets(-1, SOPS{HostKey: key}, refusing{}).Decrypt(dir); err == nil || err.Error() != "vault: no access to entry db/password" {
		t.Fatalf("%v", err)
	}
}

// rot13 is a second secret source: "*.rot13" files, to show sources plug in without changing callers.
type rot13 struct{}

func (rot13) Decrypt(dir string) ([]Decrypted, error) {
	var out []Decrypted
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(p, ".rot13") {
			return err
		}
		b, _ := os.ReadFile(p)
		for i, c := range b {
			switch {
			case c >= 'a' && c <= 'z':
				b[i] = 'a' + (c-'a'+13)%26
			case c >= 'A' && c <= 'Z':
				b[i] = 'A' + (c-'A'+13)%26
			}
		}
		out = append(out, Decrypted{Path: strings.TrimSuffix(filepath.Base(p), ".rot13")})
		return os.WriteFile(strings.TrimSuffix(p, ".rot13"), b, 0o644)
	})
	return out, err
}

func TestSecondSecretSource(t *testing.T) {
	key, _ := HostKey(t.TempDir())
	dir := appWithSecrets(t, key)
	os.WriteFile(filepath.Join(dir, "token.rot13"), []byte("uryyb"), 0o644)
	ds, err := NewSecrets(-1, SOPS{HostKey: key}, rot13{}).Decrypt(dir)
	if err != nil || len(ds) != 3 {
		t.Fatalf("%+v, %v", ds, err)
	}
	fi, _ := os.Stat(filepath.Join(dir, "token"))
	if b, _ := os.ReadFile(filepath.Join(dir, "token")); string(b) != "hello" || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token = %q %v: the second source's file gets the same mode", b, fi.Mode())
	}
}

func TestHostKey(t *testing.T) {
	state := t.TempDir()
	k1, err := HostKey(state)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := HostKey(state)
	if err != nil || k2.String() != k1.String() {
		t.Fatal("the Host Key changed on the second start")
	}
	if fi, _ := os.Stat(filepath.Join(state, "host.key")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("host.key mode %v", fi.Mode())
	}
	// C7: a Host Key others can read is refused; so is a state dir others can write, where a key could be swapped
	os.Chmod(filepath.Join(state, "host.key"), 0o644)
	if _, err := HostKey(state); err == nil || !strings.Contains(err.Error(), "only its owner may read a key") {
		t.Errorf("host.key 0644: %v", err)
	}
	os.Chmod(state, 0o700)
	if err := CheckStateDir(state); err != nil {
		t.Errorf("owner-only: %v", err)
	}
	os.Chmod(state, 0o775)
	if err := CheckStateDir(state); err != nil {
		t.Errorf("its group writing it, as umask 002 makes a folder (Debian, Ubuntu): %v", err)
	}
	for _, m := range []os.FileMode{0o777, 0o757} {
		os.Chmod(state, m)
		if err := CheckStateDir(state); err == nil || !strings.Contains(err.Error(), "chmod 700 "+state) {
			t.Errorf("mode %o: %v", m, err)
		}
	}
	os.Chmod(state, 0o700)
	if err := CheckStateDir(filepath.Join(state, "missing")); err == nil {
		t.Error("a state dir that isn't there")
	}
}

// linked stands for a source whose file is swapped, once written, for a link to target outside the folder.
type linked struct{ target string }

func (l linked) Decrypt(dir string) ([]Decrypted, error) {
	return []Decrypted{{Path: "x.env"}}, os.Symlink(l.target, filepath.Join(dir, "x.env"))
}

// The mode and group are set through the folder's root: a link out of it is refused, what it points to unchanged
// (Q572); a folder gone since is an error.
func TestDecryptSetsModesInTheFolderOnly(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "host.key")
	os.WriteFile(outside, []byte("k"), 0o600)
	for _, group := range []int{-1, os.Getgid()} {
		_, err := NewSecrets(group, linked{outside}).Decrypt(t.TempDir())
		if fi, _ := os.Stat(outside); err == nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("group %d: %v, the file outside %04o", group, err, fi.Mode().Perm())
		}
	}
	if _, err := NewSecrets(-1, failSource{wrote: "x.env"}).Decrypt(filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Fatal("a folder that isn't there")
	}
	if ds, err := NewSecrets(-1).Decrypt(filepath.Join(t.TempDir(), "gone")); err != nil || len(ds) != 0 {
		t.Fatalf("nothing decrypted: %v %v", ds, err)
	}
}
