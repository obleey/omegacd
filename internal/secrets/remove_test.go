package secrets

import (
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
)

// A container writing the folder swaps a subfolder for a link to another while DecryptDir works in it: the encrypted
// copy it removes after decrypting is removed through the folder's root, never through the link (Q572).
func TestDecryptDirRemovesOnlyInItsFolder(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	base := t.TempDir()
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	os.MkdirAll(filepath.Join(a, "sub"), 0o755)
	os.MkdirAll(b, 0o755)
	enc, err := Encrypt([]byte("K=mine\n"), "db.sops.env", []string{id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a, "sub", "db.sops.env"), enc, 0o600)
	os.WriteFile(filepath.Join(b, "db.sops.env"), []byte("b's"), 0o600)
	afterDecrypt = func() { // sub becomes a link to b
		os.Rename(filepath.Join(a, "sub"), filepath.Join(a, "old"))
		os.Symlink(b, filepath.Join(a, "sub"))
	}
	defer func() { afterDecrypt = func() {} }()
	if _, err := (Decryptor{}).DecryptDir(a, []string{id.String()}); err == nil {
		t.Error("want the encrypted copy's removal refused, sub a link now")
	}
	if _, err := os.Stat(filepath.Join(b, "db.sops.env")); err != nil {
		t.Fatalf("a file outside the folder removed: %v", err)
	}
}
