package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/samber/lo"
	"k8s.io/klog/v2"

	consoleclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/cmd/mcpserver/agent/args"
	"github.com/pluralsh/plural/go/deployment-operator/internal/controller"
	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/internal/mcpserver/agent"
	"github.com/pluralsh/plural/go/deployment-operator/internal/mcpserver/agent/exa"
	"github.com/pluralsh/plural/go/deployment-operator/internal/mcpserver/agent/scm"
	"github.com/pluralsh/plural/go/deployment-operator/internal/mcpserver/agent/tool"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/agentrun/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/environment"
	console "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
)

const (
	dev = "0.0.0"
)

// Version of this binary
var Version = dev

func init() {
	defaultFlagSet := flag.CommandLine

	// Init klog
	klog.InitFlags(defaultFlagSet)
}

func main() {
	klog.V(log.LogLevelDefault).InfoS("starting plural mcp server", "version", Version)

	if err := run(); err != nil {
		klog.Fatalf("plural mcp server exited with error: %v", err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// the run proves who it is to the console with its projected service account token, which it exchanges for the
	// short lived token its calls are authenticated with, see federation.LeafSource
	tokens := federation.NewLeaf(args.ConsoleURL(), federation.KindAgentRun, args.AgentRunID(), args.TokenFile())
	consoleToken := func() string {
		token, err := tokens.Token(ctx)
		if err != nil {
			klog.ErrorS(err, "could not get a console token")
		}
		return token
	}
	extClient := console.NewWithSource(args.ConsoleExtApiURL(), tokens)

	agentRun, err := extClient.GetAgentRun(ctx, args.AgentRunID())
	if err != nil {
		return fmt.Errorf("could not get agent run: %w", err)
	}

	mcpServer, credentials, err := serversForRun(ctx, extClient, agentRun, consoleToken)
	if err != nil {
		return err
	}

	grpcServer := scm.NewServer(credentials.SCMClient)

	mcpErrChan := startMcpServer(mcpServer)
	scmErrChan, err := grpcServer.Start()
	if err != nil {
		return fmt.Errorf("could not start scm grpc server: %w", err)
	}

	var serveErr error
	select {
	case <-ctx.Done():
		klog.V(log.LogLevelDefault).InfoS("shutdown signal received")
	case err = <-mcpErrChan:
		if err != nil {
			serveErr = fmt.Errorf("mcp server failed: %w", err)
		} else {
			klog.V(log.LogLevelDefault).InfoS("mcp server stopped")
		}
	case err = <-scmErrChan:
		if err != nil {
			serveErr = fmt.Errorf("scm grpc server failed: %w", err)
		} else {
			klog.V(log.LogLevelDefault).InfoS("scm grpc server stopped")
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	shutdownErr := shutdownServers(shutdownCtx, grpcServer, mcpServer)
	if serveErr != nil {
		if shutdownErr != nil {
			return fmt.Errorf("%w; shutdown error: %w", serveErr, shutdownErr)
		}
		return serveErr
	}

	if shutdownErr != nil {
		return shutdownErr
	}

	return nil
}

func serversForRun(ctx context.Context, extClient console.Client, run *consoleclient.AgentRunFragment, consoleToken func() string) (*agent.Server, *credentialStore, error) {
	if run.RunnerType == consoleclient.AgentRunnerTypeDevbox {
		credentials := newCredentialStore("")
		if lo.FromPtr(run.Babysit) {
			refresh := func(ctx context.Context) error {
				creds, err := extClient.GetDevboxAgentRunSCM(ctx, run.ID)
				if err != nil {
					return err
				}
				credentials.storeSCMCredentials(&consoleclient.AgentRunCredentialsFragment{ScmCreds: creds})
				return nil
			}
			if err := refresh(ctx); err != nil {
				return nil, nil, fmt.Errorf("load SCM credentials for PR babysitting: %w", err)
			}
			startCredentialsRefresh(ctx, scmCredentialsRefreshInterval, credentials, refresh)
		}
		server := agent.NewServer(extClient,
			agent.WithConsoleExtProxy(args.ConsoleExtApiURL(), consoleToken, run.ID),
			agent.WithRunEvents(args.ConsoleURL(), consoleToken, run.ID),
		)
		return server, credentials, nil
	}

	runCredentials, err := extClient.GetAgentRunCredentials(ctx, run.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("could not get agent run credentials: %w", err)
	}
	if err = ensureCredentials(runCredentials); err != nil {
		return nil, nil, fmt.Errorf("could not get credentials: %w", err)
	}

	credentials := newCredentialStore(lo.FromPtr(runCredentials.PluralCreds.Token))
	if err = credentials.updateSCMCredentials(runCredentials); err != nil {
		return nil, nil, fmt.Errorf("could not configure SCM credentials: %w", err)
	}
	client := console.New(mgmtAPIURL(runCredentials.PluralCreds), *runCredentials.PluralCreds.Token)
	mcpServer := agent.NewServer(client, createServerOptions(client, extClient, run, runCredentials.ScmCreds, credentials, consoleToken)...)

	err = environment.New(
		environment.WithAgentRun(new(v1.AgentRun).FromAgentRunFragment(run).WithCredentials(runCredentials)),
		environment.WithWorkingDir(args.WorkingDir()),
		environment.WithConsoleTokenClient(client),
	).Setup()
	if err != nil {
		return nil, nil, fmt.Errorf("could not setup environment: %w", err)
	}

	startCredentialsRefresh(ctx, scmCredentialsRefreshInterval, credentials, func(ctx context.Context) error {
		return refreshCredentials(ctx, extClient, run.ID, credentials)
	})
	return mcpServer, credentials, nil
}

// mgmtAPIURL is the endpoint for the console's management api (/gql).  When the console is split-horizoned, that lives on a
// different domain from the agent-facing one this run was configured with, so prefer the url the console hands out
// alongside the plural token, and only derive it from the agent-facing url when it didn't send one.
func mgmtAPIURL(creds *consoleclient.PluralCredsFragment) string {
	if u := strings.TrimSpace(lo.FromPtr(creds.GetURL())); u != "" {
		return u
	}

	return args.ConsoleApiURL()
}

func ensureCredentials(runCredentials *consoleclient.AgentRunCredentialsFragment) error {
	if runCredentials.ScmCreds == nil || runCredentials.ScmCreds.Token == "" {
		return fmt.Errorf("agent run does not have scm creds")
	}

	if runCredentials.PluralCreds == nil || runCredentials.PluralCreds.Token == nil {
		return fmt.Errorf("agent run does not have plural creds")
	}

	return nil
}

func shutdownServers(ctx context.Context, grpcServer *scm.Server, mcpServer *agent.Server) error {
	grpcDone := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(grpcDone)
	}()

	select {
	case <-grpcDone:
	case <-ctx.Done():
		grpcServer.Stop()
	}

	if err := mcpServer.Shutdown(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("mcp server shutdown failed: %w", err)
	}

	return nil
}

func startMcpServer(server *agent.Server) <-chan error {
	errChan := make(chan error, 1)

	go func() {
		errChan <- server.Start(args.Address())
		close(errChan)
	}()

	return errChan
}

func createServerOptions(
	client, runtimeClient console.Client,
	agentRun *consoleclient.AgentRunFragment,
	scmCreds *consoleclient.ScmCredentialFragment,
	credentials *credentialStore,
	consoleToken func() string,
) []agent.Option {
	opts := []agent.Option{
		agent.WithTools(),
		agent.WithVersion(Version),
	}

	run := new(v1.AgentRun).FromAgentRunFragment(agentRun)
	// Both proxies send the run's console token, so a run that doesn't use the Console AI proxy must not get them.
	if run.IsStreamingProxyEnabled() {
		opts = append(opts, agent.WithOpenAIProxy(args.ConsoleURL()+"/ext/ai/v1/chat/completions", args.ConsoleURL()+"/ext/ai/v1/responses", consoleToken))
	}
	// The AI proxy accepts the run's own token, which is renewed, unlike the user token, so it stays valid however long the run is.
	if run.UsesConsoleAIProxy() {
		opts = append(opts, agent.WithConsoleAIProxy(args.ConsoleURL()+"/ext/ai", consoleToken))
	}
	opts = append(opts, agent.WithConsoleExtProxy(args.ConsoleExtApiURL(), consoleToken, args.AgentRunID()))
	opts = append(opts, agent.WithRunEvents(args.ConsoleURL(), consoleToken, args.AgentRunID()))
	if upstream := helpers.GetPluralEnv(controller.EnvWorkbenchMCPURL, ""); upstream != "" {
		opts = append(opts, agent.WithWorkbenchMCPProxy(upstream, credentials.PluralToken))
	}

	return append(opts, createServerTools(client, runtimeClient, agentRun, scmCreds, credentials.SCMClient)...)
}

func createServerTools(
	client, runtimeClient console.Client,
	agentRun *consoleclient.AgentRunFragment,
	scmCreds *consoleclient.ScmCredentialFragment,
	scmClient tool.SCMClientProvider,
) []agent.Option {
	excludedTools, err := args.ExcludeTools()
	if err != nil {
		klog.Fatalf("could not parse excluded tools: %v", err)
	}

	toolMap := map[tool.ID]tool.Tool{
		tool.CreateBranchTool:      tool.NewCreateBranch(client, runtimeClient, args.AgentRunID()),
		tool.CreateCommitTool:      tool.NewCreateCommit(client, args.AgentRunID()),
		tool.CreatePullRequestTool: tool.NewCreatePullRequest(client, runtimeClient, args.AgentRunID()),
		tool.AgentPrReviewTool:     tool.NewAgentPrReview(client, args.AgentRunID()),
		tool.FetchTodosTool:        tool.NewFetchTodos(client, args.AgentRunID()),
		tool.UpdateAnalysisTool:    tool.NewUpdateAnalysis(client, args.AgentRunID()),
		tool.UpdateTodosTool:       tool.NewUpdateTodos(client, args.AgentRunID()),
		tool.GetPRStateTool:        tool.NewGetPRState(scmClient),
		tool.GetCILogsTool:         tool.NewGetCILogs(scmClient),
		tool.ReactToCommentTool:    tool.NewReactToComment(scmClient),
		tool.DownloadManifestsTool: tool.NewDownloadManifests(client),
	}

	if exaConn, enabled := exa.ResolveConnection(helpers.GetPluralEnv(controller.EnvExaConnection, ""), scmCreds); enabled {
		exaClient, err := exa.NewClient(exaConn)
		if err != nil {
			klog.Fatalf("could not configure exa client: %v", err)
		}
		toolMap[tool.WebSearchExaTool] = tool.NewWebSearchExa(exaClient)
		toolMap[tool.WebFetchExaTool] = tool.NewWebFetchExa(exaClient)
	}

	for _, excluded := range excludedTools {
		delete(toolMap, excluded)
	}
	excludeFollowupTools(toolMap, agentRun)

	return lo.Map(lo.Values(toolMap), func(t tool.Tool, _ int) agent.Option {
		return agent.WithTool(t)
	})
}

func excludeFollowupTools(toolMap map[tool.ID]tool.Tool, agentRun *consoleclient.AgentRunFragment) {
	if agentRun == nil || agentRun.Followup == nil || !*agentRun.Followup {
		return
	}

	delete(toolMap, tool.CreateBranchTool)
	delete(toolMap, tool.CreatePullRequestTool)
}
