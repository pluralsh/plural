package harness

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/proc"
)

// AgySignedIn checks the same private home as ACP. Never capture account details.
// Exit 1 means signed out. A missing binary or a timeout is a different failure.
func (s *Spec) AgySignedIn(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := proc.CommandContext(ctx, s.Path, "login", "--status")
	cmd.Env, cmd.Dir = s.Env, s.Dir
	err := proc.Run(cmd)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && ctx.Err() == nil {
		return false, nil
	}
	return err == nil, err
}
