package controller

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/klog/v2"

	gqlclient "github.com/pluralsh/plural/go/client"

	agentrunv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/environment"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/output"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool"
	toolv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/usage"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	internalerrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/scm"
)

// Start starts the manager and waits indefinitely.
// There are a couple of ways to have start return:
//   - An error has occurred in one of the internal operations
//   - All commands have finished their execution
//   - It was running for too long and timed out
//   - Remote cancellation signal was received and stopped the execution
func (in *agentRunController) Start(ctx context.Context) (retErr error) {
	if in.isDevbox() {
		return in.startDevbox(ctx)
	}
	in.Lock()

	ready := false
	defer func() {
		// Only unlock if we haven't reached
		// the internal readiness condition.
		if !ready {
			in.Unlock()
		}

		// Make sure to always run postStart before exiting
		in.postStart(retErr)
	}()

	if retErr = in.prepare(ctx); retErr != nil {
		return retErr
	}

	if retErr = in.preStart(ctx); retErr != nil {
		return retErr
	}

	in.ensureToolCallMessageIDs()
	in.output = output.New(ctx, in.consoleClient)
	in.tool.OnMessage(func(message *gqlclient.AgentMessageAttributes, callID string) {
		in.handleAgentMessage(ctx, message, callID)
	})
	in.tool.OnOutput(func(callID, stdout string) {
		in.handleToolOutput(callID, stdout)
	})

	in.tool.Run(
		ctx,
		exec.WithHook(v1.LifecyclePreStart, in.preExecHook()),
		exec.WithHook(v1.LifecyclePostStart, in.postExecHook()),
	)

	go func() {
		in.babysitLoop(ctx, in.tool.BabysitRun)
		// Close done after the babysit loop exits so the controller's select
		// unblocks only once both Run and babysitting have fully completed.
		close(in.done)
	}()

	ready = true
	in.Unlock()
	select {
	// Stop the execution if provided context is done.
	case <-ctx.Done():
		retErr = context.Cause(ctx)
	// In case of any error finish the execution and return error.
	case err := <-in.errChan:
		retErr = err
	// If execution finished successfully, return without error.
	case <-in.done:
		select {
		case retErr = <-in.errChan:
		default:
		}
	}

	klog.V(log.LogLevelExtended).InfoS("all subroutines finished")
	return retErr
}

// prepare sets up the agent run environment and AI credentials.
func (in *agentRunController) prepare(ctx context.Context) error {
	var err error
	repositoryDir := filepath.Join(in.dir, "shared", "repository")
	if err := environment.ConfigureGitSafeDirectory(repositoryDir); err != nil {
		return fmt.Errorf("configure git safe directory: %w", err)
	}
	if err := environment.ConfigurePrebakeGitSafeDirectories(); err != nil {
		return fmt.Errorf("configure prebake git safe directories: %w", err)
	}

	resumeFollowup := in.applyFollowupBootPrompt()
	if err := in.requireFollowupBootPrompt(resumeFollowup); err != nil {
		return err
	}
	if !resumeFollowup {
		// Mark prompts present at boot as already consumed so only newly
		// queued prompts are dispatched mid-run. Follow-up boot claims the
		// oldest pending prompt itself and advances lastPromptSeq.
		in.initializePromptCursor()
	}
	prepareAttachmentsDir()
	attachDir := "run"
	if resumeFollowup {
		attachDir = promptAttachmentsDir(in.lastPromptSeq)
	}
	in.agentRun.Prompt = in.withAttachments(ctx, attachDir, in.agentRun.Prompt, in.agentRun.Attachments)
	if in.tool, err = tool.New(in.agentRun.Runtime.Type, toolv1.Config{
		WorkDir:        in.dir,
		RepositoryDir:  repositoryDir,
		FinishedChan:   in.done,
		ErrorChan:      in.errChan,
		Run:            in.agentRun,
		Usage:          in.usage,
		ResumeFollowup: resumeFollowup,
	}); err != nil {
		return err
	}

	if err := in.tool.Configure(); err != nil {
		return err
	}
	return in.restoreFollowupSession(ctx)
}

// completeAgentRun updates the agent run status in the Console API
func (in *agentRunController) completeAgentRun(status gqlclient.AgentRunStatus, agentRunErr error) error {
	var errorMsg *string
	if agentRunErr != nil {
		errorMsg = new(agentRunErr.Error())
	}

	statusAttrs := gqlclient.AgentRunStatusAttributes{
		Status: status,
		Error:  errorMsg,
	}

	_, err := in.updateAgentRun(context.Background(), statusAttrs)
	return err
}

func (in *agentRunController) updateAgentRun(ctx context.Context, attrs gqlclient.AgentRunStatusAttributes) (*gqlclient.AgentRunUpdateFragment, error) {
	if in.usage != nil {
		attrs.Usage = in.usage.Attributes()
	}
	agentRun, err := in.consoleClient.UpdateAgentRun(ctx, in.agentRunID, attrs)
	if err != nil {
		return nil, err
	}
	return agentRun, nil
}

// init initializes the controller with the agent run data from Console API
func (in *agentRunController) init() (Controller, error) {
	if len(in.agentRunID) == 0 {
		return nil, fmt.Errorf("could not initialize controller: agent run id is empty")
	}

	if in.consoleClient == nil {
		return nil, fmt.Errorf("could not initialize controller: consoleClient is nil")
	}

	// Fetch agent run from Console API
	agentRunFragment, err := in.consoleClient.GetAgentRun(context.Background(), in.agentRunID)
	if err != nil {
		return nil, fmt.Errorf("could not fetch agent run: %w", err)
	}

	// Convert console fragment to harness type
	in.agentRun = (&agentrunv1.AgentRun{}).FromAgentRunFragment(agentRunFragment)
	if !in.isDevbox() {
		in.usage = usage.New(in.agentRun.Usage)
	}

	klog.V(log.LogLevelInfo).InfoS("found agent run",
		"id", in.agentRun.ID,
		"status", in.agentRun.Status,
		"mode", in.agentRun.Mode,
		"type", in.agentRun.Runtime.Type,
		"repository", in.agentRun.Repository)

	return in, nil
}

// babysitLoop waits for the initial autonomous run, then optionally enters
// post-run phases:
//
//  1. Analysis persistence (if configured)
//  2. Post-run poll (approval mode): queued user prompts or approval → PR prompt
//  3. Babysit loop (if enabled): user prompts on every pushed status, or every promptPollInterval,
//     PR/SCM checks every babysitInterval (default 60s)
//
// When both approval and babysit are enabled, approval follow-up creates the PR
// before step 3; babysit then monitors PRs and continues accepting user prompts.
func (in *agentRunController) babysitLoop(ctx context.Context, callback func(ctx context.Context, bCtx *toolv1.BabysitContext) bool,
) {
	prInterval := time.Duration(in.agentRun.BabysitInterval) * time.Second

	// Wait for initial Run() to complete.
	select {
	case <-ctx.Done():
		return
	case <-in.done:
		return
	case <-in.runDone:
		klog.Info("initial agent run completed, evaluating post-run work")
		if !in.ensureAnalysisPersistedAfterInitialRun(ctx) {
			return
		}
		if in.agentRun.Mode == gqlclient.AgentRunModeAnalyze ||
			in.agentRun.Mode == gqlclient.AgentRunModeReview {
			klog.V(log.LogLevelInfo).InfoS("read-only mode complete, skipping babysit loop", "mode", in.agentRun.Mode)
			return
		}
		if !in.runPostRunPollLoop(ctx) || !in.agentRun.Babysit {
			return
		}
		if in.tool != nil {
			if err := in.tool.ConfigureBabysitRun(); err != nil {
				return
			}
		}
	}

	for {
		agentRun, err := in.runStatus(ctx)
		if err != nil {
			klog.ErrorS(err, "could not poll agent run during babysit", "id", in.agentRunID)
			if in.waitForPoll(ctx) {
				return
			}
			continue
		}
		if agentRun.Status == gqlclient.AgentRunStatusCancelled && !environment.IsDev() {
			in.errChan <- internalerrors.ErrRemoteCancel
			return
		}

		dispatched, err := in.dispatchQueuedUserPrompt(ctx, agentRun, false)
		if err != nil {
			in.errChan <- err
			return
		}
		if dispatched {
			if in.waitForPoll(ctx) {
				return
			}
			continue
		}

		if untilPR := prInterval - time.Since(in.lastBabysitPRPollAt); !in.lastBabysitPRPollAt.IsZero() && untilPR > 0 {
			if in.waitForPollUpTo(ctx, untilPR) {
				return
			}
			continue
		}

		in.lastBabysitPRPollAt = time.Now()
		if in.runBabysitPR(ctx, callback) {
			return
		}

		if in.waitForPoll(ctx) {
			return
		}
	}
}

func (in *agentRunController) runBabysitPR(ctx context.Context, callback func(ctx context.Context, bCtx *toolv1.BabysitContext) bool) bool {
	agentRun, err := in.updateAgentRun(ctx, gqlclient.AgentRunStatusAttributes{Status: gqlclient.AgentRunStatusBabysitting})
	if err != nil {
		klog.ErrorS(err, "failed to update agent run status during babysit")
		return false
	}

	urls := in.resolveBabysitPRURLs(agentRun)
	if len(urls) == 0 {
		klog.V(log.LogLevelInfo).InfoS("no pull requests to babysit, stopping babysit loop")
		return true
	}

	babysitClient, err := in.babysitSCMClient()
	if err != nil {
		klog.ErrorS(err, "failed to initialize babysit grpc client")
		return false
	}

	defer func() { _ = babysitClient.Close() }()

	allDone := true
	for _, prURL := range urls {
		details, err := babysitClient.GetPRSummary(ctx, prURL)
		if err != nil {
			klog.ErrorS(err, "failed to fetch PR summary via mcp sidecar", "url", prURL)
			allDone = false // If we can't check, don't exit babysit
			break
		}
		if details.Pollable() {
			allDone = false
			break
		}
	}

	if allDone {
		klog.V(log.LogLevelInfo).InfoS("all pull requests are merged or closed in SCM, stopping babysit loop")
		return true
	}

	bCtx := in.buildBabysitContext(ctx, urls, babysitClient)
	if bCtx == nil {
		return false
	}

	if _, err = in.updateAgentRun(ctx, gqlclient.AgentRunStatusAttributes{Status: gqlclient.AgentRunStatusRunning}); err != nil {
		klog.ErrorS(err, "failed to update agent run status during babysit")
		return false
	}

	stop := callback(ctx, bCtx)
	in.uploadAgentRunArtifacts(context.Background())
	return stop
}

func (in *agentRunController) babysitSCMClient() (scm.GRPCClient, error) {
	if in.newBabysitClient != nil {
		return in.newBabysitClient()
	}
	return scm.NewGRPCClient(common.AgentMCPGRPCAddress)
}

// resolveBabysitPRURLs returns the PR URLs the babysit loop should poll via SCM.
// Created PR URLs take precedence; followupPrUrl is used when the run has no
// associated PRs (the follow-up path).
func (in *agentRunController) resolveBabysitPRURLs(agentRun *gqlclient.AgentRunUpdateFragment) []string {
	if urls := createdPRURLs(agentRun); len(urls) > 0 {
		in.babysitPRURLs = urls
		return urls
	}
	if url := followupPRURL(agentRun, in.agentRun); url != "" {
		in.babysitPRURLs = []string{url}
		return in.babysitPRURLs
	}
	return in.babysitPRURLs
}

func createdPRURLs(agentRun *gqlclient.AgentRunUpdateFragment) []string {
	if agentRun == nil {
		return nil
	}
	var urls []string
	seen := map[string]struct{}{}
	for _, pr := range agentRun.PullRequests {
		if pr == nil {
			continue
		}
		u := strings.TrimSpace(pr.URL)
		if u == "" {
			continue
		}
		if _, ok := seen[u]; ok {
			continue
		}
		seen[u] = struct{}{}
		urls = append(urls, u)
	}
	return urls
}

func followupPRURL(agentRun *gqlclient.AgentRunUpdateFragment, harnessRun *agentrunv1.AgentRun) string {
	if agentRun != nil && agentRun.FollowupPrURL != nil {
		if u := strings.TrimSpace(*agentRun.FollowupPrURL); u != "" {
			return u
		}
	}
	if harnessRun != nil {
		return strings.TrimSpace(harnessRun.PRURL)
	}
	return ""
}

// buildBabysitContext fetches live PR data from the SCM provider, computes a
// dedup SHA, and returns a populated BabysitContext if the state has changed
// since the last check. Returns nil when nothing has changed (no reprompt needed).
func (in *agentRunController) buildBabysitContext(ctx context.Context, prURLs []string, babysitClient scm.GRPCClient) *toolv1.BabysitContext {
	var enriched []toolv1.EnrichedPR
	var details []*scm.PRDetails
	for _, prURL := range prURLs {
		if prURL == "" {
			continue
		}

		d, err := babysitClient.GetPRDetails(ctx, prURL)
		if err != nil {
			klog.ErrorS(err, "failed to fetch PR details via mcp sidecar", "url", prURL)
			continue
		}
		if !d.Pollable() {
			continue
		}

		enriched = append(enriched, toolv1.EnrichedPR{
			URL:         prURL,
			Title:       d.Title,
			Details:     d,
			NewComments: in.newOrUpdatedPRComments(prURL, d.Comments),
		})
		details = append(details, d)
	}

	if len(enriched) == 0 {
		return nil
	}

	sha, err := scm.PRStateHash(details...)
	if err != nil {
		klog.ErrorS(err, "failed to compute PR state hash")
		return nil
	}

	if in.lastPRSHA == "" && !in.isDevbox() {
		for _, e := range enriched {
			in.recordSeenPRComments(e.URL, e.Details.Comments)
		}
		in.lastPRSHA = sha
		in.lastPRCheckAt = time.Now()
		klog.V(log.LogLevelExtended).InfoS("PR state baseline recorded, skipping reprompt")
		return nil
	}

	if sha == in.lastPRSHA {
		for _, e := range enriched {
			in.recordSeenPRComments(e.URL, e.Details.Comments)
		}
		klog.V(log.LogLevelExtended).InfoS("PR state unchanged, skipping reprompt")
		return nil
	}

	if !hasBabysitActivity(enriched) {
		in.lastPRSHA = sha
		in.lastPRCheckAt = time.Now()
		klog.V(log.LogLevelExtended).InfoS("PR state changed without new comments or failing CI, skipping reprompt")
		return nil
	}

	// Determine working branch from the live PR head ref.
	// Fall back to a generic placeholder if none of the PRs carry a head ref.
	branch := "your working branch"
	for _, e := range enriched {
		if e.Details != nil && e.Details.HeadRef != "" {
			branch = e.Details.HeadRef
			break
		}
	}

	repositoryDir := filepath.Join(in.dir, "shared", "repository")
	prompt := buildBabysitPrompt(branch, repositoryDir, enriched, in.lastPRCheckAt)

	// Persist the new SHA and timestamp so the next tick can diff against it.
	for _, e := range enriched {
		in.recordSeenPRComments(e.URL, e.Details.Comments)
	}
	in.lastPRSHA = sha
	in.lastPRCheckAt = time.Now()

	return &toolv1.BabysitContext{
		PRs:           enriched,
		Prompt:        prompt,
		LastCheckedAt: in.lastPRCheckAt,
		Branch:        branch,
		RepositoryDir: repositoryDir,
	}
}

// buildBabysitPrompt constructs a structured reprompt message for the AI agent
// describing new PR activity (comments and CI failures) since the last check.
func buildBabysitPrompt(branch, _ string, prs []toolv1.EnrichedPR, lastChecked time.Time) string {
	lastCheckedStr := "<beginning>"
	if !lastChecked.IsZero() {
		lastCheckedStr = lastChecked.UTC().Format(time.RFC3339)
	}

	var sb strings.Builder
	_, _ = fmt.Fprintf(&sb,
		"Your pull requests have new activity since %s. Act on the new comments and failures now.\n"+
			"Every human-authored comment below is actionable unless it is clearly informational; prioritize it over resuming the original task. "+
			"Consider bot and automated feedback too, but do not let it displace actionable human instructions.\n\n",
		lastCheckedStr,
	)

	for _, e := range prs {
		_, _ = fmt.Fprintf(&sb, "## PR: %s\nURL: %s\n", e.Title, e.URL)
		_, _ = fmt.Fprintf(&sb, "### Branch: %s\n", branch)
		if len(e.NewComments) > 0 {
			sb.WriteString("### New or updated comments since last reprompt\n\n")
			for _, c := range e.NewComments {
				body := strings.ReplaceAll(c.Body, "\n", "\n  > ")
				location := ""
				if commentLocation := c.Location(); commentLocation != "" {
					location = fmt.Sprintf(" on `%s`", commentLocation)
				}
				if c.Reactable() {
					_, _ = fmt.Fprintf(&sb, "- **%s**%s at %s (commentId: `%s`):\n  > %s\n\n",
						c.Author, location, c.CreatedAt.UTC().Format(time.RFC3339), c.ReactableID(), body)
				} else {
					_, _ = fmt.Fprintf(&sb, "- **%s**%s at %s (reviewId: `%s`, not reactable):\n  > %s\n\n",
						c.Author, location, c.CreatedAt.UTC().Format(time.RFC3339), c.ReactableID(), body)
				}
			}
		} else {
			sb.WriteString("No new or updated comments since last reprompt.\n\n")
		}

		// CI check status.
		var failing, pending []scm.CICheck
		for _, ci := range e.Details.CIChecks {
			switch ci.Conclusion {
			case "failure", "timed_out", "cancelled":
				failing = append(failing, ci)
			case "":
				if ci.Status != "completed" {
					pending = append(pending, ci)
				}
			}
		}
		if len(failing) > 0 {
			sb.WriteString("### Failing CI checks — diagnose before changing code\n\n")
			sb.WriteString("Fetch logs with plural MCP `getCILogs` and classify each failure.\n")
			sb.WriteString("- **Fix and push** only when the logs show a defect caused by this PR's code, tests, or config.\n")
			sb.WriteString("- **Do not commit or push** if it is a CI flake: transient network/DNS errors, third-party registry or API outages, rate limits, runner eviction, cancelled jobs, or similar infrastructure issues not caused by this PR. Report the flake and stop; do not push a no-op or retry commit.\n\n")
			for _, ci := range failing {
				_, _ = fmt.Fprintf(&sb, "- **%s**: %s (%s)\n", ci.Name, ci.Status, ci.Conclusion)
			}
			sb.WriteString("\n")
		}
		if len(pending) > 0 {
			sb.WriteString("### CI checks still running\n\n")
			sb.WriteString("Do not wait for or poll these checks. The harness keeps monitoring the PR and will reprompt you if they fail.\n\n")
			for _, ci := range pending {
				_, _ = fmt.Fprintf(&sb, "- **%s**: %s\n", ci.Name, ci.Status)
			}
			sb.WriteString("\n")
		}
		if len(failing) == 0 && len(pending) == 0 {
			sb.WriteString("All CI checks passed.\n\n")
		}
	}
	sb.WriteString("Handle only the activity above, then end this turn. PR monitoring runs outside your session: " +
		"the harness polls CI and comments itself and starts a new turn when there is more to act on, " +
		"so do not loop, sleep, or repeatedly call `getPRState` waiting for changes.\n")
	return sb.String()
}

func hasBabysitActivity(prs []toolv1.EnrichedPR) bool {
	for _, pr := range prs {
		if len(pr.NewComments) > 0 {
			return true
		}
		if pr.Details != nil && hasFailingCICheck(pr.Details.CIChecks) {
			return true
		}
	}

	return false
}

func hasFailingCICheck(checks []scm.CICheck) bool {
	for _, ci := range checks {
		switch ci.Conclusion {
		case scm.CICheckConclusionFailure, "timed_out", scm.CICheckConclusionCancelled:
			return true
		}
	}

	return false
}

func (in *agentRunController) newOrUpdatedPRComments(prURL string, comments []scm.PRComment) []scm.PRComment {
	in.ensureSeenPRCommentBodies()

	var result []scm.PRComment
	for _, comment := range comments {
		key := prCommentKey(prURL, comment)
		if body, ok := in.seenPRCommentBodies[key]; !ok || body != comment.Body {
			result = append(result, comment)
		}
	}

	return result
}

func (in *agentRunController) recordSeenPRComments(prURL string, comments []scm.PRComment) {
	in.ensureSeenPRCommentBodies()

	for _, comment := range comments {
		in.seenPRCommentBodies[prCommentKey(prURL, comment)] = comment.Body
	}
}

func (in *agentRunController) ensureSeenPRCommentBodies() {
	if in.seenPRCommentBodies == nil {
		in.seenPRCommentBodies = make(map[string]string)
	}
}

func prCommentKey(prURL string, comment scm.PRComment) string {
	return prURL + "|" + comment.ReactableID()
}

// NewAgentRunController creates a new agent run controller
func NewAgentRunController(opts ...Option) (Controller, error) {
	finishedChan := make(chan struct{})
	errChan := make(chan error, 1)
	ctrl := &agentRunController{
		errChan: errChan,
		done:    finishedChan,
		runDone: make(chan struct{}),
	}

	for _, option := range opts {
		option(ctrl)
	}

	return ctrl.init()
}
