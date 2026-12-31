package terraform

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	stackrunv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/tool/v1"
)

const mockTerraformOutputEnv = "MOCK_TERRAFORM_OUTPUT"
const mockTerraformJSONEnv = "MOCK_TERRAFORM_JSON"

// setupMockTerraform creates a mock terraform executable in a temporary directory
// and adds it to the PATH. The mock executable echoes MOCK_TERRAFORM_JSON when
// invoked with -json (falling back to MOCK_TERRAFORM_OUTPUT), otherwise it
// echoes MOCK_TERRAFORM_OUTPUT. This allows tests to control terraform show
// and terraform show -json independently.
func setupMockTerraform(t *testing.T) {
	tmpDir := t.TempDir()
	script := filepath.Join(tmpDir, "terraform")
	content := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "-json" ]; then
    if [ -n "$` + mockTerraformJSONEnv + `" ]; then
      echo "$` + mockTerraformJSONEnv + `"
      exit 0
    fi
  fi
done
echo "$` + mockTerraformOutputEnv + `"
`

	err := os.WriteFile(script, []byte(content), 0755)
	if err != nil {
		t.Fatal(err)
	}

	path := os.Getenv("PATH")
	t.Setenv("PATH", tmpDir+string(os.PathListSeparator)+path)
}

func TestShowSeparatesDiagnostics(t *testing.T) {
	for _, engine := range []string{"terraform", "tofu"} {
		t.Run(engine, func(t *testing.T) {
			bin := t.TempDir()
			script := `#!/bin/sh
echo '{"value":"private-state"}'
echo "plan diagnostic" >&2
exit "$SHOW_EXIT_CODE"
`
			require.NoError(t, os.WriteFile(filepath.Join(bin, engine), []byte(script), 0755))
			t.Setenv("PATH", bin)
			tf := &Terraform{dir: t.TempDir(), tofu: engine == "tofu", env: []string{"SHOW_EXIT_CODE=1"}}

			output, err := tf.show("-json", "terraform.tfplan")
			var exitErr *exec.ExitError
			require.ErrorAs(t, err, &exitErr)
			assert.Equal(t, 1, exitErr.ExitCode())
			assert.ErrorContains(t, err, engine+" show -json terraform.tfplan")
			assert.ErrorContains(t, err, "plan diagnostic")
			assert.NotContains(t, err.Error(), "private-state")
			assert.Nil(t, output)

			tf.env = []string{"SHOW_EXIT_CODE=0"}
			output, err = tf.show("-json", "terraform.tfplan")
			require.NoError(t, err)
			assert.JSONEq(t, `{"value":"private-state"}`, string(output))
		})
	}
}

func TestHasChanges(t *testing.T) {
	// Setup the mock terraform executable.
	// This will intercept calls to "terraform" and return controlled output.
	setupMockTerraform(t)

	tests := []struct {
		name           string
		plan           *tfjson.Plan
		expectedResult bool
		expectedError  error
	}{
		{
			name: "no changes",
			plan: &tfjson.Plan{
				FormatVersion:   "1.0",
				ResourceChanges: []*tfjson.ResourceChange{},
				OutputChanges:   map[string]*tfjson.Change{},
			},
			expectedResult: false,
		},
		{
			name: "deferred changes",
			plan: &tfjson.Plan{
				FormatVersion:   "1.0",
				DeferredChanges: []*tfjson.DeferredResourceChange{{}},
			},
			expectedResult: true,
		},
		{
			name: "resource changes",
			plan: &tfjson.Plan{
				FormatVersion: "1.0",
				ResourceChanges: []*tfjson.ResourceChange{
					{
						Change: &tfjson.Change{
							Actions: tfjson.Actions{tfjson.ActionCreate},
						},
					},
				},
			},
			expectedResult: true,
		},
		{
			name: "resource no-op",
			plan: &tfjson.Plan{
				FormatVersion: "1.0",
				ResourceChanges: []*tfjson.ResourceChange{
					{
						Change: &tfjson.Change{
							Actions: tfjson.Actions{tfjson.ActionNoop},
						},
					},
				},
			},
			expectedResult: false,
		},
		{
			name: "output changes",
			plan: &tfjson.Plan{
				FormatVersion: "1.0",
				OutputChanges: map[string]*tfjson.Change{
					"output": {
						Actions: tfjson.Actions{tfjson.ActionCreate},
					},
				},
			},
			expectedResult: true,
		},
		{
			name: "output no-op",
			plan: &tfjson.Plan{
				FormatVersion: "1.0",
				OutputChanges: map[string]*tfjson.Change{
					"output": {
						Actions: tfjson.Actions{tfjson.ActionNoop},
					},
				},
			},
			expectedResult: false,
		},
		{
			name: "resource drift",
			plan: &tfjson.Plan{
				FormatVersion: "1.0",
				ResourceDrift: []*tfjson.ResourceChange{{}},
			},
			expectedResult: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Serialize the test plan to JSON and set it as the mock output.
			// When HasChanges calls "terraform show -json", the mock script
			// will output this JSON.
			output, _ := json.Marshal(tt.plan)
			t.Setenv(mockTerraformOutputEnv, string(output))

			tmpDir := t.TempDir()
			tf := &Terraform{
				dir:          tmpDir,
				planFileName: "terraform.tfplan",
			}

			hasChanges, err := tf.HasChanges()
			if tt.expectedError != nil {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expectedResult, hasChanges)
			}
		})
	}
}

func TestHasChangesUsesCachedPlanJSON(t *testing.T) {
	tf := &Terraform{
		planJSONCache: &tfjson.Plan{
			FormatVersion: "1.0",
			ResourceChanges: []*tfjson.ResourceChange{
				{
					Change: &tfjson.Change{
						Actions: tfjson.Actions{tfjson.ActionCreate},
					},
				},
			},
		},
	}

	hasChanges, err := tf.HasChanges()

	assert.NoError(t, err)
	assert.True(t, hasChanges)
}

func TestPlanUsesCachedText(t *testing.T) {
	setupMockTerraform(t)

	t.Setenv(mockTerraformOutputEnv, "first")
	tf := &Terraform{
		dir:          t.TempDir(),
		planFileName: "terraform.tfplan",
	}

	first, err := tf.Plan()
	assert.NoError(t, err)
	assert.Equal(t, "first\n", *first.Plan)
	assert.Nil(t, first.PlanJSON)

	t.Setenv(mockTerraformOutputEnv, "second")
	second, err := tf.Plan()
	assert.NoError(t, err)
	assert.Equal(t, "first\n", *second.Plan)
	assert.Nil(t, second.PlanJSON)
}

func TestPlanIncludesPlanJSON(t *testing.T) {
	setupMockTerraform(t)

	planJSON := `{"format_version":"1.0","resource_changes":[]}`
	t.Setenv(mockTerraformOutputEnv, "Terraform will perform the following actions")
	t.Setenv(mockTerraformJSONEnv, planJSON)

	tf := &Terraform{
		dir:          t.TempDir(),
		planFileName: "terraform.tfplan",
	}

	result, err := tf.Plan()
	assert.NoError(t, err)
	assert.Equal(t, "Terraform will perform the following actions\n", *result.Plan)
	assert.Equal(t, planJSON+"\n", *result.PlanJSON)

	t.Setenv(mockTerraformJSONEnv, `{"format_version":"1.0","resource_changes":[{"address":"changed"}]}`)
	cached, err := tf.Plan()
	assert.NoError(t, err)
	assert.Equal(t, planJSON+"\n", *cached.PlanJSON)
}

func TestStateUsesCachedJSON(t *testing.T) {
	setupMockTerraform(t)

	t.Setenv(mockTerraformOutputEnv, `{"format_version":"1.0","values":{"root_module":{"resources":[{"address":"aws_s3_bucket.example"}]}}}`)
	tf := &Terraform{
		dir: t.TempDir(),
	}

	first, err := tf.state()
	assert.NoError(t, err)
	assert.Equal(t, "aws_s3_bucket.example", first.Values.RootModule.Resources[0].Address)

	t.Setenv(mockTerraformOutputEnv, `{"format_version":"1.0","values":{"root_module":{"resources":[{"address":"aws_s3_bucket.other"}]}}}`)
	second, err := tf.state()
	assert.NoError(t, err)
	assert.Equal(t, "aws_s3_bucket.example", second.Values.RootModule.Resources[0].Address)
}

// Providers may take their credentials from the stack environment (ARM_* on Azure), so the harness's own
// terraform show must get it like the run steps do, or the run stores no state and no outputs.
func TestOutputUsesStackEnvironment(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
if [ "$ARM_USE_OIDC" != "true" ]; then
  echo "Error building ARM Config: launching Azure CLI" >&2
  exit 1
fi
echo '{"format_version":"1.0","values":{"outputs":{"snapshot_location":{"value":"azblob://snapshots/","type":"string"}}}}'
`
	if err := os.WriteFile(filepath.Join(bin, "terraform"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	tf := New(v1.Config{
		ExecDir: t.TempDir(),
		Run:     &stackrunv1.StackRun{},
		Env:     []string{"ARM_USE_OIDC=true"},
	})

	output, err := tf.Output()
	assert.NoError(t, err)
	assert.Len(t, output, 1)
	assert.Equal(t, "snapshot_location", output[0].Name)
	assert.Equal(t, "azblob://snapshots/", output[0].Value)
}
