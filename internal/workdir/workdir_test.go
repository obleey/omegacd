package workdir

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/obleey/omegacd/internal/domain"
)

// write writes path → content into dest with Write; "*.sh" is executable, "@target" a symlink.
func write(dest string, m map[string]string) error {
	blobs := map[string][]byte{}
	var files []domain.File
	for p, content := range m {
		mode := fs.FileMode(0o644)
		if filepath.Ext(p) == ".sh" {
			mode = 0o755
		}
		if content != "" && content[0] == '@' {
			mode, content = fs.ModeSymlink|0o777, content[1:]
		}
		sum := sha256.Sum256([]byte(content))
		h := hex.EncodeToString(sum[:])
		blobs[h] = []byte(content)
		files = append(files, domain.File{Path: p, Mode: mode, SHA256: h})
	}
	return Write(dest, files, func(h string) ([]byte, error) { return blobs[h], nil })
}

func TestWrite(t *testing.T) {
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "stale.txt"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(dest, "olddir"), 0o755)
	os.WriteFile(filepath.Join(dest, "olddir", "f"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dest, "db.env"), []byte("decrypted"), 0o600) // secrets output
	os.WriteFile(filepath.Join(dest, domain.MarkerFile), []byte("web"), 0o644)
	if err := write(dest, map[string]string{"compose.yaml": "services: {}\n", "run.sh": "#!/bin/sh\n", "db.sops.env": "enc\n", "link": "@compose.yaml"}); err != nil {
		t.Fatal(err)
	}
	compose := filepath.Join(dest, "compose.yaml")
	before, err := os.Stat(compose)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(dest, "run.sh")); fi.Mode().Perm() != 0o755 {
		t.Errorf("run.sh mode %v", fi.Mode())
	}
	if l, _ := os.Readlink(filepath.Join(dest, "link")); l != "compose.yaml" {
		t.Errorf("link -> %q", l)
	}
	for _, gone := range []string{"stale.txt", "olddir", domain.MarkerFile} {
		if _, err := os.Stat(filepath.Join(dest, gone)); !os.IsNotExist(err) {
			t.Errorf("%s not deleted", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "db.env")); err != nil {
		t.Error("decrypted secret output was deleted")
	}

	if err := write(dest, map[string]string{"compose.yaml": "services: {web: {}}\n"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(compose)
	if !os.SameFile(before, after) {
		t.Error("compose.yaml inode changed")
	}
	if b, _ := os.ReadFile(compose); string(b) != "services: {web: {}}\n" {
		t.Errorf("content %q", b)
	}
}

func TestWriteRefusesEscapes(t *testing.T) {
	for _, m := range []map[string]string{
		{"evil": "@../../etc/passwd"},
		{"../evil": "x"},
		{"/etc/evil": "x"},
	} {
		if err := write(t.TempDir(), m); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("%v: want ErrInvalid, got %v", m, err)
		}
	}
}

// A link is checked where it resolves, not by its text: links that each stay inside but lead outside together are
// refused, and nothing is written outside the folder through one.
func TestWriteRefusesLinksResolvingOutside(t *testing.T) {
	for name, m := range map[string]map[string]string{
		"a chain":                     {"a/b": "@..", "c": "@a/b/.."},
		"a chain, a file through it":  {"a/b": "@..", "c": "@a/b/..", "c/out/x": "x"},
		"a chain to a folder's place": {"a/b": "@..", "c": "@a/b/../out"},
		"a loop":                      {"l": "@m", "m": "@l"},
		"a link leading out once a folder is written": {"q": "@d/..", "p": "@q/../secret", "d/f": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dest := filepath.Join(parent, "app")
			err := write(dest, m)
			if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "leads outside the app path, or loops") {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
			if entries, _ := os.ReadDir(parent); len(entries) != 1 {
				t.Fatalf("written outside the folder: %v", entries)
			}
			filepath.WalkDir(dest, func(p string, d fs.DirEntry, _ error) error {
				if d != nil && d.Type()&fs.ModeSymlink != 0 {
					t.Errorf("a link left behind: %s", p)
				}
				return nil
			})
		})
	}
	// a link resolving inside, or to nothing yet, is a link like any other
	if err := write(t.TempDir(), map[string]string{"a/b": "@..", "c": "@a/b", "d": "@missing", "a/f": "x"}); err != nil {
		t.Fatal(err)
	}
	// a folder where the last Write left a link is a folder: nothing written through the link
	dest := t.TempDir()
	if err := write(dest, map[string]string{"cfg": "@conf.d", "conf.d/x": "a"}); err != nil {
		t.Fatal(err)
	}
	if err := write(dest, map[string]string{"cfg/x": "b", "conf.d/x": "a"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "cfg", "x")); string(b) != "b" {
		t.Errorf("cfg/x: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "conf.d", "x")); string(b) != "a" {
		t.Errorf("conf.d/x: %q", b)
	}
}

func TestClaim(t *testing.T) {
	root := t.TempDir()
	mk := func(name string, files map[string]string) string {
		dir := filepath.Join(root, name)
		os.MkdirAll(dir, 0o750)
		for f, content := range files {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o750)
			os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644)
		}
		return dir
	}
	kids := []string{"web", "api"}
	for _, tt := range []struct {
		name  string
		dir   string
		owned bool
		ok    bool
	}{
		{"missing", filepath.Join(root, "missing", "web"), false, true},
		{"empty", mk("empty", nil), false, true},
		{"a file deep down", mk("dirs", map[string]string{"a/b/.keep": ""}), false, false}, // even an empty one
		{"owned", mk("owned", map[string]string{"compose.yaml": "x"}), true, true},
		{"marked for web", mk("mine", map[string]string{domain.MarkerFile: "web", "compose.yaml": "x"}), false, true},
		{"marked for another app", mk("other", map[string]string{domain.MarkerFile: "api"}), true, false},
		{"foreign files", mk("foreign", map[string]string{"data": "x"}), false, false},
		{"children's folders", mk("parent", map[string]string{"web/compose.yaml": "x", "api/compose.yaml": "x"}), false, true},
		{"children's folders and more", mk("mixed", map[string]string{"api/compose.yaml": "x", "notes": "x"}), false, false},
		{"another app's folder", mk("stranger", map[string]string{"db/data": "x"}), false, false},
	} {
		err := Claim(tt.dir, "web", tt.owned, kids)
		if (err == nil) != tt.ok {
			t.Errorf("%s: %v", tt.name, err)
		}
		if _, merr := os.Stat(filepath.Join(tt.dir, domain.MarkerFile)); tt.ok && !errors.Is(merr, fs.ErrNotExist) {
			t.Errorf("%s: marker left: %v", tt.name, merr)
		}
	}
	os.RemoveAll(filepath.Join(root, "dirs", "a", "b", ".keep"))
	if err := Claim(filepath.Join(root, "dirs"), "web", false, nil); err != nil {
		t.Errorf("only empty directories: %v", err)
	}
}

// A file whose content is already there keeps its inode, a new mode is set in place, a symlink pointing elsewhere
// is made again, and a folder where a file goes is replaced.
func TestWriteChanges(t *testing.T) {
	dest := t.TempDir()
	if err := write(dest, map[string]string{"run.sh": "x", "link": "@a", "conf": "x"}); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dest, "conf"))
	os.MkdirAll(filepath.Join(dest, "conf", "sub"), 0o755)
	if err := write(dest, map[string]string{"run.sh": "x", "link": "@a", "conf": "x"}); err != nil {
		t.Fatal(err)
	}
	if err := write(dest, map[string]string{"run.txt": "x", "link": "@b", "conf": "x"}); err != nil {
		t.Fatal(err)
	}
	if l, _ := os.Readlink(filepath.Join(dest, "link")); l != "b" {
		t.Errorf("link -> %q", l)
	}
	if fi, err := os.Stat(filepath.Join(dest, "conf")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("conf: %v, %v", fi, err)
	}
	// same content, another mode: chmod, same file
	os.Rename(filepath.Join(dest, "run.txt"), filepath.Join(dest, "run.sh"))
	before, _ := os.Stat(filepath.Join(dest, "run.sh"))
	if err := write(dest, map[string]string{"run.sh": "x"}); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(filepath.Join(dest, "run.sh")); after.Mode().Perm() != 0o755 || !os.SameFile(before, after) {
		t.Errorf("run.sh: %v", after.Mode())
	}
}

// What the filesystem refuses comes back as its error: a folder that can't be made, entries that can't be replaced,
// a folder that can't be read when pruning.
func TestWriteFailures(t *testing.T) {
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "file"), []byte("x"), 0o644)
	if err := write(filepath.Join(dest, "file", "app"), map[string]string{"a": "x"}); err == nil {
		t.Error("an app folder under a file")
	}
	if err := write(dest, map[string]string{"file/a": "x"}); err != nil {
		t.Errorf("a folder where an earlier Write's file is: %v", err)
	}
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere") // the suite runs as a normal user
	}
	sub := filepath.Join(dest, "sub")
	for name, files := range map[string]map[string]string{
		"a symlink where another one is": {"sub/link": "@b"},
		"a file where a folder is":       {"sub/dir": "x", "sub/link": "@a"},
	} {
		os.RemoveAll(sub)
		os.MkdirAll(filepath.Join(sub, "dir", "x"), 0o755)
		os.Symlink("a", filepath.Join(sub, "link"))
		os.Chmod(sub, 0o500)
		if err := write(dest, files); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s in a read-only folder: %v", name, err)
		}
		os.Chmod(sub, 0o755)
	}
	os.Chmod(filepath.Join(sub, "dir"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(sub, "dir"), 0o755) })
	if err := write(dest, map[string]string{"file": "x"}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("pruning an unreadable folder: %v", err)
	}
}

// Q57: a root is allowed when it is one of the roots or under one; a sibling sharing a prefix isn't.
func TestAllowed(t *testing.T) {
	roots := []string{"/run/omegacd", "/srv/apps"}
	for root, want := range map[string]bool{
		"/run/omegacd": true, "/srv/apps/shop": true, "/srv/apps2": false, "/etc": false, "/srv": false,
	} {
		if got := Allowed(root, roots); got != want {
			t.Errorf("Allowed(%s) = %v", root, got)
		}
	}
	if Allowed("/run/omegacd", nil) {
		t.Error("no roots allow nothing")
	}
}

// A plain file and the .sops. file decrypting to it, both in Git: refused, naming both, before anything is written
// (Q328). SOPS's own .sops.yaml beside a .yaml isn't a secret, so it isn't a conflict.
func TestWriteRefusesDecryptingOverGit(t *testing.T) {
	dest := t.TempDir()
	err := write(dest, map[string]string{"compose.yaml": "services: {}\n", "conf/app.yaml": "a: 1\n", "conf/app.sops.yaml": "a: ENC\n"})
	if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "conf/app.yaml and conf/app.sops.yaml are both in Git, and decrypting conf/app.sops.yaml would replace conf/app.yaml") {
		t.Fatalf("Write = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "compose.yaml")); !os.IsNotExist(err) {
		t.Error("files written before the refusal")
	}
	if err := write(dest, map[string]string{".sops.yaml": "creation_rules: []\n", ".yaml": "a: 1\n"}); err != nil {
		t.Errorf("Write with .sops.yaml = %v", err)
	}
}

// Pruning removes through the folder's root: a folder swapped for a link while it is read removes nothing outside
// (Q572).
func TestPruneStaysInTheFolder(t *testing.T) {
	outside, dest := t.TempDir(), t.TempDir()
	sub := filepath.Join(dest, "sub")
	var stop atomic.Bool
	var wg sync.WaitGroup
	defer func() { stop.Store(true); wg.Wait() }()
	wg.Go(func() { // a folder of a container's, swapped for a link and back
		for !stop.Load() {
			os.Remove(sub)
			os.Mkdir(sub, 0o755)
			os.WriteFile(filepath.Join(sub, "keep"), nil, 0o644)
			os.RemoveAll(sub)
			os.Symlink(outside, sub)
		}
	})
	for range 5000 {
		os.WriteFile(filepath.Join(outside, "keep"), nil, 0o644)
		_ = write(dest, map[string]string{"a": "x"}) // fails when the link is met mid-way: refused
		if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
			t.Fatalf("a file outside the folder was removed: %v", err)
		}
	}
}

// What a container of the app swaps in while the Agent writes its folder, a FIFO where a file of the Revision goes, is
// refused or replaced, never waited on: the Agent's lock is held meanwhile, no writer stopped yet (Q572).
func TestWriteUnderAWriter(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "app")
	os.Mkdir(dir, 0o755)
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tmp := filepath.Join(base, "p.fifo")
		for {
			select {
			case <-quit:
				return
			default:
			}
			syscall.Mkfifo(tmp, 0o644)
			os.Rename(tmp, filepath.Join(dir, "app.conf"))
		}
	}()
	defer func() { close(quit); <-done }()
	for i := range 2000 {
		c := []byte{'v', byte('a' + i%20)}
		s := sha256.Sum256(c)
		res := make(chan error, 1)
		go func() {
			res <- Write(dir, []domain.File{{Path: "app.conf", SHA256: hex.EncodeToString(s[:]), Mode: 0o644}}, func(string) ([]byte, error) { return c, nil })
		}()
		select {
		case err := <-res:
			if err != nil && !errors.Is(err, domain.ErrInvalid) && !errors.Is(err, syscall.ENXIO) && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("write %d: %v", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("write %d waits on a FIFO", i)
		}
	}
}

// A file of the folder read to compare, a FIFO by then, is refused, not waited on.
func TestReadInAFIFO(t *testing.T) {
	dir := t.TempDir()
	syscall.Mkfifo(filepath.Join(dir, "f"), 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := readIn(root, "f"); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("a FIFO: %v", err)
	}
	if _, err := readIn(root, "none"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("none: %v", err)
	}
}
