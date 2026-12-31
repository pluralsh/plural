package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"

	agentrunv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	toolv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/v1"
)

func TestEnvRoutesThroughProxy(t *testing.T) {
	run := &agentrunv1.AgentRun{Runtime: &agentrunv1.AgentRuntime{AiProxy: true}}
	g := &Gemini{DefaultTool: toolv1.DefaultTool{Config: toolv1.Config{WorkDir: "/work", Run: run}}, apiKey: "ignored"}

	require.Subset(t, g.env(), []string{
		"GEMINI_API_KEY=plural-sidecar",
		"GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8080/plural/ext/ai/gemini",
		"GEMINI_CLI_AUTH_OVERRIDE=gemini-api-key",
	})
	require.NotContains(t, g.env(), "GEMINI_API_KEY=ignored")

	run.Runtime.AiProxy = false
	require.Contains(t, g.env(), "GEMINI_API_KEY=ignored")
	require.NotContains(t, g.env(), "GEMINI_CLI_AUTH_OVERRIDE=gemini-api-key")
}
