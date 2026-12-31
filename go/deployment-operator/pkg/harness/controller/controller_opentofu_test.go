package controller

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	tfjson "github.com/hashicorp/terraform-json"
	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	harnesserrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
)

type openTofuClient struct {
	*cancellationClient
	plan   *gqlclient.StackStateAttributes
	result gqlclient.StackRunAttributes
}

func (c *openTofuClient) UpdateStackRun(_ string, attrs gqlclient.StackRunAttributes) error {
	if attrs.State != nil {
		c.plan = attrs.State
	}
	return nil
}

func (c *openTofuClient) CompleteStackRun(_ string, attrs gqlclient.StackRunAttributes) error {
	c.result = attrs
	return nil
}

func TestOpenTofuStackRun(t *testing.T) {
	tofu, err := exec.LookPath("tofu")
	if err != nil {
		t.Skip("requires OpenTofu CLI")
	}

	// Match the OpenTofu-only image so a stray terraform show cannot pass locally.
	bin := t.TempDir()
	require.NoError(t, os.Symlink(tofu, filepath.Join(bin, "tofu")))
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CHECKPOINT_DISABLE", "1")
	// The steps stream tofu's output to os.Stdout, and its last write ends in a color reset with no newline: `go test
	// -json` then misses this test's "--- PASS" line and gotestsum reports it failed. Keep it out of the test output,
	// logging it only if the test fails.
	out, err := os.Create(filepath.Join(t.TempDir(), "tofu.log"))
	require.NoError(t, err)
	stdout := os.Stdout
	os.Stdout = out
	t.Cleanup(func() {
		os.Stdout = stdout
		_ = out.Close()
		if t.Failed() {
			if b, err := os.ReadFile(out.Name()); err == nil {
				t.Logf("tofu output:\n%s", b)
			}
		}
	})
	for _, key := range []string{"TF_CLI_CONFIG_FILE", "TF_CLI_ARGS", "TF_CLI_ARGS_init", "TF_CLI_ARGS_plan", "TF_CLI_ARGS_apply", "TF_CLI_ARGS_show", "TF_DATA_DIR", "TF_WORKSPACE", "TF_LOG"} {
		t.Setenv(key, "")
	}

	// The built-in resource exercises real plan and state files without provider downloads.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.tf"), []byte(`
resource "terraform_data" "probe" { input = "hello" }
output "message" { value = terraform_data.probe.output }
`), 0600))

	run := func(id string) (*openTofuClient, error) {
		t.Helper()
		stack := (&v1.StackRun{}).FromStackRunBaseFragment(&gqlclient.StackRunBaseFragment{
			ID: id, Type: gqlclient.StackTypeTerraform, Status: gqlclient.StackStatusRunning,
			Configuration: gqlclient.StackConfigurationFragment{
				Terraform: &gqlclient.StackConfigurationFragment_Terraform{Tofu: lo.ToPtr(true), ApproveEmpty: lo.ToPtr(true)},
			},
			Steps: []*gqlclient.RunStepFragment{
				{ID: "init", Stage: gqlclient.StepStageInit, Cmd: "tofu", Args: []string{"init", "-input=false"}},
				{ID: "plan", Index: 1, Stage: gqlclient.StepStagePlan, Cmd: "tofu", Args: []string{"plan", "-input=false"}},
				{ID: "apply", Index: 2, Stage: gqlclient.StepStageApply, Cmd: "tofu", Args: []string{"apply", "terraform.tfplan"}},
			},
		})
		c := &openTofuClient{cancellationClient: &cancellationClient{run: stack}}
		ctrl, err := NewStackRunController(WithStackRun(id), WithConsoleClient(c), WithFetchClient(c), WithWorkingDir(dir))
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		return c, ctrl.Start(ctx)
	}

	first, err := run("create")
	require.NoError(t, err)
	require.Equal(t, gqlclient.StackStatusSuccessful, first.result.Status)
	// Reporting errors can be logged without failing the run, so check the Console payloads.
	require.NotNil(t, first.plan)
	require.Contains(t, lo.FromPtr(first.plan.Plan), "terraform_data.probe")
	var plan tfjson.Plan
	require.NoError(t, plan.UnmarshalJSON([]byte(lo.FromPtr(first.plan.PlanJSON))))
	require.Len(t, plan.ResourceChanges, 1)
	require.Equal(t, "terraform_data.probe", plan.ResourceChanges[0].Address)
	require.NotNil(t, first.result.State)
	require.Len(t, first.result.State.State, 1)
	require.Equal(t, "terraform_data.probe", first.result.State.State[0].Identifier)
	require.Len(t, first.result.Output, 1)
	require.Equal(t, "message", first.result.Output[0].Name)
	require.Equal(t, "hello", first.result.Output[0].Value)

	second, err := run("unchanged")
	require.ErrorIs(t, err, harnesserrors.ErrNoChanges)
	require.Equal(t, gqlclient.StackStatusSuccessful, second.result.Status)
}
