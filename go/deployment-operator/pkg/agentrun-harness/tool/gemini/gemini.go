package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"

	"k8s.io/klog/v2"

	console "github.com/pluralsh/plural/go/client"

	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/attachments"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/prebake"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/gemini/events"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/exec"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
)

// Gemini implements v1.Tool interface.
type Gemini struct {
	v1.DefaultTool

	// onMessage is a callback called when a new message is received.
	onMessage v1.MessageCallback

	// executable is the Gemini executable used to call CLI.
	executable exec.Executable

	// apiKey used to authenticate with the API.
	apiKey string

	// model used to generate code.
	model Model

	// sessionID is the latest native Gemini session identifier observed in stream events.
	sessionID string
}

func (in *Gemini) BabysitRun(ctx context.Context, bCtx *v1.BabysitContext) bool {
	if bCtx == nil {
		return false
	}

	env := in.env()
	if in.Config.Run.Runtime.Config.Gemini.Endpoint != nil {
		env = append(env, fmt.Sprintf("GEMINI_API_BASE_URL=%s", *in.Config.Run.Runtime.Config.Gemini.Endpoint))
	}

	in.executable = exec.NewExecutable(
		"gemini",
		exec.WithArgs(in.args(bCtx.Prompt, true)),
		exec.WithDir(in.Config.WorkDir),
		exec.WithEnv(env),
		exec.WithTimeout(in.Config.Run.Runtime.Config.Gemini.Timeout),
	)

	klog.V(log.LogLevelInfo).InfoS("Gemini executable configured", "timeout", in.Config.Run.Runtime.Config.Gemini.Timeout)

	// Send the initial prompt as a message too
	if in.onMessage != nil {
		in.onMessage(&console.AgentMessageAttributes{Message: bCtx.Prompt, Role: console.AiRoleUser}, "")
	}

	err := in.executable.RunStream(ctx, func(line []byte) {
		klog.V(log.LogLevelTrace).InfoS("Gemini stream event", "line", string(line))

		// This is here to prevent unavoidable log lines being reported as errors.
		// TODO: Remove once https://github.com/google-gemini/gemini-cli/issues/15053 is fixed.
		trimmed := strings.TrimSpace(string(line))
		if !strings.HasPrefix(trimmed, "{") {
			klog.V(log.LogLevelDebug).InfoS("ignoring non-json Gemini stream line", "trimmed", trimmed)
			return
		}

		event := &events.EventBase{}
		if err := json.Unmarshal(line, event); err != nil {
			klog.ErrorS(err, "failed to unmarshal Gemini stream event", "line", line)
			in.Config.ErrorChan <- err
			return
		}
		in.recordSessionID(line, event.Type)

		if err := event.OnMessage(line, in.onMessage); err != nil {
			klog.ErrorS(err, "failed to process Gemini stream event", "line", string(line))
			in.Config.ErrorChan <- err
		}
	})
	if err != nil {
		klog.ErrorS(err, "Gemini execution failed")
		in.Config.ErrorChan <- err
		return false
	}

	return false
}

// FollowUpRun re-runs the Gemini CLI with the same settings as the initial
// run, using followUpPrompt as the user prompt. Errors are returned to the
// caller and must not be sent on ErrorChan.
func (in *Gemini) FollowUpRun(ctx context.Context, followUpPrompt string) error {
	klog.V(log.LogLevelInfo).InfoS(
		"follow-up: reprompting gemini",
		"prompt_len", len(followUpPrompt),
		"resumeSession", in.sessionID != "",
		"sessionID", in.sessionID,
	)

	env := in.env()
	if in.Config.Run.Runtime.Config.Gemini.Endpoint != nil {
		env = append(env, fmt.Sprintf("GEMINI_API_BASE_URL=%s", *in.Config.Run.Runtime.Config.Gemini.Endpoint))
	}

	in.executable = exec.NewExecutable(
		"gemini",
		exec.WithArgs(in.args(followUpPrompt, true)),
		exec.WithDir(in.Config.WorkDir),
		exec.WithEnv(env),
		exec.WithTimeout(in.Config.Run.Runtime.Config.Gemini.Timeout),
	)

	err := in.executable.RunStream(ctx, func(line []byte) {
		klog.V(log.LogLevelTrace).InfoS("Gemini stream event (follow-up)", "line", string(line))

		trimmed := strings.TrimSpace(string(line))
		if !strings.HasPrefix(trimmed, "{") {
			klog.V(log.LogLevelDebug).InfoS("ignoring non-json Gemini stream line", "trimmed", trimmed)
			return
		}

		event := &events.EventBase{}
		if err := json.Unmarshal(line, event); err != nil {
			klog.ErrorS(err, "failed to unmarshal Gemini stream event (follow-up)", "line", line)
			return
		}
		in.recordSessionID(line, event.Type)

		if err := event.OnMessage(line, in.onMessage); err != nil {
			klog.ErrorS(err, "failed to process Gemini stream event (follow-up)", "line", string(line))
		}
	})
	if err != nil {
		return fmt.Errorf("gemini follow-up execution failed: %w", err)
	}
	klog.V(log.LogLevelExtended).InfoS("Gemini follow-up execution finished")
	return nil
}

func (in *Gemini) ConfigureBabysitRun() error {
	if err := in.ConfigureSystemPromptForBabysitRun(console.AgentRuntimeTypeGemini); err != nil {
		return err
	}

	return in.ConfigureSkills(in.skillsPath())
}

func (in *Gemini) Run(ctx context.Context, options ...exec.Option) {
	go in.start(ctx, options...)
}

func (in *Gemini) start(ctx context.Context, options ...exec.Option) {
	env := in.env()
	if in.Config.Run.Runtime.Config.Gemini.Endpoint != nil {
		env = append(env, fmt.Sprintf("GEMINI_API_BASE_URL=%s", *in.Config.Run.Runtime.Config.Gemini.Endpoint))
	}

	resume := in.Config.ResumeFollowup && in.sessionID != ""
	in.executable = exec.NewExecutable(
		"gemini",
		append(
			options,
			exec.WithArgs(in.args("", resume)),
			exec.WithDir(in.Config.WorkDir),
			exec.WithEnv(env),
			exec.WithTimeout(in.Config.Run.Runtime.Config.Gemini.Timeout),
		)...,
	)

	klog.V(log.LogLevelInfo).InfoS("Gemini executable configured", "timeout", in.Config.Run.Runtime.Config.Gemini.Timeout)

	// Cold-start follow-ups already persist the user prompt via createAgentRunPrompt.
	if !in.Config.ResumeFollowup && in.onMessage != nil {
		in.onMessage(&console.AgentMessageAttributes{Message: in.Config.Run.Prompt, Role: console.AiRoleUser}, "")
	}

	err := in.executable.RunStream(ctx, func(line []byte) {
		klog.V(log.LogLevelTrace).InfoS("Gemini stream event", "line", string(line))

		// This is here to prevent unavoidable log lines being reported as errors.
		// TODO: Remove once https://github.com/google-gemini/gemini-cli/issues/15053 is fixed.
		trimmed := strings.TrimSpace(string(line))
		if !strings.HasPrefix(trimmed, "{") {
			klog.V(log.LogLevelDebug).InfoS("ignoring non-json Gemini stream line", "trimmed", trimmed)
			return
		}

		event := &events.EventBase{}
		if err := json.Unmarshal(line, event); err != nil {
			klog.ErrorS(err, "failed to unmarshal Gemini stream event", "line", line)
			in.Config.ErrorChan <- err
			return
		}
		in.recordSessionID(line, event.Type)

		if err := event.OnMessage(line, in.onMessage); err != nil {
			klog.ErrorS(err, "failed to process Gemini stream event", "line", string(line))
			in.Config.ErrorChan <- err
		}
	})
	if err != nil {
		klog.ErrorS(err, "Gemini execution failed")
		in.Config.ErrorChan <- err
		return
	}
	klog.V(log.LogLevelExtended).InfoS("Gemini execution finished")
	// FinishedChan is closed by the controller after the babysit loop exits.
}

func (in *Gemini) args(prompt string, resume bool) []string {
	if len(prompt) > 0 {
		in.Config.Run.Prompt = prompt
	}

	args := []string{"--output-format", "stream-json"}
	for _, dir := range in.includeDirectories() {
		args = append(args, "--include-directories", dir)
	}
	if in.Config.Run.Mode == console.AgentRunModeWrite {
		args = append([]string{"--approval-mode", "yolo"}, args...)
	}
	if resume && in.sessionID != "" {
		return append(args, "--resume", in.sessionID, "--prompt", in.Config.Run.Prompt)
	}
	return append(args, "--prompt", in.Config.Run.Prompt)
}

func (in *Gemini) includeDirectories() []string {
	candidates := append(append([]string{in.Config.RepositoryDir}, prebake.ExtraReadDirs()...), attachments.ReadDirs()...)
	dirs := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		dirs = append(dirs, dir)
	}
	return dirs
}

func (in *Gemini) Configure() error {
	if err := in.ConfigureSystemPrompt(console.AgentRuntimeTypeGemini); err != nil {
		return err
	}
	if err := in.ConfigureSkills(in.skillsPath()); err != nil {
		return err
	}

	input := &ConfigTemplateInput{
		RepositoryDir:     in.Config.RepositoryDir,
		ExtraDirectories:  append(prebake.ExtraReadDirs(), attachments.ReadDirs()...),
		AgentRunID:        in.Config.Run.ID,
		AgentRunMode:      in.Config.Run.Mode,
		InactivityTimeout: int64(in.Config.Run.Runtime.Config.Gemini.InactivityTimeout.Seconds()),
		Model:             in.model,
		GitAccessToken:    os.Getenv("GIT_ACCESS_TOKEN"),
	}

	_, content, err := settings(input)
	if err != nil {
		return err
	}

	if err = helpers.File().Create(in.settingsPath(), content, 0644); err != nil {
		return fmt.Errorf("failed configuring Gemini settings file %q: %w", SettingsFileName, err)
	}

	klog.V(log.LogLevelExtended).InfoS("Gemini configured", "settings", in.settingsPath(), "inactivityTimeout", in.Config.Run.Runtime.Config.Gemini.InactivityTimeout)
	return nil
}

func (in *Gemini) settingsPath() string {
	return path.Join(in.providerPath(), SettingsFileName)
}

func (in *Gemini) skillsPath() string {
	return path.Join(in.providerPath(), "skills")
}

func (in *Gemini) providerPath() string {
	return path.Join(in.Config.WorkDir, ".gemini")
}

func (in *Gemini) env() []string {
	env := []string{
		fmt.Sprintf("GEMINI_CLI_TRUST_WORKSPACE=%s", "true"),
		fmt.Sprintf("GEMINI_CLI_HOME=%s", in.Config.WorkDir),
	}
	if !in.Config.Run.IsProxyEnabled() {
		return append(env, fmt.Sprintf("GEMINI_API_KEY=%s", in.apiKey))
	}

	// The sidecar swaps the placeholder key for the run's token. A base URL alone makes the CLI
	// pick the "gateway" auth type, which it rejects in non-interactive mode, so pin the API-key type.
	return append(env,
		fmt.Sprintf("GEMINI_API_KEY=%s", common.AgentAIProxyAPIKey),
		fmt.Sprintf("GOOGLE_GEMINI_BASE_URL=%s/ext/ai/gemini", common.AgentConsoleProxyURL),
		"GEMINI_CLI_AUTH_OVERRIDE=gemini-api-key",
	)
}

func (in *Gemini) recordSessionID(line []byte, eventType events.EventType) {
	if eventType != events.EventTypeInit {
		return
	}
	initEvent := &events.InitEvent{}
	if err := json.Unmarshal(line, initEvent); err != nil || initEvent.SessionID == "" {
		return
	}
	in.sessionID = initEvent.SessionID
}

func (in *Gemini) OnMessage(f v1.MessageCallback) {
	in.onMessage = f
}

func New(config v1.Config) v1.Tool {
	if len(config.WorkDir) == 0 {
		klog.Fatalln("working directory is not set")
	}

	if len(config.RepositoryDir) == 0 {
		klog.Fatalln("repository directory is not set")
	}

	if config.Run == nil {
		klog.Fatalln("agent run is not set")
	}

	return &Gemini{
		DefaultTool: v1.DefaultTool{Config: config},
		apiKey:      config.Run.Runtime.Config.Gemini.APIKey,
		// the proxy's Gemini route takes the model from a URL path segment, so it can't carry a provider prefix
		model: EnsureModel(strings.TrimPrefix(config.Run.Runtime.Config.Gemini.Model, "vertex/")),
	}
}
