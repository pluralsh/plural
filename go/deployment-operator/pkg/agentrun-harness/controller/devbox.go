package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gqlgo/gqlgenc/clientv2"

	console "github.com/pluralsh/plural/go/client"
	agentrunv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	toolv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/v1"
	internalerrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"
)

const devboxTurnPollInterval = 2 * time.Second

func (in *agentRunController) isDevbox() bool {
	return in.agentRun != nil && in.agentRun.RunnerType == console.AgentRunnerTypeDevbox
}

// Every request identifies a logical turn. Console persists its prompt ID before
// delivery, so losing a response or replacing the pod resumes the same turn.
func (in *agentRunController) startDevbox(ctx context.Context) (err error) {
	switch in.agentRun.Status {
	case console.AgentRunStatusSuccessful, console.AgentRunStatusFailed, console.AgentRunStatusCancelled:
		return nil
	case console.AgentRunStatusPending, console.AgentRunStatusRunning, console.AgentRunStatusBabysitting, console.AgentRunStatusPendingApproval:
	default:
		return fmt.Errorf("unknown devbox agent run status %q", in.agentRun.Status)
	}
	defer func() { err = in.finishDevboxRun(ctx, err) }()

	if in.agentRun.Status == console.AgentRunStatusPending {
		if _, err := in.updateAgentRun(ctx, console.AgentRunStatusAttributes{Status: console.AgentRunStatusRunning}); err != nil {
			return err
		}
	}
	key, prompt := "initial", devboxInitialPrompt(in.agentRun)
	if in.applyFollowupBootPrompt() {
		key, prompt = fmt.Sprintf("user:%d", in.lastPromptSeq), in.agentRun.Prompt
		if in.agentRun.Mode == console.AgentRunModeWrite && in.agentRun.Approval && in.agentRun.ApprovedAt == nil {
			prompt = "The run requires fresh approval before you push or open a pull request.\n\n" + prompt
		}
	}
	if err := in.devboxTurn(ctx, key, prompt, devboxTurnPollInterval); err != nil {
		return err
	}
	// Replaying queued keys is safe after a restart. Advancing to the largest
	// sequence at startup would skip prompts that arrived while the pod was down.
	if err := in.drainDevboxPrompts(ctx); err != nil {
		return err
	}
	close(in.runDone)
	in.babysitLoop(ctx, func(ctx context.Context, bCtx *toolv1.BabysitContext) bool {
		if err := in.devboxTurn(ctx, "babysit:"+in.lastPRSHA, bCtx.Prompt, devboxTurnPollInterval); err != nil {
			in.errChan <- err
			return true
		}
		return false
	})
	select {
	case err := <-in.errChan:
		return err
	default:
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return in.drainDevboxPrompts(ctx)
}

func (in *agentRunController) drainDevboxPrompts(ctx context.Context) error {
	run, err := in.consoleClient.GetAgentRun(ctx, in.agentRunID)
	if err != nil {
		return err
	}
	for prompt := nextPrompt(run.Prompts, in.lastPromptSeq); prompt != nil; prompt = nextPrompt(run.Prompts, in.lastPromptSeq) {
		if err := in.devboxTurn(ctx, fmt.Sprintf("user:%d", prompt.Seq), prompt.Prompt, devboxTurnPollInterval); err != nil {
			return err
		}
		in.lastPromptSeq = prompt.Seq
	}
	return nil
}

func devboxInitialPrompt(run *agentrunv1.AgentRun) string {
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "Work in the devbox checkout for repository %s.", run.Repository)
	if run.Branch != nil {
		fmt.Fprintf(&prompt, " Use base branch %q.", *run.Branch)
	}
	if run.HeadBranch != nil {
		fmt.Fprintf(&prompt, " Use working branch %q.", *run.HeadBranch)
	}
	if run.PRURL != "" {
		fmt.Fprintf(&prompt, " The existing pull request is %s.", run.PRURL)
	}

	switch run.Mode {
	case console.AgentRunModeAnalyze:
		prompt.WriteString(" Investigate the task without modifying the repository, pushing commits or creating a pull request.")
	case console.AgentRunModeReview:
		fmt.Fprintf(&prompt, " Review the existing pull request at %s depth. Submit findings using agentPrReview. Do not edit the repository or create another pull request.", run.ReviewDepth)
	case console.AgentRunModeWrite:
		if run.HeadBranch == nil || *run.HeadBranch == "" {
			fmt.Fprintf(&prompt, " Work on the branch %q starting from the specified base. Use this exact head for any push and create_pull_request.", "devbox/run-"+run.ID)
		}
		switch {
		case run.Approval && run.ApprovedAt == nil:
			prompt.WriteString(" Prepare the requested changes for review and wait for the user to approve this run before pushing or opening a pull request.")
		case run.PRURL != "":
			prompt.WriteString(" Update the existing pull request and push the changes to its branch.")
		default:
			prompt.WriteString(" Commit and push the requested changes, then open a pull request with create_pull_request.")
		}
	}
	prompt.WriteString(" Use fetchAgentRunTodos and updateAgentRunTodos to maintain the workbench plan. Before finishing, call updateAgentRunAnalysis with a non-empty summary and detailed analysis.")
	for _, skill := range run.Skills {
		fmt.Fprintf(&prompt, "\n\nSkill %s\n%s", skill.Name, skill.Contents)
	}
	fmt.Fprintf(&prompt, "\n\nUser task\n%s", run.Prompt)
	return prompt.String()
}

func (in *agentRunController) followUp(ctx context.Context, key, prompt string) error {
	if in.isDevbox() {
		return in.devboxTurn(ctx, key, prompt, devboxTurnPollInterval)
	}
	return in.tool.FollowUpRun(ctx, prompt)
}

// A lost status-update response must preserve the outcome of the remote turn.
// Console serializes the final update with reprompts and owner cancellation.
func (in *agentRunController) finishDevboxRun(ctx context.Context, outcome error) error {
	attrs := console.AgentRunStatusAttributes{Status: console.AgentRunStatusSuccessful}
	if errors.Is(outcome, internalerrors.ErrRemoteCancel) {
		attrs.Status = console.AgentRunStatusCancelled
	} else if outcome != nil {
		attrs.Status = console.AgentRunStatusFailed
		attrs.Error = new(outcome.Error())
	}
	if err := pollDevbox(ctx, devboxTurnPollInterval, func() (bool, error) {
		_, err := in.updateAgentRun(ctx, attrs)
		return err == nil, err
	}); err != nil {
		return err
	}
	return outcome
}

func (in *agentRunController) devboxTurn(ctx context.Context, key, prompt string, interval time.Duration) error {
	return pollDevbox(ctx, interval, func() (bool, error) {
		turn, err := in.consoleClient.DevboxAgentRunTurn(ctx, in.agentRunID, key, prompt)
		if err != nil {
			return false, fmt.Errorf("devbox turn %s: %w", key, err)
		}
		if turn == nil {
			return false, fmt.Errorf("devbox turn %s returned no state", key)
		}
		switch turn.State {
		case "pending", "running":
			return false, nil
		case "successful":
			return true, nil
		case "cancelled":
			return false, internalerrors.ErrRemoteCancel
		case "failed":
			if turn.Error != nil {
				return false, fmt.Errorf("devbox turn %s failed: %s", key, *turn.Error)
			}
			return false, fmt.Errorf("devbox turn %s failed", key)
		default:
			return false, fmt.Errorf("unknown devbox turn state %q", turn.State)
		}
	})
}

func pollDevbox(ctx context.Context, interval time.Duration, reconcile func() (bool, error)) error {
	for {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		done, err := reconcile()
		if done || (err != nil && !retryDevboxTurn(err)) {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(interval):
		}
	}
}

func retryDevboxTurn(err error) bool {
	var response *clientv2.ErrorResponse
	if errors.As(err, &response) {
		return response.NetworkError != nil && (response.NetworkError.Code >= 500 || response.NetworkError.Code == http.StatusTooManyRequests || response.NetworkError.Code == http.StatusRequestTimeout)
	}
	var networkError net.Error
	return errors.As(err, &networkError) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}
