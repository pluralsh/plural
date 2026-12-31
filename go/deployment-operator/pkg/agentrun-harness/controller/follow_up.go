package controller

import (
	"context"
	"fmt"
	"strings"

	gqlclient "github.com/pluralsh/plural/go/client"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
)

// runFollowUpPrompt re-invokes the provider in the same session with a new user
// or harness-authored prompt. When restorePendingApproval is true the run is
// returned to pending_approval after the follow-up so the post-run poll loop
// can continue waiting for approval.
func (in *agentRunController) runFollowUpPrompt(ctx context.Context, key, prompt string, restorePendingApproval bool) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil
	}

	if _, err := in.updateAgentRun(ctx, gqlclient.AgentRunStatusAttributes{Status: gqlclient.AgentRunStatusRunning}); err != nil {
		return fmt.Errorf("could not update agent run status before follow-up: %w", err)
	}

	if err := in.followUp(ctx, key, prompt); err != nil {
		return err
	}

	if restorePendingApproval && in.requiresApprovalFollowUp() {
		if err := in.enterPendingApproval(ctx); err != nil {
			return err
		}
	} else {
		in.uploadAgentRunArtifacts(context.Background())
	}

	return nil
}

// dispatchQueuedUserPrompt consumes the next queued user prompt, if the polled status lists one.
// The full run, with prompt text and attachments, is only fetched then. Returns true when a
// prompt was dispatched.
func (in *agentRunController) dispatchQueuedUserPrompt(ctx context.Context, status *gqlclient.AgentRunStatusFragment, restorePendingApproval bool) (bool, error) {
	if !hasPromptAfter(status.Prompts, in.lastPromptSeq) {
		return false, nil
	}

	run, err := in.consoleClient.GetAgentRun(ctx, in.agentRunID)
	if err != nil {
		klog.ErrorS(err, "could not fetch queued user prompts", "id", in.agentRunID)
		return true, nil
	}
	prompt := nextPrompt(run.Prompts, in.lastPromptSeq)
	if prompt == nil {
		// Only blank prompts are queued, which are never dispatched, so don't refetch for them.
		in.lastPromptSeq = max(in.lastPromptSeq, maxPromptSeq(run.Prompts))
		return false, nil
	}
	return true, in.dispatchUserPrompt(ctx, prompt, restorePendingApproval)
}

func hasPromptAfter(prompts []*gqlclient.AgentRunStatusFragment_Prompts, after int64) bool {
	for _, prompt := range prompts {
		if prompt != nil && prompt.Seq > after {
			return true
		}
	}
	return false
}

func (in *agentRunController) dispatchUserPrompt(ctx context.Context, prompt *gqlclient.AgentPromptFragment, restorePendingApproval bool) error {
	in.lastPromptSeq = prompt.Seq
	klog.V(log.LogLevelInfo).InfoS(
		"dispatching queued user prompt",
		"id", in.agentRunID,
		"seq", prompt.Seq,
		"restorePendingApproval", restorePendingApproval,
	)
	text := prompt.Prompt
	if !in.isDevbox() {
		text = in.withAttachments(ctx, promptAttachmentsDir(prompt.Seq), text, prompt.Attachments)
	}
	return in.runFollowUpPrompt(ctx, fmt.Sprintf("user:%d", prompt.Seq), text, restorePendingApproval)
}

// dispatchApprovalGrantedPrompt unlocks PR creation after the user approves.
func (in *agentRunController) dispatchApprovalGrantedPrompt(ctx context.Context, run *gqlclient.AgentRunStatusFragment) error {
	in.agentRun.ApprovedAt = run.ApprovedAt
	in.agentRun.HeadBranch = run.HeadBranch
	in.approvalPromptSent = true

	headBranch := ""
	if run.HeadBranch != nil {
		headBranch = *run.HeadBranch
	}

	klog.V(log.LogLevelInfo).InfoS(
		"agent run approved, sending PR follow-up prompt",
		"id", in.agentRunID,
		"headBranch", headBranch,
	)
	prompt := buildApprovalGrantedPrompt(headBranch)
	if in.isDevbox() {
		prompt = "The user approved the proposed changes. Commit and push them."
		if in.agentRun.PRURL == "" {
			prompt += " Open the pull request using create_pull_request."
		} else {
			prompt += " Update the existing pull request at " + in.agentRun.PRURL + "."
		}
		if headBranch == "" {
			headBranch = "devbox/run-" + in.agentRunID
		}
		prompt += fmt.Sprintf(" Use the exact head branch %q.", headBranch)
	}
	return in.runFollowUpPrompt(ctx, "approval:"+*run.ApprovedAt, prompt, false)
}
