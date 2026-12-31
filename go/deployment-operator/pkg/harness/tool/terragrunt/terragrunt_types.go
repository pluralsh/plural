package terragrunt

import (
	toolv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/tool/v1"
)

// Terragrunt implements tool.Tool interface.
type Terragrunt struct {
	toolv1.DefaultTool

	// workDir is the root directory where the stack tarball was extracted.
	workDir string

	// dir is a working directory used by harness.
	dir string

	// planFileName is a terraform plan file name.
	// Default: terraform.tfplan
	planFileName string

	// variablesFileName is a terraform variables file name.
	// Default: plural.auto.tfvars.json
	variablesFileName string

	// variables is a JSON encoded string representing
	// terraform variable file.
	variables *string

	// parallelism is the number of parallel terraform operations.
	// Default: 10
	parallelism *int64

	// refresh is a flag to refresh the state.
	// Default: true
	refresh *bool

	// env is the stack run environment. The harness's own terragrunt calls need it like the run steps do, since
	// providers may take their credentials from it (e.g. ARM_* variables on Azure).
	env []string

	// runAll runs terragrunt across every unit under dir.
	runAll bool

	// outDir stores per-unit plan files for a runAll plan.
	outDir string

	// jsonOutDir stores per-unit JSON plans for a runAll plan.
	jsonOutDir string
}
