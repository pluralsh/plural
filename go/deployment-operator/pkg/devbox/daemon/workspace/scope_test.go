package workspace

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/gittest"
)

func TestManagedWorkspaceChecksStoredRepositories(t *testing.T) {
	const repo = "https://git.example/team/main.git"
	home := t.TempDir()
	m := &Manager{opts: Options{Home: home}}
	dir := gittest.Repo(t, filepath.Join(home, "main"), map[string]string{"README": "task"})
	gittest.Git(t, dir, "remote", "add", "origin", repo)
	gittest.Git(t, dir, "worktree", "add", "--detach", filepath.Join(home, ".threads", "one", "main"))
	if err := m.CheckRepositoryScope(context.Background(), repo); err != nil {
		t.Fatalf("single repository with its linked worktree: %v", err)
	}
	second := filepath.Join(home, ".cache", "mirror.git")
	gittest.Git(t, home, "init", "--bare", second)
	gittest.Git(t, second, "remote", "add", "origin", "https://git.example/team/other.git")
	if err := m.CheckRepositoryScope(context.Background(), repo); err == nil {
		t.Fatal("expected out-of-scope bare repository to prevent admission")
	}
}
