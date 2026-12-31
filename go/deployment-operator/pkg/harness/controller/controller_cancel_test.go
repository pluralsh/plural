package controller

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	harnesserrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
)

// Re-execute the test binary as Terraform or OpenTofu so apply tests never touch infrastructure.
func TestMain(m *testing.M) {
	if cmd := filepath.Base(os.Args[0]); cmd != "terraform" && cmd != "tofu" {
		os.Exit(m.Run())
	}
	switch os.Args[1] {
	case "show":
		fmt.Println(`{"format_version":"1.0"}`)
	case "apply":
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt)
		if err := os.WriteFile("args", []byte(strings.Join(os.Args[1:], " ")), 0600); err != nil {
			panic(err)
		}
		mark("running")
		<-interrupt
		mark("interrupted")
		for {
			if _, err := os.Stat("release"); err == nil {
				mark("unlocked")
				os.Exit(130)
			}
			time.Sleep(10 * time.Millisecond)
		}
	default:
		os.Exit(1)
	}
}

func mark(name string) {
	if err := os.WriteFile(name, nil, 0600); err != nil {
		panic(err)
	}
}

type cancellationClient struct {
	client.Client
	helpers.FetchClient
	run       *v1.StackRun
	pending   chan struct{}
	completed chan gqlclient.StackStatus
}

func (c *cancellationClient) Tarball(string) (string, error)               { return "", nil }
func (c *cancellationClient) GetStackRunBase(string) (*v1.StackRun, error) { return c.run, nil }
func (c *cancellationClient) GetStackRunStatus(string) (*gqlclient.GetStackRunStatus_StackRun, error) {
	return &gqlclient.GetStackRunStatus_StackRun{Status: gqlclient.StackStatusRunning}, nil
}
func (c *cancellationClient) AddStackRunLogs(string, string) error { return nil }
func (c *cancellationClient) UpdateStackRunStep(string, gqlclient.RunStepAttributes) error {
	return nil
}
func (c *cancellationClient) UpdateStackRun(_ string, attrs gqlclient.StackRunAttributes) error {
	if attrs.Status == gqlclient.StackStatusPendingApproval {
		close(c.pending)
	}
	return nil
}
func (c *cancellationClient) CompleteStackRun(_ string, attrs gqlclient.StackRunAttributes) error {
	c.completed <- attrs.Status
	return nil
}

func startTestRun(t *testing.T, dir string, run *v1.StackRun, opts ...Option) (*cancellationClient, context.CancelCauseFunc, <-chan error) {
	t.Helper()
	c := &cancellationClient{run: run, pending: make(chan struct{}), completed: make(chan gqlclient.StackStatus, 1)}
	ctrl, err := NewStackRunController(append(opts, WithStackRun(run.ID), WithConsoleClient(c), WithFetchClient(c), WithWorkingDir(dir))...)
	require.NoError(t, err)
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	done := make(chan error, 1)
	go func() { done <- ctrl.Start(ctx) }()
	return c, cancel, done
}

func startTestApply(t *testing.T, cmd string, approval bool, opts ...exec.Option) (string, *cancellationClient, context.CancelCauseFunc, <-chan error) {
	t.Helper()
	dir := t.TempDir()
	binary, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, os.Symlink(binary, filepath.Join(dir, "terraform")))
	require.NoError(t, os.Symlink(binary, filepath.Join(dir, "tofu")))
	t.Setenv("PATH", dir)
	t.Setenv("TF_CLI_ARGS", "")
	t.Setenv("TF_CLI_ARGS_apply", "")
	run := &v1.StackRun{
		ID: "test", Type: gqlclient.StackTypeTerraform, Status: gqlclient.StackStatusRunning, Approval: approval,
		Steps: []*gqlclient.RunStepFragment{{ID: "apply", Stage: gqlclient.StepStageApply, Cmd: cmd, Args: []string{"apply", "terraform.tfplan"}}},
	}
	c, cancel, done := startTestRun(t, dir, run, WithExecOptions(opts...))
	return dir, c, cancel, done
}

func waitForFile(t *testing.T, dir, name string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, name)
}

func TestCancellationWaitsForTerraformApply(t *testing.T) {
	for _, tc := range []struct {
		cmd    string
		cause  error
		status gqlclient.StackStatus
	}{
		{"terraform", harnesserrors.ErrRemoteCancel, gqlclient.StackStatusCancelled},
		{"terraform", harnesserrors.ErrTerminated, gqlclient.StackStatusFailed},
		{"tofu", harnesserrors.ErrRemoteCancel, gqlclient.StackStatusCancelled},
		{"tofu", harnesserrors.ErrTerminated, gqlclient.StackStatusFailed},
	} {
		t.Run(tc.cmd+"/"+tc.cause.Error(), func(t *testing.T) {
			dir, c, cancel, done := startTestApply(t, tc.cmd, false)
			waitForFile(t, dir, "running")
			cancel(tc.cause)
			waitForFile(t, dir, "interrupted")
			select {
			case status := <-c.completed:
				t.Errorf("run completed as %s while %s held the lock", status, tc.cmd)
			case <-time.After(150 * time.Millisecond):
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
			require.ErrorIs(t, awaitResult(t, done), tc.cause)
			require.FileExists(t, filepath.Join(dir, "unlocked"))
			args, err := os.ReadFile(filepath.Join(dir, "args"))
			require.NoError(t, err)
			require.Equal(t, "apply -lock-timeout=1m terraform.tfplan", string(args))
			select {
			case status := <-c.completed:
				require.Equal(t, tc.status, status)
			default:
				t.Fatal("controller returned without reporting completion")
			}
		})
	}
}

func TestCancellationBoundsUnresponsiveTerraform(t *testing.T) {
	dir, _, cancel, done := startTestApply(t, "terraform", false, exec.WithCancelGracePeriod(250*time.Millisecond))
	waitForFile(t, dir, "running")
	cancel(harnesserrors.ErrRemoteCancel)
	require.ErrorIs(t, awaitResult(t, done), harnesserrors.ErrRemoteCancel)
	require.FileExists(t, filepath.Join(dir, "interrupted"))
	require.NoFileExists(t, filepath.Join(dir, "unlocked"))
}

func TestCancellationDuringApprovalSkipsApply(t *testing.T) {
	dir, c, cancel, done := startTestApply(t, "terraform", true)
	select {
	case <-c.pending:
	case <-time.After(5 * time.Second):
		t.Fatal("run never reached approval")
	}
	cancel(harnesserrors.ErrRemoteCancel)
	require.ErrorIs(t, awaitResult(t, done), harnesserrors.ErrRemoteCancel)
	require.NoFileExists(t, filepath.Join(dir, "running"))
}

func awaitResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("controller did not return")
		return nil
	}
}
