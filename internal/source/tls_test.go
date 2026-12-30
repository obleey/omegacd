package source

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Certificates that can't be written or read are the filesystem's error, naming the file: a folder under a file, a
// file already there as a dangling link (never written through), a missing or empty CA, a missing key or certificate.
func TestCertificateFailures(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	if err := GenerateCerts(filepath.Join(file, "certs"), nil); err == nil {
		t.Error("certificates under a file")
	}
	for _, name := range []string{caFile, serverCert, serverKey} {
		dir := t.TempDir()
		os.Symlink(filepath.Join(dir, "nowhere"), filepath.Join(dir, name))
		if err := GenerateCerts(dir, nil); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s a dangling link: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "nowhere")); err == nil {
			t.Errorf("%s: written through the link", name)
		}
	}

	if _, err := ServerTLS(t.TempDir()); err == nil {
		t.Error("server TLS without a CA")
	}
	if _, err := ClientTLS(t.TempDir(), "x"); err == nil {
		t.Error("client TLS without a CA")
	}
	empty := t.TempDir()
	os.WriteFile(filepath.Join(empty, caFile), []byte("not PEM"), 0o644)
	if _, err := ServerTLS(empty); err == nil || !strings.Contains(err.Error(), "ca.pem: no certificate") {
		t.Errorf("a CA file without a certificate: %v", err)
	}
	for _, key := range []string{serverKey, clientKey} {
		dir := t.TempDir()
		if err := GenerateCerts(dir, []string{"localhost"}); err != nil {
			t.Fatal(err)
		}
		os.Remove(filepath.Join(dir, key))
		if _, err := ServerTLS(dir); (err != nil) != (key == serverKey) {
			t.Errorf("ServerTLS without %s: %v", key, err)
		}
		if _, err := ClientTLS(dir, "localhost"); (err != nil) != (key == clientKey) {
			t.Errorf("ClientTLS without %s: %v", key, err)
		}
	}
	// a key others may read is refused, saying how to fix it (Q572); a certificate missing is the filesystem's error
	dir := t.TempDir()
	if err := GenerateCerts(dir, []string{"localhost"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{serverKey, clientKey} {
		os.Chmod(filepath.Join(dir, key), 0o640)
	}
	if _, err := ServerTLS(dir); err == nil || !strings.Contains(err.Error(), "server.key is mode 0640") || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("a server.key its group may read: %v", err)
	}
	if _, err := ClientTLS(dir, "localhost"); err == nil || !strings.Contains(err.Error(), "client.key is mode 0640") {
		t.Errorf("a client.key its group may read: %v", err)
	}
	os.Chmod(filepath.Join(dir, serverKey), 0o400)
	os.Remove(filepath.Join(dir, serverCert))
	if _, err := ServerTLS(dir); err == nil || !strings.Contains(err.Error(), serverCert) {
		t.Errorf("ServerTLS without %s: %v", serverCert, err)
	}
}
