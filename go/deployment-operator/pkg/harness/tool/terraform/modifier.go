package terraform

import (
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/samber/lo"

	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/tool/v1"
)

// WithLockTimeout lets a queued run wait for its predecessor to unlock. Explicit
// CLI flags take precedence over Terraform's environment defaults, so check both.
func WithLockTimeout(args, env []string) []string {
	if len(args) == 0 {
		return args
	}
	switch args[0] {
	case "init", "plan", "apply", "destroy":
	default:
		return args
	}

	if hasLockOption(args[1:]) {
		return args
	}
	for _, key := range []string{"TF_CLI_ARGS", "TF_CLI_ARGS_" + args[0]} {
		value := os.Getenv(key)
		for _, entry := range env {
			if v, ok := strings.CutPrefix(entry, key+"="); ok {
				value = v
			}
		}
		if hasLockOption(strings.Fields(value)) {
			return args
		}
	}

	// Terraform stops parsing options at the saved plan filename.
	return slices.Concat(args[:1], []string{"-lock-timeout=1m"}, args[1:])
}

func hasLockOption(args []string) bool {
	for _, arg := range args {
		arg = strings.Trim(arg, "'\"")
		name, _, _ := strings.Cut(arg, "=")
		if name == "-lock-timeout" || name == "--lock-timeout" || arg == "-lock=false" || arg == "--lock=false" {
			return true
		}
	}
	return false
}

// Args implements [v1.ArgsModifier] type.
func (in *PlanArgsModifier) Args(args []string) []string {
	if !lo.Contains(args, "plan") {
		return args
	}

	if in.parallelism != nil {
		args = append(args, fmt.Sprintf("-parallelism=%d", *in.parallelism))
	}

	if in.refresh != nil {
		args = append(args, fmt.Sprintf("-refresh=%t", *in.refresh))
	}

	return append(args, fmt.Sprintf("-out=%s", in.planFileName))
}

func (in *Terraform) NewPlanArgsModifier(planFileName string) v1.Modifier {
	return &PlanArgsModifier{planFileName: planFileName, parallelism: in.parallelism, refresh: in.refresh}
}

// Args implements [v1.ArgsModifier] type.
func (in *ApplyArgsModifier) Args(args []string) []string {
	if !lo.Contains(args, "apply") {
		return args
	}

	if !helpers.Exists(path.Join(in.dir, in.planFileName)) || lo.Contains(args, in.planFileName) {
		return args
	}

	if in.parallelism != nil {
		args = append(args, fmt.Sprintf("-parallelism=%d", *in.parallelism))
	}

	return append(args, in.planFileName)
}

func (in *Terraform) NewApplyArgsModifier(dir, planFileName string) v1.Modifier {
	return &ApplyArgsModifier{planFileName: planFileName, dir: dir, parallelism: in.parallelism, refresh: in.refresh}
}
