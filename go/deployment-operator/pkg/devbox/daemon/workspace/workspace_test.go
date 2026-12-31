package workspace

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/gitutil"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/gittest"
)

func repo(name, remote string) RepoInfo {
	return RepoInfo{Checkout: &devboxv1.Checkout{Name: name, Path: "/home/dev/" + name, RemoteUrl: remote,
		DefaultBranch: "main", Branch: "main", HeadSha: "0123456789abcdef"}}
}

func TestProjectMDBlockAndStubs(t *testing.T) {
	user := "# Checkout service\n\nOur notes, written by hand.\n\n## Repositories\n\n### api\nThe API. Keep this text.\n\n## Runbook\nDon't touch.\n"
	doc := UpdateProjectMD(user, []RepoInfo{repo("api", "https://github.com/acme/api.git"), repo("web", "git@github.com:acme/web.git")})

	if strings.Count(doc, BlockEnd) != 1 || !strings.Contains(doc, BlockStart) {
		t.Fatalf("managed block missing:\n%s", doc)
	}
	if strings.Index(doc, BlockStart) < strings.Index(doc, "# Checkout service") {
		t.Fatal("block inserted above the H1")
	}
	for _, keep := range []string{"Our notes, written by hand.", "The API. Keep this text.", "## Runbook\nDon't touch.\n"} {
		if !strings.Contains(doc, keep) {
			t.Fatalf("user content %q lost:\n%s", keep, doc)
		}
	}
	if strings.Count(doc, "### api") != 1 {
		t.Fatalf("existing stub duplicated:\n%s", doc)
	}
	webStub := strings.Index(doc, "### web")
	if webStub < 0 || webStub > strings.Index(doc, "## Runbook") || webStub < strings.Index(doc, "### api") {
		t.Fatalf("web stub not appended at the end of ## Repositories:\n%s", doc)
	}
	if !strings.Contains(doc, "github.com/acme/web") || !strings.Contains(doc, "main @ 0123456") {
		t.Fatalf("table rows:\n%s", doc)
	}

	// Regeneration replaces only the block; a repo going away doesn't remove its prose.
	again := UpdateProjectMD(doc, []RepoInfo{repo("api", "https://github.com/acme/api.git")})
	if strings.Contains(between(again, BlockStart, BlockEnd), "web") {
		t.Fatalf("stale row kept:\n%s", again)
	}
	if !strings.Contains(again, "### web") || strings.Count(again, "### api") != 1 {
		t.Fatalf("stubs changed on regeneration:\n%s", again)
	}
	if UpdateProjectMD(again, []RepoInfo{repo("api", "https://github.com/acme/api.git")}) != again {
		t.Fatal("regeneration is not idempotent")
	}

	// No ## Repositories section: one is created.
	bare := UpdateProjectMD("# P\n\nhello\n", []RepoInfo{repo("api", "")})
	if !strings.Contains(bare, "\n## Repositories\n") || !strings.Contains(bare, "### api") {
		t.Fatalf("section not created:\n%s", bare)
	}
}

func between(s, a, b string) string {
	i, j := strings.Index(s, a), strings.Index(s, b)
	if i < 0 || j < i {
		return ""
	}
	return s[i:j]
}

func newWorkspace(t *testing.T) (*Manager, string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	home := t.TempDir()
	skel := t.TempDir()
	gittest.Write(t, skel, map[string]string{".bashrc": "# skel\n"})
	m, err := New(Options{Home: home, StateDir: filepath.Join(home, ".plural"), SkelDir: skel,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return m, home
}

// recordProgress collects what the hydration busy reason says at each OnProgress ("done" once it's gone).
func recordProgress(m *Manager) func() []string {
	var mu sync.Mutex
	var seen []string
	m.opts.OnProgress = func() {
		detail := "done"
		if rs := m.BusyReasons(); len(rs) == 1 && rs[0].GetTerminalId() == HydrationReasonID {
			detail = rs[0].GetDetail()
		}
		mu.Lock()
		defer mu.Unlock()
		if len(seen) == 0 || seen[len(seen)-1] != detail {
			seen = append(seen, detail)
		}
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// checkProgress requires seen to step through want in order, with every step's start and end and "done": clones
// finishing together can skip a count between.
func checkProgress(t *testing.T, seen []string, want ...string) {
	t.Helper()
	// only a count between a step's first and last can be skipped
	skippable := func(w string) bool {
		done, total, ok := strings.Cut(w[strings.LastIndex(w, " ")+1:], "/")
		return ok && done != "0" && done != total
	}
	i := 0
	for _, s := range seen {
		for i < len(want) && want[i] != s {
			if !skippable(want[i]) {
				t.Fatalf("progress %q skipped %q (want %q)", seen, want[i], want)
			}
			i++
		}
		if i == len(want) {
			t.Fatalf("progress %q, want %q", seen, want)
		}
		i++
	}
	if i != len(want) {
		t.Fatalf("progress %q stopped short of %q", seen, want)
	}
}

func TestHydrationReportsCloneProgress(t *testing.T) {
	m, _ := newWorkspace(t)
	seen := recordProgress(m)
	src := t.TempDir()
	api := gittest.Repo(t, filepath.Join(src, "acme", "api"), map[string]string{"main.go": "package main\n"})
	web := gittest.Repo(t, filepath.Join(src, "acme", "web"), map[string]string{"index.html": "<html>\n"})

	if err := m.Hydrate(context.Background(), "instance", []*devboxv1.RepositorySpec{{Url: api}, {Url: web}}); err != nil {
		t.Fatal(err)
	}
	checkProgress(t, seen(), "cloning repositories 0/2", "cloning repositories 1/2", "cloning repositories 2/2",
		"reading repositories 0/2", "reading repositories 1/2", "reading repositories 2/2", "done")
	if rs := m.BusyReasons(); len(rs) != 0 {
		t.Fatalf("still busy after hydrating: %v", rs)
	}
}

func TestHydrationPreparesSparesBeforeThreadsStart(t *testing.T) {
	m, home := newWorkspace(t)
	m.opts.Spawn = func(f func(context.Context)) { go f(context.Background()) }
	seen := recordProgress(m)
	src := t.TempDir()
	var repos []*devboxv1.RepositorySpec
	for _, name := range []string{"api", "web", "docs"} {
		repos = append(repos, &devboxv1.RepositorySpec{Url: gittest.Repo(t, filepath.Join(src, "acme", name), map[string]string{"README.md": name + "\n"})})
	}

	if err := m.Hydrate(context.Background(), "instance", repos); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api", "web", "docs"} {
		if !gitutil.IsRepo(filepath.Join(home, ThreadsDir, SparesDir, name)) {
			t.Errorf("no spare of %s once hydration ends", name)
		}
	}
	checkProgress(t, seen(), "cloning repositories 0/3", "cloning repositories 1/3", "cloning repositories 2/3", "cloning repositories 3/3",
		"reading repositories 0/3", "reading repositories 1/3", "reading repositories 2/3", "reading repositories 3/3",
		"preparing worktrees 0/3", "preparing worktrees 1/3", "preparing worktrees 2/3", "preparing worktrees 3/3", "done")
}

func TestHydrationCollision(t *testing.T) {
	m, home := newWorkspace(t)
	src := t.TempDir()
	acmeAPI := gittest.Repo(t, filepath.Join(src, "acme", "api"), map[string]string{"main.go": "package main\n"})
	otherAPI := gittest.Repo(t, filepath.Join(src, "other", "api"), map[string]string{"lib.go": "package lib\n"})
	acmeWeb := gittest.Repo(t, filepath.Join(src, "acme", "web"), map[string]string{"index.html": "<html>\n"})
	if err := os.MkdirAll(filepath.Join(home, "web"), 0o755); err != nil { // a plain directory, not a checkout
		t.Fatal(err)
	}

	err := m.Hydrate(context.Background(), "instance", []*devboxv1.RepositorySpec{{Url: acmeAPI}, {Url: otherAPI}, {Url: acmeWeb, Description: "The frontend"}})
	if err != nil {
		t.Fatal(err)
	}
	for dir, file := range map[string]string{"api": "main.go", "other-api": "lib.go", "acme-web": "index.html"} {
		if _, err := os.Stat(filepath.Join(home, dir, file)); err != nil {
			t.Errorf("%s not cloned into ~/%s: %v", file, dir, err)
		}
	}
	// Same remote again resolves to the existing checkout.
	if d, _ := m.DirFor(&devboxv1.RepositorySpec{Url: acmeAPI}); d != filepath.Join(home, "api") {
		t.Fatalf("same remote resolved to %s", d)
	}
	// A third repository named api gets a numbered directory.
	if d, _ := m.DirFor(&devboxv1.RepositorySpec{Url: "https://github.com/acme/api-fork/api"}); d != filepath.Join(home, "api-fork-api") {
		t.Fatalf("third api resolved to %s", d)
	}

	pm, err := os.ReadFile(m.ProjectMDPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"~/api", "~/other-api", "~/acme-web", "### other-api", "The frontend"} {
		if !strings.Contains(string(pm), name) {
			t.Errorf("Project.md missing %q:\n%s", name, pm)
		}
	}
	agents, err := os.ReadFile(filepath.Join(home, "AGENTS.md"))
	if err != nil || !strings.HasPrefix(string(agents), "# Plural DevBox") {
		t.Fatalf("AGENTS.md: %v", err)
	}
	for _, link := range []string{"CLAUDE.md", "GEMINI.md"} {
		if target, err := os.Readlink(filepath.Join(home, link)); err != nil || target != "AGENTS.md" {
			t.Errorf("%s -> %q (%v)", link, target, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".bashrc")); string(b) != "# skel\n" {
		t.Error("skeleton not applied")
	}

	// A restarted daemon doesn't clone again, and user edits to Project.md survive a refresh.
	edited := strings.Replace(string(pm), "### api\n", "### api\nHand-written notes.\n", 1)
	if err := os.WriteFile(m.ProjectMDPath(), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	m2, err := New(Options{Home: home, StateDir: filepath.Join(home, ".plural"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Hydrate(context.Background(), "instance", []*devboxv1.RepositorySpec{{Url: "/does/not/exist"}}); err != nil {
		t.Fatalf("second hydration cloned again: %v", err)
	}
	if pm2, _ := os.ReadFile(m.ProjectMDPath()); !strings.Contains(string(pm2), "Hand-written notes.") {
		t.Fatal("user edit lost on refresh")
	}
}

func TestWorktrees(t *testing.T) {
	m, home := newWorkspace(t)
	src := t.TempDir()
	a := gittest.Repo(t, filepath.Join(src, "acme", "api"), map[string]string{"a": "1\n"})
	b := gittest.Repo(t, filepath.Join(src, "acme", "web"), map[string]string{"b": "1\n"})
	if err := m.Hydrate(context.Background(), "instance", []*devboxv1.RepositorySpec{{Url: a}, {Url: b}}); err != nil {
		t.Fatal(err)
	}
	cwd, err := m.Worktrees("t1", []string{"api", "web"})
	if err != nil {
		t.Fatal(err)
	}
	if cwd != filepath.Join(home, ".threads", "t1") {
		t.Fatalf("cwd %s", cwd)
	}
	for _, r := range []string{"api", "web"} {
		out := gittest.Git(t, filepath.Join(cwd, r), "rev-parse", "--abbrev-ref", "HEAD")
		if strings.TrimSpace(out) != "devbox/t1" {
			t.Errorf("%s worktree on %q", r, out)
		}
	}
	if _, err := os.Lstat(filepath.Join(cwd, "Project.md")); err != nil {
		t.Error("Project.md not linked into the thread dir")
	}
	if got := m.ThreadWorktrees("t1"); len(got) != 2 {
		t.Fatalf("thread worktrees %v", got)
	}
	single, err := m.Worktrees("t2", []string{"api"})
	if err != nil || single != filepath.Join(home, ".threads", "t2", "api") {
		t.Fatalf("single-repo worktree cwd %s %v", single, err)
	}
	repeated, err := m.Worktrees("t3", []string{"api", "web", "api", "web", "api"})
	if err != nil || repeated != filepath.Join(home, ".threads", "t3") {
		t.Fatalf("repeated repos: cwd %s %v", repeated, err)
	}
	if got := m.ThreadWorktrees("t3"); len(got) != 2 {
		t.Fatalf("repeated repos made worktrees %v", got)
	}
}

func TestThreadsTakeSpareWorktrees(t *testing.T) {
	m, home := newWorkspace(t)
	m.opts.Spawn = func(f func(context.Context)) { f(context.Background()) }
	src := t.TempDir()
	api := gittest.Repo(t, filepath.Join(src, "acme", "api"), map[string]string{"main.go": "package main\n"})
	web := gittest.Repo(t, filepath.Join(src, "acme", "web"), map[string]string{"index.html": "<html>\n"})
	if err := m.Hydrate(context.Background(), "instance", []*devboxv1.RepositorySpec{{Url: api}, {Url: web}}); err != nil {
		t.Fatal(err)
	}
	m.FillSpares(context.Background())
	spare := filepath.Join(home, ThreadsDir, SparesDir)
	for _, name := range []string{"api", "web"} {
		if _, err := os.Stat(filepath.Join(spare, name, ".git")); err != nil {
			t.Fatalf("no spare worktree of %s: %v", name, err)
		}
	}
	if all := m.AllThreadWorktrees(); len(all) != 0 {
		t.Fatalf("spares listed as thread worktrees: %v", all)
	}
	for _, c := range m.List(context.Background(), true).GetCheckouts() {
		if c.GetWorktreeThreadId() != "" {
			t.Fatalf("spare listed as a checkout: %v", c)
		}
	}

	// the main checkout moves on after the spare was made; the thread starts from where it is now
	main := filepath.Join(home, "api")
	gittest.Write(t, main, map[string]string{"new.go": "package main\n"})
	gittest.Git(t, main, "add", "-A")
	gittest.Git(t, main, "commit", "--quiet", "-m", "after the spare")
	gittest.Write(t, spare, map[string]string{"api/marker": "taken\n"})

	if _, err := m.Worktrees("t1", []string{"api", "web"}); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(home, ThreadsDir, "t1", "api")
	if _, err := os.Stat(filepath.Join(wt, "marker")); err != nil {
		t.Fatal("the thread's worktree was checked out afresh rather than taken from the spare")
	}
	if _, err := os.Stat(filepath.Join(wt, "new.go")); err != nil {
		t.Fatal("the thread's worktree isn't at the main checkout's HEAD")
	}
	if b := strings.TrimSpace(gittest.Git(t, wt, "rev-parse", "--abbrev-ref", "HEAD")); b != devboxv1.WorktreeBranch("t1") {
		t.Fatalf("thread worktree on %q", b)
	}
	if !strings.Contains(gittest.Git(t, main, "worktree", "list"), filepath.Join(ThreadsDir, "t1", "api")) {
		t.Fatal("git lost track of the moved worktree")
	}
	if got := m.ThreadWorktrees("t1"); len(got) != 2 {
		t.Fatalf("thread worktrees %v", got)
	}
	if _, err := os.Stat(filepath.Join(spare, "api", "marker")); err == nil {
		t.Fatal("the spare wasn't replaced")
	} else if _, err := os.Stat(filepath.Join(spare, "api", "new.go")); err != nil {
		t.Fatal("no fresh spare of api after the thread took it")
	}

	// a thread whose branch already exists gets that branch
	gittest.Git(t, main, "branch", devboxv1.WorktreeBranch("t2"), "HEAD~1")
	if _, err := m.Worktrees("t2", []string{"api"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ThreadsDir, "t2", "api", "new.go")); err == nil {
		t.Fatal("existing thread branch not checked out")
	}
}

func TestReconcileWorktrees(t *testing.T) {
	m, home := newWorkspace(t)
	src := t.TempDir()
	api := gittest.Repo(t, filepath.Join(src, "acme", "api"), map[string]string{"main.go": "package main\n"})
	if err := m.Hydrate(context.Background(), "instance", []*devboxv1.RepositorySpec{{Url: api}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t1", "t2"} {
		if _, err := m.Worktrees(id, []string{"api"}); err != nil {
			t.Fatal(err)
		}
	}
	// a crash right after a spare's rename into t3, before `git worktree repair`
	m.FillSpares(context.Background())
	threads, main := filepath.Join(home, ThreadsDir), filepath.Join(home, "api")
	if err := os.MkdirAll(filepath.Join(threads, "t3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(threads, SparesDir, "api"), filepath.Join(threads, "t3", "api")); err != nil {
		t.Fatal(err)
	}

	removed := m.ReconcileWorktrees(context.Background(), func(id string) bool { return id != "t2" })
	if strings.Join(removed, ",") != "t2" {
		t.Fatalf("removed %v, want t2", removed)
	}
	if _, err := os.Stat(filepath.Join(threads, "t2")); !os.IsNotExist(err) {
		t.Fatalf("orphaned thread directory left: %v", err)
	}
	gittest.Git(t, main, "worktree", "prune")
	list := gittest.Git(t, main, "worktree", "list")
	if strings.Contains(list, filepath.Join(ThreadsDir, "t2")) {
		t.Fatalf("orphaned worktree still registered:\n%s", list)
	}
	for _, id := range []string{"t1", "t3"} {
		if !strings.Contains(list, filepath.Join(ThreadsDir, id, "api")) {
			t.Fatalf("%s's worktree unregistered after a prune:\n%s", id, list)
		}
	}
	if !strings.Contains(gittest.Git(t, main, "branch", "--list", devboxv1.WorktreeBranch("t2")), devboxv1.WorktreeBranch("t2")) {
		t.Fatal("the orphaned thread's branch was deleted")
	}
}

func TestManagedSnapshotBranch(t *testing.T) {
	for _, scenario := range []string{"new branch", "fast forward", "dirty", "diverged", "missing", "ordinary restore", "invalid branch"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			src := gittest.Repo(t, filepath.Join(t.TempDir(), "api"), map[string]string{"README": "main"})
			m, home := newWorkspace(t)
			if err := m.Hydrate(ctx, "source", []*devboxv1.RepositorySpec{{Url: src}}); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, "api")
			const branch = "feature/fix"
			spec := &devboxv1.RepositorySpec{Url: src, Branch: branch, ManagedGitUrl: "https://gateway.example/git"}
			gittest.Git(t, src, "switch", "-c", branch)
			gittest.Write(t, src, map[string]string{"README": "upstream"})
			gittest.Git(t, src, "commit", "-am", "after snapshot")
			wantBranch, wantFile, wantErr := "main", "main", true
			switch scenario {
			case "fast forward":
				gittest.Git(t, dir, "branch", branch)
				fallthrough
			case "new branch":
				wantBranch, wantFile, wantErr = branch, "upstream", false
			case "dirty":
				gittest.Write(t, dir, map[string]string{"README": "local"})
				wantFile = "local"
			case "diverged":
				gittest.Git(t, dir, "switch", "-c", branch)
				gittest.Write(t, dir, map[string]string{"README": "local"})
				gittest.Git(t, dir, "commit", "-am", "local commit")
				gittest.Git(t, dir, "switch", "main")
			case "missing":
				spec.Branch = "no-such-branch"
			case "ordinary restore":
				spec.ManagedGitUrl = ""
				wantErr = false
			case "invalid branch":
				spec.Branch = "--detach"
			}
			restored, err := New(m.opts)
			if err != nil {
				t.Fatal(err)
			}
			err = restored.Hydrate(ctx, "restored", []*devboxv1.RepositorySpec{spec})
			if (err != nil) != wantErr {
				t.Fatalf("hydrate error = %v, want error %v", err, wantErr)
			}
			if got := strings.TrimSpace(gittest.Git(t, dir, "branch", "--show-current")); got != wantBranch {
				t.Fatalf("branch = %q, want %q", got, wantBranch)
			}
			if got := readFile(t, filepath.Join(dir, "README")); got != wantFile {
				t.Fatalf("README = %q, want %q", got, wantFile)
			}
		})
	}
}

func TestManagedSnapshotKeepsWorkingBranchOnRestart(t *testing.T) {
	ctx := t.Context()
	src := gittest.Repo(t, filepath.Join(t.TempDir(), "api"), map[string]string{"README": "main"})
	m, home := newWorkspace(t)
	repos := []*devboxv1.RepositorySpec{{Url: src, Branch: "main", ManagedGitUrl: "https://gateway.example/git"}}
	boot := func(id string) {
		t.Helper()
		inst, err := New(m.opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := inst.Hydrate(ctx, id, repos); err != nil {
			t.Fatal(err)
		}
	}
	boot("first")
	dir := filepath.Join(home, "api")
	gittest.Git(t, dir, "switch", "-c", "local-work")
	boot("first")
	if got := strings.TrimSpace(gittest.Git(t, dir, "branch", "--show-current")); got != "local-work" {
		t.Fatalf("restart switched the working branch to %q", got)
	}
	boot("second")
	if got := strings.TrimSpace(gittest.Git(t, dir, "branch", "--show-current")); got != "main" {
		t.Fatalf("new instance retained the previous working branch %q", got)
	}
}

// The golden boot's clones are refetched when an instance first boots: a clean checkout fast-forwards or switches
// to the branch the instance asks for, and one with local changes is left alone.
func TestPrecloneRefetchedOnFirstBoot(t *testing.T) {
	src := t.TempDir()
	api := gittest.Repo(t, filepath.Join(src, "acme", "api"), map[string]string{"main.go": "package main\n"})
	web := gittest.Repo(t, filepath.Join(src, "acme", "web"), map[string]string{"index.html": "<html>\n"})
	gittest.Git(t, web, "branch", "next")
	cli := gittest.Repo(t, filepath.Join(src, "acme", "cli"), map[string]string{"cli.go": "package cli\n"})

	golden, home := newWorkspace(t)
	if err := golden.Preclone(context.Background(), []*devboxv1.RepositorySpec{{Url: api}, {Url: web}, {Url: cli}}); err != nil {
		t.Fatal(err)
	}
	if golden.Hydrated() {
		t.Fatal("a preclone hydrated the workspace; instances must still hydrate")
	}
	for _, dir := range []string{"api", "web", "cli"} {
		if !strings.Contains(between(readFile(t, golden.ProjectMDPath()), BlockStart, BlockEnd), "~/"+dir) {
			t.Errorf("Project.md doesn't list precloned ~/%s", dir)
		}
	}

	// the remotes move on after the revision is built
	gittest.Write(t, api, map[string]string{"new.go": "package main\n"})
	gittest.Git(t, api, "add", "-A")
	gittest.Git(t, api, "commit", "--quiet", "-m", "after golden")
	gittest.Write(t, cli, map[string]string{"cli.go": "package cli // upstream\n"})
	gittest.Git(t, cli, "commit", "--quiet", "-am", "upstream change")
	// and the box has a local change in cli
	gittest.Write(t, home, map[string]string{"cli/cli.go": "package cli // local\n"})

	inst, err := New(Options{Home: home, StateDir: filepath.Join(home, ".plural"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Hydrate(context.Background(), "instance", []*devboxv1.RepositorySpec{{Url: web, Branch: "next"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "api", "new.go")); err != nil {
		t.Errorf("precloned api wasn't fast-forwarded: %v", err)
	}
	if b := strings.TrimSpace(gittest.Git(t, filepath.Join(home, "web"), "rev-parse", "--abbrev-ref", "HEAD")); b != "next" {
		t.Errorf("precloned web is on %q, want the requested next", b)
	}
	if got := readFile(t, filepath.Join(home, "cli", "cli.go")); got != "package cli // local\n" {
		t.Errorf("a local change was overwritten: %q", got)
	}
	if !inst.Hydrated() {
		t.Error("the instance's hydration wasn't recorded")
	}
}

// Precloned repositories count as cloned while they're refetched, rather than all at once after, and each counts
// once though the clone pass that follows finds them in place too.
func TestRefetchedPreclonesReportProgressOnce(t *testing.T) {
	src := t.TempDir()
	var specs []*devboxv1.RepositorySpec
	for _, name := range []string{"api", "web", "cli"} {
		specs = append(specs, &devboxv1.RepositorySpec{Url: gittest.Repo(t, filepath.Join(src, "acme", name), map[string]string{"f": name + "\n"})})
	}
	golden, home := newWorkspace(t)
	if err := golden.Preclone(context.Background(), specs); err != nil {
		t.Fatal(err)
	}
	inst, err := New(Options{Home: home, StateDir: filepath.Join(home, ".plural"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	seen := recordProgress(inst)
	if err := inst.Hydrate(context.Background(), "instance", specs); err != nil {
		t.Fatal(err)
	}
	checkProgress(t, seen(), "cloning repositories 0/3", "cloning repositories 1/3", "cloning repositories 2/3", "cloning repositories 3/3",
		"reading repositories 0/3", "reading repositories 1/3", "reading repositories 2/3", "reading repositories 3/3", "done")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A box restored from a snapshot can hydrate before its network is back: clones that couldn't reach the remote
// aren't recorded as done, so the next boot retries them and clears the condition.
func TestHydrationRetriesUnreachableClones(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	home := t.TempDir()
	remote := filepath.Join(t.TempDir(), "acme", "api")
	type cond struct {
		msg    string
		active bool
	}
	var conds []cond
	open := func() *Manager {
		m, err := New(Options{Home: home, StateDir: filepath.Join(home, ".plural"), CloneRetry: -1,
			Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
			Condition: func(_, _, msg string, active bool) { conds = append(conds, cond{msg, active}) }})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	repos := []*devboxv1.RepositorySpec{{Url: remote}}

	if err := open().Hydrate(context.Background(), "instance", repos); err == nil {
		t.Fatal("hydrating from a missing remote should fail")
	}
	if len(conds) != 1 || !conds[0].active {
		t.Fatalf("conditions = %v, want one active failure", conds)
	}
	m := open()
	if m.Hydrated() {
		t.Fatal("a failed clone was recorded as hydrated")
	}

	gittest.Repo(t, remote, map[string]string{"main.go": "package main\n"})
	if err := m.Hydrate(context.Background(), "instance", repos); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "api", "main.go")); err != nil {
		t.Fatalf("not cloned on the next boot: %v", err)
	}
	if last := conds[len(conds)-1]; last.active {
		t.Errorf("conditions = %v, want the failure cleared", conds)
	}
	if !open().Hydrated() {
		t.Error("a finished hydration wasn't recorded")
	}
}
