package v1

import (
	"context"
	"time"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/artifacts"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/usage"

	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/scm"
)

const (
	SystemPromptFile = "AGENTS.md"

	// RunningToolOutput is the placeholder tool output shown while a tool call is in progress.
	RunningToolOutput = "running..."
)

// MessageCallback persists agent messages from a tool stream.
// callID correlates a tool start (RUNNING/PENDING) with its completion update.
// Empty callID means the controller should always create a new message.
type MessageCallback func(message *console.AgentMessageAttributes, callID string)

// OutputCallback streams incremental tool stdout for a provider tool call ID.
// stdout is the accumulated output so far; the controller converts it to deltas.
type OutputCallback func(callID, stdout string)

// EnrichedPR pairs the Console PR fragment with its live SCM state.
type EnrichedPR struct {
	URL         string
	Title       string
	Details     *scm.PRDetails
	NewComments []scm.PRComment
}

// BabysitContext is passed to BabysitRun when PR state has changed since the last check.
// A nil BabysitContext means nothing has changed and the tool should skip reprompting.
type BabysitContext struct {
	// PRs is the list of open PRs with live SCM state.
	PRs []EnrichedPR
	// Prompt is the pre-built reprompt message for the AI.
	Prompt string
	// LastCheckedAt records the time of the previous check, so the AI can
	// filter comments it has already addressed.
	LastCheckedAt time.Time
	// Branch is the working branch the agent must commit to.
	Branch string
	// RepositoryDir is the absolute path to the cloned repository on disk.
	RepositoryDir string
}

// Tool handles one of the supported AI agents CLI tools.
// The list of supported tools is based on the console.AgentRuntimeType.
type Tool interface {
	// Run executes the tool in the background. Use Config to get the tool configuration
	// and signal when the tool is finished or failed.
	Run(ctx context.Context, options ...exec.Option)

	// BabysitRun is called periodically by the babysit loop.
	// bCtx is non-nil only when PR state has changed and the agent needs reprompting.
	// Returning true exits the loop.
	BabysitRun(ctx context.Context, bCtx *BabysitContext) bool

	// ConfigureBabysitRun ConfigureSystemPrompt prepares system prompt/context files for the provider and puts them in the required directory
	ConfigureBabysitRun() error

	// Configure configures the provider CLI.
	Configure() error

	// OnMessage registers a callback called when a new message is received.
	// callID correlates a tool start (RUNNING/PENDING) with its completion update.
	// Empty callID means the controller should always create a new message.
	OnMessage(MessageCallback)

	// OnOutput registers a callback for incremental tool stdout. Providers that
	// do not stream tool output may leave this unimplemented via DefaultTool.
	OnOutput(OutputCallback)

	// FollowUpRun re-invokes the provider CLI with a user prompt after the
	// initial run, resuming the provider session when a session ID was captured
	// during streaming. It must not write to ErrorChan; failures are returned
	// to the caller. Implementations must not emit followUpPrompt via OnMessage:
	// user reprompts are already persisted as agent messages by the API.
	FollowUpRun(ctx context.Context, followUpPrompt string) error

	// UploadArtifacts collects provider-native session state and other
	// best-effort artifacts for createAgentRunUpload. Failures must not be
	// written to ErrorChan; the controller logs them without failing the run.
	UploadArtifacts(ctx context.Context) (*artifacts.UploadArtifacts, error)

	// RestoreSession downloads and restores a prior session archive so a
	// follow-up cold start can resume provider history. Returns the restored
	// session ID. Failures are returned to the caller and must not be written
	// to ErrorChan.
	RestoreSession(ctx context.Context, sessionURL string) (sessionID string, err error)
}

// DefaultTool is a partial base implementation of the Tool interface.
// It contains the common configuration logic.
type DefaultTool struct {
	Config Config

	onOutput OutputCallback
}

// OnOutput stores the stdout streaming callback used by providers that emit
// incremental tool output.
func (in *DefaultTool) OnOutput(f OutputCallback) {
	in.onOutput = f
}

// EmitOutput forwards accumulated tool stdout to the registered OutputCallback.
func (in *DefaultTool) EmitOutput(callID, stdout string) {
	if in.onOutput == nil || callID == "" || stdout == "" {
		return
	}
	in.onOutput(callID, stdout)
}

type Config struct {
	// WorkDir is the working directory for the tool.
	WorkDir string

	// RepositoryDir is the directory where the cloned repository is located.
	RepositoryDir string

	// FinishedChan is a channel that gets closed when the tool is finished.
	FinishedChan chan struct{}

	// ErrorChan is a channel that returns an error if the tool failed
	// and immediately closes.
	ErrorChan chan error

	// Run is the agent run that is being processed.
	Run *v1.AgentRun

	// Usage accumulates run-level token and cost usage emitted by provider streams.
	Usage *usage.Usage

	// SkipInitialRun skips the actual AI CLI execution in Run() and signals
	// completion immediately. Use this in tests to jump straight to babysitLoop
	// without needing a real Claude/Gemini/Codex process.
	SkipInitialRun bool

	// ResumeFollowup runs the configured prompt as a follow-up turn that
	// resumes a restored session instead of emitting a fresh initial user
	// message. Used when cold-starting a terminal reprompt.
	ResumeFollowup bool
}
