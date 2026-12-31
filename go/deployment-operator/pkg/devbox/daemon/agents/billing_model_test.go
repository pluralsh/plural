package agents

import (
	"testing"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// A Codex thread resumed on the proxy still names its ChatGPT-plan model, which the proxy doesn't serve.
func TestModelFallback(t *testing.T) {
	opt := func(cur string, opts ...any) acp.Object {
		return acp.Object{"type": "select", "currentValue": cur, "options": opts}
	}
	m := func(v string) map[string]any { return map[string]any{"value": v} }
	group := map[string]any{"name": "proxy", "options": []any{m("openai/gpt-5")}}

	cases := []struct {
		o    acp.Object
		want string
	}{
		{opt("gpt-6.2-sol", m("openai/gpt-5"), m("openai/gpt-5-mini")), "openai/gpt-5"},
		{opt("openai/gpt-5-mini", m("openai/gpt-5"), m("openai/gpt-5-mini")), ""},
		{opt("gpt-6.2-sol", group), "openai/gpt-5"},
		{opt("anything"), ""},
	}
	for _, c := range cases {
		if got := modelFallback(c.o); got != c.want {
			t.Errorf("modelFallback(%v) = %q, want %q", c.o, got, c.want)
		}
	}
}

// A thread keeps its model across a billing switch, whichever way: the same model goes by another name on the proxy
// and on the agent's own plan.
func TestEquivalentModel(t *testing.T) {
	opt := func(opts ...string) acp.Object {
		var os []any
		for _, o := range opts {
			os = append(os, map[string]any{"value": o})
		}
		return acp.Object{"type": "select", "options": os}
	}
	claude := devboxv1.AgentType_AGENT_TYPE_CLAUDE
	codex := devboxv1.AgentType_AGENT_TYPE_CODEX
	plan := opt("default", "opus", "sonnet", "haiku")
	proxy := opt("anthropic/claude-opus-5-5", "anthropic/claude-sonnet-5-5", "anthropic/claude-haiku-5-5")

	cases := []struct {
		agent devboxv1.AgentType
		want  string
		o     acp.Object
		out   string
	}{
		{claude, "anthropic/claude-sonnet-5-5", plan, "sonnet"},
		{claude, "anthropic/claude-opus-5-5", plan, "opus"},
		{claude, "sonnet", proxy, "anthropic/claude-sonnet-5-5"},
		{claude, "claude-haiku-5-5", proxy, "anthropic/claude-haiku-5-5"},
		{claude, "sonnet", plan, "sonnet"},
		{claude, "anthropic/some-other-model", plan, ""},
		{codex, "openai/gpt-5", opt("gpt-5", "gpt-5-mini"), "gpt-5"},
		{codex, "gpt-5", opt("openai/gpt-5"), "openai/gpt-5"},
		{claude, "", plan, ""},
	}
	for _, c := range cases {
		if got := equivalentModel(c.agent, c.want, c.o); got != c.out {
			t.Errorf("equivalentModel(%s, %q) = %q, want %q", c.agent, c.want, got, c.out)
		}
	}
}
