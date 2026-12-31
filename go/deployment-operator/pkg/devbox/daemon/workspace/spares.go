package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/gitutil"
)

// SparesDir, under ThreadsDir, holds a spare worktree of each main checkout, detached at its HEAD: a new thread
// moves it into place and switches branch, which only rewrites the files that differ, instead of checking the
// whole repository out again.
const SparesDir = ".spare"

// partialSuffix marks a spare still being checked out; it's renamed into place once complete.
const partialSuffix = ".partial"

func (m *Manager) sparesDir() string { return filepath.Join(m.opts.Home, ThreadsDir, SparesDir) }

// RefillSpares runs FillSpares in the background (Options.Spawn); without Spawn there are no spares.
func (m *Manager) RefillSpares() {
	if m.opts.Spawn != nil {
		m.opts.Spawn(m.FillSpares)
	}
}

// FillSpares checks out a spare worktree of every main checkout that lacks one and drops the spares of
// repositories that went away. Calls while a fill runs fold into one more pass.
func (m *Manager) FillSpares(ctx context.Context) {
	for {
		if !m.fillMu.TryLock() {
			m.fillAgain.Store(true)
			return
		}
		m.fillAgain.Store(false)
		m.fillSpares(ctx)
		m.fillMu.Unlock()
		if !m.fillAgain.Load() {
			return
		}
	}
}

func (m *Manager) fillSpares(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	dir := m.sparesDir()
	var names []string
	for _, c := range m.CheckoutInfo() {
		names = append(names, c.GetName())
	}
	if len(names) > 0 {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			m.log.Warn("spare worktrees", "err", err)
			return
		}
	}
	des, _ := os.ReadDir(dir)
	for _, de := range des {
		name, p := de.Name(), filepath.Join(dir, de.Name())
		if strings.HasSuffix(name, partialSuffix) || !slices.Contains(names, name) || !gitutil.IsRepo(p) {
			m.dropWorktree(ctx, filepath.Join(m.opts.Home, strings.TrimSuffix(name, partialSuffix)), p)
		}
	}
	var g errgroup.Group
	g.SetLimit(worktreeParallelism)
	for _, name := range names {
		src, spare := filepath.Join(m.opts.Home, name), filepath.Join(dir, name)
		if gitutil.IsRepo(spare) {
			continue
		}
		g.Go(func() error {
			if ctx.Err() != nil {
				return nil
			}
			defer m.stepDone(stepWorktrees)
			tmp := spare + partialSuffix
			if _, err := gitutil.Run(ctx, src, gitutil.Checkout("worktree", "add", "--quiet", "--detach", tmp, "HEAD")...); err != nil {
				m.log.Warn("checking out a spare worktree", "repo", name, "err", err)
				m.dropWorktree(ctx, src, tmp)
				return nil
			}
			if err := m.moveWorktree(ctx, src, tmp, spare); err != nil {
				m.log.Warn("checking out a spare worktree", "repo", name, "err", err)
				m.dropWorktree(ctx, src, tmp)
			}
			return nil
		})
	}
	_ = g.Wait()
}

// missingSpares counts the main checkouts without a spare worktree, which FillSpares checks out.
func (m *Manager) missingSpares() int {
	n := 0
	for _, c := range m.CheckoutInfo() {
		if !gitutil.IsRepo(filepath.Join(m.sparesDir(), c.GetName())) {
			n++
		}
	}
	return n
}

// takeSpare moves the repository's spare worktree to dst on branch, created at the main checkout's HEAD unless it
// already exists. False leaves dst absent, for a regular `git worktree add`.
func (m *Manager) takeSpare(ctx context.Context, name, dst, branch string, branchExists bool) bool {
	src, spare := filepath.Join(m.opts.Home, name), filepath.Join(m.sparesDir(), name)
	if m.opts.Spawn == nil || !gitutil.IsRepo(spare) {
		return false
	}
	// the rename is what claims it: of two threads taking the same spare, one gets ENOENT
	if err := m.moveWorktree(ctx, src, spare, dst); err != nil {
		return false
	}
	args := gitutil.Checkout("checkout", "--quiet", branch)
	if !branchExists {
		head, err := gitutil.Run(ctx, src, "rev-parse", "--verify", "HEAD")
		if err != nil {
			m.dropWorktree(ctx, src, dst)
			return false
		}
		args = gitutil.Checkout("checkout", "--quiet", "-b", branch, strings.TrimSpace(string(head)))
	}
	if _, err := gitutil.Run(ctx, dst, args...); err != nil {
		m.log.Warn("switching a spare worktree to the thread's branch", "repo", name, "err", err)
		m.dropWorktree(ctx, src, dst)
		return false
	}
	return true
}

// moveWorktree renames a worktree and points git at its new path, dropping it when git can't. `git worktree move`
// refuses worktrees of repositories with submodules, so it's a plain rename and `git worktree repair`.
func (m *Manager) moveWorktree(ctx context.Context, src, from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	if _, err := gitutil.Run(ctx, src, "worktree", "repair", to); err != nil {
		m.dropWorktree(ctx, src, to)
		return err
	}
	return nil
}

// dropWorktree removes a worktree, including one a crashed `git worktree add` left locked.
func (m *Manager) dropWorktree(ctx context.Context, src, p string) {
	if gitutil.IsRepo(src) {
		_, _ = gitutil.Run(ctx, src, "worktree", "remove", "--force", "--force", p)
	}
	_ = os.RemoveAll(p)
	if gitutil.IsRepo(src) {
		_, _ = gitutil.Run(ctx, src, "worktree", "prune")
	}
}
