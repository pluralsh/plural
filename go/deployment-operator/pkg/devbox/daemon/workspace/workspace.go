// Package workspace hydrates and maintains the multi-repo home directory (DBX-44, section 4.2b): skeleton files,
// repository clones with the naming rule, the home instruction file, Project.md's managed table and stubs,
// AddRepository, per-thread worktrees, and uploaded git bundles.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/derr"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/gitutil"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/fsutil"
)

const (
	// ProjectMD is the cross-repo map's file name in the home directory.
	ProjectMD = "Project.md"
	// ThreadsDir holds per-thread worktrees.
	ThreadsDir = ".threads"
	// rescanEvery catches changes the top-level watch can't see (a clone finishing, a branch switch).
	rescanEvery = 30 * time.Second
	// debounce coalesces top-level filesystem events.
	debounce = 2 * time.Second
	// DefaultCloneRetry is how long hydration keeps retrying clones that can't reach their remote.
	DefaultCloneRetry = 3 * time.Minute
	// DefaultPrecloneRetry is how long the golden boot keeps retrying clones that fail for any reason: egress may
	// not know the golden actor yet when it first boots.
	DefaultPrecloneRetry = 5 * time.Minute
	cloneBackoff         = time.Second
	maxCloneBackoff      = 20 * time.Second
	// refetchTimeout bounds each git command refreshing a precloned repository on an instance's first boot.
	refetchTimeout = 5 * time.Minute
	// worktreeParallelism bounds the concurrent checkouts when a thread gets worktrees of many repositories.
	worktreeParallelism = 4
)

// Options configure a Manager.
type Options struct {
	Home     string
	StateDir string
	// SkelDir is copied into the home directory on first boot without overwriting (/etc/devbox/skel).
	SkelDir string
	Log     *slog.Logger
	// Condition reports a daemon condition (hydration failures).
	Condition func(typ, severity, msg string, active bool)
	// OnChange is called after the checkout list changed.
	OnChange func()
	// OnProgress is called when first-boot cloning starts, clones another repository, or ends (BusyReasons).
	OnProgress func()
	// CloneRetry bounds how long hydration retries clones that can't reach their remote (DefaultCloneRetry when
	// zero, none when negative).
	CloneRetry time.Duration
	// PrecloneRetry bounds how long Preclone retries failed clones (DefaultPrecloneRetry when zero, none when
	// negative).
	PrecloneRetry time.Duration
	// Resources reports the box's size for AGENTS.md (DetectResources when nil).
	Resources func() Resources
	// Spawn runs background work until shutdown: refilling spare worktrees after a thread takes them. Nil
	// disables the spares.
	Spawn func(func(ctx context.Context))
}

type repoRecord struct {
	URL         string `json:"url"`
	Dir         string `json:"dir"`
	Branch      string `json:"branch,omitempty"`
	Description string `json:"description,omitempty"`
	// Precloned marks a clone made by the golden boot, which instances refetch when they first boot.
	Precloned bool `json:"precloned,omitempty"`
}

type state struct {
	Hydrated   bool      `json:"hydrated"`
	HydratedAt time.Time `json:"hydratedAt,omitempty"`
	// A managed run can switch to its own working branch. Do not select its starting branch again on restart.
	ManagedInstanceID string `json:"managedInstanceId,omitempty"`
	// ClonesFailed records a hydration that left clones behind, so the boot that finishes them clears the condition.
	ClonesFailed bool              `json:"clonesFailed,omitempty"`
	SkelApplied  bool              `json:"skelApplied"`
	Repos        []repoRecord      `json:"repos,omitempty"`
	AddKeys      map[string]string `json:"addKeys,omitempty"`
}

// Manager maintains the workspace.
type Manager struct {
	opts Options
	log  *slog.Logger

	mu        sync.Mutex
	st        state
	checkouts []*devboxv1.Checkout
	hydrated  bool
	// cloneMu guards choosing clone directories and inflight, the clones running by directory.
	cloneMu  sync.Mutex
	inflight map[string]inflightClone
	// hydration is a first boot's progress (cloning, then preparing worktrees), while it runs.
	hydration *hydrationProgress
	// fillMu serializes FillSpares; fillAgain asks the running fill for another pass.
	fillMu    sync.Mutex
	fillAgain atomic.Bool
}

type inflightClone struct {
	url  string
	done chan struct{}
}

// hydrationProgress is a first boot's step ("cloning repositories", "reading repositories", then "preparing
// worktrees") and how far it got. counted holds what's been counted in the step, so a repository refetched and
// then found already cloned counts once.
type hydrationProgress struct {
	step        string
	done, total int
	counted     map[string]bool
}

// HydrationReasonID is the terminal_id of the busy reason a first boot reports until threads can start: clients
// match it to show the progress in its detail ("cloning repositories <done>/<total>", then "preparing worktrees
// <done>/<total>"; "reading repositories <done>/<total>" in between).
const HydrationReasonID = "workspace-hydration"

const (
	stepCloning   = "cloning repositories"
	stepReading   = "reading repositories"
	stepWorktrees = "preparing worktrees"
)

// scanParallelism bounds the checkouts a scan inspects at once: each runs several git commands, one a status.
const scanParallelism = 8

// cloneParallelism bounds the clones a first boot runs at once.
const cloneParallelism = 8

// BusyReasons reports a first boot's hydration, which keeps the box awake and tells clients how far it got.
func (m *Manager) BusyReasons() []*devboxv1.BusyReason {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hydration == nil {
		return nil
	}
	return []*devboxv1.BusyReason{{Kind: devboxv1.BusyReasonKind_BUSY_REASON_KIND_PROCESS_ACTIVITY, TerminalId: HydrationReasonID,
		Detail: fmt.Sprintf("%s %d/%d", m.hydration.step, m.hydration.done, m.hydration.total)}}
}

func (m *Manager) setHydration(p *hydrationProgress) {
	m.mu.Lock()
	m.hydration = p
	m.mu.Unlock()
	m.progress()
}

// stepDone counts one more item of step, when it's the hydration's current one.
func (m *Manager) stepDone(step string) {
	m.stepDoneOnce(step, "")
}

// stepDoneOnce counts key as done in step, when it's the hydration's current one, unless it was already: an empty
// key always counts.
func (m *Manager) stepDoneOnce(step, key string) {
	m.mu.Lock()
	h := m.hydration
	counted := h != nil && h.step == step && (key == "" || !h.counted[key])
	if counted {
		h.done++
		if key != "" {
			if h.counted == nil {
				h.counted = map[string]bool{}
			}
			h.counted[key] = true
		}
	}
	m.mu.Unlock()
	if counted {
		m.progress()
	}
}

func (m *Manager) progress() {
	if m.opts.OnProgress != nil {
		m.opts.OnProgress()
	}
}

// New returns a Manager and loads the recorded workspace state.
func New(opts Options) (*Manager, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.CloneRetry == 0 {
		opts.CloneRetry = DefaultCloneRetry
	}
	if opts.PrecloneRetry == 0 {
		opts.PrecloneRetry = DefaultPrecloneRetry
	}
	m := &Manager{opts: opts, log: opts.Log.With("component", "workspace")}
	if _, err := fsutil.ReadJSON(m.statePath(), &m.st); err != nil {
		return nil, err
	}
	m.hydrated = m.st.Hydrated
	return m, nil
}

func (m *Manager) statePath() string { return filepath.Join(m.opts.StateDir, "workspace.json") }

func (m *Manager) saveLocked() error { return fsutil.WriteJSON(m.statePath(), m.st, 0o600) }

func (m *Manager) condition(typ, severity, msg string, active bool) {
	if m.opts.Condition != nil {
		m.opts.Condition(typ, severity, msg, active)
	}
}

// Hydrated reports whether the workspace was hydrated (on this or a previous boot, including a snapshot's).
func (m *Manager) Hydrated() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hydrated
}

// ProjectMDPath is the absolute path of Project.md.
func (m *Manager) ProjectMDPath() string { return filepath.Join(m.opts.Home, ProjectMD) }

// ApplySkel copies the image skeleton into the home directory once, without overwriting existing files.
func (m *Manager) ApplySkel() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.st.SkelApplied || m.opts.SkelDir == "" {
		return nil
	}
	if _, err := os.Stat(m.opts.SkelDir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	n, err := fsutil.CopyTreeNoClobber(m.opts.SkelDir, m.opts.Home)
	if err != nil {
		return err
	}
	m.log.Info("applied home skeleton", "files", n)
	m.st.SkelApplied = true
	return m.saveLocked()
}

// WriteInstructions writes ~/AGENTS.md, with the box's current resources, and links ~/CLAUDE.md and ~/GEMINI.md
// to it. Existing regular files are left alone (the user owns them).
func (m *Manager) WriteInstructions() error {
	path := filepath.Join(m.opts.Home, "AGENTS.md")
	cur, err := os.ReadFile(path)
	if err != nil || strings.HasPrefix(string(cur), "# Plural DevBox\n") {
		resources := m.opts.Resources
		if resources == nil {
			resources = func() Resources { return DetectResources(m.opts.Home) }
		}
		if next := RenderAgentsMD(resources()); string(cur) != next {
			if err := fsutil.WriteFileAtomic(path, []byte(next), 0o644); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{"CLAUDE.md", "GEMINI.md"} {
		if err := linkIfAbsent(filepath.Join(m.opts.Home, name), "AGENTS.md"); err != nil {
			return err
		}
	}
	return nil
}

func linkIfAbsent(link, target string) error {
	if fi, err := os.Lstat(link); err == nil {
		if fi.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		if cur, _ := os.Readlink(link); cur == target {
			return nil
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	}
	return os.Symlink(target, link)
}

// RepoName returns owner and repo from a clone URL.
func RepoName(raw string) (owner, repo string) {
	s := strings.TrimSpace(raw)
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		s = u.Path
	} else if i := strings.Index(s, ":"); i > 0 {
		s = s[i+1:]
	}
	s = strings.Trim(strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git"), "/")
	parts := strings.Split(s, "/")
	repo = parts[len(parts)-1]
	if len(parts) >= 2 {
		owner = parts[len(parts)-2]
	}
	return owner, repo
}

// SameRemote compares clone URLs ignoring scheme, credentials, case of the host and a .git suffix.
func SameRemote(a, b string) bool {
	return strings.EqualFold(displayRemote(a), displayRemote(b))
}

// DirFor applies the naming rule: ~/<repo>, or ~/<owner>-<repo> when ~/<repo> is another repository's.
func (m *Manager) DirFor(spec *devboxv1.RepositorySpec) (string, error) {
	if d := spec.GetDirectory(); d != "" {
		if strings.Contains(d, "/") || strings.HasPrefix(d, ".") {
			return "", derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "directory must be a plain name under ~", nil)
		}
		return filepath.Join(m.opts.Home, d), nil
	}
	owner, repo := RepoName(spec.GetUrl())
	if repo == "" {
		return "", derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "can't derive a name from "+spec.GetUrl(), nil)
	}
	candidates := []string{repo}
	if owner != "" {
		candidates = append(candidates, owner+"-"+repo)
	}
	for _, name := range candidates {
		dir := filepath.Join(m.opts.Home, name)
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			return dir, nil
		}
		if gitutil.IsRepo(dir) {
			remote, _ := gitutil.OriginURL(context.Background(), dir)
			if SameRemote(strings.TrimSpace(remote), spec.GetUrl()) {
				return dir, nil
			}
		}
	}
	for i := 2; ; i++ {
		dir := filepath.Join(m.opts.Home, fmt.Sprintf("%s-%s-%d", owner, repo, i))
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			return dir, nil
		}
	}
}

// Clone clones a repository into its directory (idempotent when it's already there).
func (m *Manager) Clone(ctx context.Context, spec *devboxv1.RepositorySpec) (string, error) {
	return m.clone(ctx, spec, false)
}

// clone is Clone; a preclone has no per-command timeout (the golden boot's deadline bounds it) and is recorded as
// precloned.
func (m *Manager) clone(ctx context.Context, spec *devboxv1.RepositorySpec, preclone bool) (string, error) {
	dir, done, err := m.claimCloneDir(ctx, spec)
	return m.cloneInto(ctx, spec, preclone, dir, done, err)
}

// cloneInto finishes a clone claimCloneDir claimed.
func (m *Manager) cloneInto(ctx context.Context, spec *devboxv1.RepositorySpec, preclone bool, dir string, done chan struct{}, err error) (string, error) {
	if err != nil || done == nil {
		if err == nil && preclone {
			err = m.markPrecloned(spec, dir)
		}
		return dir, err
	}
	defer func() {
		m.cloneMu.Lock()
		delete(m.inflight, dir)
		m.cloneMu.Unlock()
		close(done)
	}()
	args := gitutil.Checkout("clone", "--quiet")
	if spec.GetBranch() != "" {
		args = append(args, "--branch", spec.GetBranch())
	}
	args = append(args, "--", spec.GetUrl(), dir)
	run := gitutil.Run
	if preclone {
		run = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
			return gitutil.RunTimeout(ctx, 0, dir, args...)
		}
	}
	if _, err := run(ctx, m.opts.Home, args...); err != nil {
		_ = os.RemoveAll(dir)
		var ge *gitutil.Error
		if errors.As(err, &ge) && (strings.Contains(ge.Stderr, "403") || strings.Contains(strings.ToLower(ge.Stderr), "forbidden")) {
			return "", derr.New(codes.PermissionDenied, devboxv1.ErrorReason_ERROR_REASON_REPOSITORY_NOT_ALLOWED, "repository is not allowlisted: "+spec.GetUrl(), map[string]string{"url": spec.GetUrl()})
		}
		return "", derr.New(codes.Unavailable, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, err.Error(), map[string]string{"url": spec.GetUrl()})
	}
	m.mu.Lock()
	m.st.Repos = append(m.st.Repos, repoRecord{URL: spec.GetUrl(), Dir: filepath.Base(dir), Branch: spec.GetBranch(),
		Description: spec.GetDescription(), Precloned: preclone})
	err = m.saveLocked()
	m.mu.Unlock()
	return dir, err
}

// claimCloneDir picks the repository's directory and reserves it (empty, which git clones into) for the caller
// to clone into, closing done once it has. Choosing names is serialized, since they're picked by what's on disk,
// but clones run in parallel; one of the same remote or directory already running is waited for. A nil done
// means the checkout is already there.
func (m *Manager) claimCloneDir(ctx context.Context, spec *devboxv1.RepositorySpec) (string, chan struct{}, error) {
	for {
		m.cloneMu.Lock()
		var wait chan struct{}
		for _, c := range m.inflight {
			if SameRemote(c.url, spec.GetUrl()) {
				wait = c.done
			}
		}
		dir := ""
		if wait == nil {
			var err error
			if dir, err = m.DirFor(spec); err != nil {
				m.cloneMu.Unlock()
				return "", nil, err
			}
			if c, ok := m.inflight[dir]; ok {
				wait = c.done
			}
		}
		if wait != nil {
			m.cloneMu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return "", nil, ctx.Err()
			}
		}
		done, err := m.reserveCloneDirLocked(spec, dir)
		m.cloneMu.Unlock()
		if err != nil {
			return "", nil, err
		}
		return dir, done, nil
	}
}

func (m *Manager) reserveCloneDirLocked(spec *devboxv1.RepositorySpec, dir string) (chan struct{}, error) {
	if gitutil.IsRepo(dir) {
		return nil, nil
	}
	if _, err := os.Stat(dir); err == nil {
		return nil, derr.New(codes.AlreadyExists, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, dir+" exists and is not a git checkout", nil)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	if m.inflight == nil {
		m.inflight = map[string]inflightClone{}
	}
	done := make(chan struct{})
	m.inflight[dir] = inflightClone{url: spec.GetUrl(), done: done}
	return done, nil
}

// markPrecloned records a checkout the golden boot found already in place (from the image's skeleton, or an
// earlier attempt) as precloned.
func (m *Manager) markPrecloned(spec *devboxv1.RepositorySpec, dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := filepath.Base(dir)
	for i, r := range m.st.Repos {
		if r.Dir == name {
			if r.Precloned {
				return nil
			}
			m.st.Repos[i].Precloned = true
			return m.saveLocked()
		}
	}
	m.st.Repos = append(m.st.Repos, repoRecord{URL: spec.GetUrl(), Dir: name, Branch: spec.GetBranch(),
		Description: spec.GetDescription(), Precloned: true})
	return m.saveLocked()
}

// Hydrate prepares the workspace at boot: skeleton, instructions, clones (first boot only: a snapshot's
// workspace is already hydrated, and the golden boot's clones are refetched instead), and Project.md.
func (m *Manager) Hydrate(ctx context.Context, instanceID string, repos []*devboxv1.RepositorySpec) error {
	if err := m.ApplySkel(); err != nil {
		m.log.Warn("apply skeleton", "err", err)
	}
	if err := m.WriteInstructions(); err != nil {
		m.log.Warn("write AGENTS.md", "err", err)
	}
	m.mu.Lock()
	already := m.st.Hydrated
	managedRestart := m.st.ManagedInstanceID == instanceID
	m.mu.Unlock()
	var errs []error
	if !already {
		m.setHydration(&hydrationProgress{step: stepCloning, total: len(repos)})
		defer m.setHydration(nil)
		m.refetch(ctx, repos)
		failed, transient := m.cloneAll(ctx, repos, false)
		for _, r := range repos {
			if err, ok := failed[r]; ok {
				errs = append(errs, err)
				m.condition("workspace_hydration_failed", "warning", fmt.Sprintf("clone %s: %v", r.GetUrl(), err), true)
			}
		}
		m.mu.Lock()
		if len(failed) == 0 && m.st.ClonesFailed {
			m.condition("workspace_hydration_failed", "warning", "", false)
		}
		m.st.ClonesFailed = len(failed) > 0
		// a clone that never reached the remote is retried on the next boot rather than given up on
		if !transient {
			m.st.Hydrated = true
			m.st.HydratedAt = time.Now()
		}
		_ = m.saveLocked()
		m.mu.Unlock()
	}
	for _, repo := range repos {
		if repo.GetManagedGitUrl() == "" {
			continue
		}
		dir, err := m.DirFor(repo)
		if err == nil {
			// Pin the repository, replacing any push URLs inherited from a snapshot.
			// The daemon's git config rewrites this URL to the current run's gateway.
			// A regular instance restored from this home uses the upstream again.
			_, err = gitutil.Run(ctx, dir, "config", "--replace-all", "remote.origin.pushurl", repo.GetUrl())
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("configuring managed push for %s: %w", repo.GetUrl(), err))
			continue
		}
		if managedRestart || repo.GetBranch() == "" {
			continue
		}
		if already {
			if err := switchSnapshotBranch(ctx, dir, repo.GetBranch()); err != nil {
				errs = append(errs, fmt.Errorf("selecting snapshot branch %q: %w", repo.GetBranch(), err))
				continue
			}
		}
		m.mu.Lock()
		m.st.ManagedInstanceID = instanceID
		err = m.saveLocked()
		m.mu.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
	}
	if !already {
		m.setHydration(&hydrationProgress{step: stepReading, total: m.repoDirs()})
	}
	if err := m.Refresh(ctx); err != nil {
		errs = append(errs, err)
	}
	if !already && m.opts.Spawn != nil {
		// the first thread takes these instead of checking every repository out itself, so threads wait for them
		m.setHydration(&hydrationProgress{step: stepWorktrees, total: m.missingSpares()})
		m.FillSpares(ctx)
	}
	m.mu.Lock()
	m.hydrated = true
	m.mu.Unlock()
	return errors.Join(errs...)
}

// A restored snapshot already has a checkout, but it may predate the requested branch.
func switchSnapshotBranch(ctx context.Context, dir, branch string) error {
	head, err := gitutil.Run(ctx, dir, "branch", "--show-current")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(head)) == branch {
		return nil
	}
	if name, err := gitutil.Run(ctx, dir, "check-ref-format", "--branch", branch); err != nil || strings.TrimSpace(string(name)) != branch {
		return errors.New("invalid branch name")
	}
	status, err := gitutil.Run(ctx, dir, "status", "--porcelain")
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return errors.New("snapshot checkout has local changes")
	}
	// Fetching directly into a local branch without force refuses divergent history
	// and branches in use by another worktree. A failed fetch must not select a stale ref.
	ref := "refs/heads/" + branch
	if _, err := gitutil.RunTimeout(ctx, refetchTimeout, dir, "fetch", "--quiet", "--no-tags", "origin", ref+":"+ref); err != nil {
		return err
	}
	_, err = gitutil.Run(ctx, dir, gitutil.Checkout("switch", "--quiet", "--no-guess", "--no-overwrite-ignore", branch)...)
	return err
}

// Preclone clones the golden boot's repositories, retrying any failure for up to PrecloneRetry, and records them
// as precloned without hydrating the workspace: each instance still hydrates on its first boot.
func (m *Manager) Preclone(ctx context.Context, repos []*devboxv1.RepositorySpec) error {
	failed, _ := m.cloneAll(ctx, repos, true)
	var errs []error
	for _, r := range repos {
		if err, ok := failed[r]; ok {
			errs = append(errs, fmt.Errorf("clone %s: %w", r.GetUrl(), err))
		}
	}
	if err := m.Refresh(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// refetch brings the golden boot's clones up to date on an instance's first boot, since their remotes have moved
// on since the revision was built: each is fetched, switched to the branch the instance asks for when that's
// another, and fast-forwarded. Checkouts with local changes or diverged branches, and remotes egress won't reach
// for this instance, are left as the golden boot made them.
func (m *Manager) refetch(ctx context.Context, repos []*devboxv1.RepositorySpec) {
	m.mu.Lock()
	var precloned []repoRecord
	for _, r := range m.st.Repos {
		if r.Precloned {
			precloned = append(precloned, r)
		}
	}
	m.mu.Unlock()
	var g errgroup.Group
	g.SetLimit(cloneParallelism)
	for _, r := range precloned {
		g.Go(func() error {
			m.refetchOne(ctx, repos, r)
			return nil
		})
	}
	_ = g.Wait()
}

func (m *Manager) refetchOne(ctx context.Context, repos []*devboxv1.RepositorySpec, r repoRecord) {
	dir := filepath.Join(m.opts.Home, r.Dir)
	if !gitutil.IsRepo(dir) {
		return
	}
	log := m.log.With("repo", r.Dir)
	for _, spec := range repos {
		if SameRemote(spec.GetUrl(), r.URL) {
			// counted however this ends, since the repository is in place either way; the clone pass after only
			// checks that, and counts what's left (by directory, so nothing twice)
			defer m.stepDoneOnce(stepCloning, dir)
			break
		}
	}
	if _, err := gitutil.RunTimeout(ctx, refetchTimeout, dir, "fetch", "--quiet", "--prune", "origin"); err != nil {
		log.Warn("refetching precloned repository; keeping the golden boot's checkout", "err", err)
		return
	}
	if out, err := gitutil.Run(ctx, dir, "status", "--porcelain", "--untracked-files=no"); err != nil || len(strings.TrimSpace(string(out))) > 0 {
		log.Info("precloned repository has local changes; leaving its checkout alone")
		return
	}
	branch := r.Branch
	for _, spec := range repos {
		if SameRemote(spec.GetUrl(), r.URL) && spec.GetBranch() != "" {
			branch = spec.GetBranch()
		}
	}
	out, _ := gitutil.Run(ctx, dir, "symbolic-ref", "--short", "-q", "HEAD")
	current := strings.TrimSpace(string(out))
	if branch != "" && branch != current {
		if _, err := gitutil.Run(ctx, dir, gitutil.Checkout("checkout", "--quiet", branch)...); err != nil {
			log.Warn("switching precloned repository to the requested branch", "branch", branch, "err", err)
			return
		}
		current = branch
	}
	if current == "" {
		return
	}
	if _, err := gitutil.Run(ctx, dir, gitutil.Checkout("merge", "--ff-only", "--quiet", "@{upstream}")...); err != nil {
		log.Warn("fast-forwarding precloned repository", "branch", current, "err", err)
	}
}

// cloneAll clones every repository, retrying ones that couldn't reach the remote with backoff for up to
// CloneRetry: a box restored from a snapshot can run this before its network (DNS first) is back. A preclone
// retries every failure, for up to PrecloneRetry. It returns the clones that still failed and whether any of
// those failures may yet clear.
func (m *Manager) cloneAll(ctx context.Context, repos []*devboxv1.RepositorySpec, preclone bool) (map[*devboxv1.RepositorySpec]error, bool) {
	window := m.opts.CloneRetry
	if preclone {
		window = m.opts.PrecloneRetry
	}
	deadline := time.Now().Add(window)
	backoff := cloneBackoff
	pending := repos
	failed := map[*devboxv1.RepositorySpec]error{}
	for {
		var retry []*devboxv1.RepositorySpec
		var mu sync.Mutex
		var g errgroup.Group
		g.SetLimit(cloneParallelism)
		for _, r := range pending {
			// directories are claimed in order, so of two repositories with one name the first gets it
			dir, done, err := m.claimCloneDir(ctx, r)
			g.Go(func() error {
				cloned, err := m.cloneInto(ctx, r, preclone, dir, done, err)
				if err == nil {
					m.stepDoneOnce(stepCloning, cloned)
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					delete(failed, r)
				case derr.Code(err) == codes.Unavailable ||
					preclone && derr.Code(err) != codes.InvalidArgument && derr.Code(err) != codes.AlreadyExists:
					failed[r] = err
					retry = append(retry, r)
				default:
					failed[r] = err
				}
				return nil
			})
		}
		_ = g.Wait()
		if len(retry) == 0 || !time.Now().Add(backoff).Before(deadline) {
			return failed, len(retry) > 0
		}
		m.log.Info("retrying clones", "repos", len(retry), "in", backoff.String(), "err", failed[retry[0]])
		select {
		case <-ctx.Done():
			return failed, true
		case <-time.After(backoff):
		}
		pending = retry
		backoff = min(backoff*2, maxCloneBackoff)
	}
}

// scan lists checkouts directly under the home directory, inspecting up to scanParallelism at once: one at a time,
// the git commands each runs (a status among them) added seconds to a first boot.
func (m *Manager) scan(ctx context.Context) []*devboxv1.Checkout {
	names := m.checkoutDirs()
	dirs := make([]string, 0, len(names))
	for _, name := range names {
		dirs = append(dirs, filepath.Join(m.opts.Home, name))
	}
	found := make([]*devboxv1.Checkout, len(dirs))
	var g errgroup.Group
	g.SetLimit(scanParallelism)
	for i, dir := range dirs {
		g.Go(func() error {
			if c, err := gitutil.Inspect(ctx, dir); err == nil {
				found[i] = c
			}
			m.stepDone(stepReading)
			return nil
		})
	}
	_ = g.Wait()
	out := make([]*devboxv1.Checkout, 0, len(found))
	for _, c := range found {
		if c != nil {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetName() < out[j].GetName() })
	return out
}

// checkoutDirs names the git checkouts directly under the home directory.
func (m *Manager) checkoutDirs() []string {
	des, err := os.ReadDir(m.opts.Home)
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range des {
		if de.IsDir() && !strings.HasPrefix(de.Name(), ".") && gitutil.IsRepo(filepath.Join(m.opts.Home, de.Name())) {
			out = append(out, de.Name())
		}
	}
	return out
}

// repoDirs counts the checkouts a scan inspects, the total of the "reading repositories" step.
func (m *Manager) repoDirs() int { return len(m.checkoutDirs()) }

func (m *Manager) description(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.st.Repos {
		if r.Dir == name {
			return r.Description
		}
	}
	return ""
}

// Refresh rescans checkouts and regenerates Project.md's managed table and stubs.
func (m *Manager) Refresh(ctx context.Context) error {
	cs := m.scan(ctx)
	m.mu.Lock()
	changed := !sameCheckouts(m.checkouts, cs)
	m.checkouts = cs
	m.mu.Unlock()
	infos := make([]RepoInfo, 0, len(cs))
	for _, c := range cs {
		infos = append(infos, RepoInfo{Checkout: c, Description: m.description(c.GetName())})
	}
	path := m.ProjectMDPath()
	cur, err := os.ReadFile(path)
	var next string
	switch {
	case os.IsNotExist(err):
		next = NewProjectMD(infos)
	case err != nil:
		return err
	default:
		next = UpdateProjectMD(string(cur), infos)
	}
	if next != string(cur) {
		if err := fsutil.WriteFileAtomic(path, []byte(next), 0o644); err != nil {
			return err
		}
	}
	if changed && m.opts.OnChange != nil {
		m.opts.OnChange()
	}
	return nil
}

func sameCheckouts(a, b []*devboxv1.Checkout) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].GetPath() != b[i].GetPath() || a[i].GetHeadSha() != b[i].GetHeadSha() || a[i].GetBranch() != b[i].GetBranch() ||
			a[i].GetDirty() != b[i].GetDirty() || a[i].GetRemoteUrl() != b[i].GetRemoteUrl() {
			return false
		}
	}
	return true
}

// Watch keeps Project.md current: a watch on the home directory's top level, debounced, plus a periodic rescan.
func (m *Manager) Watch(ctx context.Context) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		m.log.Warn("home watch unavailable", "err", err)
	} else {
		defer w.Close()
		if err := w.Add(m.opts.Home); err != nil {
			m.log.Warn("home watch unavailable", "err", err)
		}
	}
	var events <-chan fsnotify.Event
	if w != nil {
		events = w.Events
	}
	tick := time.NewTicker(rescanEvery)
	defer tick.Stop()
	var fire <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			base := filepath.Base(ev.Name)
			if strings.HasPrefix(base, ".") || base == ProjectMD {
				continue
			}
			if ev.Has(fsnotify.Create) || ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
				fire = time.After(debounce)
			}
		case <-fire:
			fire = nil
			if err := m.Refresh(ctx); err != nil {
				m.log.Warn("refresh Project.md", "err", err)
			}
		case <-tick.C:
			if err := m.Refresh(ctx); err != nil {
				m.log.Warn("refresh Project.md", "err", err)
			}
		}
	}
}

// Checkouts returns the main checkouts' paths (files.Checkouts).
func (m *Manager) Checkouts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.checkouts))
	for _, c := range m.checkouts {
		out = append(out, c.GetPath())
	}
	return out
}

// CheckoutInfo returns the cached checkouts (for the instance aggregate).
func (m *Manager) CheckoutInfo() []*devboxv1.Checkout {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*devboxv1.Checkout(nil), m.checkouts...)
}

// ThreadWorktrees returns a thread's worktree paths.
func (m *Manager) ThreadWorktrees(threadID string) []string {
	base := filepath.Join(m.opts.Home, ThreadsDir, threadID)
	des, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range des {
		p := filepath.Join(base, de.Name())
		if de.IsDir() && gitutil.IsRepo(p) {
			out = append(out, p)
		}
	}
	return out
}

// AllThreadWorktrees returns every thread's worktree paths, each mapped to its thread's id.
func (m *Manager) AllThreadWorktrees() map[string]string {
	out := map[string]string{}
	for _, id := range m.threadIDs() {
		for _, p := range m.ThreadWorktrees(id) {
			out[p] = id
		}
	}
	return out
}

// threadIDs lists the threads with a directory under ThreadsDir, leaving out SparesDir.
func (m *Manager) threadIDs() []string {
	des, _ := os.ReadDir(filepath.Join(m.opts.Home, ThreadsDir))
	var out []string
	for _, de := range des {
		if de.IsDir() && !strings.HasPrefix(de.Name(), ".") {
			out = append(out, de.Name())
		}
	}
	return out
}

// List implements ListRepositories.
func (m *Manager) List(ctx context.Context, includeWorktrees bool) *devboxv1.ListRepositoriesResponse {
	resp := &devboxv1.ListRepositoriesResponse{Checkouts: m.scan(ctx), ProjectMdPath: m.ProjectMDPath()}
	if includeWorktrees {
		for _, id := range m.threadIDs() {
			for _, p := range m.ThreadWorktrees(id) {
				if c, err := gitutil.Inspect(ctx, p); err == nil {
					c.WorktreeThreadId = id
					resp.Checkouts = append(resp.Checkouts, c)
				}
			}
		}
	}
	return resp
}

// AddRepository clones a repository and registers it. Repeating an idempotency key returns the same checkout.
func (m *Manager) AddRepository(ctx context.Context, spec *devboxv1.RepositorySpec, key string) (*devboxv1.Checkout, error) {
	if spec.GetUrl() == "" {
		return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "repository url is required", nil)
	}
	if key != "" {
		m.mu.Lock()
		dir, ok := m.st.AddKeys[key]
		m.mu.Unlock()
		if ok && gitutil.IsRepo(filepath.Join(m.opts.Home, dir)) {
			return gitutil.Inspect(ctx, filepath.Join(m.opts.Home, dir))
		}
	}
	dir, err := m.Clone(ctx, spec)
	if err != nil {
		return nil, err
	}
	if key != "" {
		m.mu.Lock()
		if m.st.AddKeys == nil {
			m.st.AddKeys = map[string]string{}
		}
		m.st.AddKeys[key] = filepath.Base(dir)
		_ = m.saveLocked()
		m.mu.Unlock()
	}
	if err := m.Refresh(ctx); err != nil {
		m.log.Warn("refresh Project.md", "err", err)
	}
	return gitutil.Inspect(ctx, dir)
}

// WorktreeBranch is the branch a thread's worktrees start on; a pull request renames it.
func WorktreeBranch(threadID string) string { return "devbox/" + threadID }

// Worktrees creates ~/.threads/<id>/<repo> worktrees (branch devbox/<id>) and returns the session cwd: the
// worktree itself for one repository, else ~/.threads/<id>. ~/.threads/<id> gets Project.md and AGENTS.md
// symlinks so the thread still sees the cross-repo map.
func (m *Manager) Worktrees(threadID string, repos []string) (string, error) {
	if threadID == "" || strings.ContainsAny(threadID, "/\\") || strings.HasPrefix(threadID, ".") {
		return "", derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "invalid thread id", nil)
	}
	base := filepath.Join(m.opts.Home, ThreadsDir, threadID)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	// a repeated name would race two `git worktree add`s for the same destination
	names := make([]string, 0, len(repos))
	created := make([]string, 0, len(repos))
	for _, name := range repos {
		if slices.Contains(names, name) {
			continue
		}
		if strings.ContainsAny(name, "/\\") || !gitutil.IsRepo(filepath.Join(m.opts.Home, name)) {
			return "", derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "no checkout ~/"+name, nil)
		}
		names = append(names, name)
		created = append(created, filepath.Join(base, name))
	}
	branch := WorktreeBranch(threadID)
	ctx := context.Background()
	var g errgroup.Group
	g.SetLimit(worktreeParallelism)
	for i, name := range names {
		src, dst := filepath.Join(m.opts.Home, name), created[i]
		if gitutil.IsRepo(dst) {
			continue
		}
		g.Go(func() error {
			_, err := gitutil.Run(ctx, src, "rev-parse", "--verify", "-q", "refs/heads/"+branch)
			branchExists := err == nil
			if m.takeSpare(ctx, names[i], dst, branch, branchExists) {
				return nil
			}
			args := gitutil.Checkout("worktree", "add", "--quiet", "-b", branch, dst)
			if branchExists {
				args = gitutil.Checkout("worktree", "add", "--quiet", dst, branch)
			}
			if _, err := gitutil.Run(ctx, src, args...); err != nil {
				return derr.New(codes.FailedPrecondition, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, err.Error(), nil)
			}
			return nil
		})
	}
	err := g.Wait()
	m.RefillSpares()
	if err != nil {
		return "", err
	}
	for _, name := range []string{ProjectMD, "AGENTS.md", "CLAUDE.md", "GEMINI.md"} {
		if err := linkIfAbsent(filepath.Join(base, name), filepath.Join(m.opts.Home, name)); err != nil {
			return "", err
		}
	}
	if len(created) == 1 {
		return created[0], nil
	}
	return base, nil
}

// ApplyBundle applies an uploaded `git bundle` of local commits to ~/<name> (the `plural devbox push` path):
// the bundle's branches land under refs/remotes/bundle/*, the current branch fast-forwards when it can, and
// other branches are created locally when absent. A missing checkout is cloned from the bundle.
func (m *Manager) ApplyBundle(ctx context.Context, name, remoteURL string, bundle io.Reader) (*devboxv1.Checkout, error) {
	if name == "" && remoteURL != "" {
		dir, err := m.DirFor(&devboxv1.RepositorySpec{Url: remoteURL})
		if err != nil {
			return nil, err
		}
		name = filepath.Base(dir)
	}
	if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
		return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "invalid repository name", nil)
	}
	tmp, err := os.CreateTemp(m.opts.StateDir, "bundle-*.bundle")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, bundle); err != nil {
		tmp.Close()
		return nil, err
	}
	tmp.Close()
	dir := filepath.Join(m.opts.Home, name)
	m.cloneMu.Lock()
	defer m.cloneMu.Unlock()
	if !gitutil.IsRepo(dir) {
		if _, err := gitutil.Run(ctx, m.opts.Home, "clone", "--quiet", tmp.Name(), dir); err != nil {
			return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, err.Error(), nil)
		}
		if remoteURL != "" {
			_, _ = gitutil.Run(ctx, dir, "remote", "set-url", "origin", remoteURL)
		}
	} else {
		if _, err := gitutil.Run(ctx, dir, "fetch", "--quiet", "--force", tmp.Name(), "refs/heads/*:refs/remotes/bundle/*"); err != nil {
			return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, err.Error(), nil)
		}
		out, _ := gitutil.Run(ctx, dir, "for-each-ref", "--format=%(refname:strip=3)", "refs/remotes/bundle/")
		cur, _ := gitutil.Run(ctx, dir, "symbolic-ref", "--short", "-q", "HEAD")
		current := strings.TrimSpace(string(cur))
		for _, br := range strings.Fields(string(out)) {
			if br == current {
				if _, err := gitutil.Run(ctx, dir, "merge", "--ff-only", "--quiet", "refs/remotes/bundle/"+br); err != nil {
					m.log.Warn("bundle branch doesn't fast-forward; left under refs/remotes/bundle", "repo", name, "branch", br)
				}
				continue
			}
			if _, err := gitutil.Run(ctx, dir, "rev-parse", "--verify", "-q", "refs/heads/"+br); err != nil {
				_, _ = gitutil.Run(ctx, dir, "branch", "--quiet", br, "refs/remotes/bundle/"+br)
			}
		}
	}
	if err := m.Refresh(ctx); err != nil {
		m.log.Warn("refresh Project.md", "err", err)
	}
	return gitutil.Inspect(ctx, dir)
}
