package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/gitutil"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/gitremote"
)

// CheckRepositoryScope checks the disk itself, including unregistered clones,
// submodules, bare repositories and linked worktrees under the restored home.
func (m *Manager) CheckRepositoryScope(ctx context.Context, repo string) error {
	home, err := filepath.EvalSymlinks(m.opts.Home)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	return filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := filepath.Dir(path)
		switch entry.Name() {
		case ".git":
		case "HEAD":
			// A bare clone has no .git entry. A submodule can leave its object
			// store under .git/modules even after its worktree was removed.
			fi, err := os.Stat(filepath.Join(dir, "objects"))
			if errors.Is(err, os.ErrNotExist) || (err == nil && !fi.IsDir()) {
				return nil
			}
			if err != nil {
				return err
			}
		case "objects":
			if entry.IsDir() && seen[dir] {
				return filepath.SkipDir
			}
			return nil
		default:
			return nil
		}
		out, err := gitutil.Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return fmt.Errorf("cannot verify Git repository in %s", dir)
		}
		common, err := filepath.EvalSymlinks(string(bytes.TrimSpace(out)))
		if err != nil {
			return fmt.Errorf("cannot verify Git directory in %s", dir)
		}
		rel, err := filepath.Rel(home, common)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("checkout in %s uses a Git directory outside the workspace", dir)
		}
		if seen[common] {
			return nil
		}
		// An alternate object store can carry history from outside this checkout.
		if _, err := os.Lstat(filepath.Join(common, "objects", "info", "alternates")); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cannot verify alternate Git objects in %s", dir)
		}
		out, err = gitutil.Run(ctx, dir, "config", "--local", "--includes", "--null", "--get-regexp", `^remote\..*\.url$`)
		if err != nil {
			return fmt.Errorf("cannot verify Git remotes in %s", dir)
		}
		for setting := range bytes.SplitSeq(bytes.TrimSuffix(out, []byte{0}), []byte{0}) {
			_, remote, ok := bytes.Cut(setting, []byte{'\n'})
			if !ok || !gitremote.SameRepository(string(remote), repo) {
				return fmt.Errorf("checkout in %s is outside the run repository", dir)
			}
		}
		seen[common] = true
		return nil
	})
}
