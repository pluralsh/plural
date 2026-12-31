package main

import (
	"os"
	"testing"

	"github.com/samber/lo"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/environment"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/test/mocks"

	consoleclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/internal/mcpserver/agent/tool"
)

func TestExcludeFollowupTools(t *testing.T) {
	followup := true
	toolMap := map[tool.ID]tool.Tool{
		tool.CreateBranchTool:      nil,
		tool.CreateCommitTool:      nil,
		tool.CreatePullRequestTool: nil,
	}

	excludeFollowupTools(toolMap, &consoleclient.AgentRunFragment{Followup: &followup})

	if _, ok := toolMap[tool.CreateBranchTool]; ok {
		t.Fatal("expected createBranch to be excluded for follow-up runs")
	}
	if _, ok := toolMap[tool.CreatePullRequestTool]; ok {
		t.Fatal("expected agentPullRequest to be excluded for follow-up runs")
	}
	if _, ok := toolMap[tool.CreateCommitTool]; !ok {
		t.Fatal("expected createCommit to remain available for follow-up runs")
	}
}

func TestExcludeFollowupToolsLeavesRegularRunTools(t *testing.T) {
	followup := false
	toolMap := map[tool.ID]tool.Tool{
		tool.CreateBranchTool:      nil,
		tool.CreateCommitTool:      nil,
		tool.CreatePullRequestTool: nil,
	}

	excludeFollowupTools(toolMap, &consoleclient.AgentRunFragment{Followup: &followup})

	for _, toolID := range []tool.ID{
		tool.CreateBranchTool,
		tool.CreateCommitTool,
		tool.CreatePullRequestTool,
	} {
		if _, ok := toolMap[toolID]; !ok {
			t.Fatalf("expected %s to remain available for regular runs", toolID)
		}
	}
}

func TestDevboxSidecarUsesOnlyBabysitterCredentials(t *testing.T) {
	for name, value := range map[string]string{"console-url": "http://console.test"} {
		old, err := pflag.CommandLine.GetString(name)
		require.NoError(t, err)
		require.NoError(t, pflag.Set(name, value))
		t.Cleanup(func() { _ = pflag.Set(name, old) })
	}
	t.Setenv(environment.EnvGitAccessToken, "")
	for _, babysit := range []bool{false, true} {
		c := mocks.NewClientMock(t)
		if babysit {
			c.EXPECT().GetDevboxAgentRunSCM(mock.Anything, "run").Return(&consoleclient.ScmCredentialFragment{Token: "repo-token"}, nil).Once()
		}
		server, credentials, err := serversForRun(t.Context(), c, &consoleclient.AgentRunFragment{
			ID: "run", RunnerType: consoleclient.AgentRunnerTypeDevbox, Babysit: &babysit,
		}, func() string { return "workload-token" })
		require.NoError(t, err)
		require.NotNil(t, server)
		require.Empty(t, credentials.pluralToken.Load())
		require.Equal(t, babysit, credentials.scmCredential.Load().(scmCredential).token == "repo-token")
		require.Empty(t, os.Getenv(environment.EnvGitAccessToken))
	}
}

func TestMgmtAPIURL(t *testing.T) {
	old, err := pflag.CommandLine.GetString("console-url")
	require.NoError(t, err)
	require.NoError(t, pflag.Set("console-url", "https://agents.example.com/ext/gql"))
	t.Cleanup(func() { _ = pflag.Set("console-url", old) })

	derived := "https://agents.example.com/gql"
	for name, tc := range map[string]struct {
		creds *consoleclient.PluralCredsFragment
		want  string
	}{
		"console provided url":   {creds: &consoleclient.PluralCredsFragment{URL: lo.ToPtr("https://mgmt.example.com/gql")}, want: "https://mgmt.example.com/gql"},
		"trims console provided": {creds: &consoleclient.PluralCredsFragment{URL: lo.ToPtr(" https://mgmt.example.com/gql\n")}, want: "https://mgmt.example.com/gql"},
		"nil url falls back":     {creds: &consoleclient.PluralCredsFragment{}, want: derived},
		"empty url falls back":   {creds: &consoleclient.PluralCredsFragment{URL: lo.ToPtr("")}, want: derived},
		"blank url falls back":   {creds: &consoleclient.PluralCredsFragment{URL: lo.ToPtr("  ")}, want: derived},
		"nil creds falls back":   {creds: nil, want: derived},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, mgmtAPIURL(tc.creds))
		})
	}
}
