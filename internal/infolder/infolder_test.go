package infolder

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestFiles(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(filepath.Dir(dir), "outside.yaml")
	for name, body := range map[string]string{
		"compose.yaml": "include:\n  - path: [c.yaml, c.yaml, a.yaml]\n    env_file: [x.env, 1]\n",
		"a.yaml":       "include: [b.yaml, bad.yaml]\n",
		"c.yaml":       "services: {}\n",
		"b.yaml":       "include: [" + out + "]\n",
		"bad.yaml":     "services: [\n",
	} {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
	}
	if _, _, err := Files(dir, []string{filepath.Join(dir, "compose.yaml")}); err == nil {
		t.Error("an include's include outside the folder: want a refusal")
	}
	if _, _, err := Files(dir, []string{filepath.Join(dir, "bad.yaml")}); err == nil {
		t.Error("YAML that doesn't parse: want an error")
	}
	if _, _, err := Files(dir, []string{filepath.Join(dir, "none.yaml")}); err == nil {
		t.Error("a compose file that isn't there: want an error")
	}
	// /dev/null compose skips; an include's own .env is among those it reads
	os.WriteFile(filepath.Join(dir, "null.yaml"), []byte("include: [{path: c.yaml, env_file: /dev/null}, sub/c.yaml]\n"), 0o644)
	envs, _, err := Files(dir, []string{filepath.Join(dir, "null.yaml")})
	if err != nil || !slices.Contains(envs, filepath.Join(dir, "sub", ".env")) || slices.Contains(envs, "/dev/null") {
		t.Errorf("the env files compose reads: %v, %v", envs, err)
	}
	// and the env and label files its services name, a hook's too, as named: compose opens them
	os.WriteFile(filepath.Join(dir, "svc.yaml"), []byte("services:\n  s:\n    env_file: [a.env, {path: b.env}]\n    label_file: c.labels\n"+
		"    pre_start: [{env_file: d.env}]\n  t:\n    env_file: ${X}.env\n"), 0o644)
	_, read, err := Files(dir, []string{filepath.Join(dir, "svc.yaml")})
	for _, f := range []string{"a.env", "b.env", "c.labels", "d.env", "${X}.env"} {
		if err != nil || !slices.Contains(read, filepath.Join(dir, f)) {
			t.Errorf("%s not among %v, %v", f, read, err)
		}
	}
}

// A compose file that isn't a regular file is refused before it is read: a FIFO would hold the reader (Q572).
func TestNotRegular(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "f.yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("include: [f.yaml]\n"), 0o644)
	if _, _, err := Files(dir, []string{filepath.Join(dir, "compose.yaml")}); err == nil || !strings.Contains(err.Error(), "f.yaml is not a regular file") {
		t.Errorf("an include that is a FIFO: %v", err)
	}
	for p, ok := range map[string]bool{"compose.yaml": true, "none": true, "f.yaml": false, ".": false} {
		if err := Regular(filepath.Join(dir, p)); (err == nil) != ok {
			t.Errorf("%s: %v", p, err)
		}
	}
	// and read so, never waiting on a FIFO, nor through a link out of the folder
	outside := filepath.Join(t.TempDir(), "x")
	os.WriteFile(outside, nil, 0o644)
	os.Symlink(outside, filepath.Join(dir, "out"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for p, ok := range map[string]bool{"compose.yaml": true, "none": false, "f.yaml": false, "out": false} {
		if _, err := ReadIn(root, p); (err == nil) != ok {
			t.Errorf("read %s: %v", p, err)
		}
	}
}

func TestDirs(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"data", "public/etc"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.Symlink("data/m", filepath.Join(root, "cfg"))          // a link of the folder's own...
	os.Symlink("../public", filepath.Join(root, "data", "m")) // ...through one in data, to public
	os.Symlink(root+"/public", filepath.Join(root, "abs"))
	os.Symlink("loop", filepath.Join(root, "loop"))
	for p, want := range map[string][]string{
		root + "/cfg/etc":      {root, root + "/data", root + "/public"},
		root + "/abs/etc":      {root, "/", root + "/public"},
		root + "/data/../cfg":  {root, root + "/data"},
		root + "/./none/x":     {root, root + "/none"},
		root + "/loop/x":       {root},
		root + "//public/etc/": {root, root + "/public"},
	} {
		got := Dirs(p)
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("%s: %v lacks %s", p, got, w)
			}
		}
		if slices.Contains(got, root+"/public/etc") {
			t.Errorf("%s: %v holds the path itself", p, got)
		}
	}
}
