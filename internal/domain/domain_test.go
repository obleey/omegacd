package domain

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestComposeFilesIn(t *testing.T) {
	for _, tc := range []struct {
		named   []string
		present []string
		want    []string
	}{
		{nil, []string{"compose.yaml", "compose.yml"}, []string{"compose.yaml"}},
		{nil, []string{"compose.yml", "docker-compose.yml"}, []string{"compose.yml"}},
		{nil, []string{"docker-compose.yaml", "docker-compose.yml"}, []string{"docker-compose.yaml"}},
		{nil, []string{"docker-compose.yml"}, []string{"docker-compose.yml"}},
		{nil, nil, []string{"compose.yaml"}}, // none there: errors name the first default
		{[]string{"base.yaml", "prod.yaml"}, []string{"compose.yaml"}, []string{"base.yaml", "prod.yaml"}},
	} {
		dir := t.TempDir()
		for _, f := range tc.present {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("services: {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := (Application{ComposeFiles: tc.named}).ComposeFilesIn(dir); !slices.Equal(got, tc.want) {
			t.Errorf("named %v, present %v: got %v, want %v", tc.named, tc.present, got, tc.want)
		}
	}
	// a directory named like a compose file is not one
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "compose.yaml"), 0o700)
	os.WriteFile(filepath.Join(dir, "compose.yml"), []byte("services: {}\n"), 0o600)
	if got := (Application{}).ComposeFilesIn(dir); !slices.Equal(got, []string{"compose.yml"}) {
		t.Errorf("dir named compose.yaml: got %v", got)
	}
}

// Q215, Q216: from an Agent, the file, its keys shortened, this Host's key in full and the fix; without one, the keys.
func TestWrongKeyError(t *testing.T) {
	e := &WrongKeyError{File: "app.sops.env", Recipients: []string{"age1abcdefghijklmnopqrstuvwxyz7x2c", "age1short"}}
	if got := e.Error(); got != "app.sops.env is encrypted for age1abcdefghijklmnopqrstuvwxyz7x2c, age1short" {
		t.Errorf("without a Host key: %s", got)
	}
	e.HostKey = "age1thishost"
	want := "app.sops.env can't be decrypted on this Host: it's encrypted for age1abcd…7x2c, age1short, not for this Host's key " +
		"age1thishost. Add that key to the file's rule in .sops.yaml and run sops updatekeys on it"
	if got := e.Error(); got != want {
		t.Errorf("from an Agent:\n%s\nwant\n%s", got, want)
	}
}

// A certificate's fingerprint as `openssl x509 -fingerprint -sha256` and install.sh show it (Q482, Q499): the
// expected value is sha256("x") from shasum.
func TestCertFingerprint(t *testing.T) {
	want := "2D:71:16:42:B7:26:B0:44:01:62:7C:A9:FB:AC:32:F5:C8:53:0F:B1:90:3C:C4:DB:02:25:87:17:92:1A:48:81"
	if got := CertFingerprint([]byte("x")); got != want {
		t.Errorf("got %s", got)
	}
}
