package v1

import (
	"strings"
	"time"

	"github.com/samber/lo"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/internal/controller"
	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
)

const (
	// defaultTimeout is the default timeout for AI provider CLI execution.
	defaultTimeout = 120 * time.Minute

	// defaultBashTimeout is the default timeout for any bash command Claude executes.
	defaultBashTimeout = 30 * time.Minute

	// defaultBashMaxTimeout is the maximum time Claude is permitted to wait
	// for a command before it is terminated.
	defaultBashMaxTimeout = defaultTimeout

	// defaultInactivityTimeout is the default Gemini CLI timeout for the process,
	// tool call, or session if there is no output or input detected.
	defaultInactivityTimeout = defaultBashTimeout

	defaultBabysitInterval = int64(60) // seconds between PR/SCM babysit checks
)

type AgentRun struct {
	RunnerType  console.AgentRunnerType  `json:"runnerType"`
	ID          string                   `json:"id"`
	Prompt      string                   `json:"prompt"`
	Repository  string                   `json:"repository"`
	Branch      *string                  `json:"branch,omitempty"`
	HeadBranch  *string                  `json:"headBranch,omitempty"`
	Mode        console.AgentRunMode     `json:"mode"`
	ReviewDepth console.AgentReviewDepth `json:"reviewDepth"`
	Status      console.AgentRunStatus   `json:"status"`
	FlowID      *string                  `json:"flowId,omitempty"`
	User        *AgentUser               `json:"user,omitempty"`

	// Credentials for SCM and Plural Console
	ScmCreds    *console.ScmCredentialFragment `json:"scmCreds,omitempty"`
	PluralCreds *console.PluralCredsFragment   `json:"pluralCreds,omitempty"`

	// Runtime information
	Runtime *AgentRuntime `json:"runtime,omitempty"`
	Prompts []*console.AgentPromptFragment
	Skills  []AgentSkill

	// Attachments are files attached to the initial prompt, downloaded before the run starts.
	Attachments []*console.AgentAttachmentFragment
	Usage       *console.AgentRunUsage

	DindEnabled    bool
	BrowserEnabled bool
	MemoryEnabled  bool

	Babysit         bool
	BabysitInterval int64
	Approval        bool
	ApprovedAt      *string
	Followup        bool
	PRURL           string
	// SessionURL is the signed download URL for the uploaded agent session
	// archive, when object-store uploads are enabled.
	SessionURL string
}

// AgentUser is the Console user who initiated the agent run. Git commits
// created by the run use this identity when it is available.
type AgentUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type AgentSkill struct {
	Name        string
	Description *string
	Contents    string
}

type AgentRuntime struct {
	ID             string                   `json:"id"`
	Name           string                   `json:"name"`
	Type           console.AgentRuntimeType `json:"type"`
	AiProxy        bool                     `json:"aiProxy"`
	Memory         bool                     `json:"memory"`
	StreamingProxy bool                     `json:"streamingProxy"`
	Config         *AgentRuntimeConfig      `json:"config,omitempty"`
	ExaConnection  bool                     `json:"exaConnection,omitempty"`
}

type AgentRuntimeConfig struct {
	Claude   *ClaudeConfig   `json:"claude,omitempty"`
	OpenCode *OpencodeConfig `json:"opencode,omitempty"`
	Gemini   *GeminiConfig   `json:"gemini,omitempty"`
	Codex    *CodexConfig    `json:"codex,omitempty"`
	Pi       *PiConfig       `json:"pi,omitempty"`
}

type OpencodeConfig struct {
	Provider         string        `json:"provider"`
	Endpoint         string        `json:"endpoint"`
	Model            string        `json:"model,omitempty"`
	Method           string        `json:"method,omitempty"`
	Token            string        `json:"token,omitempty"`
	OpenAICompatible bool          `json:"openaiCompatible,omitempty"`
	Timeout          time.Duration `json:"timeout,omitempty"`
}

type ClaudeConfig struct {
	ApiKey         string        `json:"apiKey"`
	Model          string        `json:"model,omitempty"`
	ExtraArgs      []string      `json:"extraArgs,omitempty"`
	Timeout        time.Duration `json:"timeout"`
	BashTimeout    time.Duration `json:"bashTimeout"`
	BashMaxTimeout time.Duration `json:"bashMaxTimeout"`
	Endpoint       *string       `json:"endpoint,omitempty"`
}

type GeminiConfig struct {
	APIKey            string        `json:"apiKey"`
	Model             string        `json:"model,omitempty"`
	Timeout           time.Duration `json:"timeout"`
	InactivityTimeout time.Duration `json:"inactivityTimeout"`
	Endpoint          *string       `json:"endpoint,omitempty"`
}

type CodexConfig struct {
	ApiKey   string        `json:"apiKey"`
	Model    string        `json:"model,omitempty"`
	Method   string        `json:"method,omitempty"`
	Timeout  time.Duration `json:"timeout"`
	Endpoint *string       `json:"endpoint,omitempty"`
}

type PiConfig struct {
	APIKey   string        `json:"apiKey"`
	Provider string        `json:"provider,omitempty"`
	Model    string        `json:"model,omitempty"`
	Method   string        `json:"method,omitempty"`
	Endpoint *string       `json:"endpoint,omitempty"`
	Timeout  time.Duration `json:"timeout"`
}

// WithCredentials sets the run's SCM and Plural credentials, which are fetched
// separately from the run so only agent-bootstrap and the mcpserver sidecar get them.
func (ar *AgentRun) WithCredentials(credentials *console.AgentRunCredentialsFragment) *AgentRun {
	ar.ScmCreds = credentials.GetScmCreds()
	ar.PluralCreds = credentials.GetPluralCreds()
	return ar
}

// FromAgentRunFragment converts Console API fragment to harness type
func (ar *AgentRun) FromAgentRunFragment(fragment *console.AgentRunFragment) *AgentRun {
	run := &AgentRun{
		ID:          fragment.ID,
		RunnerType:  fragment.RunnerType,
		Prompt:      fragment.Prompt,
		Repository:  fragment.Repository,
		Branch:      fragment.Branch,
		HeadBranch:  fragment.HeadBranch,
		Mode:        fragment.Mode,
		ReviewDepth: console.AgentReviewDepthMedium,
		Status:      fragment.Status,
		Runtime:     &AgentRuntime{},
		Prompts:     fragment.Prompts,
		Attachments: fragment.Attachments,
		Usage:       usageFromFragment(fragment.Usage),
		Skills: lo.Map(
			lo.Filter(fragment.Skills, func(skill *console.AgentRunFragment_Skills, _ int) bool { return skill != nil }),
			func(skill *console.AgentRunFragment_Skills, _ int) AgentSkill {
				return AgentSkill{
					Name:        skill.Name,
					Description: skill.Description,
					Contents:    skill.Contents,
				}
			}),
	}
	if fragment.ReviewDepth != nil {
		run.ReviewDepth = *fragment.ReviewDepth
	}

	if fragment.User != nil {
		run.User = &AgentUser{
			Name:  fragment.User.Name,
			Email: fragment.User.Email,
		}
	}

	if fragment.Flow != nil {
		run.FlowID = &fragment.Flow.ID
	}

	run.Runtime = run.fromEnv(fragment.Runtime)

	if helpers.GetPluralEnvBool(controller.EnvDindEnabled, false) {
		run.DindEnabled = true
	}

	if helpers.GetPluralEnvBool(controller.EnvBrowserEnabled, false) {
		run.BrowserEnabled = true
	}

	if helpers.GetPluralEnvBool(controller.EnvMemoryEnabled, false) {
		run.MemoryEnabled = true
	}

	if fragment.Babysit != nil {
		run.Babysit = *fragment.Babysit
	}
	run.BabysitInterval = defaultBabysitInterval
	if fragment.BabysitInterval != nil {
		run.BabysitInterval = *fragment.BabysitInterval
	}
	if fragment.Approval != nil {
		run.Approval = *fragment.Approval
	}
	run.ApprovedAt = fragment.ApprovedAt
	if fragment.Followup != nil {
		run.Followup = *fragment.Followup
	}
	if fragment.FollowupPrURL != nil {
		run.PRURL = *fragment.FollowupPrURL
	}
	if fragment.Upload != nil && fragment.Upload.Session != nil {
		run.SessionURL = strings.TrimSpace(*fragment.Upload.Session)
	}

	return run
}

func usageFromFragment(usage *console.AgentRunFragment_Usage) *console.AgentRunUsage {
	if usage == nil {
		return nil
	}

	return &console.AgentRunUsage{
		InputTokens:     usage.InputTokens,
		OutputTokens:    usage.OutputTokens,
		TotalTokens:     usage.TotalTokens,
		CachedTokens:    usage.CachedTokens,
		ReasoningTokens: usage.ReasoningTokens,
		InputCost:       usage.InputCost,
		OutputCost:      usage.OutputCost,
		TotalCost:       usage.TotalCost,
	}
}

func (ar *AgentRun) fromEnv(runtime *console.AgentRuntimeFragment) *AgentRuntime {
	result := &AgentRuntime{}

	if runtime == nil {
		return result
	}

	result.ID = runtime.ID
	result.Name = runtime.Name
	result.Type = runtime.Type
	if ar.RunnerType == console.AgentRunnerTypeDevbox {
		return result
	}
	result.AiProxy = runtime.AiProxy != nil && *runtime.AiProxy
	result.Memory = helpers.GetPluralEnvBool(controller.EnvMemoryEnabled, false)
	result.StreamingProxy = helpers.GetPluralEnvBool(controller.EnvStreamingProxy, false)
	result.ExaConnection = helpers.GetPluralEnv(controller.EnvExaConnection, "") != ""

	config := &AgentRuntimeConfig{}
	switch runtime.Type {
	case console.AgentRuntimeTypeClaude:
		config.Claude = &ClaudeConfig{
			ApiKey:         helpers.GetEnv(controller.EnvClaudeToken, ""),
			Model:          helpers.GetPluralEnv(controller.EnvClaudeModel, ""),
			ExtraArgs:      helpers.GetPluralEnvSlice(controller.EnvClaudeArgs, nil),
			Timeout:        helpers.GetPluralEnvDuration(controller.EnvExecTimeout, defaultTimeout),
			BashTimeout:    helpers.GetPluralEnvDuration(controller.EnvClaudeBashDefaultTimeout, defaultBashTimeout),
			BashMaxTimeout: helpers.GetPluralEnvDuration(controller.EnvClaudeBashMaxTimeout, defaultBashMaxTimeout),
		}
		if endpoint := helpers.GetPluralEnv(controller.EnvClaudeEndpoint, ""); endpoint != "" {
			config.Claude.Endpoint = &endpoint
		}
	case console.AgentRuntimeTypeOpencode:
		config.OpenCode = &OpencodeConfig{
			Provider:         helpers.GetPluralEnv(controller.EnvOpenCodeProvider, ""),
			Endpoint:         helpers.GetPluralEnv(controller.EnvOpenCodeEndpoint, ""),
			Model:            helpers.GetPluralEnv(controller.EnvOpenCodeModel, ""),
			Method:           helpers.GetPluralEnv(controller.EnvOpenCodeMethod, ""),
			Token:            helpers.GetPluralEnv(controller.EnvOpenCodeToken, ""),
			OpenAICompatible: helpers.GetPluralEnvBool(controller.EnvOpenCodeOpenAICompatible, false),
			Timeout:          helpers.GetPluralEnvDuration(controller.EnvExecTimeout, defaultTimeout),
		}
	case console.AgentRuntimeTypeGemini:
		config.Gemini = &GeminiConfig{
			APIKey:            helpers.GetPluralEnv(controller.EnvGeminiAPIKey, ""),
			Model:             helpers.GetPluralEnv(controller.EnvGeminiModel, ""),
			Timeout:           helpers.GetPluralEnvDuration(controller.EnvExecTimeout, defaultTimeout),
			InactivityTimeout: helpers.GetPluralEnvDuration(controller.EnvGeminiInactivityTimeout, defaultInactivityTimeout),
		}
		if endpoint := helpers.GetPluralEnv(controller.EnvGeminiEndpoint, ""); endpoint != "" {
			config.Gemini.Endpoint = &endpoint
		}
	case console.AgentRuntimeTypeCodex:
		config.Codex = &CodexConfig{
			ApiKey:  helpers.GetPluralEnv(controller.EnvCodexAPIKey, ""),
			Model:   helpers.GetPluralEnv(controller.EnvCodexModel, ""),
			Method:  helpers.GetPluralEnv(controller.EnvCodexMethod, ""),
			Timeout: helpers.GetPluralEnvDuration(controller.EnvExecTimeout, defaultTimeout),
		}
		if endpoint := helpers.GetPluralEnv(controller.EnvCodexEndpoint, ""); endpoint != "" {
			config.Codex.Endpoint = &endpoint
		}
	case console.AgentRuntimeTypePi:
		config.Pi = &PiConfig{
			APIKey:   helpers.GetPluralEnv(controller.EnvPiAPIKey, ""),
			Provider: helpers.GetPluralEnv(controller.EnvPiProvider, ""),
			Model:    helpers.GetPluralEnv(controller.EnvPiModel, ""),
			Method:   helpers.GetPluralEnv(controller.EnvPiMethod, ""),
			Timeout:  helpers.GetPluralEnvDuration(controller.EnvExecTimeout, defaultTimeout),
		}
		if endpoint := helpers.GetPluralEnv(controller.EnvPiEndpoint, ""); endpoint != "" {
			config.Pi.Endpoint = &endpoint
		}
	}

	result.Config = config
	return result
}

func (ar *AgentRun) IsProxyEnabled() bool {
	if ar == nil || ar.Runtime == nil {
		return false
	}

	return ar.Runtime.AiProxy
}

// UsesConsoleAIProxy reports whether the agent's model calls go to the Console AI proxy, which the
// sidecar serves. OpenCode falls back to the Plural provider when none is set, even with aiProxy off.
func (ar *AgentRun) UsesConsoleAIProxy() bool {
	if ar.IsProxyEnabled() {
		return true
	}
	if ar == nil || ar.Runtime == nil || ar.Runtime.Config == nil || ar.Runtime.Config.OpenCode == nil {
		return false
	}

	openCode := ar.Runtime.Config.OpenCode
	return !openCode.OpenAICompatible && (openCode.Provider == "" || openCode.Provider == "plural")
}

func (ar *AgentRun) IsStreamingProxyEnabled() bool {
	return ar.IsProxyEnabled() && ar.Runtime != nil && ar.Runtime.StreamingProxy
}

func (ar *AgentRun) ExaConnectionEnabled() bool {
	return ar.Runtime != nil && ar.Runtime.ExaConnection
}

func ExaPluralToolAllowlist() []string {
	return []string{
		"mcp__plural__web_search_exa",
		"mcp__plural__web_fetch_exa",
	}
}
