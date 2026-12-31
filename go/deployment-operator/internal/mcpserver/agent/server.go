package agent

import (
	"context"
	"fmt"
	"net"
	"net/http"

	"github.com/mark3labs/mcp-go/server"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/internal/mcpserver/agent/tool"
	console "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
)

// Server wraps the mcp server with Plural credentials
type Server struct {
	// name is the name of the MCP server
	name string

	// version is the version of the MCP server
	version string

	// server is the MCP server instance
	server *server.MCPServer

	// mcpHandler serves MCP streamable HTTP requests
	mcpHandler *server.StreamableHTTPServer

	// httpServer serves MCP and auxiliary HTTP endpoints
	httpServer *http.Server

	// client is the Plural console client
	client console.Client

	// toolsEnabled indicates whether tools are enabled
	toolsEnabled bool

	// tools is a list of tools supported by the MCP server
	tools []tool.Tool

	// openaiProxy optionally exposes a local OpenAI chat completion endpoint
	openaiProxy http.Handler

	// openaiResponsesProxy optionally exposes a local OpenAI responses endpoint
	openaiResponsesProxy http.Handler

	// workbenchMCPProxy exposes the originating workbench without sharing its
	// user credential with the coding-agent container.
	workbenchMCPProxy http.Handler

	// consoleExtProxy forwards the harness's allowlisted Console ext calls, adding the deploy token.
	consoleExtProxy http.Handler

	// consoleAIProxy forwards the agent's model calls to the Console AI proxy, adding the deploy token.
	consoleAIProxy http.Handler

	// runEvents relays Console notifications about this agent run to the harness.
	runEvents *runEvents
}

// Start starts the MCP server with streamable HTTP transport
func (in *Server) Start(addr string) error {
	if in.httpServer == nil {
		return fmt.Errorf("http server is not initialized")
	}

	in.httpServer.Addr = addr
	if in.runEvents != nil {
		in.runEvents.start()
	}
	klog.V(log.LogLevelDefault).InfoS("started plural console mcp server", "version", in.version, "address", addr)
	return in.httpServer.ListenAndServe()
}

// Shutdown gracefully stops the MCP HTTP server.
func (in *Server) Shutdown(ctx context.Context) error {
	if in == nil || in.httpServer == nil {
		return nil
	}

	if in.runEvents != nil {
		_ = in.runEvents.close()
	}
	return in.httpServer.Shutdown(ctx)
}

func (in *Server) init() *Server {
	in.server = server.NewMCPServer(
		in.name,
		in.version,
		server.WithToolCapabilities(in.toolsEnabled),
	)

	for _, tool := range in.tools {
		tool.Install(in.server)
		klog.V(log.LogLevelDefault).InfoS("registered tool with mcp server", "tool", tool.ID())
	}

	in.mcpHandler = server.NewStreamableHTTPServer(in.server)

	mux := http.NewServeMux()
	mux.Handle("/mcp", in.mcpHandler)
	if in.workbenchMCPProxy != nil {
		mux.Handle(common.AgentWorkbenchMCPPath, in.workbenchMCPProxy)
		klog.V(log.LogLevelDefault).InfoS("registered workbench mcp proxy", "path", common.AgentWorkbenchMCPPath)
	}
	if in.consoleExtProxy != nil {
		mux.Handle(common.AgentConsoleExtGQLPath, in.consoleExtProxy)
		klog.V(log.LogLevelDefault).InfoS("registered console ext proxy", "path", common.AgentConsoleExtGQLPath)
	}
	if in.runEvents != nil {
		mux.Handle(common.AgentRunEventsPath, in.runEvents)
		klog.V(log.LogLevelDefault).InfoS("registered agent run events", "path", common.AgentRunEventsPath)
	}
	if in.consoleAIProxy != nil {
		mux.Handle(common.AgentConsoleAIPath, in.consoleAIProxy)
		klog.V(log.LogLevelDefault).InfoS("registered console ai proxy", "path", common.AgentConsoleAIPath)
	}
	if in.openaiProxy != nil {
		mux.Handle(common.AgentOpenAIChatCompletionsPath, in.openaiProxy)
		klog.V(log.LogLevelDefault).InfoS("registered openai chat completion proxy", "path", common.AgentOpenAIChatCompletionsPath)
	}
	if in.openaiResponsesProxy != nil {
		mux.Handle(common.AgentOpenAIResponsesPath, in.openaiResponsesProxy)
		klog.V(log.LogLevelDefault).InfoS("registered openai responses proxy", "path", common.AgentOpenAIResponsesPath)
	}

	in.httpServer = &http.Server{Handler: loopbackOnly(mux)}
	return in
}

// NewServer creates a new MCP server instance
func NewServer(client console.Client, options ...Option) *Server {
	mcpServer := &Server{
		name:    "Plural Console MCP Server",
		version: "0.0.0-dev",
		client:  client,
	}

	for _, option := range options {
		option(mcpServer)
	}

	return mcpServer.init()
}

// loopbackOnly rejects callers that are not in the pod itself. The listener stays on all interfaces
// because the kubelet's startup probe dials the pod IP, but the proxies behind it inject the deploy
// token and must not be usable by other pods.
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			http.Error(w, "only local callers are allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
