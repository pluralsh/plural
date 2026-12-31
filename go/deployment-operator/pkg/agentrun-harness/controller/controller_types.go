package controller

import (
	"context"
	"sync"
	"time"

	agentrunv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/events"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/output"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/usage"
	console "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/scm"
)

type Controller interface {
	Start(ctx context.Context) error
}

type agentRunController struct {
	sync.Mutex

	// agentRun is the agent run that is being processed
	agentRun *agentrunv1.AgentRun

	// agentRunID is the ID of the agent run that is being processed
	agentRunID string

	// consoleClient is the client for Console API
	consoleClient console.Client

	// status serves the run's status from Console's pushes. When nil, every check fetches it.
	status *events.Status

	// kicks fires when Console pushes a new status, so polls don't wait for the next tick.
	kicks <-chan struct{}

	// tool is the agent run tool that is being executed
	tool v1.Tool

	// usage tracks token and cost usage emitted by the provider stream.
	usage *usage.Usage

	// dir is the working directory where the repository will be cloned.
	dir string

	// errChan signals that an error occurred during command execution
	errChan chan error

	// done signals that all commands execution is finished
	done chan struct{}

	// runDone signals that the initial AI tool Run() has completed.
	// The babysit loop waits on this before its first tick so that
	// BabysitRun is never called concurrently with the initial Run.
	runDone chan struct{}

	// lastPRSHA is the dedup hash of the last-seen PR state (comments + CI checks).
	// The babysit loop skips reprompting when this matches the current state.
	lastPRSHA string

	// lastPRCheckAt is the time the agent last established or updated its PR baseline.
	lastPRCheckAt time.Time

	// lastPromptSeq is the latest follow-up prompt sequence the controller sent
	// back to the agent after the initial run.
	lastPromptSeq int64

	// lastBabysitPRPollAt is when PR/SCM babysit work last ran. Queued user
	// prompts are polled more frequently via promptPollInterval.
	lastBabysitPRPollAt time.Time

	// babysitPRURLs are the PR URLs polled via SCM for mergeability. Created
	// PR URLs take precedence over followupPrUrl.
	babysitPRURLs []string

	// newBabysitClient, if set, constructs the SCM client used by the babysit
	// loop. Tests inject a fake; production leaves this nil and dials the sidecar.
	newBabysitClient func() (scm.GRPCClient, error)

	// approvalPromptSent ensures the approval-unblocked prompt is only sent once.
	approvalPromptSent bool

	// seenPRCommentBodies tracks comment IDs and bodies already considered by
	// babysit. This catches delayed SCM API visibility even when created_at is old.
	seenPRCommentBodies map[string]string

	// toolCallMu guards toolCallMessageIDs.
	toolCallMu sync.RWMutex

	// toolCallMessageIDs maps provider tool call IDs to Console agent message IDs
	// so long-running tools can be created on start and updated on completion.
	toolCallMessageIDs map[string]string

	// toolCallWriteMu serializes tool call message writes, so a delayed create can't race the
	// tool's later updates and output. It guards pendingToolCalls.
	toolCallWriteMu sync.Mutex

	// pendingToolCalls holds open tool calls whose create is delayed by toolCallCreateDelay.
	pendingToolCalls map[string]*pendingToolCall
	pendingSeq       uint64

	// toolCallCreateDelay overrides defaultToolCallCreateDelay when set.
	toolCallCreateDelay time.Duration

	// output streams buffered tool stdout to Console.
	output *output.Streamer
}

type Option func(*agentRunController)
