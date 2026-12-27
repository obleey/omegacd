// Package infolder keeps what compose reads for an Application to its folder (Q556): a file outside it is refused
// before it is read, by the Agent rendering the project and by the Source Server validating it.
package infolder

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/obleey/omegacd/internal/domain"
)

// Files refuses, before compose loads files, what they name for compose to read itself and that is outside dir: an
// include's files, env_file and project_directory, an extends' file, through every file included or extended (Q568's
// first pass). A path named by a variable is refused: what it is isn't known before the load.
func Files(dir string, files []string) error {
	seen := map[string]bool{}
	var walk func(f string) error
	walk = func(f string) error {
		if seen[f] {
			return nil
		}
		seen[f] = true
		b, err := os.ReadFile(f)
		if err != nil {
			return nil // compose's load names it
		}
		var y struct {
			Include  []any                     `yaml:"include"`
			Services map[string]map[string]any `yaml:"services"`
		}
		if yaml.Unmarshal(b, &y) != nil {
			return nil // compose's load names it
		}
		base := filepath.Dir(f)
		check := func(p string, compose bool) error {
			if strings.Contains(p, "$") {
				return fmt.Errorf("%w: %s: named by a variable, a file compose reads may be outside the Application's folder: name it as a path", domain.ErrInvalid, p)
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(base, p)
			}
			if err := Check(dir, p); err != nil {
				return err
			}
			if compose {
				return walk(p)
			}
			return nil
		}
		var named []string
		for _, i := range y.Include {
			m, ok := i.(map[string]any)
			if !ok {
				m = map[string]any{"path": i}
			}
			for _, p := range strs(m["path"]) {
				if err := check(p, true); err != nil {
					return err
				}
			}
			named = append(append(named, strs(m["env_file"])...), strs(m["project_directory"])...)
		}
		for _, s := range y.Services {
			if e, ok := s["extends"].(map[string]any); ok {
				for _, p := range strs(e["file"]) {
					if err := check(p, true); err != nil {
						return err
					}
				}
			}
		}
		for _, p := range named {
			if err := check(p, false); err != nil {
				return err
			}
		}
		return nil
	}
	for _, f := range files {
		if err := walk(f); err != nil {
			return err
		}
	}
	return nil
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
	if !Within(Physical(p), Physical(dir)) {
		return refused(p)
	}
	return nil
}

func refused(p string) error {
	return fmt.Errorf("%w: %s is outside the Application's folder, which is all OmegaCD reads", domain.ErrInvalid, p)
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
