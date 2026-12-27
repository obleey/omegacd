package infolder

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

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
