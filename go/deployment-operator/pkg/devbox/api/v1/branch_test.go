package devboxv1

import "testing"

func TestIsWorktreeBranch(t *testing.T) {
	const id = "fa7ce1ec-15c6-4844-b3ec-14af870f3e95"
	for branch, want := range map[string]bool{
		WorktreeBranch(id):            true,
		"devbox/run-" + id:            false,
		"devbox/use-plural-go-module": false,
		"devbox/" + id + "-fix":       false,
		id:                            false,
		"devbox/":                     false,
		"main":                        false,
	} {
		if got := IsWorktreeBranch(branch); got != want {
			t.Errorf("IsWorktreeBranch(%q) = %v, want %v", branch, got, want)
		}
	}
}
