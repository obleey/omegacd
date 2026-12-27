// Package infolder keeps what compose reads for an Application to its folder (Q556): a file outside it is refused
// before it is read, by the Agent rendering the project and by the Source Server validating it.
package infolder

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/v2/loader"

	"github.com/obleey/omegacd/internal/domain"
)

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

// Loader is the first loader compose asks for an include or an extends' file: it takes only a path outside dir, and
// refuses it before it is read; every other path stays with compose's own loader. A relative path is resolved by
// compose against the file naming it, inside the folder; one climbing out isn't let through.
func Loader(dir string) loader.ResourceLoader { return folderOnly{dir} }

type folderOnly struct{ dir string }

func (f folderOnly) Accept(p string) bool {
	if filepath.IsAbs(p) {
		return Check(f.dir, p) != nil
	}
	return !filepath.IsLocal(p)
}

func (folderOnly) Load(_ context.Context, p string) (string, error) { return "", refused(p) }

func (folderOnly) Dir(p string) string { return filepath.Dir(p) } // coverage: unreachable, compose asks it only of a path Load returned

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
