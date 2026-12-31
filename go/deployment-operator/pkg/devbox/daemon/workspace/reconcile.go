package workspace

import (
	"context"
	"os"
	"path/filepath"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/gitutil"
)

// ReconcileWorktrees runs at boot, before threads or spares touch worktrees. It points git back at every worktree
// under ThreadsDir, since a crash between a spare's rename and its `git worktree repair` leaves git with the old
// path (and a later prune would then unregister the worktree). Then it removes the directories of threads known
// doesn't recognize: a crash or failed session/new after the worktrees were made, or threads a restored instance
// forgot. Their devbox/<id> branches stay, so committed work is still reachable. It returns the threads removed.
func (m *Manager) ReconcileWorktrees(ctx context.Context, known func(threadID string) bool) []string {
	byRepo := map[string][]string{}
	ids := m.threadIDs()
	for _, id := range append(ids, SparesDir) {
		for _, p := range m.ThreadWorktrees(id) {
			byRepo[filepath.Base(p)] = append(byRepo[filepath.Base(p)], p)
		}
	}
	for name, paths := range byRepo {
		src := filepath.Join(m.opts.Home, name)
		if !gitutil.IsRepo(src) {
			continue
		}
		if _, err := gitutil.Run(ctx, src, append([]string{"worktree", "repair"}, paths...)...); err != nil {
			m.log.Warn("repairing thread worktrees", "repo", name, "err", err)
		}
	}

	var removed []string
	for _, id := range ids {
		if known(id) {
			continue
		}
		for _, p := range m.ThreadWorktrees(id) {
			m.dropWorktree(ctx, filepath.Join(m.opts.Home, filepath.Base(p)), p)
		}
		if err := os.RemoveAll(filepath.Join(m.opts.Home, ThreadsDir, id)); err != nil {
			m.log.Warn("removing an orphaned thread directory", "thread", id, "err", err)
			continue
		}
		m.log.Info("removed the worktrees of a thread the daemon doesn't know", "thread", id)
		removed = append(removed, id)
	}
	return removed
}
