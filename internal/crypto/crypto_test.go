package crypto

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

func TestLoadIdentityAndSeal(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "age.key")
	key := "# created: now\n# public key: " + id.Recipient().String() + "\n" + id.String() + "\n"
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.String() != id.String() {
		t.Fatal("identity mismatch")
	}

	s := NewSealer(loaded)
	sealed, err := s.Seal("hunter2")
	if err != nil || sealed == "" || sealed == "hunter2" {
		t.Fatalf("seal: %q %v", sealed, err)
	}
	got, err := s.Open(sealed)
	if err != nil || got != "hunter2" {
		t.Fatalf("open: %q %v", got, err)
	}
	if e, _ := s.Seal(""); e != "" {
		t.Fatal("empty should seal to empty")
	}
	if e, _ := s.Open(""); e != "" {
		t.Fatal("empty should open to empty")
	}

	other, _ := age.GenerateX25519Identity()
	if _, err := NewSealer(other).Open(sealed); err == nil {
		t.Fatal("open with wrong key should fail")
	}
	if _, err := LoadIdentity(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing file should fail")
	}

	// C7: a key of OmegaCD's own only its owner reads; the person's (LoadIdentity) unchecked
	if loaded, err := LoadKey(path); err != nil || loaded.String() != id.String() {
		t.Fatalf("owner-only: %v", err)
	}
	for _, m := range []os.FileMode{0o640, 0o604, 0o620} {
		os.Chmod(path, m)
		if _, err := LoadKey(path); err == nil || !strings.Contains(err.Error(), "only its owner may read a key: chmod 600 "+path) {
			t.Errorf("mode %o: %v", m, err)
		}
	}
	if _, err := LoadIdentity(path); err != nil {
		t.Errorf("a person's key, any mode: %v", err)
	}
	if _, _, err := LoadOrCreateIdentity(path); err == nil {
		t.Error("LoadOrCreateIdentity takes a key others can write")
	}
}

// Q115: a missing key is made, owner-only in a folder made for it; the next call reads the same one; what isn't a key
// file, or a folder where none can be made, is an error.
func TestLoadOrCreateIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "etc", "omegacd", "age.key")
	id, created, err := LoadOrCreateIdentity(path)
	if err != nil || !created {
		t.Fatalf("created %v, %v", created, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	again, created, err := LoadOrCreateIdentity(path)
	if err != nil || created || again.String() != id.String() {
		t.Fatalf("again: %v %v", created, err)
	}
	bad := filepath.Join(t.TempDir(), "age.key")
	os.WriteFile(bad, []byte("not a key"), 0o600)
	if _, _, err := LoadOrCreateIdentity(bad); err == nil {
		t.Fatal("a file that isn't a key was taken")
	}
	file := filepath.Join(t.TempDir(), "a-file")
	os.WriteFile(file, nil, 0o600)
	if _, _, err := LoadOrCreateIdentity(filepath.Join(file, "age.key")); err == nil {
		t.Fatal("made a key under a file")
	}
	if os.Geteuid() == 0 {
		return // root writes into read-only folders
	}
	ro := t.TempDir()
	os.Chmod(ro, 0o500)
	defer os.Chmod(ro, 0o700)
	for _, p := range []string{filepath.Join(ro, "age.key"), filepath.Join(ro, "sub", "age.key")} {
		if _, _, err := LoadOrCreateIdentity(p); err == nil {
			t.Fatalf("made %s in a read-only folder", p)
		}
	}
}

// A post-quantum age key is a valid key file OmegaCD can't use: refused, saying which to make; a sealed value that
// isn't base64 (a column edited by hand) doesn't open.
func TestUnusableKeyAndSealed(t *testing.T) {
	pq, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(path, []byte(pq.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(path); err == nil || !strings.Contains(err.Error(), "post-quantum key isn't supported (age-keygen makes one by default since age 1.4); make one with omegacd keygen, or age-keygen -pq=false") {
		t.Fatalf("pq key: %v", err)
	}
	id, _ := age.GenerateX25519Identity()
	if _, err := NewSealer(id).Open("not base64!"); err == nil {
		t.Fatal("opened what isn't base64")
	}
}
