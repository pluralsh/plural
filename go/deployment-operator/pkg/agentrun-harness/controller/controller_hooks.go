package controller

import (
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"

	"k8s.io/klog/v2"

	gqlclient "github.com/pluralsh/plural/go/client"
	internalerrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"

	operatorctrl "github.com/pluralsh/plural/go/deployment-operator/internal/controller"
	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/environment"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
)

const bootstrapScriptPath = "/bootstrap/bootstrap.sh"

var miseConfigPath = "/mise/config.toml"

// preStart function is executed before agent run steps
func (in *agentRunController) preStart(ctx context.Context) error {
	if !in.canStartStatus() && !environment.IsDev() {
		klog.Fatalf("could not start agent run: invalid status: %s", in.agentRun.Status)
	}

	// When in dev mode, restart agent run and clear all messages and errors.
	if in.agentRun.Status != gqlclient.AgentRunStatusPending && environment.IsDev() {
		_, _ = in.updateAgentRun(ctx, gqlclient.AgentRunStatusAttributes{
			Status:   gqlclient.AgentRunStatusPending,
			Messages: nil, // clear messages
			Error:    nil, // clear error
		})
		klog.V(log.LogLevelInfo).InfoS("agent run restarted",
			"id", in.agentRunID,
			"status", in.agentRun.Status,
			"mode", in.agentRun.Mode,
			"type", in.agentRun.Runtime.Type,
			"dev", environment.IsDev(),
		)
	}

	if _, err := in.updateAgentRun(ctx, gqlclient.AgentRunStatusAttributes{Status: gqlclient.AgentRunStatusRunning}); err != nil {
		klog.ErrorS(err, "could not update agent run status to running")
	}

	return nil
}

// postStart function is executed after all agent run steps
func (in *agentRunController) postStart(err error) {
	in.flushPendingToolCalls()
	if in.output != nil {
		in.output.CloseAll()
	}

	var status gqlclient.AgentRunStatus

	switch {
	case err == nil:
		status = gqlclient.AgentRunStatusSuccessful
	case errors.Is(err, internalerrors.ErrRemoteCancel):
		status = gqlclient.AgentRunStatusCancelled
		// Do not send an error if agent run was cancelled
		err = nil
	default:
		status = gqlclient.AgentRunStatusFailed
	}

	if err := in.completeAgentRun(status, err); err != nil {
		errorMsg := err.Error()
		if _, updateErr := in.updateAgentRun(context.Background(), gqlclient.AgentRunStatusAttributes{
			Status: gqlclient.AgentRunStatusFailed,
			Error:  &errorMsg,
		}); updateErr != nil {
			klog.ErrorS(updateErr, "could not mark agent run as failed")
		}
		klog.ErrorS(err, "could not complete agent run")
	}

	klog.V(log.LogLevelExtended).InfoS("agent run completed")
}

// postExecHook is a callback function started by the exec.Executable after it finishes
func (in *agentRunController) postExecHook() v1.HookFunction {
	return func() error {
		klog.V(log.LogLevelDebug).InfoS("post exec hook")
		in.uploadAgentRunArtifacts(context.Background())
		// Signal that the initial AI run has finished so the babysit loop
		// can start.
		select {
		case <-in.runDone:
			// already closed
		default:
			close(in.runDone)
		}
		return nil
	}
}

// preExecHook is a callback function started by the exec.Executable before it runs
func (in *agentRunController) preExecHook() v1.HookFunction {
	return func() error {
		klog.V(log.LogLevelInfo).InfoS("starting agent CLI execution", "runtime", in.agentRun.Runtime.Type)

		if err := in.validateAgentRunStatus(); err != nil {
			return err
		}

		if err := in.runMiseBootstrap(); err != nil {
			return err
		}

		return in.runBootstrapScript()
	}
}

// runBootstrapScript executes the bootstrap script mounted at bootstrapScriptPath
// inside the cloned repository directory, before the coding agent is invoked.
func (in *agentRunController) runBootstrapScript() error {
	if _, err := os.Stat(bootstrapScriptPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to stat bootstrap script: %w", err)
	}

	klog.V(log.LogLevelInfo).InfoS("running bootstrap script", "path", bootstrapScriptPath, "dir", in.dir)

	return exec.NewExecutable("bash",
		exec.WithArgs([]string{bootstrapScriptPath}),
		exec.WithDir(in.dir),
	).Run(context.Background())
}

func (in *agentRunController) repositoryDir() string {
	return filepath.Join(in.dir, "shared", "repository")
}

// runMiseBootstrap applies the mounted mise.toml via `mise bootstrap --yes`
// when the runtime root filesystem is writable. See https://mise.jdx.dev/bootstrap.html
func (in *agentRunController) runMiseBootstrap() error {
	if _, err := os.Stat(miseConfigPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to stat mise config: %w", err)
	}

	miseBin, err := osexec.LookPath("mise")
	if err != nil {
		klog.ErrorS(err, "mise is not on PATH; install it in the agent image")
		return nil
	}

	repoDir := in.repositoryDir()
	if err := os.MkdirAll(repoDir, 0755); err != nil {
		return fmt.Errorf("failed to create repository directory for mise: %w", err)
	}

	klog.V(log.LogLevelInfo).InfoS("trusting mise configuration", "path", miseConfigPath, "dir", repoDir)
	if err := exec.NewExecutable(miseBin,
		exec.WithArgs([]string{"trust", "--all"}),
		exec.WithDir(repoDir),
	).Run(context.Background()); err != nil {
		return fmt.Errorf("mise trust failed: %w", err)
	}

	if helpers.GetPluralEnvBool(operatorctrl.EnvMiseBootstrap, false) {
		klog.V(log.LogLevelInfo).InfoS("running mise bootstrap", "path", miseConfigPath, "dir", repoDir)
		if err := exec.NewExecutable(miseBin,
			exec.WithArgs([]string{"bootstrap", "--yes"}),
			exec.WithDir(repoDir),
		).Run(context.Background()); err != nil {
			return fmt.Errorf("mise bootstrap failed: %w", err)
		}
	}

	prependMiseShimsToPath()
	return nil
}

func prependMiseShimsToPath() {
	dataDir := os.Getenv(operatorctrl.EnvMiseDataDir)
	if dataDir == "" {
		return
	}
	shims := filepath.Join(dataDir, "shims")
	path := os.Getenv("PATH")
	if path == "" {
		_ = os.Setenv("PATH", shims)
		return
	}
	_ = os.Setenv("PATH", shims+string(os.PathListSeparator)+path)
}

// validateAgentRunStatus checks if agent run can be started
func (in *agentRunController) validateAgentRunStatus() error {
	if !in.canStartStatus() && !environment.IsDev() {
		return fmt.Errorf("could not start agent run: invalid status: %s", in.agentRun.Status)
	}
	return nil
}

func (in *agentRunController) canStartStatus() bool {
	return in.agentRun.Status == gqlclient.AgentRunStatusPending ||
		in.agentRun.Status == gqlclient.AgentRunStatusPendingApproval
}
