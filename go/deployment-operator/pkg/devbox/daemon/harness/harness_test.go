package harness

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	devboxv1 "github.com/pluralsh/console/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/runtimemanifest"
)

var proxyEndpoints = &devboxv1.HarnessEndpoints{AiProxyUrl: "https://console.example.com/ext/ai/"}

func testConfig(t *testing.T) *Config {
	t.Helper()
	dir := t.TempDir()
	return &Config{
		Home: dir, StateDir: dir,
		BaseEnv: func() []string {
			return []string{"PATH=/usr/bin", "ANTHROPIC_DEFAULT_OPUS_MODEL=stale"}
		},
		CodexBundledModels: func() ([]byte, error) { return nil, errors.New("no codex in tests") },
		// Not the machine's: tests run the same inside a devbox image, which has managed settings.
		ClaudeManagedSettings: filepath.Join(dir, "no-managed-settings.json"),
	}
}

func claudeProxyModels() *devboxv1.ProxyModels {
	return &devboxv1.ProxyModels{
		DefaultModel: "bedrock/us.anthropic.claude-sonnet-4-5-v1:0",
		Models:       []string{"bedrock/us.anthropic.claude-sonnet-4-5-v1:0", "bedrock/us.anthropic.claude-haiku-4-5-v1:0"},
		Aliases: map[string]string{
			"opus":   "bedrock/us.anthropic.claude-sonnet-4-5-v1:0",
			"sonnet": "bedrock/us.anthropic.claude-sonnet-4-5-v1:0",
			"haiku":  "bedrock/us.anthropic.claude-haiku-4-5-v1:0",
		},
	}
}

func envIs(t *testing.T, env []string, key, want string) {
	t.Helper()
	got, ok := EnvValue(env, key)
	if want == "" {
		if ok {
			t.Errorf("%s = %q, want unset", key, got)
		}
		return
	}
	if got != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

func TestClaudeProxyTiers(t *testing.T) {
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE, ProxyModels: claudeProxyModels()}
	spec, err := testConfig(t).Spec(launch, proxyEndpoints, "")
	if err != nil {
		t.Fatal(err)
	}
	envIs(t, spec.Env, "ANTHROPIC_BASE_URL", "https://console.example.com/ext/ai/anthropic")
	envIs(t, spec.Env, "ANTHROPIC_DEFAULT_OPUS_MODEL", "bedrock/us.anthropic.claude-sonnet-4-5-v1:0")
	envIs(t, spec.Env, "ANTHROPIC_DEFAULT_SONNET_MODEL", "bedrock/us.anthropic.claude-sonnet-4-5-v1:0")
	envIs(t, spec.Env, "ANTHROPIC_DEFAULT_HAIKU_MODEL", "bedrock/us.anthropic.claude-haiku-4-5-v1:0")
	envIs(t, spec.Env, "ANTHROPIC_SMALL_FAST_MODEL", "bedrock/us.anthropic.claude-haiku-4-5-v1:0")
	envIs(t, spec.Env, "ANTHROPIC_MODEL", "")
	if got := claudeAvailableModels(t, spec.Dir); !slices.Equal(got, launch.ProxyModels.Models) {
		t.Errorf("availableModels = %v, want the proxy's models", got)
	}
}

func claudeAvailableModels(t *testing.T, home string) []string {
	t.Helper()
	data, err := os.ReadFile(home + "/.claude/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		AvailableModels []string `json:"availableModels"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	return settings.AvailableModels
}

func TestClaudeAvailableModelsSync(t *testing.T) {
	c := testConfig(t)
	settings := c.Home + "/.claude/settings.json"
	if err := os.MkdirAll(c.Home+"/.claude", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"theme": "dark"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE, ProxyModels: claudeProxyModels()}
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(settings)
	if !strings.Contains(string(data), `"theme": "dark"`) {
		t.Errorf("user settings dropped: %s", data)
	}

	// the proxy's list changing replaces the daemon's
	launch.ProxyModels.Models = []string{"openai/gpt-5"}
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	if got := claudeAvailableModels(t, c.Home); !slices.Equal(got, []string{"openai/gpt-5"}) {
		t.Errorf("availableModels = %v, want the new proxy list", got)
	}

	// switching to the owner's plan removes it
	launch.Billing = devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	if got := claudeAvailableModels(t, c.Home); got != nil {
		t.Errorf("availableModels = %v, want removed on subscription billing", got)
	}
}

func TestClaudeAvailableModelsKeepsUserList(t *testing.T) {
	c := testConfig(t)
	if err := os.MkdirAll(c.Home+"/.claude", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Home+"/.claude/settings.json", []byte(`{"availableModels": ["opus"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE, ProxyModels: claudeProxyModels()}
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	if got := claudeAvailableModels(t, c.Home); !slices.Equal(got, []string{"opus"}) {
		t.Errorf("availableModels = %v, want the user's list kept", got)
	}
}

func TestClaudeSubscriptionIgnoresProxyModels(t *testing.T) {
	launch := &devboxv1.AgentLaunch{
		Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE, Billing: devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION,
		ProxyModels: claudeProxyModels(),
	}
	spec, err := testConfig(t).Spec(launch, proxyEndpoints, "opus")
	if err != nil {
		t.Fatal(err)
	}
	envIs(t, spec.Env, "ANTHROPIC_DEFAULT_OPUS_MODEL", "")
	envIs(t, spec.Env, "ANTHROPIC_BASE_URL", "")
	envIs(t, spec.Env, "ANTHROPIC_MODEL", "opus")
}

// A box started on the proxy names its model as the proxy does, which a Claude plan rejects; it keeps its tier.
func TestClaudeSubscriptionMapsProxyBootModel(t *testing.T) {
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE, Billing: devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION}
	for boot, want := range map[string]string{
		"anthropic/claude-sonnet-5-5": "sonnet",
		"anthropic/claude-opus-5-5":   "opus",
		"claude-haiku-5-5":            "haiku",
		"vertex/some-other-model":     "",
	} {
		spec, err := testConfig(t).Spec(launch, proxyEndpoints, boot)
		if err != nil {
			t.Fatal(err)
		}
		envIs(t, spec.Env, "ANTHROPIC_MODEL", want)
		if spec.BootModel != want {
			t.Errorf("BootModel for %q = %q, want %q", boot, spec.BootModel, want)
		}
	}
}

func TestCodexSubscriptionMapsProxyBootModel(t *testing.T) {
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CODEX, Billing: devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION}
	c := testConfig(t)
	if _, err := c.Spec(launch, proxyEndpoints, "openai/gpt-5"); err != nil {
		t.Fatal(err)
	}
	if got := codexConfig(t, c)["model"]; got != "gpt-5" {
		t.Errorf("model = %v, want the bare model a ChatGPT plan knows", got)
	}
}

// "default" is Claude Code's ACP alias for the account's own default model, not a model id the API knows
func TestClaudeDefaultAliasLeavesModelUnset(t *testing.T) {
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE, Billing: devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION}
	spec, err := testConfig(t).Spec(launch, proxyEndpoints, "default")
	if err != nil {
		t.Fatal(err)
	}
	envIs(t, spec.Env, "ANTHROPIC_MODEL", "")
}

func TestCodexDefaultsToProxyModel(t *testing.T) {
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_CODEX,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5", Models: []string{"openai/gpt-5"}},
	}
	c := testConfig(t)
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	if got := codexConfig(t, c)["model"]; got != "openai/gpt-5" {
		t.Errorf("model = %v, want the proxy's default", got)
	}
	if _, err := c.Spec(launch, proxyEndpoints, "openai/gpt-5-mini"); err != nil {
		t.Fatal(err)
	}
	if got := codexConfig(t, c)["model"]; got != "openai/gpt-5-mini" {
		t.Errorf("model = %v, want the box's model", got)
	}
}

func codexConfig(t *testing.T, c *Config) map[string]any {
	t.Helper()
	cfg := map[string]any{}
	data, err := os.ReadFile(c.CodexHome() + "/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// codex-acp starts `codex app-server` itself and drops flags, so the proxy setup has to live in config.toml
func TestPiSubagents(t *testing.T) {
	c := testConfig(t)
	c.PiSubagentExtension = filepath.Join(t.TempDir(), "subagent")
	files := map[string]string{
		"index.ts":         "export default function () {}\n",
		"agents/scout.md":  "---\nname: scout\ndescription: Fast recon\ntools: read, bash\nmodel: claude-haiku-4-5\n---\n\nmodel: stays in the body\n",
		"agents/worker.md": "---\nname: worker\nmodel: claude-sonnet-4-5\n---\nWork.\n",
		"agents/helper.md": "---\nname: helper\nmodel: claude-sonnet-4-5\n---\nHelp.\n",
	}
	for name, body := range files {
		p := filepath.Join(c.PiSubagentExtension, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	agentDir := filepath.Join(c.Home, ".pi", "agent")
	if err := os.MkdirAll(filepath.Join(agentDir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "agents", "worker.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"defaultModel":"m1","extensions":["/x/ext.ts"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_PI}
	for range 2 {
		spec, err := c.Spec(launch, proxyEndpoints, "")
		if err != nil {
			t.Fatal(err)
		}
		if spec.TranscriptTool != "subagent" {
			t.Fatalf("transcript tool %q", spec.TranscriptTool)
		}
	}
	var settings map[string]any
	data, _ := os.ReadFile(filepath.Join(agentDir, "settings.json"))
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	exts, _ := settings["extensions"].([]any)
	if settings["defaultModel"] != "m1" || len(exts) != 2 || exts[0] != "/x/ext.ts" || exts[1] != filepath.Join(c.PiSubagentExtension, "index.ts") {
		t.Fatalf("settings %v", settings)
	}
	scout, _ := os.ReadFile(filepath.Join(agentDir, "agents", "scout.md"))
	if want := "---\nname: scout\ndescription: Fast recon\ntools: read, bash\n---\n\nmodel: stays in the body\n"; string(scout) != want {
		t.Fatalf("scout.md:\n%s", scout)
	}
	// a subagent with every tool would get the subagent tool too, and could spawn its own
	helper, _ := os.ReadFile(filepath.Join(agentDir, "agents", "helper.md"))
	if want := "---\nname: helper\ntools: read, bash, edit, write, grep, find, ls\n---\nHelp.\n"; string(helper) != want {
		t.Fatalf("helper.md:\n%s", helper)
	}
	if worker, _ := os.ReadFile(filepath.Join(agentDir, "agents", "worker.md")); string(worker) != "mine" {
		t.Fatalf("the user's worker.md was replaced: %s", worker)
	}
}

func TestNativeSubagentAdapters(t *testing.T) {
	c := testConfig(t)
	for agent, want := range map[devboxv1.AgentType]bool{
		devboxv1.AgentType_AGENT_TYPE_CLAUDE: true,
		devboxv1.AgentType_AGENT_TYPE_CODEX:  true,
		devboxv1.AgentType_AGENT_TYPE_GEMINI: false,
	} {
		launch := &devboxv1.AgentLaunch{
			Agent:       agent,
			ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5", Models: []string{"openai/gpt-5"}},
		}
		spec, err := c.Spec(launch, proxyEndpoints, "")
		if err != nil {
			t.Fatal(err)
		}
		if spec.NativeSubagents != want {
			t.Errorf("%s: native subagents %v, want %v", agent, spec.NativeSubagents, want)
		}
	}
}

func TestCodexProxyLivesInConfig(t *testing.T) {
	c := testConfig(t)
	if err := os.MkdirAll(c.CodexHome(), 0o755); err != nil {
		t.Fatal(err)
	}
	user := "approval_policy = \"never\"\n\n[mcp_servers.docs]\ncommand = \"docs-mcp\"\n"
	if err := os.WriteFile(c.CodexHome()+"/config.toml", []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_CODEX,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5", Models: []string{"openai/gpt-5"}},
	}
	spec, err := c.Spec(launch, proxyEndpoints, "")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(spec.Args, "-c") {
		t.Errorf("args %v: the adapter doesn't pass -c on", spec.Args)
	}
	envIs(t, spec.Env, "CODEX_API_KEY", PlaceholderKey)

	cfg := codexConfig(t, c)
	provider, _ := cfg["model_providers"].(map[string]any)["plural"].(map[string]any)
	if cfg["model_provider"] != "plural" || provider["base_url"] != "https://console.example.com/ext/ai/v1" ||
		provider["env_key"] != "CODEX_API_KEY" || provider["wire_api"] != "responses" || provider["supports_websockets"] != false {
		t.Fatalf("proxy provider not configured: %v", cfg)
	}
	if cfg["approval_policy"] != "never" || cfg["mcp_servers"] == nil {
		t.Errorf("user settings dropped: %v", cfg)
	}

	// the owner's plan points the same provider at ChatGPT (Codex threads can't change provider, so they resume
	// across a billing switch) without WebSockets, which egress refuses; the proxy catalog goes
	launch.Billing = devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	cfg = codexConfig(t, c)
	providers, _ := cfg["model_providers"].(map[string]any)
	provider, _ = providers["plural"].(map[string]any)
	if cfg["model_provider"] != "plural" || cfg["cli_auth_credentials_store"] != "file" ||
		provider["base_url"] != "https://chatgpt.com/backend-api/codex" || provider["requires_openai_auth"] != true ||
		provider["supports_websockets"] != false || provider["env_key"] != nil {
		t.Errorf("subscription config = %v", cfg)
	}
	if _, ok := cfg["model_catalog_json"]; ok {
		t.Errorf("proxy catalog left behind: %v", cfg)
	}
	if cfg["approval_policy"] != "never" {
		t.Errorf("user settings dropped: %v", cfg)
	}
}

func TestCodexNegotiatesStatelessMCPUnlessTheUserTurnsItOff(t *testing.T) {
	c := testConfig(t)
	codex := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CODEX}
	if _, err := c.Spec(codex, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	features, _ := codexConfig(t, c)["features"].(map[string]any)
	if features["mcp_2026_07_28"] != true {
		t.Fatalf("codex features = %v, want mcp_2026_07_28 on", features)
	}

	cfg := codexConfig(t, c)
	cfg["features"].(map[string]any)["mcp_2026_07_28"] = false
	out, _ := toml.Marshal(cfg)
	if err := os.WriteFile(c.CodexHome()+"/config.toml", out, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Spec(codex, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	features, _ = codexConfig(t, c)["features"].(map[string]any)
	if features["mcp_2026_07_28"] != false {
		t.Errorf("codex features = %v, want the user's off kept", features)
	}
}

func TestHarnessesLeaveSandboxingToTheBox(t *testing.T) {
	c := testConfig(t)
	codex := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CODEX}
	if _, err := c.Spec(codex, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	if got := codexConfig(t, c)["sandbox_mode"]; got != "danger-full-access" {
		t.Errorf("codex sandbox_mode = %v", got)
	}

	cfg := codexConfig(t, c)
	cfg["sandbox_mode"] = "workspace-write"
	out, _ := toml.Marshal(cfg)
	if err := os.WriteFile(c.CodexHome()+"/config.toml", out, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Spec(codex, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	if got := codexConfig(t, c)["sandbox_mode"]; got != "workspace-write" {
		t.Errorf("codex sandbox_mode = %v, want the user's kept", got)
	}

	gemini, err := c.Spec(&devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_GEMINI}, proxyEndpoints, "")
	if err != nil {
		t.Fatal(err)
	}
	envIs(t, gemini.Env, "GEMINI_SANDBOX", "false")
}

func TestGeminiSendsThePlaceholderAsAnAuthorizationHeader(t *testing.T) {
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_GEMINI}
	bearer := "Authorization: Bearer " + PlaceholderKey

	spec, err := testConfig(t).Spec(launch, proxyEndpoints, "")
	if err != nil {
		t.Fatal(err)
	}
	envIs(t, spec.Env, "GEMINI_CLI_CUSTOM_HEADERS", bearer)

	// the runner's own headers are kept, and an Authorization of theirs can't replace the placeholder egress swaps
	c := testConfig(t)
	c.BaseEnv = func() []string {
		return []string{"GEMINI_CLI_CUSTOM_HEADERS=X-Team: infra, authorization: Bearer theirs,X-Trace: on"}
	}
	if spec, err = c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	envIs(t, spec.Env, "GEMINI_CLI_CUSTOM_HEADERS", bearer+", X-Team: infra, X-Trace: on")

	// without the proxy there's no placeholder to send
	if spec, err = testConfig(t).Spec(launch, &devboxv1.HarnessEndpoints{}, ""); err != nil {
		t.Fatal(err)
	}
	envIs(t, spec.Env, "GEMINI_CLI_CUSTOM_HEADERS", "")
}

func TestCodexKeepsAModelTheUserPicked(t *testing.T) {
	c := testConfig(t)
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_CODEX,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5", Models: []string{"openai/gpt-5", "openai/gpt-5-mini"}},
	}
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	cfg := codexConfig(t, c)
	cfg["model"] = "openai/gpt-5-mini"
	cfg["model_provider"] = "openai"
	out, _ := toml.Marshal(cfg)
	if err := os.WriteFile(c.CodexHome()+"/config.toml", out, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	cfg = codexConfig(t, c)
	if cfg["model"] != "openai/gpt-5-mini" {
		t.Errorf("model = %v, want the user's pick kept", cfg["model"])
	}
	if cfg["model_provider"] != "plural" {
		t.Errorf("model_provider = %v, want the proxy enforced while it bills", cfg["model_provider"])
	}
}

const bundledCodexModels = `{"models": [
  {"slug": "gpt-6-astra", "priority": 1, "use_responses_lite": true, "tool_mode": "code_mode_only", "base_instructions": "astra"},
  {"slug": "gpt-5.5", "priority": 12, "use_responses_lite": false, "tool_mode": null, "base_instructions": "classic", "service_tiers": [{"id": "priority"}]},
  {"slug": "gpt-5.4", "priority": 16, "use_responses_lite": false, "tool_mode": null, "base_instructions": "five-four", "visibility": "hide"}
]}`

func TestCodexCatalogListsProxyModels(t *testing.T) {
	c := testConfig(t)
	c.CodexBundledModels = func() ([]byte, error) { return []byte(bundledCodexModels), nil }
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_CODEX,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5.4", Models: []string{"openai/gpt-5.4", "anthropic/claude-sonnet-4-5"}},
	}
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	path := c.StateDir + "/harness/codex-models.json"
	if got := codexConfig(t, c)["model_catalog_json"]; got != path {
		t.Fatalf("model_catalog_json = %v, want %s", got, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Models) != 2 {
		t.Fatalf("models = %v", catalog.Models)
	}
	known, other := catalog.Models[0], catalog.Models[1]
	if known["slug"] != "openai/gpt-5.4" || known["base_instructions"] != "five-four" || known["visibility"] != "list" {
		t.Errorf("a bundled model should keep its own setup: %v", known)
	}
	if other["slug"] != "anthropic/claude-sonnet-4-5" || other["base_instructions"] != "classic" || len(other["service_tiers"].([]any)) != 0 {
		t.Errorf("other models should clone the leading classic model without speed tiers: %v", other)
	}
}

func TestCodexKeepsItsListWithoutABundledCatalog(t *testing.T) {
	c := testConfig(t)
	c.CodexBundledModels = func() ([]byte, error) { return nil, errors.New("no codex") }
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_CODEX,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5", Models: []string{"openai/gpt-5"}},
	}
	if _, err := c.Spec(launch, proxyEndpoints, ""); err != nil {
		t.Fatal(err)
	}
	if got, ok := codexConfig(t, c)["model_catalog_json"]; ok {
		t.Errorf("unexpected catalog %v", got)
	}
}

func TestPiRegistersTheProxyProvider(t *testing.T) {
	c := testConfig(t)
	path := c.Home + "/.pi/agent/models.json"
	if err := os.MkdirAll(c.Home+"/.pi/agent", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"providers": {"ollama": {"baseUrl": "http://localhost:11434/v1"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_PI,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5", Models: []string{"openai/gpt-5", "anthropic/claude-sonnet-4-5"}},
	}
	spec, err := c.Spec(launch, proxyEndpoints, "openai/gpt-5")
	if err != nil {
		t.Fatal(err)
	}
	envIs(t, spec.Env, "PI_MODEL", "")
	envIs(t, spec.Env, "OPENAI_BASE_URL", "")

	read := func() map[string]map[string]any {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Providers map[string]map[string]any `json:"providers"`
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg.Providers
	}
	providers := read()
	plural := providers["plural"]
	if plural["baseUrl"] != "https://console.example.com/ext/ai/v1" || plural["apiKey"] != PlaceholderKey || len(plural["models"].([]any)) != 2 {
		t.Errorf("plural provider = %v", plural)
	}
	if _, ok := providers["ollama"]; !ok {
		t.Errorf("user providers dropped: %v", providers)
	}

	if _, err := c.Spec(launch, &devboxv1.HarnessEndpoints{}, ""); err != nil {
		t.Fatal(err)
	}
	if providers := read(); providers["plural"] != nil || providers["ollama"] == nil {
		t.Errorf("without the proxy only the plural provider should go: %v", providers)
	}
}

func TestOpenCodeListsProxyModels(t *testing.T) {
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_OPENCODE,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "openai/gpt-5", Models: []string{"openai/gpt-5", "anthropic/claude-sonnet-4-5"}},
	}
	spec, err := testConfig(t).Spec(launch, proxyEndpoints, "")
	if err != nil {
		t.Fatal(err)
	}
	path, _ := EnvValue(spec.Env, "OPENCODE_CONFIG")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Model    string `json:"model"`
		Provider struct {
			Plural struct {
				Models map[string]any `json:"models"`
			} `json:"plural"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "plural/openai/gpt-5" {
		t.Errorf("model = %q", cfg.Model)
	}
	if _, ok := cfg.Provider.Plural.Models["anthropic/claude-sonnet-4-5"]; !ok || len(cfg.Provider.Plural.Models) != 2 {
		t.Errorf("models = %v", cfg.Provider.Plural.Models)
	}
}

func TestGeminiDropsTheProviderPrefix(t *testing.T) {
	launch := &devboxv1.AgentLaunch{
		Agent:       devboxv1.AgentType_AGENT_TYPE_GEMINI,
		ProxyModels: &devboxv1.ProxyModels{DefaultModel: "vertex/gemini-2.5-pro"},
	}
	spec, err := testConfig(t).Spec(launch, proxyEndpoints, "")
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(spec.Args, "--model"); i < 0 || spec.Args[i+1] != "gemini-2.5-pro" {
		t.Errorf("args = %v", spec.Args)
	}
}

func TestModelIDsMatchEachPicker(t *testing.T) {
	for _, tc := range []struct {
		agent devboxv1.AgentType
		model string
		want  []string
	}{
		{devboxv1.AgentType_AGENT_TYPE_CLAUDE, "anthropic/claude-opus-4-1", []string{"anthropic/claude-opus-4-1"}},
		{devboxv1.AgentType_AGENT_TYPE_CODEX, "gpt-5", []string{"gpt-5", "openai/gpt-5"}},
		{devboxv1.AgentType_AGENT_TYPE_OPENCODE, "openai/gpt-5", []string{"openai/gpt-5", "plural/openai/gpt-5"}},
		{devboxv1.AgentType_AGENT_TYPE_PI, "anthropic/claude-sonnet-4-5", []string{"anthropic/claude-sonnet-4-5", "plural/anthropic/claude-sonnet-4-5"}},
		{devboxv1.AgentType_AGENT_TYPE_PI, "plural/openai/gpt-5", []string{"plural/openai/gpt-5"}},
		{devboxv1.AgentType_AGENT_TYPE_GEMINI, "vertex/gemini-2.5-pro", []string{"vertex/gemini-2.5-pro", "gemini-2.5-pro"}},
	} {
		if got := ModelIDs(tc.agent, tc.model); !slices.Equal(got, tc.want) {
			t.Errorf("ModelIDs(%s, %q) = %v, want %v", tc.agent, tc.model, got, tc.want)
		}
	}
}

func TestHeadlessUsesSubscriptionCredentials(t *testing.T) {
	c := &Config{Home: "/home/dev", BaseEnv: func() []string {
		return []string{"ANTHROPIC_BASE_URL=https://proxy", "OPENAI_API_KEY=x", "PATH=/bin"}
	}}
	path, args, env, err := c.Headless(devboxv1.AgentType_AGENT_TYPE_CLAUDE, "write it", "/tmp/out")
	if err != nil || path != "claude" || args[0] != "-p" || args[1] != "write it" {
		t.Fatalf("claude headless = %s %v, %v", path, args, err)
	}
	if v, _ := EnvValue(env, "CLAUDE_CODE_OAUTH_TOKEN"); v != ClaudeOAuthPlaceholder {
		t.Fatalf("claude env lacks the OAuth placeholder: %v", env)
	}
	if _, ok := EnvValue(env, "ANTHROPIC_BASE_URL"); ok {
		t.Fatalf("claude headless must not use the proxy: %v", env)
	}

	path, args, env, err = c.Headless(devboxv1.AgentType_AGENT_TYPE_CODEX, "write it", "/tmp/out")
	if err != nil || path != "codex" || args[0] != "exec" || !slices.Contains(args, "/tmp/out") || args[len(args)-1] != "write it" {
		t.Fatalf("codex headless = %s %v, %v", path, args, err)
	}
	if v, _ := EnvValue(env, "CODEX_HOME"); v != "/home/dev/.codex" {
		t.Fatalf("codex env %v", env)
	}
	if _, ok := EnvValue(env, "OPENAI_API_KEY"); ok {
		t.Fatalf("codex headless must not use an API key: %v", env)
	}

	if _, _, _, err := c.Headless(devboxv1.AgentType_AGENT_TYPE_GEMINI, "x", ""); err == nil {
		t.Fatal("gemini has no headless mode")
	}
}

func TestAntigravityLaunch(t *testing.T) {
	const agent = devboxv1.AgentType_AGENT_TYPE_AGY
	cfg := testConfig(t)
	base := []string{"PATH=/usr/bin", "SSL_CERT_FILE=/trust", "GOOGLE_API_KEY=ambient", "GEMINI_API_KEY=ambient", "AGY_LLM_GATEWAY_URL=ambient", "AGY_LLM_GATEWAY_MODELS=ambient", "AGY_LLM_GATEWAY_API_KEY=ambient", "GOOGLE_APPLICATION_CREDENTIALS=/oidc", "GOOGLE_GEMINI_BASE_URL=ambient"}
	cfg.BaseEnv = func() []string { return base }
	launch := &devboxv1.AgentLaunch{Agent: agent, ProxyModels: &devboxv1.ProxyModels{Models: []string{"vertex/gemini-a", "vertex/gemini-b"}}}
	spec, err := cfg.Spec(launch, proxyEndpoints, "vertex/gemini-b")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != "agy" || !slices.Equal(spec.Args, []string{"acp", "--disable-telemetry"}) || spec.RequestV2 {
		t.Fatalf("unexpected launch: %s %v", spec.Path, spec.Args)
	}
	if !slices.Equal(spec.Env, []string{"PATH=/usr/bin", "SSL_CERT_FILE=/trust", "GOOGLE_APPLICATION_CREDENTIALS=/oidc", "AGY_CLI_DISABLE_AUTO_UPDATE=true", "AGY_LLM_GATEWAY_URL=https://console.example.com/ext/ai/gemini", "AGY_LLM_GATEWAY_API_KEY=" + PlaceholderKey, "AGY_LLM_GATEWAY_MODELS=gemini-b,gemini-a"}) {
		t.Fatal("unexpected Antigravity environment")
	}
	if base[2] != "GOOGLE_API_KEY=ambient" {
		t.Fatal("launch changed shared environment")
	}
	if !slices.Equal(ModelIDs(agent, "vertex/gemini-a"), []string{"vertex/gemini-a", "gemini-a"}) {
		t.Fatal("missing bare ACP model id")
	}
	if _, err := cfg.Spec(launch, nil, ""); err == nil {
		t.Error("allowed missing proxy endpoint")
	}
	if _, err := cfg.Spec(launch, proxyEndpoints, "vertex/gemini-c"); err == nil {
		t.Error("allowed unlisted model")
	}
	for _, models := range [][]string{nil, {"openai/gpt-5"}, {"vertex/gemini-a,gemini-c"}, {"vertex/gemini-a/path"}, {"vertex/gemini-a?b"}, {"vertex/gemini-"}} {
		launch.ProxyModels.Models = models
		if _, err := cfg.Spec(launch, proxyEndpoints, ""); err == nil {
			t.Errorf("allowed invalid models %v", models)
		}
	}
	launch.Billing = devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION
	launch.ProxyModels.Models = []string{"vertex/gemini-a"}
	if _, err := cfg.Spec(launch, proxyEndpoints, ""); err == nil {
		t.Error("silently switched billing")
	}
}

func TestAntigravityPersonalLaunch(t *testing.T) {
	cfg := testConfig(t)
	cfg.AgentAuthDir = t.TempDir()
	cfg.BaseEnv = func() []string {
		return []string{"PATH=/usr/bin", "GOOGLE_API_KEY=ambient", "GEMINI_API_KEY=ambient", "AGY_LLM_GATEWAY_URL=ambient", "GOOGLE_GEMINI_BASE_URL=ambient", "DBUS_SESSION_BUS_ADDRESS=ambient"}
	}
	launch := &devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_AGY, ProxyModels: &devboxv1.ProxyModels{Models: []string{"gemini-3.1-pro"}}}
	for _, mode := range []devboxv1.BillingMode{devboxv1.BillingMode_BILLING_MODE_API_KEY, devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION} {
		launch.Billing, launch.CredentialKind, launch.CredentialId = mode, "", ""
		if _, err := cfg.Spec(launch, proxyEndpoints, ""); err == nil {
			t.Fatal("accepted a missing credential kind")
		}
		direct := mode == devboxv1.BillingMode_BILLING_MODE_API_KEY
		if direct {
			launch.CredentialKind, launch.CredentialId = "gemini_api_key", "fixture"
		} else {
			launch.CredentialKind = "agy_oauth"
		}
		launch.AllowCollaborators = true
		if _, err := cfg.Spec(launch, proxyEndpoints, ""); err == nil {
			t.Fatal("accepted shared billing")
		}
		launch.AllowCollaborators = false
		if _, err := cfg.Spec(launch, proxyEndpoints, "gemini-unlisted"); err == nil {
			t.Fatal("accepted unlisted model")
		}
		spec, err := cfg.Spec(launch, proxyEndpoints, "gemini-3.1-pro")
		if err != nil {
			t.Fatal(err)
		}
		if spec.Billing != mode {
			t.Fatal("changed billing mode")
		}
		for _, key := range []string{"GOOGLE_API_KEY", "AGY_LLM_GATEWAY_URL", "AGY_LLM_GATEWAY_API_KEY"} {
			if _, ok := EnvValue(spec.Env, key); ok {
				t.Fatalf("unexpected %s", key)
			}
		}
		key, _ := EnvValue(spec.Env, "GEMINI_API_KEY")
		endpoint, _ := EnvValue(spec.Env, "GOOGLE_GEMINI_BASE_URL")
		if direct {
			if key != PlaceholderKey || spec.AuthMethodID != "gemini-api-key" || endpoint != "https://generativelanguage.googleapis.com" {
				t.Fatal("incorrect direct key configuration")
			}
		} else {
			home, _ := EnvValue(spec.Env, "HOME")
			git, _ := EnvValue(spec.Env, "GIT_CONFIG_GLOBAL")
			if home != filepath.Join(cfg.AgentAuthDir, "agy") || git != filepath.Join(cfg.Home, ".gitconfig") || key != "" || endpoint != "" || spec.AuthMethodID != "" {
				t.Fatal("incorrect private Google environment")
			}
		}
	}
}

// The runtime sidecar's agents win over the image's, by absolute path, with their env; the image keeps the
// agents the runtime doesn't carry.
func TestMergeRuntime(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	m := &runtimemanifest.Manifest{
		Contract: runtimemanifest.Contract,
		Components: map[string]runtimemanifest.Component{
			"daemon":         {Version: "1", Hash: hash, Dir: "../components/daemon-x"},
			"claude":         {Version: "2.1.0", Hash: hash, Dir: "../components/claude-x", Bin: map[string]runtimemanifest.Bin{"claude": {Path: "bin/claude"}}},
			"claude-acp":     {Version: "0.75.1", Hash: hash, Dir: "../components/claude-acp-x", Bin: map[string]runtimemanifest.Bin{"claude-agent-acp": {Path: "index.mjs"}}},
			"opencode":       {Version: "1.18.0", Hash: hash, Dir: "../components/opencode-x", Bin: map[string]runtimemanifest.Bin{"opencode": {Path: "bin/opencode"}}},
			"pi":             {Version: "0.84.1", Hash: hash, Dir: "../components/pi-x", Bin: map[string]runtimemanifest.Bin{"pi": {Path: "cli.js"}}},
			"playwright-mcp": {Version: "0.0.85", Hash: hash, Dir: "../components/pw-x", Bin: map[string]runtimemanifest.Bin{"playwright-mcp": {Path: "cli.js"}}},
		},
		Agents: map[string]runtimemanifest.Agent{
			"claude": {Tool: runtimemanifest.Tool{Component: "claude", Command: "claude"},
				ACP: runtimemanifest.Tool{Component: "claude-acp", Command: "claude-agent-acp"},
				Env: map[string]string{"CLAUDE_CODE_EXECUTABLE": "${bin}/claude"}},
			"opencode": {Tool: runtimemanifest.Tool{Component: "opencode", Command: "opencode"},
				ACP: runtimemanifest.Tool{Component: "opencode", Command: "opencode", Args: []string{"acp"}}},
			"pi": {Tool: runtimemanifest.Tool{Component: "pi", Command: "pi"}, ACP: runtimemanifest.Tool{Component: "pi", Command: "pi"}},
		},
		PlaywrightMCP: &runtimemanifest.Tool{Component: "playwright-mcp", Command: "playwright-mcp"},
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	img := &ImageInfo{PlaywrightMCP: "playwright-mcp", Agents: map[string]ImageAgent{
		"claude": {Command: "claude", Version: "1.0.0"},
		"gemini": {Command: "gemini", Version: "0.44.1"},
	}}
	dir := "/home/dev/.plural-runtime/sha256-aaaa"
	img.MergeRuntime(dir, m)

	claude := img.Agents["claude"]
	if claude.Command != dir+"/bin/claude" || claude.ACP.Command != dir+"/bin/claude-agent-acp" || claude.Version != "2.1.0" || claude.ACP.Version != "0.75.1" {
		t.Errorf("claude = %+v", claude)
	}
	if got := claude.Env["CLAUDE_CODE_EXECUTABLE"]; got != dir+"/bin/claude" {
		t.Errorf("CLAUDE_CODE_EXECUTABLE = %q", got)
	}
	if oc := img.Agents["opencode"]; oc.ACP.Version != "" || !slices.Equal(oc.ACP.Args, []string{"acp"}) {
		t.Errorf("opencode = %+v, want no adapter version", oc)
	}
	if img.Agents["gemini"].Command != "gemini" {
		t.Errorf("the image's gemini was dropped: %+v", img.Agents["gemini"])
	}
	if img.PlaywrightMCP != dir+"/bin/playwright-mcp" {
		t.Errorf("playwrightMcp = %q", img.PlaywrightMCP)
	}

	c := testConfig(t)
	c.Image = img
	if got := c.AdapterVersion(devboxv1.AgentType_AGENT_TYPE_CLAUDE); got != "0.75.1" {
		t.Errorf("adapter version = %q", got)
	}
	if got := c.PiSubagentDir(); got != "/home/dev/.plural-runtime/components/pi-x/node_modules/"+piSubagentExtension {
		t.Errorf("pi subagent dir = %q", got)
	}
	spec, err := c.Spec(&devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != dir+"/bin/claude-agent-acp" {
		t.Errorf("path = %q", spec.Path)
	}
	envIs(t, spec.Env, "CLAUDE_CODE_EXECUTABLE", dir+"/bin/claude")
}

// An update moves pi's extension (image to runtime, one pi component to the next): only the current copy stays
// registered, next to the user's own extensions.
func TestPiSubagentsReplacesEarlierCopies(t *testing.T) {
	c := testConfig(t)
	c.PiSubagentExtension = filepath.Join(t.TempDir(), "components", "pi-new", "node_modules", piSubagentExtension)
	if err := os.MkdirAll(c.PiSubagentExtension, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.PiSubagentExtension, "index.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(c.Home, ".pi", "agent", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"extensions": ["/usr/local/lib/node_modules/` + piSubagentExtension + `/index.ts", "/home/dev/mine.ts",
		"/home/dev/.plural-runtime/components/pi-old/node_modules/` + piSubagentExtension + `/index.ts"]}`
	if err := os.WriteFile(settings, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.syncPiSubagents(); err != nil {
		t.Fatal(err)
	}
	var got struct{ Extensions []string }
	data, _ := os.ReadFile(settings)
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"/home/dev/mine.ts", filepath.Join(c.PiSubagentExtension, "index.ts")}
	if !slices.Equal(got.Extensions, want) {
		t.Errorf("extensions = %v, want %v", got.Extensions, want)
	}
}

// Without the devbox images' managed settings, Claude's own sandbox is turned off in the user's settings, unless
// the user chose otherwise.
func TestClaudeSandboxOffWithoutManagedSettings(t *testing.T) {
	c := testConfig(t)
	c.ClaudeManagedSettings = filepath.Join(t.TempDir(), "missing.json")
	settings := filepath.Join(c.Home, ".claude", "settings.json")
	read := func() map[string]any {
		t.Helper()
		data, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]any{}
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if _, err := c.Spec(&devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got := read()["sandbox"]; !reflect.DeepEqual(got, map[string]any{"enabled": false}) {
		t.Errorf("sandbox = %v, want disabled", got)
	}

	if err := os.WriteFile(settings, []byte(`{"sandbox": {"enabled": true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Spec(&devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got := read()["sandbox"]; !reflect.DeepEqual(got, map[string]any{"enabled": true}) {
		t.Errorf("sandbox = %v, the user's choice was overwritten", got)
	}

	// The image's managed settings already turn it off.
	c.ClaudeManagedSettings = settings
	c.Home = t.TempDir()
	if _, err := c.Spec(&devboxv1.AgentLaunch{Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(c.Home, ".claude", "settings.json")); err == nil {
		t.Error("user settings were written although the image has managed settings")
	}
}
