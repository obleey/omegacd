// Package workdir writes an Application's files, a rendered Desired State, into its folder.
package workdir

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/infolder"
	"github.com/obleey/omegacd/internal/secrets"
)

// Write makes dest hold exactly files, reading each one's content with blob: files are overwritten in place (same
// inode, for single-file bind mounts) and everything else is deleted, except what decrypting writes next to an
// Encrypted Secret ("x.sops.ext" → "x.ext"). Everything goes through an os.Root of dest, so nothing is written outside
// it; what an earlier Write left goes first, so nothing is written through it, and once all is written each link is
// checked where it leads.
func Write(dest string, files []domain.File, blob func(hash string) ([]byte, error)) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil { // coverage: unreachable, the folder just made
		return err
	}
	defer root.Close()
	keep := map[string]bool{}
	for _, f := range files {
		keep[f.Path] = true
	}
	for _, f := range files {
		if base := path.Base(f.Path); strings.Contains(base, ".sops.") {
			out := path.Join(path.Dir(f.Path), secrets.DecryptedName(base))
			if keep[out] && secrets.Encrypted(base) { // decrypting would silently replace a file from Git (Q328)
				return fmt.Errorf("%w: %s and %s are both in Git, and decrypting %s would replace %s: keep one",
					domain.ErrInvalid, out, f.Path, f.Path, out)
			}
			keep[out] = true
		}
	}
	if err := prune(root, keep); err != nil {
		return err
	}
	werr := writeAll(root, files, blob)
	if err := checkLinks(root, files); err != nil { // a write failing through such a link says less
		return err
	}
	return werr
}

// checkLinks refuses a link from files that leads outside root, alone or through others, or loops, and removes every
// link written, so none is left for a container's next start to follow. One leading to nothing is fine.
func checkLinks(root *os.Root, files []domain.File) error {
	var links []string
	for _, f := range files {
		if f.Mode&fs.ModeSymlink != 0 {
			links = append(links, filepath.FromSlash(f.Path))
		}
	}
	for _, l := range links {
		if _, err := root.Stat(l); err == nil || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		errs := []error{fmt.Errorf("symlink %s leads outside the app path, or loops: %w", filepath.ToSlash(l), domain.ErrInvalid)}
		for _, written := range links {
			if err := root.Remove(written); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err) // coverage: unreachable, a link just written into a folder just written to
			}
		}
		return errors.Join(errs...)
	}
	return nil
}

func writeAll(root *os.Root, files []domain.File, blob func(hash string) ([]byte, error)) error {
	for _, f := range files {
		content, err := blob(f.SHA256)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
		if err := writeEntry(root, f, content); err != nil {
			return err
		}
	}
	return nil
}

func writeEntry(root *os.Root, f domain.File, content []byte) error {
	if path.IsAbs(f.Path) || !filepath.IsLocal(filepath.FromSlash(f.Path)) {
		return fmt.Errorf("file %s is outside the app path: %w", f.Path, domain.ErrInvalid)
	}
	target := filepath.FromSlash(f.Path)
	if err := root.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	fi, statErr := root.Lstat(target)
	if f.Mode&fs.ModeSymlink != 0 {
		link := string(content)
		if path.IsAbs(link) || strings.HasPrefix(path.Join(path.Dir(f.Path), link), "..") {
			return fmt.Errorf("symlink %s -> %s points outside the app path: %w", f.Path, link, domain.ErrInvalid)
		}
		if statErr == nil {
			if cur, _ := root.Readlink(target); fi.Mode()&fs.ModeSymlink != 0 && cur == link {
				return nil
			}
			if err := root.RemoveAll(target); err != nil {
				return err
			}
		}
		return root.Symlink(link, target)
	}
	perm := f.Mode.Perm()
	if statErr == nil && !fi.Mode().IsRegular() {
		if err := root.RemoveAll(target); err != nil {
			return err
		}
	} else if statErr == nil {
		if cur, err := readIn(root, target); err == nil && bytes.Equal(cur, content) {
			if fi.Mode().Perm() == perm {
				return nil
			}
			return root.Chmod(target, perm)
		}
	}
	// Truncate in place instead of rename so the inode stays the same for Docker bind mounts. What stands there now may
	// not be what the Lstat saw: a container of the app may have swapped a FIFO in (Q572).
	file, err := infolder.Open(root.OpenFile, target, os.O_WRONLY|os.O_CREATE, perm)
	if err != nil {
		return err
	}
	err = file.Truncate(0)
	if err == nil {
		_, err = file.Write(content)
	}
	if err == nil {
		err = file.Chmod(perm)
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	return err
}

// readIn is root's file name, read without waiting on it (infolder.Open).
func readIn(root *os.Root, name string) ([]byte, error) {
	f, err := infolder.Open(root.OpenFile, name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// prune deletes files under root not in keep, then empty directories. Through root: a folder swapped for a link since
// it was read removes nothing outside it (Q572).
func prune(root *os.Root, keep map[string]bool) error {
	var dirs []string
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." {
				dirs = append(dirs, p)
			}
			return nil
		}
		if !keep[p] {
			return root.Remove(filepath.FromSlash(p))
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Reverse(dirs)
	for _, d := range dirs {
		_ = root.Remove(filepath.FromSlash(d)) // fails while non-empty, which is what we want
	}
	return nil
}

// Claim creates dir if needed when it may be written for Application name, and refuses a folder someone else
// owns (Q48): dir may be written if it carries name's marker (from older OmegaCDs, removed here), or has no marker
// and is owned (the caller knows it wrote there or runs containers from it), holds nothing but directories (Docker
// re-creates missing bind-mount sources as empty directories, which hold no one's data), or holds nothing but
// folders named in kids.
func Claim(dir, name string, owned bool, kids []string) error {
	marker := filepath.Join(dir, domain.MarkerFile)
	b, err := infolder.ReadFile(marker) // not waiting on a FIFO a container made there (Q572)
	if err == nil && string(b) == name || err != nil && (owned || !hasFiles(dir) || onlyDirs(dir, kids)) {
		if err == nil {
			os.Remove(marker) // a marker left behind is name's own, and the next Write deletes it (Q141)
		}
		return os.MkdirAll(dir, 0o750)
	}
	return fmt.Errorf("refusing to sync into %s: the folder exists and OmegaCD did not create it for Application %q; "+
		"rename the Application, pick another work dir, or move the folder away", dir, name)
}

// hasFiles reports whether dir holds anything but directories; a missing dir holds nothing, an unreadable one may.
func hasFiles(dir string) bool {
	errFound := errors.New("found")
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			return errFound
		}
		return err
	})
	return err != nil && !errors.Is(err, fs.ErrNotExist)
}

// onlyDirs reports whether dir holds nothing but folders named in names.
func onlyDirs(dir string, names []string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil || len(names) == 0 {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() || !slices.Contains(names, e.Name()) {
			return false
		}
	}
	return true
}

// Allowed is whether root is one of roots or under one (Q57): where an Agent may put an Application's folder. The
// Agent enforces it; the Control Plane checks it first against the roots the Agent reported (Q211).
func Allowed(root string, roots []string) bool {
	return slices.ContainsFunc(roots, func(r string) bool {
		return root == r || strings.HasPrefix(root, r+string(filepath.Separator))
	})
}
