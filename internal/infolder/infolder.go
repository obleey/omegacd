// Package infolder keeps what compose reads for an Application to its folder (Q556): a file outside it is refused
// before it is read, by the Agent rendering the project and by the Source Server validating it.
package infolder

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"github.com/obleey/omegacd/internal/domain"
)

// Files refuses, before compose loads files, what they name for compose to read itself and that is outside dir: an
// include's files, env_file and project_directory, an extends' file (a service's or a job's), through every document
// of every file included or extended (Q568's first pass). Compose resolves a relative path against the folder, the
// naming file's, or an include's project_directory, depending; each is checked against all of them, so no choice of
// compose's leads out. A path named by a variable is refused: what it is isn't known before the load. It returns the
// env files compose reads for an include's interpolation, wherever compose may take them from: their values may be
// secrets; and every compose file compose may read for them, there or not, with the env and label files their services
// name (one named by a variable as it is): compose opens them all.
func Files(dir string, files []string) (envs, read []string, err error) {
	bases, named, envNamed, seen, walked := []string{dir}, []string{}, []string{}, map[string]bool{}, map[string]bool{}
	var svcFiles []string
	compose := func() []string { // what it walked, also when it refuses: a writer may have changed what compose read
		maps.Copy(walked, seen)
		read := slices.Sorted(maps.Keys(walked))
		for _, f := range svcFiles {
			read = append(read, candidates(f, bases)...)
		}
		return read
	}
	envList := func() (envs []string) { // likewise
		for _, e := range envNamed {
			envs = append(envs, candidates(e, bases)...)
		}
		return envs
	}
	var walk func(f string) error
	walk = func(f string) error {
		if seen[f] {
			return nil
		}
		seen[f] = true
		if !slices.Contains(bases, filepath.Dir(f)) {
			bases = append(bases, filepath.Dir(f))
		}
		r, err := os.OpenFile(f, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a FIFO doesn't hold it
		if err != nil {
			return fmt.Errorf("%w: %v", domain.ErrInvalid, err)
		}
		defer r.Close()
		if fi, err := r.Stat(); err != nil || !fi.Mode().IsRegular() {
			return notRegular(f)
		}
		var composeFiles []string
		for dec := yaml.NewDecoder(r); ; {
			var y struct {
				Include  []any                     `yaml:"include"`
				Services map[string]map[string]any `yaml:"services"`
				Jobs     map[string]map[string]any `yaml:"jobs"`
			}
			if err := dec.Decode(&y); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return fmt.Errorf("%w: %s: %v", domain.ErrInvalid, f, err)
			}
			for _, i := range y.Include {
				m, ok := i.(map[string]any)
				if !ok {
					m = map[string]any{"path": i}
				}
				composeFiles = append(composeFiles, strs(m["path"])...)
				for _, d := range strs(m["project_directory"]) {
					named = append(named, d)
					for _, c := range candidates(d, bases) {
						if !slices.Contains(bases, c) {
							bases = append(bases, c)
						}
					}
				}
				explicit := slices.DeleteFunc(strs(m["env_file"]), func(f string) bool { return f == "/dev/null" }) // compose skips it
				named = append(named, explicit...)
				envNamed = append(envNamed, explicit...)
				if len(strs(m["env_file"])) == 0 { // compose reads the included project's own .env
					projects := strs(m["project_directory"])
					if len(projects) == 0 {
						for _, p := range strs(m["path"]) {
							projects = append(projects, filepath.Dir(p))
						}
					}
					for _, d := range projects {
						named = append(named, filepath.Join(d, ".env"))
						envNamed = append(envNamed, filepath.Join(d, ".env"))
					}
				}
			}
			for _, s := range append(slices.Collect(maps.Values(y.Services)), slices.Collect(maps.Values(y.Jobs))...) {
				if e, ok := s["extends"].(map[string]any); ok {
					composeFiles = append(composeFiles, strs(e["file"])...)
				}
				hooks, _ := s["pre_start"].([]any)
				for _, h := range append(hooks, any(s)) {
					if h, ok := h.(map[string]any); ok {
						svcFiles = append(append(svcFiles, envFiles(h["env_file"])...), strs(h["label_file"])...)
					}
				}
			}
		}
		named = append(named, composeFiles...)
		for _, p := range composeFiles { // read through every base compose may take
			for _, b := range candidates(p, bases) {
				walked[b] = true // there or not, outside or not: a writer may have changed it since compose read it
				if Check(dir, b) == nil {
					if _, err := os.Stat(b); err == nil {
						if err := walk(b); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	for _, f := range files {
		if err := walk(f); err != nil {
			return envList(), compose(), err
		}
	}
	for _, p := range named { // once every base is known
		if strings.Contains(p, "$") {
			return envList(), compose(), fmt.Errorf("%w: %s: named by a variable, a file compose reads may be outside the Application's folder: name it as a path", domain.ErrInvalid, p)
		}
		if DotDot(p) {
			return envList(), compose(), Check(dir, p)
		}
		for _, c := range candidates(p, bases) {
			if err := Check(dir, c); err != nil {
				return envList(), compose(), err
			}
		}
	}

	return envList(), compose(), nil
}

// Regular refuses p when it is there and isn't a regular file (Q572): compose opening a FIFO waits for its writer,
// the Sync for good, holding the Agent.
func Regular(p string) error {
	if fi, err := os.Stat(p); err == nil && !fi.Mode().IsRegular() {
		return notRegular(p)
	}
	return nil
}

func notRegular(p string) error {
	return fmt.Errorf("%w: %s is not a regular file, which is all OmegaCD reads or writes in an Application's folder: make it one", domain.ErrInvalid, p)
}

// Open opens name with open (os.OpenFile, or an os.Root's) without waiting on it, and refuses what isn't a regular
// file there: a FIFO a container of the app made since it was checked would hold an open for good, the Agent's lock
// with it (Q572).
func Open(open func(name string, flag int, perm fs.FileMode) (*os.File, error), name string, flag int, perm fs.FileMode) (*os.File, error) {
	f, err := open(name, flag|syscall.O_NONBLOCK, perm)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, notRegular(name)
	}
	return f, nil
}

// ReadIn is root's file name read through Open: through no link out of root, which a container of the app may have
// swapped in since it was checked (Q572).
func ReadIn(root *os.Root, name string) ([]byte, error) {
	f, err := Open(root.OpenFile, name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// candidates is p resolved against each base, or p when it is absolute.
func candidates(p string, bases []string) []string {
	if filepath.IsAbs(p) {
		return []string{p}
	}
	var c []string
	for _, b := range bases {
		c = append(c, filepath.Join(b, p))
	}
	return c
}

// envFiles is an env_file's paths: a string, or a list of strings and {path: …}.
func envFiles(v any) []string {
	s := strs(v)
	l, _ := v.([]any)
	for _, x := range l {
		if m, ok := x.(map[string]any); ok {
			s = append(s, strs(m["path"])...)
		}
	}
	return s
}

// strs is a yaml value that is a string or a list of them.
func strs(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var s []string
		for _, x := range v {
			if x, ok := x.(string); ok {
				s = append(s, x)
			}
		}
		return s
	}
	return nil
}

// Check refuses p unless it is in dir once its links are resolved.
func Check(dir, p string) error {
	if DotDot(p) {
		return fmt.Errorf("%w: %s names .., which past a link may lead outside the Application's folder: name it without", domain.ErrInvalid, p)
	}
	if !Within(Physical(p), Physical(dir)) {
		return fmt.Errorf("%w: %s is outside the Application's folder, which is all OmegaCD reads", domain.ErrInvalid, p)
	}
	return nil
}

// DotDot is whether p names "..": the kernel takes it after the link before it, a Clean before any link.
func DotDot(p string) bool {
	return slices.Contains(strings.Split(p, string(filepath.Separator)), "..")
}

// Physical is p with its links resolved, as far as it exists: a bind's source may not, yet.
func Physical(p string) string {
	p = filepath.Clean(p)
	for q := p; ; q = filepath.Dir(q) {
		if r, err := filepath.EvalSymlinks(q); err == nil {
			rest, _ := filepath.Rel(q, p)
			return filepath.Join(r, rest)
		}
		if q == filepath.Dir(q) {
			return p // coverage: unreachable, / always exists
		}
	}
}

// Within is whether p is root or under it.
func Within(p, root string) bool {
	return p == root || root == "/" || strings.HasPrefix(p, root+string(filepath.Separator))
}

// Dirs is every folder, as it is, whose entries resolving p reads: each one p passes through, and where each link on
// the way lies. Whoever can write one of them can change where p leads.
func Dirs(p string) []string {
	var dirs []string
	cur, todo := "/", strings.Split(filepath.Clean(p), string(filepath.Separator))
	for hops := 0; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		if !slices.Contains(dirs, cur) {
			dirs = append(dirs, cur)
		}
		next := filepath.Join(cur, name)
		target, err := os.Readlink(next)
		if err != nil || hops > 40 { // not a link, not there, or a loop: the engine won't follow it further either
			cur = next
			continue
		}
		hops++
		if filepath.IsAbs(target) {
			cur = "/"
		}
		todo = append(strings.Split(target, string(filepath.Separator)), todo...)
	}
	return dirs
}
