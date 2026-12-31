package controller

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/gqlgo/gqlgenc/clientv2"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	console "github.com/pluralsh/plural/go/client"
	agentrunv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	operatorclient "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	internalerrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/scm"
)

type devboxTestClient struct {
	operatorclient.Client
	run        *console.AgentRunFragment
	status     *console.AgentRunStatusFragment
	keys       []string
	prompts    map[string]string
	lastUpdate console.AgentRunStatusAttributes
	turn       func(string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error)
}

func (c *devboxTestClient) GetAgentRun(context.Context, string) (*console.AgentRunFragment, error) {
	return c.run, nil
}

func (c *devboxTestClient) GetAgentRunStatus(context.Context, string) (*console.AgentRunStatusFragment, error) {
	return c.status, nil
}

func (c *devboxTestClient) UpdateAgentRun(_ context.Context, _ string, attrs console.AgentRunStatusAttributes) (*console.AgentRunUpdateFragment, error) {
	c.lastUpdate = attrs
	return &console.AgentRunUpdateFragment{ID: c.run.ID}, nil
}

func (c *devboxTestClient) DevboxAgentRunTurn(_ context.Context, _ string, key, prompt string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error) {
	c.keys = append(c.keys, key)
	if c.prompts == nil {
		c.prompts = map[string]string{}
	}
	if _, ok := c.prompts[key]; !ok {
		c.prompts[key] = prompt
	}
	if c.turn != nil {
		return c.turn(key)
	}
	return &console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn{State: "successful"}, nil
}

func TestDevboxStartResumesApprovalWithoutLocalProviderOrSession(t *testing.T) {
	client := &devboxTestClient{
		run: &console.AgentRunFragment{
			ID: "run-id", RunnerType: console.AgentRunnerTypeDevbox, Status: console.AgentRunStatusRunning,
			Prompt: "Fix the widget", Mode: console.AgentRunModeWrite, Repository: "example/widgets", Branch: lo.ToPtr("main"),
			Approval: lo.ToPtr(true), Skills: []*console.AgentRunFragment_Skills{{Name: "widget-guide", Contents: "Use the test fixture"}},
			Prompts: []*console.AgentPromptFragment{{Seq: 9, Prompt: "Use blue"}, {Seq: 3, Prompt: "Make it round"}},
		},
		status: &console.AgentRunStatusFragment{Status: console.AgentRunStatusPendingApproval, ApprovedAt: lo.ToPtr("2026-01-02T03:04:05Z")},
	}
	client.turn = func(key string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error) {
		if key == "analysis:1" {
			client.run.Analysis = &console.AgentAnalysisFragment{Summary: "summary", Analysis: "details"}
		}
		return &console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn{State: "successful"}, nil
	}
	start := func() {
		ctrl, err := NewAgentRunController(WithAgentRun(client.run.ID), WithConsoleClient(client))
		require.NoError(t, err)
		kicks := make(chan struct{}, 1)
		kicks <- struct{}{}
		in := ctrl.(*agentRunController)
		in.kicks = kicks
		require.NoError(t, ctrl.Start(t.Context()))
		require.Nil(t, in.tool)
		require.Nil(t, client.lastUpdate.Usage)
		require.Equal(t, console.AgentRunStatusSuccessful, client.lastUpdate.Status)
	}
	start()
	require.Equal(t, []string{"initial", "user:3", "user:9", "analysis:1", "approval:2026-01-02T03:04:05Z"}, client.keys)
	require.Contains(t, client.prompts["initial"], "wait for the user to approve")
	require.Contains(t, client.prompts["initial"], "devbox/run-run-id")
	require.Contains(t, client.prompts["initial"], "Use the test fixture")
	require.Contains(t, client.prompts["approval:2026-01-02T03:04:05Z"], "create_pull_request")
	require.Equal(t, "Use blue", client.prompts["user:9"])

	// A replacement reads the persisted run and sends the same delivery keys.
	client.run.ApprovedAt = client.status.ApprovedAt
	client.keys = nil
	start()
	require.Equal(t, []string{"initial", "user:3", "user:9", "approval:2026-01-02T03:04:05Z"}, client.keys)
	require.Len(t, client.prompts, 5)
}

func TestDevboxTerminalRepromptUsesQueuedKeyWithoutArchive(t *testing.T) {
	client := &devboxTestClient{run: &console.AgentRunFragment{
		ID: "agent", RunnerType: console.AgentRunnerTypeDevbox, Status: console.AgentRunStatusPending, Mode: console.AgentRunModeAnalyze,
		Prompt: "Original investigation", Followup: lo.ToPtr(true), Prompts: []*console.AgentPromptFragment{{Seq: 22, Prompt: "Check an additional log"}},
		Analysis: &console.AgentAnalysisFragment{Summary: "summary", Analysis: "details"},
	}}
	ctrl, err := NewAgentRunController(WithAgentRun("agent"), WithConsoleClient(client))
	require.NoError(t, err)
	require.NoError(t, ctrl.Start(t.Context()))
	require.Equal(t, []string{"user:22"}, client.keys)
	require.Equal(t, "Check an additional log", client.prompts["user:22"])
}

func TestDevboxInterruptedTurnRetriesItsKey(t *testing.T) {
	client := &devboxTestClient{}
	in := &agentRunController{consoleClient: client, agentRunID: "run"}
	var calls int
	client.turn = func(string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error) {
		calls++
		switch calls {
		case 1:
			return nil, io.ErrUnexpectedEOF
		case 2:
			return nil, &clientv2.ErrorResponse{NetworkError: &clientv2.HTTPError{Code: 503}}
		case 3:
			return &console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn{State: "pending"}, nil
		case 4:
			return &console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn{State: "running"}, nil
		}
		return &console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn{State: "successful"}, nil
	}
	require.NoError(t, in.devboxTurn(t.Context(), "user:8", "task", time.Millisecond))
	require.Equal(t, []string{"user:8", "user:8", "user:8", "user:8", "user:8"}, client.keys)

	for _, test := range []struct {
		state   string
		message string
	}{{"failed", "bad repo"}, {"cancelled", "cancel"}} {
		client.turn = func(string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error) {
			return &console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn{State: test.state, Error: &test.message}, nil
		}
		err := in.devboxTurn(t.Context(), "initial", "task", time.Millisecond)
		if test.state == "cancelled" {
			require.ErrorIs(t, err, internalerrors.ErrRemoteCancel)
		} else {
			require.ErrorContains(t, err, "bad repo")
		}
	}
	denied := errors.New("denied")
	client.turn = func(string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error) { return nil, denied }
	require.ErrorIs(t, in.devboxTurn(t.Context(), "initial", "task", time.Millisecond), denied)
}

func TestDevboxBabysitRecoversIdenticalEventKeyAfterRestart(t *testing.T) {
	url := "https://github.com/example/widgets/pull/42"
	pr := &scm.PRDetails{State: scm.PRStateOpen, HeadRef: "work", CIChecks: []scm.CICheck{{Name: "build", Conclusion: "failure"}}}
	client := &fakeBabysitGRPCClient{details: map[string]*scm.PRDetails{url: pr}}
	recoverKey := func() string {
		in := &agentRunController{agentRun: &agentrunv1.AgentRun{RunnerType: console.AgentRunnerTypeDevbox}}
		bCtx := in.buildBabysitContext(t.Context(), []string{url}, client)
		require.NotNil(t, bCtx)
		require.Contains(t, bCtx.Prompt, "build")
		require.Nil(t, in.buildBabysitContext(t.Context(), []string{url}, client))
		return in.lastPRSHA
	}
	require.Equal(t, recoverKey(), recoverKey())
}

func TestTerminatingCoordinatorLeavesRemoteTurnRunning(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	client := &devboxTestClient{run: &console.AgentRunFragment{
		ID: "agent", RunnerType: console.AgentRunnerTypeDevbox, Status: console.AgentRunStatusRunning, Mode: console.AgentRunModeAnalyze,
	}}
	client.turn = func(string) (*console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn, error) {
		cancel(internalerrors.ErrTerminated)
		return &console.ReconcileDevboxAgentRunTurn_DevboxAgentRunTurn{State: "running"}, nil
	}
	ctrl, err := NewAgentRunController(WithAgentRun("agent"), WithConsoleClient(client))
	require.NoError(t, err)
	require.ErrorIs(t, ctrl.Start(ctx), internalerrors.ErrTerminated)
	require.Empty(t, client.lastUpdate.Status)
}
