package devboxv1

import (
	"strings"

	"github.com/google/uuid"
)

// BranchPrefix starts the name of every branch a devbox makes.
const BranchPrefix = "devbox/"

// WorktreeBranch is the placeholder branch a thread's worktrees start on, before anyone knows what the thread will
// change. It's renamed to say what the change is before a pull request opens: by the daemon for the Create PR button,
// by the agent when it opens its own.
func WorktreeBranch(threadID string) string { return BranchPrefix + threadID }

// IsWorktreeBranch reports whether branch is still some thread's placeholder. Thread IDs are UUIDs; an agent run's
// devbox/run-<id> branch isn't a placeholder.
func IsWorktreeBranch(branch string) bool {
	id, ok := strings.CutPrefix(branch, BranchPrefix)
	return ok && len(id) == 36 && uuid.Validate(id) == nil
}
