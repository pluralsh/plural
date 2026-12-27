// Package harness builds the launch configuration for each agent harness (DBX-46, DBX-57): the ACP command,
// environment pointing model traffic at the console AI proxy with a placeholder key (or at the owner's plan),
// CA trust, home instruction files and the per-harness model boot flags used when an adapter has no ACP model
// control. Models are set over ACP; config files only get the defaults and model lists harnesses can't take any
// other way (Claude's availableModels, Codex's provider, catalog and default model).
package harness

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	devboxv1 "github.com/pluralsh/console/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/daemon/acp"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/daemon/internal/fsutil"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/runtimemanifest"
)

// PlaceholderKey is the API key harnesses send; atenet-egress replaces the auth header with the instance's AI
// proxy token, so the real token never enters the sandbox.
const PlaceholderKey = "plural-devbox-placeholder"

// ClaudeOAuthPlaceholder has the real `sk-ant-oat01-` prefix, so Claude Code accepts it; egress swaps in the
// owner's token for api.anthropic.com (section 4.11).
const ClaudeOAuthPlaceholder = "sk-ant-oat01-plural-devbox-placeholder"

// ImageAgent is one agent entry in /etc/devbox/image.json, written by the devbox image build (DBX-49), or one the
// runtime sidecar installed (MergeRuntime).
type ImageAgent struct {
	Command string `json:"command"`
	Version string `json:"version"`
	ACP     struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
		Version string   `json:"version"`
	} `json:"acp"`
	// Env is set for the agent's ACP process.
	Env map[string]string `json:"env,omitempty"`
	// Dir is the directory of a runtime agent's CLI component.
	Dir string `json:"-"`
}

// ImageInfo is /etc/devbox/image.json, with the runtime sidecar's agents merged in.
type ImageInfo struct {
	Contract      string                `json:"contract"`
	Flavor        string                `json:"flavor"`
	DaemonVersion string                `json:"daemonVersion"`
	PlaywrightMCP string                `json:"playwrightMcp"`
	Agents        map[string]ImageAgent `json:"agents"`
	// RuntimeUnavailable says why the runtime sidecar's agents can't run here, if they can't.
	RuntimeUnavailable string `json:"-"`
}

// MergeRuntime makes the agents (and Playwright MCP) the runtime sidecar installed in dir win over the image's:
// their commands become absolute paths into dir's bin directory, and their env is set for their ACP process.
// The image's own entries remain for agents the runtime doesn't carry.
func (i *ImageInfo) MergeRuntime(dir string, m *runtimemanifest.Manifest) {
	bin := func(command string) string { return filepath.Join(dir, runtimemanifest.BinDir, command) }
	if i.Agents == nil {
		i.Agents = map[string]ImageAgent{}
	}
	for name, a := range m.Agents {
		agent := ImageAgent{Command: bin(a.Command), Version: m.Components[a.Component].Version,
			Dir: filepath.Join(dir, m.Components[a.Component].Dir)}
		agent.ACP.Command, agent.ACP.Args = bin(a.ACP.Command), a.ACP.Args
		// An agent that speaks ACP itself (opencode, gemini) has no adapter version.
		if a.ACP.Component != a.Component {
			agent.ACP.Version = m.Components[a.ACP.Component].Version
		}
		if len(a.Env) > 0 {
			agent.Env = make(map[string]string, len(a.Env))
		}
		for k, v := range a.Env {
			agent.Env[k] = m.Expand(dir, v)
		}
		i.Agents[name] = agent
	}
	if m.PlaywrightMCP != nil {
		i.PlaywrightMCP = bin(m.PlaywrightMCP.Command)
	}
}

// LoadImageInfo reads the image description. A missing file yields built-in defaults.
func LoadImageInfo(path string) (*ImageInfo, error) {
	info := &ImageInfo{}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return info, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, info); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return info, nil
}

// AgentName is the lowercase name used in image.json and CRDs.
func AgentName(t devboxv1.AgentType) string {
	return t.Name()
}

// ParseAgent parses an agent name ("claude", "AGENT_TYPE_CLAUDE").
func ParseAgent(s string) (devboxv1.AgentType, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if !strings.HasPrefix(s, "AGENT_TYPE_") {
		s = "AGENT_TYPE_" + s
	}
	v, ok := devboxv1.AgentType_value[s]
	return devboxv1.AgentType(v), ok && v != 0
}

// AllAgents lists the supported harnesses.
var AllAgents = []devboxv1.AgentType{
	devboxv1.AgentType_AGENT_TYPE_CLAUDE, devboxv1.AgentType_AGENT_TYPE_CODEX, devboxv1.AgentType_AGENT_TYPE_OPENCODE,
	devboxv1.AgentType_AGENT_TYPE_GEMINI, devboxv1.AgentType_AGENT_TYPE_PI, devboxv1.AgentType_AGENT_TYPE_AGY,
}

type agentDefaults struct {
	command string
	args    []string
	// binary is the harness CLI itself (used for `codex login` and presence checks).
	binary string
	// modelArg/modelEnv pass the model at boot for adapters without ACP model control.
	modelArg string
	modelEnv string
	// proxyProvider is the AI proxy provider prefix for bare model names (pkg/agentrun-harness/model/proxy.go).
	proxyProvider string
	lineage       acp.LineageExtractor
	// v2 is whether the pinned adapter can negotiate ACP v2 (section 4.6a); only used with the box's acpV2 flag.
	v2 bool
	// nativeSubagents is whether the adapter streams each subagent as its own session (subagent_spawned). Without
	// the client capability, claude-agent-acp drops subagent messages and only tags their tool calls, and codex-acp
	// folds every child thread's events (and approvals) into the root session unmarked.
	nativeSubagents bool
	// transcriptTool is a tool whose output streams its subagents' transcripts (acp.TranscriptTool).
	transcriptTool string
}

var defaults = map[devboxv1.AgentType]agentDefaults{
	devboxv1.AgentType_AGENT_TYPE_CLAUDE:   {command: "claude-agent-acp", binary: "claude", modelEnv: "ANTHROPIC_MODEL", proxyProvider: "anthropic", lineage: acp.ClaudeLineage, v2: true, nativeSubagents: true},
	devboxv1.AgentType_AGENT_TYPE_CODEX:    {command: "codex-acp", binary: "codex", proxyProvider: "openai", lineage: acp.NoLineage{}, v2: true, nativeSubagents: true},
	devboxv1.AgentType_AGENT_TYPE_OPENCODE: {command: "opencode", args: []string{"acp"}, binary: "opencode", proxyProvider: "openai", lineage: acp.NoLineage{}},
	devboxv1.AgentType_AGENT_TYPE_GEMINI:   {command: "gemini", args: []string{"--experimental-acp"}, binary: "gemini", modelArg: "--model", proxyProvider: "vertex", lineage: acp.NoLineage{}},
	devboxv1.AgentType_AGENT_TYPE_AGY:      {command: "agy", args: []string{"acp", "--disable-telemetry"}, binary: "agy", proxyProvider: "vertex", lineage: acp.NoLineage{}},
	devboxv1.AgentType_AGENT_TYPE_PI:       {command: "pi-acp", binary: "pi", proxyProvider: "openai", lineage: acp.NoLineage{}, transcriptTool: piSubagentTool},
}

// Command overrides an agent's ACP command (tests and custom images).
type Command struct {
	Path string
	Args []string
	Env  []string
}

// Config is the harness configuration shared by every agent.
type Config struct {
	Home string
	// StateDir is ~/.plural; daemon-managed harness config lives under StateDir/harness.
	StateDir string
	Image    *ImageInfo
	// AgentAuthDir is the tmpfs for subscription credentials (/run/plural/agent-auth).
	AgentAuthDir string
	// BaseEnv returns the environment every child process gets (CA trust, identity, PATH, ...).
	BaseEnv func() []string
	// Overrides replace the ACP command per agent.
	Overrides map[devboxv1.AgentType]Command
	// CodexBundledModels returns Codex's bundled model catalog; it defaults to `codex debug models --bundled`.
	CodexBundledModels func() ([]byte, error)
	// PiSubagentExtension overrides where pi's subagent extension is (PiSubagentDir).
	PiSubagentExtension string
	// ClaudeManagedSettings overrides where Claude Code's managed settings are (tests).
	ClaudeManagedSettings string
}

// Spec is everything needed to start one agent's ACP process.
type Spec struct {
	Agent   devboxv1.AgentType
	Path    string
	Args    []string
	Env     []string
	Dir     string
	Lineage acp.LineageExtractor
	// RequestV2 asks for protocol version 2 at initialize (acpV2 flag and adapter support).
	RequestV2 bool
	// NativeSubagents advertises the subagents client capability at initialize.
	NativeSubagents bool
	// TranscriptTool is a tool whose output streams its subagents' transcripts (acp.TranscriptTool).
	TranscriptTool string
	// BootModel is the model passed through flags/env, for adapters without ACP model control.
	BootModel string
	Billing   devboxv1.BillingMode
	// AuthMethodID, when set, is sent with `authenticate` after initialize.
	AuthMethodID string
	// OpenCodeServer is the HTTP server `opencode acp` runs its sessions on, whose event stream names the child
	// sessions of `task` subagents.
	OpenCodeServer *OpenCodeServer
}

// OpenCodeServer is where `opencode acp` serves OpenCode's own API, and its basic-auth credentials.
type OpenCodeServer struct {
	URL      string
	Username string
	Password string
}

// Binary returns the harness CLI for an agent (claude, codex, ...).
func Binary(t devboxv1.AgentType) string { return defaults[t].binary }

// CodexHome is where Codex keeps its state (sessions, config) on the workspace volume.
func (c *Config) CodexHome() string { return filepath.Join(c.Home, ".codex") }

// CodexAuthDir is the tmpfs CODEX_HOME holding auth.json for subscription billing.
func (c *Config) CodexAuthDir() string { return filepath.Join(c.AgentAuthDir, "codex") }

// Present resolves the ACP command (on PATH, or for an absolute path, if it exists) or returns its configured name
// and false.
func (c *Config) Present(t devboxv1.AgentType) (string, bool) {
	path, _ := c.command(t)
	p, err := exec.LookPath(path)
	if err != nil {
		return path, false
	}
	return p, true
}

// AdapterVersion is the pinned adapter version from image.json, if known.
func (c *Config) AdapterVersion(t devboxv1.AgentType) string {
	if c.Image == nil {
		return ""
	}
	a := c.Image.Agents[AgentName(t)]
	if a.ACP.Version != "" {
		return a.ACP.Version
	}
	return a.Version
}

func (c *Config) command(t devboxv1.AgentType) (string, []string) {
	if o, ok := c.Overrides[t]; ok {
		return o.Path, o.Args
	}
	if c.Image != nil {
		if a, ok := c.Image.Agents[AgentName(t)]; ok && a.ACP.Command != "" {
			return a.ACP.Command, a.ACP.Args
		}
	}
	d := defaults[t]
	return d.command, d.args
}

// ProxyModel prefixes a bare model with the AI proxy provider, as the agent-run harness does.
func ProxyModel(t devboxv1.AgentType, model string) string {
	model = strings.TrimSpace(model)
	if model == "" || strings.Contains(model, "/") {
		return model
	}
	if p := defaults[t].proxyProvider; p != "" {
		return p + "/" + model
	}
	return model
}

// ModelTier is the Claude tier a model ID names ("opus", "sonnet" or "haiku"), or "".
func ModelTier(model string) string {
	m := strings.ToLower(model)
	for _, tier := range []string{"opus", "sonnet", "haiku"} {
		if strings.Contains(m, tier) {
			return tier
		}
	}
	return ""
}

// SubscriptionModel is a model as the agent's own plan names it, for a box whose model came from the AI proxy:
// Claude plans take Claude Code's tier aliases (anthropic/claude-sonnet-5-5 becomes sonnet), Codex plans bare model
// IDs. "" leaves the plan's default, for a model it has no equivalent of.
func SubscriptionModel(t devboxv1.AgentType, model string) string {
	model = strings.TrimSpace(model)
	switch t {
	case devboxv1.AgentType_AGENT_TYPE_CLAUDE:
		if model == "default" {
			return model
		}
		return ModelTier(model)
	case devboxv1.AgentType_AGENT_TYPE_CODEX:
		if i := strings.LastIndex(model, "/"); i >= 0 {
			return model[i+1:]
		}
	}
	return model
}

// ModelIDs are the IDs an agent's picker may list a console model under, most specific first: the ID itself, a
// bare model under the agent's proxy provider, the `plural/` provider OpenCode and Pi register the proxy models
// under, and Gemini CLI's bare names.
func ModelIDs(t devboxv1.AgentType, model string) []string {
	model = strings.TrimSpace(model)
	ids := []string{model}
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	add(ProxyModel(t, model))
	switch t {
	case devboxv1.AgentType_AGENT_TYPE_OPENCODE, devboxv1.AgentType_AGENT_TYPE_PI:
		if strings.Contains(model, "/") && !strings.HasPrefix(model, "plural/") {
			add("plural/" + model)
		}
	case devboxv1.AgentType_AGENT_TYPE_GEMINI, devboxv1.AgentType_AGENT_TYPE_AGY:
		add(strings.TrimPrefix(model, defaults[t].proxyProvider+"/"))
	}
	return ids
}

func (s *Spec) setEnv(kv ...string) {
	for i := 0; i+1 < len(kv); i += 2 {
		s.Env = setEnv(s.Env, kv[i], kv[i+1])
	}
}

// Spec builds the launch spec for one agent connection.
func (c *Config) Spec(launch *devboxv1.AgentLaunch, endpoints *devboxv1.HarnessEndpoints, bootModel string) (*Spec, error) {
	t := launch.GetAgent()
	d, ok := defaults[t]
	if !ok {
		return nil, fmt.Errorf("unsupported agent %s", t)
	}
	path, args := c.command(t)
	billing := launch.GetBilling()
	if billing == devboxv1.BillingMode_BILLING_MODE_UNSPECIFIED {
		billing = devboxv1.BillingMode_BILLING_MODE_PROXY
	}
	spec := &Spec{
		Agent: t, Path: path, Args: append([]string(nil), args...), Dir: c.Home, Lineage: d.lineage,
		RequestV2: launch.GetAcpV2() && d.v2, NativeSubagents: d.nativeSubagents, TranscriptTool: d.transcriptTool,
		BootModel: bootModel, Billing: billing,
	}
	spec.Env = c.baseEnv()
	if c.Image != nil {
		// the runtime's agents carry env of their own (runtimemanifest.Agent.Env)
		for k, v := range c.Image.Agents[AgentName(t)].Env {
			spec.Env = setEnv(spec.Env, k, v)
		}
	}
	aiProxy := strings.TrimSuffix(endpoints.GetAiProxyUrl(), "/")
	subscription := billing == devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION
	var proxyModels *devboxv1.ProxyModels
	if !subscription && aiProxy != "" {
		proxyModels = launch.GetProxyModels()
	}
	// a box started on the proxy keeps its model as the proxy names it, which the agent's own plan doesn't know
	if subscription {
		bootModel = SubscriptionModel(t, bootModel)
		spec.BootModel = bootModel
	}
	// the box's model wins; otherwise the proxy's default, so harnesses never fall back to a model it doesn't serve
	model := bootModel
	if model == "" {
		model = proxyModels.GetDefaultModel()
	}
	switch t {
	case devboxv1.AgentType_AGENT_TYPE_CLAUDE:
		spec.Env = unsetEnv(spec.Env, append([]string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_OAUTH_TOKEN"}, claudeTierEnv...)...)
		if err := c.claudeSpec(spec.setEnv, d, subscription, aiProxy, bootModel, proxyModels); err != nil {
			return nil, err
		}
	case devboxv1.AgentType_AGENT_TYPE_CODEX:
		spec.Env = unsetEnv(spec.Env, "OPENAI_API_KEY", "CODEX_API_KEY", "DEFAULT_AUTH_REQUEST", "CODEX_CONFIG", "MODEL_PROVIDER")
		if err := c.codexSpec(spec.setEnv, d, subscription, aiProxy, model, proxyModels); err != nil {
			return nil, err
		}
	case devboxv1.AgentType_AGENT_TYPE_OPENCODE:
		cfg, err := c.writeOpenCodeConfig(aiProxy, model, proxyModels.GetModels())
		if err != nil {
			return nil, err
		}
		spec.setEnv("OPENCODE_CONFIG", cfg)
		if _, overridden := c.Overrides[t]; !overridden {
			srv, port, err := openCodeServer()
			if err != nil {
				return nil, err
			}
			spec.Env = unsetEnv(spec.Env, "OPENCODE_SERVER_USERNAME")
			spec.setEnv("OPENCODE_SERVER_PASSWORD", srv.Password)
			spec.Args = append(spec.Args, "--hostname", "127.0.0.1", "--port", strconv.Itoa(port))
			spec.OpenCodeServer = srv
		}
	case devboxv1.AgentType_AGENT_TYPE_AGY:
		if err := c.agySpec(spec, launch, aiProxy); err != nil {
			return nil, err
		}
	case devboxv1.AgentType_AGENT_TYPE_GEMINI:
		spec.setEnv("GEMINI_CLI_TRUST_WORKSPACE", "true", "GEMINI_SANDBOX", "false")
		if aiProxy != "" {
			spec.setEnv("GEMINI_API_KEY", PlaceholderKey, "GOOGLE_GEMINI_BASE_URL", aiProxy+"/gemini")
			// A base URL puts gemini-cli on its gateway auth, which sends the key only as x-goog-api-key. Egress
			// replaces an Authorization header that's present, so send the placeholder as one too.
			spec.setEnv("GEMINI_CLI_CUSTOM_HEADERS", geminiAuthHeaders(spec.Env))
		}
		// the proxy's Gemini route takes the model from a URL path segment, so it can't carry a provider prefix
		if model = strings.TrimPrefix(model, "vertex/"); model != "" {
			spec.Args = append(spec.Args, d.modelArg, model)
		}
	case devboxv1.AgentType_AGENT_TYPE_PI:
		// Pi reads custom endpoints from models.json, not the environment; the model is set over ACP
		if err := c.syncPiProvider(aiProxy, proxyModels.GetModels()); err != nil {
			return nil, err
		}
		if err := c.syncPiSubagents(); err != nil {
			return nil, err
		}
	}
	if o, ok := c.Overrides[t]; ok {
		spec.Env = append(spec.Env, o.Env...)
	}
	return spec, nil
}

func (c *Config) agySpec(spec *Spec, launch *devboxv1.AgentLaunch, aiProxy string) error {
	// Inherited credentials or gateway overrides must never change who pays for a turn.
	spec.Env = slices.DeleteFunc(slices.Clone(spec.Env), func(kv string) bool {
		return strings.HasPrefix(kv, "AGY_") || strings.HasPrefix(kv, "GEMINI_")
	})
	// Keep the devbox's OIDC identity (GOOGLE_APPLICATION_CREDENTIALS) available to tools.
	spec.Env = unsetEnv(spec.Env, "GOOGLE_API_KEY", "GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_VERTEX_BASE_URL")
	if !slices.Contains(spec.Args, "--disable-telemetry") {
		spec.Args = append(spec.Args, "--disable-telemetry")
	}
	spec.setEnv("AGY_CLI_DISABLE_AUTO_UPDATE", "true")
	switch spec.Billing {
	case devboxv1.BillingMode_BILLING_MODE_PROXY:
		models, err := agyModels(aiProxy, launch.GetProxyModels(), spec.BootModel)
		if err != nil {
			return err
		}
		spec.setEnv("AGY_LLM_GATEWAY_URL", aiProxy+"/gemini", "AGY_LLM_GATEWAY_API_KEY", PlaceholderKey, "AGY_LLM_GATEWAY_MODELS", models)
	case devboxv1.BillingMode_BILLING_MODE_API_KEY, devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION:
		if launch.GetAllowCollaborators() || len(launch.GetProxyModels().GetModels()) == 0 {
			return errors.New("personal Antigravity requires an owner-only devbox and explicit models")
		}
		for _, id := range launch.GetProxyModels().GetModels() {
			if !agyModelID.MatchString(id) {
				return errors.New("personal Antigravity requires native Gemini model IDs")
			}
		}
		if spec.BootModel != "" && !AgyAllowsModel(launch, spec.BootModel) {
			return errors.New("the Antigravity default model is outside the runner's allowed models")
		}
		if spec.Billing == devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION {
			if launch.GetCredentialKind() != "agy_oauth" || launch.GetCredentialId() != "" || !filepath.IsAbs(c.AgentAuthDir) {
				return errors.New("configure a private Google sign-in directory for Antigravity")
			}
			// Match agy-devbox-login. Keep native OAuth state away from the persisted workspace.
			home := filepath.Join(c.AgentAuthDir, "agy")
			spec.Env = unsetEnv(spec.Env, "DBUS_SESSION_BUS_ADDRESS", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_PROJECT", "GOOGLE_CLOUD_QUOTA_PROJECT", "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE")
			spec.setEnv("GIT_CONFIG_GLOBAL", filepath.Join(c.Home, ".gitconfig"))
			spec.setEnv("HOME", home, "XDG_CONFIG_HOME", filepath.Join(home, ".config"), "XDG_DATA_HOME", filepath.Join(home, ".local", "share"), "XDG_CACHE_HOME", filepath.Join(home, ".cache"))
		} else {
			if launch.GetCredentialKind() != "gemini_api_key" || launch.GetCredentialId() == "" {
				return errors.New("link a Gemini API key before starting Antigravity")
			}
			// ACP sends this placeholder as x-goog-api-key. Egress replaces it only on Google's API host.
			spec.AuthMethodID = "gemini-api-key"
			spec.setEnv("GEMINI_API_KEY", PlaceholderKey, "GOOGLE_GEMINI_BASE_URL", "https://generativelanguage.googleapis.com")
		}
	default:
		return errors.New("unsupported Antigravity billing mode")
	}
	return nil
}

var agyModelID = regexp.MustCompile(`^gemini-[a-zA-Z0-9._-]+$`)

// AgyAllowsModel checks the IDs for the selected billing source. Only proxy IDs carry a Vertex prefix.
func AgyAllowsModel(launch *devboxv1.AgentLaunch, model string) bool {
	switch launch.GetBilling() {
	case devboxv1.BillingMode_BILLING_MODE_UNSPECIFIED, devboxv1.BillingMode_BILLING_MODE_PROXY:
		model = ProxyModel(devboxv1.AgentType_AGENT_TYPE_AGY, model)
	}
	return slices.Contains(launch.GetProxyModels().GetModels(), model)
}

// agyModels supplies an explicit gateway catalog. Without one agy discovers its own models,
// including a separate model for background work. The first entry is its default.
func agyModels(proxy string, catalog *devboxv1.ProxyModels, boot string) (string, error) {
	if proxy == "" || len(catalog.GetModels()) == 0 {
		return "", errors.New("configure the AI proxy and allow at least one Vertex Gemini model for Antigravity CLI")
	}
	preferred := strings.TrimPrefix(boot, "vertex/")
	if preferred == "" {
		preferred = strings.TrimPrefix(catalog.GetDefaultModel(), "vertex/")
	}
	models := make([]string, 0, len(catalog.GetModels()))
	for _, id := range catalog.GetModels() {
		model, ok := strings.CutPrefix(id, "vertex/")
		if !ok || !agyModelID.MatchString(model) {
			return "", errors.New("use Vertex Gemini model IDs for Antigravity CLI")
		}
		models = append(models, model)
	}
	if preferred != "" {
		i := slices.Index(models, preferred)
		if i < 0 {
			return "", errors.New("the Antigravity CLI default model is outside the allowed proxy models")
		}
		models[0], models[i] = models[i], models[0]
	}
	return strings.Join(models, ","), nil
}

// claudeSpec sets Claude Code's environment and syncs its model list.
func (c *Config) claudeSpec(set func(kv ...string), d agentDefaults, subscription bool, aiProxy, bootModel string, proxyModels *devboxv1.ProxyModels) error {
	set("CLAUDE_CONFIG_DIR", filepath.Join(c.Home, ".claude"), "DISABLE_AUTOUPDATER", "1")
	if subscription {
		set("CLAUDE_CODE_OAUTH_TOKEN", ClaudeOAuthPlaceholder)
	} else if aiProxy != "" {
		set("ANTHROPIC_BASE_URL", aiProxy+"/anthropic", "ANTHROPIC_AUTH_TOKEN", PlaceholderKey)
	}
	// Claude Code picks models by tier alias (including for background work), so each tier is pinned to a
	// proxy model; ANTHROPIC_MODEL stays the box's choice so the session's model picker keeps working.
	aliases := proxyModels.GetAliases()
	for tier, key := range claudeTiers {
		if m := aliases[tier]; m != "" {
			set(key, m)
		}
	}
	if m := aliases["haiku"]; m != "" {
		set("ANTHROPIC_SMALL_FAST_MODEL", m)
	}
	// "default" is Claude Code's ACP alias for the account's default model; as ANTHROPIC_MODEL it's sent verbatim
	if bootModel != "" && bootModel != "default" {
		set(d.modelEnv, bootModel)
	}
	if err := c.defaultClaudeSandboxOff(); err != nil {
		return err
	}
	return c.syncClaudeAvailableModels(proxyModels.GetModels())
}

// codexSpec sets Codex's environment and syncs its config.toml.
func (c *Config) codexSpec(set func(kv ...string), d agentDefaults, subscription bool, aiProxy, model string, proxyModels *devboxv1.ProxyModels) error {
	set("CODEX_HOME", c.CodexHome(), "NO_BROWSER", "1")
	// Codex exits when CODEX_HOME doesn't exist, and nothing else creates it in a fresh home without a config.
	if err := os.MkdirAll(c.CodexHome(), 0o700); err != nil {
		return err
	}
	// codex-acp otherwise runs the Codex bundled with it, whose models needn't match the image's catalog
	if path, err := exec.LookPath(d.binary); err == nil {
		set("CODEX_PATH", path)
	}
	// the box is the sandbox; Codex's own cuts off the network and writes outside the workspace (package caches)
	want := map[string]any{
		"sandbox_mode": "danger-full-access",
		// MCP's stateless protocol (2026-07-28): Codex probes servers for it and falls back to the legacy handshake, and
		// a stateless server gives each call its own session, so one waiting on approval can't hold up the rest.  Still
		// an experimental flag in Codex, so a user can turn it off.
		codexStatelessMCP: true,
	}
	if subscription {
		// auth.json is a symlink into the tmpfs; keep Codex off the OS keyring so it reads and rewrites it.
		want["cli_auth_credentials_store"] = "file"
		// The proxy's provider ID, pointed at ChatGPT: Codex threads can't change provider, so this lets them
		// resume across a billing switch. Egress refuses WebSockets, which the built-in openai provider tries first.
		want["model_provider"] = codexProvider
		want["model_providers."+codexProvider] = map[string]any{
			"name": codexProvider, "base_url": codexChatGPTURL, "wire_api": "responses", "requires_openai_auth": true,
			"supports_websockets": false,
		}
	} else if aiProxy != "" {
		set("CODEX_API_KEY", PlaceholderKey, "DEFAULT_AUTH_REQUEST", `{"methodId":"api-key"}`)
		want["model_provider"] = codexProvider
		want["model_providers."+codexProvider] = map[string]any{
			"name": codexProvider, "base_url": aiProxy + "/v1", "env_key": "CODEX_API_KEY", "wire_api": "responses",
			"supports_websockets": false,
		}
		catalog, err := c.writeCodexCatalog(proxyModels.GetModels())
		if err != nil {
			return err
		}
		if catalog != "" {
			want["model_catalog_json"] = catalog
		}
	}
	if model != "" {
		want["model"] = model
	}
	return c.syncCodexConfig(want)
}

// Headless is the command line for a one-off, non-interactive prompt to a subscription agent's CLI, run with the
// credentials its ACP process gets. The CLI may read the working directory but not change it. lastMessage is a
// file Codex writes its final answer to; Claude prints a JSON result instead.
func (c *Config) Headless(t devboxv1.AgentType, prompt, lastMessage string) (path string, args, env []string, err error) {
	env = c.baseEnv()
	switch t {
	case devboxv1.AgentType_AGENT_TYPE_CLAUDE:
		env = unsetEnv(env, append([]string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"}, claudeTierEnv...)...)
		env = setEnv(env, "CLAUDE_CONFIG_DIR", filepath.Join(c.Home, ".claude"))
		env = setEnv(env, "DISABLE_AUTOUPDATER", "1")
		env = setEnv(env, "CLAUDE_CODE_OAUTH_TOKEN", ClaudeOAuthPlaceholder)
		return Binary(t), []string{"-p", prompt, "--output-format", "json", "--allowedTools", "Read,Grep,Glob", "--max-turns", "8"}, env, nil
	case devboxv1.AgentType_AGENT_TYPE_CODEX:
		env = unsetEnv(env, "OPENAI_API_KEY", "CODEX_API_KEY", "DEFAULT_AUTH_REQUEST")
		env = setEnv(env, "CODEX_HOME", c.CodexHome())
		env = setEnv(env, "NO_BROWSER", "1")
		return Binary(t), []string{"exec", "--sandbox", "read-only", "--skip-git-repo-check",
			"-c", `cli_auth_credentials_store="file"`, "--output-last-message", lastMessage, prompt}, env, nil
	}
	return "", nil, nil, fmt.Errorf("%s has no headless mode", AgentName(t))
}

func (c *Config) baseEnv() []string {
	if c.BaseEnv != nil {
		return c.BaseEnv()
	}
	return os.Environ()
}

// claudeTiers are Claude Code's per-tier model overrides, keyed by alias.
var claudeTiers = map[string]string{
	"opus":   "ANTHROPIC_DEFAULT_OPUS_MODEL",
	"sonnet": "ANTHROPIC_DEFAULT_SONNET_MODEL",
	"haiku":  "ANTHROPIC_DEFAULT_HAIKU_MODEL",
}

var claudeTierEnv = []string{
	"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_SMALL_FAST_MODEL",
}

// openCodeServer picks a loopback port and a password for the server `opencode acp` starts, which otherwise
// listens on a random port without auth. The port is free when picked; OpenCode exits if it's taken by the time
// it binds, and the connection fails like any other harness that won't start.
func openCodeServer() (*OpenCodeServer, int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, 0, fmt.Errorf("pick opencode server port: %w", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		return nil, 0, err
	}
	srv := &OpenCodeServer{URL: fmt.Sprintf("http://127.0.0.1:%d", port), Username: "opencode", Password: hex.EncodeToString(secret)}
	return srv, port, nil
}

// writeOpenCodeConfig writes the daemon-managed OpenCode config (OPENCODE_CONFIG merges with the user's own).
// The proxy's models are listed under the plural provider so OpenCode offers them.
func (c *Config) writeOpenCodeConfig(aiProxy, model string, proxyModels []string) (string, error) {
	cfg := map[string]any{
		"$schema":      "https://opencode.ai/config.json",
		"instructions": []string{filepath.Join(c.Home, "AGENTS.md")},
		// OpenCode's permissions are process-wide, so it asks for everything but reads and the daemon answers per
		// thread autonomy: forwarded to a human at manual, approved at full.
		"permission": map[string]any{
			"*": "ask", "read": "allow", "glob": "allow", "grep": "allow", "list": "allow", "todoread": "allow", "todowrite": "allow",
		},
	}
	if aiProxy != "" {
		plural := map[string]any{
			"npm":     "@ai-sdk/openai-compatible",
			"name":    "Plural AI proxy",
			"options": map[string]any{"baseURL": aiProxy + "/v1", "apiKey": PlaceholderKey},
		}
		if len(proxyModels) > 0 {
			models := make(map[string]any, len(proxyModels))
			for _, m := range proxyModels {
				models[m] = map[string]any{"name": m}
			}
			plural["models"] = models
		}
		cfg["provider"] = map[string]any{"plural": plural}
	}
	if model != "" {
		cfg["model"] = "plural/" + strings.TrimPrefix(model, "plural/")
	}
	path := filepath.Join(c.StateDir, "harness", "opencode.json")
	if err := fsutil.WriteJSON(path, cfg, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// claudeManagedSettings is where the devbox images turn Claude Code's own sandbox off: the devbox is the
// sandbox, and Claude's (no network but its own proxy) breaks package downloads through the box's egress proxy.
const claudeManagedSettings = "/etc/claude-code/managed-settings.json"

// defaultClaudeSandboxOff turns Claude Code's sandbox off in the user's settings for an environment image without
// the devbox images' managed settings, unless the user set it.
func (c *Config) defaultClaudeSandboxOff() error {
	managed := c.ClaudeManagedSettings
	if managed == "" {
		managed = claudeManagedSettings
	}
	if _, err := os.Stat(managed); err == nil {
		return nil
	}
	path := filepath.Join(c.Home, ".claude", "settings.json")
	settings := map[string]any{}
	if _, err := fsutil.ReadJSON(path, &settings); err != nil {
		return err
	}
	if _, set := settings["sandbox"]; set {
		return nil
	}
	settings["sandbox"] = map[string]any{"enabled": false}
	return fsutil.WriteJSON(path, settings, 0o644)
}

// syncClaudeAvailableModels makes Claude Code's model picker offer the proxy's models: claude-agent-acp lists
// `availableModels` from settings.json (plus Default) and passes the chosen ID verbatim to the API, which the
// proxy routes on. The list the daemon last wrote is kept beside its other harness config, so a list the user
// edited is left alone and the daemon's is removed once the box stops billing to the proxy.
func (c *Config) syncClaudeAvailableModels(models []string) error {
	settingsPath := filepath.Join(c.Home, ".claude", "settings.json")
	statePath := filepath.Join(c.StateDir, "harness", "claude-available-models.json")

	settings := map[string]any{}
	if _, err := fsutil.ReadJSON(settingsPath, &settings); err != nil {
		return err
	}
	var written []string
	if _, err := fsutil.ReadJSON(statePath, &written); err != nil {
		return err
	}
	current, present := settings["availableModels"]
	if present && !sameModels(current, written) {
		return nil
	}

	switch {
	case len(models) > 0:
		settings["availableModels"] = models
	case present:
		delete(settings, "availableModels")
	default:
		return nil
	}
	if err := fsutil.WriteJSON(settingsPath, settings, 0o644); err != nil {
		return err
	}
	return fsutil.WriteJSON(statePath, models, 0o644)
}

func sameModels(current any, written []string) bool {
	list, ok := current.([]any)
	if !ok || len(list) != len(written) {
		return false
	}
	for i, m := range list {
		if s, ok := m.(string); !ok || s != written[i] {
			return false
		}
	}
	return true
}

// writeCodexCatalog replaces Codex's model list with the proxy's models, so its picker (`model/list`) offers them.
// Each entry clones the bundled model of the same name, or a bundled one on the classic Responses API, keeping
// Codex's prompts and tool setup; the proxy routes the `provider/model` slug. Without a bundled catalog Codex keeps
// its own list.
func (c *Config) writeCodexCatalog(models []string) (string, error) {
	if len(models) == 0 {
		return "", nil
	}
	bundled := c.CodexBundledModels
	if bundled == nil {
		bundled = c.codexBundledModels
	}
	data, err := bundled()
	if err != nil {
		return "", nil
	}
	catalog, err := codexCatalog(data, models)
	if err != nil {
		return "", nil
	}
	path := filepath.Join(c.StateDir, "harness", "codex-models.json")
	if err := fsutil.WriteJSON(path, catalog, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

const codexProvider = "plural"

// codexChatGPTURL is where Codex sends ChatGPT-plan requests (its built-in openai provider under a ChatGPT login).
const codexChatGPTURL = "https://chatgpt.com/backend-api/codex"

// codexKeys are the config.toml settings the daemon manages, dotted for nested tables. Codex is configured
// through its config file rather than `-c` flags because ACP adapters start `codex app-server` themselves and
// don't pass flags on; every Codex in the box (the adapter's, a terminal's) reads the file. Codex's `model` is
// only a default: one the user changed since the daemon wrote it is theirs.
var codexKeys = []struct {
	key  string
	soft bool
}{
	{key: "model_provider"}, {key: "model_providers." + codexProvider}, {key: "model_catalog_json"},
	{key: "cli_auth_credentials_store"}, {key: "model", soft: true}, {key: "sandbox_mode", soft: true},
	{key: codexStatelessMCP, soft: true},
}

// codexStatelessMCP is Codex's feature flag for MCP's 2026-07-28 stateless protocol.
const codexStatelessMCP = "features.mcp_2026_07_28"

// syncCodexConfig sets the managed keys in want and removes the others it wrote, leaving the rest of the file
// alone. What it last wrote is kept beside its other harness config.
func (c *Config) syncCodexConfig(want map[string]any) error {
	path := filepath.Join(c.CodexHome(), "config.toml")
	statePath := filepath.Join(c.StateDir, "harness", "codex-config.json")

	cfg := map[string]any{}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	written := map[string]any{}
	if _, err := fsutil.ReadJSON(statePath, &written); err != nil {
		return err
	}

	changed := false
	for _, k := range codexKeys {
		cur, present := tomlGet(cfg, k.key)
		prev, wrote := written[k.key]
		ours := !present || (wrote && sameValue(cur, prev))
		v, wanted := want[k.key]
		switch {
		case wanted && (ours || !k.soft):
			if !present || !sameValue(cur, v) {
				tomlSet(cfg, k.key, v)
				changed = true
			}
			written[k.key] = v
		case !wanted && present && ours:
			tomlDelete(cfg, k.key)
			delete(written, k.key)
			changed = true
		default:
			delete(written, k.key)
		}
	}
	if changed {
		out, err := toml.Marshal(cfg)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := fsutil.WriteFileAtomic(path, out, 0o600); err != nil {
			return err
		}
	}
	return fsutil.WriteJSON(statePath, written, 0o644)
}

func tomlGet(cfg map[string]any, key string) (any, bool) {
	table, leaf := tomlTable(cfg, key, false)
	if table == nil {
		return nil, false
	}
	v, ok := table[leaf]
	return v, ok
}

func tomlSet(cfg map[string]any, key string, v any) {
	table, leaf := tomlTable(cfg, key, true)
	table[leaf] = v
}

// tomlDelete removes a key, and its table once that's empty (an empty [model_providers] after the proxy's goes).
func tomlDelete(cfg map[string]any, key string) {
	table, leaf := tomlTable(cfg, key, false)
	if table == nil {
		return
	}
	delete(table, leaf)
	if parent, _, nested := strings.Cut(key, "."); nested && len(table) == 0 {
		tomlDelete(cfg, parent)
	}
}

// tomlTable walks to the table holding a dotted key's last segment, creating tables on the way when asked.
func tomlTable(cfg map[string]any, key string, create bool) (map[string]any, string) {
	parts := strings.Split(key, ".")
	table := cfg
	for _, p := range parts[:len(parts)-1] {
		next, ok := table[p].(map[string]any)
		if !ok {
			if !create {
				return nil, ""
			}
			next = map[string]any{}
			table[p] = next
		}
		table = next
	}
	return table, parts[len(parts)-1]
}

// sameValue compares TOML and JSON decodings of the strings, booleans and tables the daemon writes.
func sameValue(a, b any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ja) == string(jb)
}

func (c *Config) codexBundledModels() ([]byte, error) {
	cmd := exec.Command(Binary(devboxv1.AgentType_AGENT_TYPE_CODEX), "debug", "models", "--bundled")
	cmd.Env = setEnv(c.baseEnv(), "CODEX_HOME", c.CodexHome())
	return cmd.Output()
}

func codexCatalog(bundled []byte, models []string) (map[string]any, error) {
	var doc struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(bundled, &doc); err != nil {
		return nil, err
	}
	if len(doc.Models) == 0 {
		return nil, errors.New("empty bundled catalog")
	}
	// the leading bundled model on the classic Responses API, which any proxied model can serve
	var fallback map[string]any
	for _, m := range doc.Models {
		classic := m["use_responses_lite"] != true && m["tool_mode"] == nil
		if classic && (fallback == nil || priority(m) < priority(fallback)) {
			fallback = m
		}
	}
	if fallback == nil {
		fallback = doc.Models[0]
	}

	out := make([]map[string]any, 0, len(models))
	for i, id := range models {
		_, bare, ok := strings.Cut(id, "/")
		if !ok {
			bare = id
		}
		tmpl := fallback
		for _, m := range doc.Models {
			if m["slug"] == bare {
				tmpl = m
				break
			}
		}
		entry := make(map[string]any, len(tmpl))
		for k, v := range tmpl {
			entry[k] = v
		}
		// priority tiers and upgrade prompts are OpenAI account features the proxy doesn't serve
		entry["slug"], entry["display_name"], entry["description"] = id, bare, ""
		entry["visibility"], entry["priority"] = "list", i
		entry["upgrade"], entry["availability_nux"] = nil, nil
		entry["service_tiers"], entry["additional_speed_tiers"] = []any{}, []any{}
		out = append(out, entry)
	}
	return map[string]any{"models": out}, nil
}

func priority(m map[string]any) float64 {
	if p, ok := m["priority"].(float64); ok {
		return p
	}
	return 1 << 30
}

// syncPiProvider registers the proxy as Pi's `plural` provider in ~/.pi/agent/models.json, so its models show up
// as `plural/<provider>/<model>`. The rest of the file is the user's; the provider is removed once the box stops
// billing to the proxy.
func (c *Config) syncPiProvider(aiProxy string, models []string) error {
	path := filepath.Join(c.Home, ".pi", "agent", "models.json")
	cfg := map[string]any{}
	exists, err := fsutil.ReadJSON(path, &cfg)
	if err != nil {
		return err
	}
	providers, _ := cfg["providers"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}

	if aiProxy == "" || len(models) == 0 {
		if _, ok := providers["plural"]; !ok {
			return nil
		}
		delete(providers, "plural")
	} else {
		entries := make([]any, 0, len(models))
		for _, m := range models {
			entries = append(entries, map[string]any{"id": m, "name": m})
		}
		providers["plural"] = map[string]any{
			"baseUrl": aiProxy + "/v1",
			"api":     "openai-completions",
			"apiKey":  PlaceholderKey,
			"models":  entries,
		}
	}
	if !exists && len(providers) == 0 {
		return nil
	}
	cfg["providers"] = providers
	return fsutil.WriteJSON(path, cfg, 0o644)
}

// piSubagentTool is the tool pi's subagent extension registers.
const piSubagentTool = "subagent"

// piSubagentExtension is where pi's npm package ships its subagent extension.
const piSubagentExtension = "@earendil-works/pi-coding-agent/examples/extensions/subagent"

// PiSubagentDir is pi's subagent extension: in the runtime's pi component, or in the image's global node_modules.
func (c *Config) PiSubagentDir() string {
	if c.PiSubagentExtension != "" {
		return c.PiSubagentExtension
	}
	if c.Image != nil {
		if dir := c.Image.Agents[AgentName(devboxv1.AgentType_AGENT_TYPE_PI)].Dir; dir != "" {
			return filepath.Join(dir, "node_modules", piSubagentExtension)
		}
	}
	root := "/usr/local/lib/node_modules"
	if p, ok := EnvValue(c.baseEnv(), "NODE_PATH"); ok && p != "" {
		root = filepath.SplitList(p)[0]
	}
	return filepath.Join(root, piSubagentExtension)
}

// piSubagentTools is every built-in tool but not the extension's subagent tool: a subagent runs pi with the
// global extensions, so one with all tools could spawn its own, and subagents nest one level deep.
const piSubagentTools = "read, bash, edit, write, grep, find, ls"

// syncPiSubagents gives Pi subagents: its bundled subagent extension in ~/.pi/agent/settings.json, and the
// extension's agents in ~/.pi/agent/agents, minus the Anthropic model each pins, so subagents run on the model
// the thread picked (Pi keeps it as its default) and through the proxy, and limited to piSubagentTools where
// they don't list their own. Agent files that exist are the user's.
func (c *Config) syncPiSubagents() error {
	ext := c.PiSubagentDir()
	index := filepath.Join(ext, "index.ts")
	if _, err := os.Stat(index); err != nil {
		return nil
	}
	agentDir := filepath.Join(c.Home, ".pi", "agent")
	path := filepath.Join(agentDir, "settings.json")
	settings := map[string]any{}
	if _, err := fsutil.ReadJSON(path, &settings); err != nil {
		return err
	}
	// The extension moves with pi: from the image's node_modules to the runtime's pi component, whose directory
	// changes with every pi update. Earlier copies would register the subagent tool twice, or fail to load.
	exts, _ := settings["extensions"].([]any)
	kept := slices.DeleteFunc(slices.Clone(exts), func(e any) bool {
		s, _ := e.(string)
		return s != index && strings.HasSuffix(filepath.ToSlash(s), "/examples/extensions/subagent/index.ts")
	})
	if !slices.Contains(kept, any(index)) {
		kept = append(kept, index)
	}
	if !slices.Equal(kept, exts) {
		settings["extensions"] = kept
		if err := fsutil.WriteJSON(path, settings, 0o644); err != nil {
			return err
		}
	}
	agents, err := filepath.Glob(filepath.Join(ext, "agents", "*.md"))
	if err != nil {
		return err
	}
	for _, src := range agents {
		dst := filepath.Join(agentDir, "agents", filepath.Base(src))
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		data = withFrontmatterDefault(withoutFrontmatterKey(data, "model"), "tools", piSubagentTools)
		if err := fsutil.WriteFileAtomic(dst, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// withoutFrontmatterKey drops one key from a markdown file's YAML frontmatter.
const frontmatterFence = "---"

func withoutFrontmatterKey(data []byte, key string) []byte {
	lines := strings.SplitAfter(string(data), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != frontmatterFence {
		return data
	}
	out := []string{lines[0]}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == frontmatterFence {
			return []byte(strings.Join(append(out, lines[i:]...), ""))
		}
		if !strings.HasPrefix(lines[i], key+":") {
			out = append(out, lines[i])
		}
	}
	return data
}

// withFrontmatterDefault sets a frontmatter key that isn't set yet.
func withFrontmatterDefault(data []byte, key, value string) []byte {
	lines := strings.SplitAfter(string(data), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != frontmatterFence {
		return data
	}
	for i := 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], key+":") {
			return data
		}
		if strings.TrimSpace(lines[i]) == frontmatterFence {
			out := append(append(slices.Clone(lines[:i]), key+": "+value+"\n"), lines[i:]...)
			return []byte(strings.Join(out, ""))
		}
	}
	return data
}

// InstructionLinks are each harness's global instruction file, symlinked to ~/AGENTS.md so the devbox
// conventions apply whatever the session's cwd.
func (c *Config) InstructionLinks() map[string]string {
	return map[string]string{
		filepath.Join(c.Home, ".claude", "CLAUDE.md"):             "claude",
		filepath.Join(c.Home, ".codex", "AGENTS.md"):              "codex",
		filepath.Join(c.Home, ".gemini", "GEMINI.md"):             "gemini",
		filepath.Join(c.Home, ".config", "opencode", "AGENTS.md"): "opencode",
		filepath.Join(c.Home, ".pi", "agent", "AGENTS.md"):        "pi",
	}
}

// LinkInstructions creates the global instruction symlinks that don't exist yet.
func (c *Config) LinkInstructions() error {
	target := filepath.Join(c.Home, "AGENTS.md")
	var errs []error
	for link := range c.InstructionLinks() {
		if _, err := os.Lstat(link); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.Symlink(target, link); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// geminiAuthHeaders is GEMINI_CLI_CUSTOM_HEADERS ("Name: value" pairs, comma separated) from env with any
// Authorization entry replaced by the placeholder bearer.
func geminiAuthHeaders(env []string) string {
	auth := "Authorization: Bearer " + PlaceholderKey
	cur, _ := EnvValue(env, "GEMINI_CLI_CUSTOM_HEADERS")
	headers := []string{auth}
	for _, h := range strings.Split(cur, ",") {
		name, _, _ := strings.Cut(h, ":")
		if h = strings.TrimSpace(h); h != "" && !strings.EqualFold(strings.TrimSpace(name), "Authorization") {
			headers = append(headers, h)
		}
	}
	return strings.Join(headers, ", ")
}

func setEnv(env []string, k, v string) []string {
	env = unsetEnv(env, k)
	return append(env, k+"="+v)
}

func unsetEnv(env []string, keys ...string) []string {
	out := env[:0:0]
	for _, kv := range env {
		drop := false
		for _, k := range keys {
			if strings.HasPrefix(kv, k+"=") {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}

// EnvValue returns the value of k in env.
func EnvValue(env []string, k string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], k+"="); ok {
			return v, true
		}
	}
	return "", false
}
