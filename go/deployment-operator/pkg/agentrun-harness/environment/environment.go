package environment

import (
	"context"
	"fmt"
	"net/url"
	"os"
	osexec "os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/samber/lo"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/polly/fs"

	"github.com/pluralsh/plural/go/deployment-operator/internal/controller"
	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/prebake"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"

	types "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/environment"
)

// gitSigningKeyPath is the mount path for the SSH signing key inside the container.
// Defined in pkg/common to stay in sync with the controller's agentrun_pod.go.
const gitSigningKeyPath = common.GitSigningKeyMountPath
const gitAskpassFileName = ".git-askpass"
const codebaseMemoryGitExcludePattern = ".codebase-memory/"

// Setup implements Environment interface.
func (in *environment) Setup() error {
	if err := in.prepareWorkingDir(); err != nil {
		return fmt.Errorf("failed to prepare working directory: %w", err)
	}
	if err := in.cloneRepository(); err != nil {
		return fmt.Errorf("failed to clone repository: %w", err)
	}
	if err := ConfigurePrebakeGitSafeDirectories(); err != nil {
		return fmt.Errorf("failed to configure prebake git safe directories: %w", err)
	}

	return nil
}

// prepareWorkingDir creates the working directory
func (in *environment) prepareWorkingDir() error {
	if err := os.MkdirAll(in.dir, 0755); err != nil {
		return fmt.Errorf("failed to create working directory: %w", err)
	}

	klog.V(log.LogLevelInfo).InfoS("working directory prepared", "path", in.dir)
	return nil
}

// cloneRepository clones the target repository using SCM credentials
func (in *environment) cloneRepository() error {
	if in.agentRun.Repository == "" {
		return fmt.Errorf("repository URL is required")
	}

	repoDir := "repository"
	repoDirPath := path.Join(in.dir, repoDir)
	if _, err := in.configureGitCredentials(); err != nil {
		return err
	}
	userName, userEmail := in.commitIdentity()
	if err := ConfigureGitSafeDirectory(repoDirPath); err != nil {
		return fmt.Errorf("failed to configure git safe directory: %w", err)
	}

	if _, err := os.Stat(path.Join(repoDirPath, ".git")); err == nil {
		klog.V(log.LogLevelInfo).InfoS("repository already exists, skipping clone", "dir", repoDirPath)
		if err := in.checkoutRequestedBranch(repoDirPath); err != nil {
			return err
		}
		return in.finalizeRepository(repoDirPath, userName, userEmail)
	}

	copied, err := in.cloneFromPrebake(repoDirPath)
	if err != nil {
		return err
	}
	if copied {
		return in.finalizeRepository(repoDirPath, userName, userEmail)
	}

	cloneArgs := []string{"clone"}
	if branch := strings.TrimSpace(lo.FromPtr(in.agentRun.Branch)); branch != "" {
		cloneArgs = append(cloneArgs, "--branch", branch)
	}
	cloneArgs = append(cloneArgs, in.agentRun.Repository, repoDir)

	if err := exec.NewExecutable("git", exec.WithArgs(in.gitNetworkArgs(cloneArgs)), exec.WithDir(in.dir)).Run(context.Background()); err != nil {
		return err
	}

	repoDirPath = path.Join(in.dir, repoDir)
	return in.finalizeRepository(repoDirPath, userName, userEmail)
}

func (in *environment) cloneFromPrebake(repoDirPath string) (bool, error) {
	match, err := prebake.Lookup(in.agentRun.Repository)
	if err != nil {
		klog.ErrorS(err, "failed to load repository prebake manifest, falling back to git clone")
		return false, nil
	}
	if match == nil {
		return false, nil
	}

	klog.V(log.LogLevelInfo).InfoS("placing prebaked repository", "src", match.Dir, "dst", repoDirPath, "url", in.agentRun.Repository)
	moveRepository := in.movePrebakedRepository
	if moveRepository == nil {
		moveRepository = fs.MoveDir
	}
	if err := moveRepository(match.Dir, repoDirPath); err != nil {
		if _, statErr := os.Stat(filepath.Join(repoDirPath, ".git")); statErr == nil {
			klog.ErrorS(err, "prebake source leftover after placing working copy", "src", match.Dir, "dst", repoDirPath)
		} else {
			if removeErr := os.RemoveAll(repoDirPath); removeErr != nil {
				klog.ErrorS(removeErr, "failed to clean up incomplete prebake copy", "dir", repoDirPath)
			}
			klog.ErrorS(err, "prebake place failed, falling back to git clone", "src", match.Dir)
			return false, nil
		}
	}

	if err := exec.NewExecutable("git",
		exec.WithArgs([]string{"remote", "set-url", "origin", in.agentRun.Repository}),
		exec.WithDir(repoDirPath),
	).Run(context.Background()); err != nil {
		if addErr := exec.NewExecutable("git",
			exec.WithArgs([]string{"remote", "add", "origin", in.agentRun.Repository}),
			exec.WithDir(repoDirPath),
		).Run(context.Background()); addErr != nil {
			return false, fmt.Errorf("failed to set origin remote after prebake place: %w", err)
		}
	}

	in.updateFromOrigin(repoDirPath)
	return true, nil
}

// movePrebakedRepositoryFast keeps the normal same-volume rename path effectively
// free, but uses fcp for the cross-filesystem fallback when agent-bootstrap
// explicitly enables it. Other environment consumers retain polly/fs behavior.
func movePrebakedRepositoryFast(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("move prebaked repository: destination already exists: %s", dst)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}

	if err := copyPrebakedRepository(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	if err := os.RemoveAll(src); err != nil {
		return fmt.Errorf("move prebaked repository: copied to %s but failed to remove %s: %w", dst, src, err)
	}
	return nil
}

func copyPrebakedRepository(src, dst string) error {
	binary, lookupErr := osexec.LookPath("fcp")
	if lookupErr == nil {
		output, copyErr := osexec.Command(binary, src, dst).CombinedOutput()
		if copyErr == nil {
			return nil
		}
		if removeErr := os.RemoveAll(dst); removeErr != nil {
			return fmt.Errorf("fcp failed: %w; remove partial destination: %w", copyErr, removeErr)
		}
		klog.ErrorS(copyErr, "fcp failed, using portable repository copy", "src", src, "dst", dst, "output", strings.TrimSpace(string(output)))
	}
	return fs.CopyDir(src, dst)
}

// updateFromOrigin refreshes the copied prebake checkout, then applies the
// agent run branch. The run branch is not expected to exist in the image; it
// is fetched from origin like `git clone --branch`. Failures keep the local copy.
func (in *environment) updateFromOrigin(repoDirPath string) {
	if out, err := exec.NewExecutable("git",
		exec.WithArgs(in.gitNetworkArgs([]string{"fetch", "origin"})),
		exec.WithDir(repoDirPath),
	).RunWithOutput(context.Background()); err != nil {
		klog.InfoS("prebake fetch failed, using local copy", "dir", repoDirPath, "err", err, "out", string(out))
		return
	}

	current, err := exec.NewExecutable("git",
		exec.WithArgs([]string{"branch", "--show-current"}),
		exec.WithDir(repoDirPath),
	).RunWithOutput(context.Background())
	if err != nil {
		klog.InfoS("prebake could not determine current branch, using fetched copy", "dir", repoDirPath, "err", err)
	} else if branch := strings.TrimSpace(string(current)); branch != "" {
		if out, err := exec.NewExecutable("git",
			exec.WithArgs([]string{"merge", "--ff-only", "origin/" + branch}),
			exec.WithDir(repoDirPath),
		).RunWithOutput(context.Background()); err != nil {
			klog.InfoS("prebake fast-forward failed, using local copy", "dir", repoDirPath, "branch", branch, "err", err, "out", string(out))
		}
	}

	if err := in.checkoutRequestedBranch(repoDirPath); err != nil {
		klog.InfoS("prebake checkout of run branch failed, using prebake branch", "dir", repoDirPath, "err", err)
	}
}

// ConfigurePrebakeGitSafeDirectories marks every repository in the prebake
// manifest as a git safe.directory so the harness can inspect them.
func ConfigurePrebakeGitSafeDirectories() error {
	repos, err := prebake.List()
	if err != nil {
		klog.ErrorS(err, "failed to load repository prebake manifest")
		return nil
	}
	for _, repo := range repos {
		if err := ConfigureGitSafeDirectory(repo.Dir); err != nil {
			return err
		}
	}
	return nil
}

// commitIdentity resolves the author identity for commits created by this run.
// The initiating user is part of the AgentRun response, unlike Me(), which is
// evaluated using the run's deploy token and may identify a service account.
func (in *environment) commitIdentity() (userName, userEmail string) {
	if in.agentRun.User != nil {
		userName = in.agentRun.User.Name
		userEmail = in.agentRun.User.Email
	}

	if (userName == "" || userEmail == "") && in.consoleTokenClient != nil {
		user, _ := in.consoleTokenClient.Me()
		if user != nil {
			if userName == "" {
				userName = user.Name
			}
			if userEmail == "" {
				userEmail = user.Email
			}
		}
	}

	if userName == "" && in.agentRun.ScmCreds != nil {
		userName = in.agentRun.ScmCreds.Username
	}
	if userEmail == "" {
		userEmail = "agent@plural.sh"
	}

	return userName, userEmail
}

func (in *environment) checkoutRequestedBranch(repoDirPath string) error {
	branch := strings.TrimSpace(lo.FromPtr(in.agentRun.Branch))
	if branch == "" {
		return nil
	}

	currentBranch, _ := exec.NewExecutable("git",
		exec.WithArgs([]string{"branch", "--show-current"}),
		exec.WithDir(repoDirPath),
	).RunWithOutput(context.Background())
	if strings.TrimSpace(string(currentBranch)) == branch {
		return nil
	}

	if out, err := exec.NewExecutable("git",
		exec.WithArgs(in.gitNetworkArgs([]string{"fetch", "origin", branch})),
		exec.WithDir(repoDirPath),
	).RunWithOutput(context.Background()); err != nil {
		return fmt.Errorf("failed to fetch branch %s: %w: %s", branch, err, out)
	}

	if out, err := exec.NewExecutable("git",
		exec.WithArgs([]string{"checkout", branch}),
		exec.WithDir(repoDirPath),
	).RunWithOutput(context.Background()); err != nil {
		return fmt.Errorf("failed to checkout branch %s: %w: %s", branch, err, out)
	}

	return nil
}

func (in *environment) finalizeRepository(repoDirPath, userName, userEmail string) error {
	if err := in.checkoutFollowupBranch(repoDirPath); err != nil {
		return err
	}
	return in.configureRepository(repoDirPath, userName, userEmail)
}

func (in *environment) checkoutFollowupBranch(repoDirPath string) error {
	if in.agentRun == nil || !in.agentRun.Followup {
		return nil
	}

	// Prefer the PR head branch when present (write/review follow-ups). Analyze
	// and other runs without a head branch stay on the default clone / Branch.
	headBranch := strings.TrimSpace(lo.FromPtr(in.agentRun.HeadBranch))
	if headBranch == "" {
		headBranch = strings.TrimSpace(lo.FromPtr(in.agentRun.Branch))
	}
	if headBranch == "" {
		return nil
	}

	if output, err := exec.NewExecutable("git",
		exec.WithArgs(in.gitNetworkArgs([]string{"fetch", "origin", headBranch})),
		exec.WithDir(repoDirPath),
	).RunWithOutput(context.Background()); err != nil {
		return fmt.Errorf("fetch follow-up head branch %q: %w: %s", headBranch, err, output)
	}

	if output, err := exec.NewExecutable("git",
		exec.WithArgs([]string{"checkout", "-B", headBranch, "origin/" + headBranch}),
		exec.WithDir(repoDirPath),
	).RunWithOutput(context.Background()); err != nil {
		return fmt.Errorf("check out follow-up head branch %q: %w: %s", headBranch, err, output)
	}

	return nil
}

func (in *environment) configureRepository(repoDirPath, userName, userEmail string) error {
	if userName != "" {
		if err := exec.NewExecutable("git",
			exec.WithArgs([]string{"config", "user.name", userName}),
			exec.WithDir(repoDirPath),
		).Run(context.Background()); err != nil {
			return err
		}
	}

	if userEmail != "" {
		if err := exec.NewExecutable("git",
			exec.WithArgs([]string{"config", "user.email", userEmail}),
			exec.WithDir(repoDirPath),
		).Run(context.Background()); err != nil {
			return err
		}
	}

	if err := in.configureGitSigning(repoDirPath); err != nil {
		return fmt.Errorf("failed to configure git signing: %w", err)
	}

	if err := in.configureGitProxy(repoDirPath); err != nil {
		return fmt.Errorf("failed to configure git proxy: %w", err)
	}

	if !helpers.GetPluralEnvBool(controller.EnvMemoryEnabled, false) {
		if err := configureCodebaseMemoryGitExclude(repoDirPath); err != nil {
			return fmt.Errorf("failed to configure codebase-memory git exclude: %w", err)
		}
	}

	cmd := exec.NewExecutable("git", exec.WithArgs([]string{"branch", "--show-current"}), exec.WithDir(repoDirPath))
	output, err := cmd.RunWithOutput(context.Background())
	if err != nil {
		return err
	}
	baseBranch := strings.TrimSpace(string(output))

	cmd = exec.NewExecutable("git", exec.WithArgs([]string{"rev-parse", "HEAD"}), exec.WithDir(repoDirPath))
	output, err = cmd.RunWithOutput(context.Background())
	if err != nil {
		return err
	}
	baseCommit := strings.TrimSpace(string(output))

	// Terminal / PR follow-ups check out the head branch tip. Diffing against
	// that tip only captures new uncommitted work and would replace a useful
	// full-PR patch with an empty or partial one. Prefer merge-base with the
	// stored base branch so regenerated patches still cover the PR.
	if mb := in.followupMergeBaseCommit(repoDirPath); mb != "" {
		baseCommit = mb
	}

	config := &Config{
		Dir:        repoDirPath,
		BaseBranch: baseBranch,
		BaseCommit: baseCommit,
	}

	klog.V(log.LogLevelInfo).InfoS("repository ready", "url", in.agentRun.Repository, "dir", repoDirPath)
	return config.Save()
}

func (in *environment) followupMergeBaseCommit(repoDirPath string) string {
	if in.agentRun == nil || !in.agentRun.Followup {
		return ""
	}
	baseRef := strings.TrimSpace(lo.FromPtr(in.agentRun.Branch))
	if baseRef == "" {
		return ""
	}

	for _, ref := range []string{"origin/" + baseRef, baseRef} {
		cmd := exec.NewExecutable("git",
			exec.WithArgs([]string{"merge-base", "HEAD", ref}),
			exec.WithDir(repoDirPath),
		)
		output, err := cmd.RunWithOutput(context.Background())
		if err != nil {
			continue
		}
		if mb := strings.TrimSpace(string(output)); mb != "" {
			return mb
		}
	}
	return ""
}

// ConfigureGitSafeDirectory marks the repository as trusted for git when the
// directory is owned by a different user than the current process (for example
// when agent-bootstrap clones into a shared volume and the harness runs later).
func ConfigureGitSafeDirectory(repoDirPath string) error {
	abs, err := filepath.Abs(repoDirPath)
	if err != nil {
		return fmt.Errorf("resolve repository path: %w", err)
	}

	if err := exec.NewExecutable("git",
		exec.WithArgs([]string{"config", "--global", "--add", "safe.directory", abs}),
	).Run(context.Background()); err != nil {
		return fmt.Errorf("git config safe.directory %q: %w", abs, err)
	}

	klog.V(log.LogLevelInfo).InfoS("configured git safe directory", "path", abs)
	return nil
}

func (in *environment) configureGitCredentials() (string, error) {
	if in.agentRun.ScmCreds == nil || in.agentRun.ScmCreds.Token == "" {
		return "", nil
	}

	username := strings.TrimSpace(in.agentRun.ScmCreds.Username)
	if username == "" {
		username = defaultGitUsername
	}

	klog.V(log.LogLevelDefault).InfoS("configuring git credentials", "username", username)
	if err := os.Setenv(EnvGitAccessToken, in.agentRun.ScmCreds.Token); err != nil {
		return "", err
	}
	if err := os.Setenv(EnvGitUsername, username); err != nil {
		return "", err
	}

	askpassPath := path.Join(in.dir, gitAskpassFileName)
	if err := os.WriteFile(askpassPath, []byte(gitAskpassScript()), 0700); err != nil {
		return "", err
	}

	if err := exec.NewExecutable("git",
		exec.WithArgs([]string{"config", "--global", "core.askPass", askpassPath}),
	).Run(context.Background()); err != nil {
		return "", err
	}

	if err := os.Setenv(EnvGitAskpass, askpassPath); err != nil {
		return "", err
	}

	return askpassPath, nil
}

// gitAskpassScript answers git credential prompts for HTTP Basic.
// Git calls ASKPASS once for "Username for ..." and once for "Password for ...".
// Bitbucket Data Center requires the real username plus the PAT as password;
// returning the token for both prompts 401s.
func gitAskpassScript() string {
	return `#!/bin/sh
case "$1" in
*[Uu]sername*)
	printf '%s\n' "${GIT_USERNAME:-apikey}"
	;;
*)
	printf '%s\n' "${GIT_ACCESS_TOKEN}"
	;;
esac
`
}

// configureGitSigning configures SSH commit signing using the mounted private key.
func (in *environment) configureGitSigning(repoDirPath string) error {
	if _, err := os.Stat(gitSigningKeyPath); os.IsNotExist(err) {
		return nil
	}

	klog.V(log.LogLevelInfo).InfoS("configuring SSH git commit signing", "path", gitSigningKeyPath)

	for _, args := range [][]string{
		{"config", "gpg.format", "ssh"},
		{"config", "user.signingKey", gitSigningKeyPath},
		{"config", "commit.gpgSign", "true"},
	} {
		if err := exec.NewExecutable("git",
			exec.WithArgs(args),
			exec.WithDir(repoDirPath),
		).Run(context.Background()); err != nil {
			return fmt.Errorf("git %v failed: %w", args, err)
		}
	}

	klog.V(log.LogLevelInfo).InfoS("git SSH commit signing configured", "key", gitSigningKeyPath)
	return nil
}

// configureGitProxy writes http.proxy into the repo-local git config so that
// later push/fetch operations inside the repository use the proxy.
func (in *environment) configureGitProxy(repoDirPath string) error {
	proxy, noProxy := in.scmProxy()
	if proxy == "" || proxyBypassed(in.agentRun.Repository, noProxy) {
		return nil
	}

	klog.V(log.LogLevelInfo).InfoS("configuring git proxy", "proxy", proxy)
	return exec.NewExecutable("git",
		exec.WithArgs([]string{"config", "http.proxy", proxy}),
		exec.WithDir(repoDirPath),
	).Run(context.Background())
}

// gitNetworkArgs applies the proxy only to this git invocation. This is needed
// before the repository exists and avoids leaking proxy configuration to other
// processes in the harness container.
func (in *environment) gitNetworkArgs(args []string) []string {
	proxy, noProxy := in.scmProxy()
	if proxy == "" || proxyBypassed(in.agentRun.Repository, noProxy) {
		return args
	}

	return append([]string{"-c", "http.proxy=" + proxy}, args...)
}

func (in *environment) scmProxy() (string, string) {
	if in.agentRun.ScmCreds != nil && in.agentRun.ScmCreds.Proxy != nil && in.agentRun.ScmCreds.Proxy.Enabled {
		proxy := strings.TrimSpace(in.agentRun.ScmCreds.Proxy.URL)
		if proxy != "" {
			return proxy, strings.TrimSpace(lo.FromPtr(in.agentRun.ScmCreds.Proxy.Noproxy))
		}
	}

	return strings.TrimSpace(os.Getenv("PLRL_GIT_PROXY")), strings.TrimSpace(os.Getenv(EnvNoProxy))
}

func proxyBypassed(target, noProxy string) bool {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	for entry := range strings.SplitSeq(noProxy, ",") {
		entry = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entry)), ".")
		if entry != "" && (host == entry || strings.HasSuffix(host, "."+entry)) {
			return true
		}
	}
	return false
}

func configureCodebaseMemoryGitExclude(repoDirPath string) error {
	excludePath := path.Join(repoDirPath, ".git", "info", "exclude")
	if err := os.MkdirAll(path.Dir(excludePath), 0755); err != nil {
		return err
	}

	contents, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	for _, line := range strings.Split(string(contents), "\n") {
		if strings.TrimSpace(line) == codebaseMemoryGitExcludePattern {
			return nil
		}
	}

	prefix := ""
	if len(contents) > 0 && !strings.HasSuffix(string(contents), "\n") {
		prefix = "\n"
	}
	return os.WriteFile(excludePath, append(contents, []byte(prefix+codebaseMemoryGitExcludePattern+"\n")...), 0644)
}

// init ensures that all required values are initialized
func (in *environment) init() types.Environment {
	if in.agentRun == nil {
		klog.Fatal("could not initialize environment: agentRun is nil")
	}
	if in.movePrebakedRepository == nil {
		in.movePrebakedRepository = fs.MoveDir
	}

	if len(in.dir) != 0 {
		helpers.EnsureDirOrDie(in.dir)
	}

	return in
}

// New creates a new Environment.
func New(options ...Option) types.Environment {
	result := new(environment)

	for _, opt := range options {
		opt(result)
	}

	return result.init()
}
