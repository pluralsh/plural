package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/fakeacp"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/harness"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/transcript"
)

const agy = devboxv1.AgentType_AGENT_TYPE_AGY

func TestAntigravityRequiresFullAutonomy(t *testing.T) {
	full := devboxv1.Autonomy_AUTONOMY_FULL
	auto := devboxv1.Autonomy_AUTONOMY_AUTO
	m := New(Options{Home: t.TempDir()})
	for _, policy := range []*devboxv1.AutonomyPolicy{nil, autonomyPolicy(auto, full), autonomyPolicy(full, auto)} {
		m.SetAutonomy(policy)
		_, err := m.CreateThread(t.Context(), &devboxv1.CreateThreadRequest{Agent: agy, ThreadId: "restricted"})
		require.ErrorContains(t, err, "requires full autonomy")
		_, err = m.ImportThread(t.Context(), &devboxv1.ImportThreadRequest{Agent: agy, ThreadId: "restricted"})
		require.ErrorContains(t, err, "requires full autonomy")
	}
	m.SetAutonomy(autonomyPolicy(full, full))
	m.SetDecisionReview(true)
	require.Equal(t, []devboxv1.Autonomy{full}, m.supportedLevelsLocked(agy, nil))
	require.False(t, m.reviewedAutoLocked(agy, nil))
	for _, value := range []string{"manual", "auto", "unknown"} {
		_, err := m.CreateThread(t.Context(), &devboxv1.CreateThreadRequest{Agent: agy, ThreadId: "restricted", ConfigOptions: []*devboxv1.ConfigOptionSetting{{ConfigId: autonomyCategory, Value: value}}})
		require.ErrorContains(t, err, "requires full autonomy")
	}
	require.Empty(t, m.Threads())
}

func TestAntigravityImportWorkspace(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	m := New(Options{Home: home})
	require.NoError(t, os.Symlink(outside, filepath.Join(home, "link")))
	require.True(t, m.importableWorkspace(home))
	linked := filepath.Join(t.TempDir(), "home")
	require.NoError(t, os.Symlink(home, linked))
	linkedManager := New(Options{Home: linked})
	require.True(t, linkedManager.importableWorkspace(linked))
	require.True(t, linkedManager.importableWorkspace(home))
	require.False(t, linkedManager.importableWorkspace(filepath.Join(linked, "link")))
	file := filepath.Join(home, "file")
	require.NoError(t, os.WriteFile(file, nil, 0600))
	for _, cwd := range []string{"", file, home + "/link/..", outside, filepath.Join(home, "missing"), filepath.Join(home, "link")} {
		require.False(t, m.importableWorkspace(cwd))
	}
}

func TestAntigravityImportAndResume(t *testing.T) {
	h := newManager(t, 1)
	home := h.m.opts.Home
	cwd := filepath.Join(home, "repo")
	require.NoError(t, os.Mkdir(cwd, 0700))
	t.Setenv(fakeacp.ExternalCwdEnv, cwd)
	h.m.Configure(instance, agy, "", nil, []*devboxv1.AgentLaunch{{Agent: agy, Billing: devboxv1.BillingMode_BILLING_MODE_PROXY, ProxyModels: &devboxv1.ProxyModels{Models: []string{"vertex/fast"}}}}, 1)
	h.m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_FULL, devboxv1.Autonomy_AUTONOMY_FULL))
	req := &devboxv1.ImportThreadRequest{Agent: agy, ThreadId: "external", AgentSessionId: "external-1", Cwd: "~"}
	_, err := h.m.ImportThread(t.Context(), req)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Empty(t, h.calls(t, acp.MethodSessionLoad))
	req.Cwd = "~/repo"
	row, err := h.m.ImportThread(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, cwd, row.GetCwd())
	h.m.StopAgents(func(devboxv1.AgentType, devboxv1.BillingMode) bool { return true })
	require.NoError(t, os.Rename(cwd, cwd+".old"))
	require.NoError(t, os.Symlink(t.TempDir(), cwd))
	retry, err := h.m.ImportThread(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, row.GetSessionId(), retry.GetSessionId())
	_, err = h.m.ResumeThread(t.Context(), &devboxv1.ThreadRef{InstanceId: instance, ThreadId: "external"}, false)
	require.ErrorContains(t, err, "restore the original Antigravity workspace")
	require.Empty(t, h.calls(t, acp.MethodSessionResume))
}

func TestAntigravityCoexistence(t *testing.T) {
	h := newManagerBilling(t, 2, devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION)
	t.Setenv(fakeacp.ExternalCwdEnv, h.m.opts.Home)
	h.m.Configure(instance, claude, "", nil, []*devboxv1.AgentLaunch{
		{Agent: claude, Billing: devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION},
		{Agent: agy, Billing: devboxv1.BillingMode_BILLING_MODE_PROXY, ProxyModels: &devboxv1.ProxyModels{Models: []string{"vertex/fast"}}},
	}, 2)
	h.m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_FULL, devboxv1.Autonomy_AUTONOMY_FULL))
	other := h.create(t, "other")
	imported, err := h.m.ImportThread(t.Context(), &devboxv1.ImportThreadRequest{Agent: agy, ThreadId: "external", AgentSessionId: "external-1"})
	require.NoError(t, err)
	h.prompt(t, other, "p1", "other agent")
	h.prompt(t, imported, "p2", "proxy agent")
	eventually(t, "both replies", func() bool {
		return h.thread("other").GetUsage().GetTotalTokens() == 15 && h.thread("external").GetUsage().GetTotalTokens() == 15
	})
	require.Equal(t, devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION, h.thread("other").GetUsage().GetBilling())
	require.Equal(t, devboxv1.BillingMode_BILLING_MODE_PROXY, h.thread("external").GetUsage().GetBilling())
	require.Equal(t, []string{"echo:other agent"}, h.agentText(other.GetSessionId()))
	require.Contains(t, h.agentText(imported.GetSessionId()), "echo:proxy agent")
	require.NotContains(t, h.agentText(imported.GetSessionId()), "echo:other agent")
	old, err := h.m.connection(t.Context(), claude)
	require.NoError(t, err)
	h.m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_MANUAL, devboxv1.Autonomy_AUTONOMY_FULL))
	require.True(t, old.alive())
}

func TestAntigravityMissing(t *testing.T) {
	entries := Probe(t.Context(), ProbeOptions{Present: func(devboxv1.AgentType) bool { return false }}, []*devboxv1.AgentProbeSpec{{Type: agy}})
	require.Equal(t, devboxv1.ProbeStatus_PROBE_STATUS_MISSING, entries[0].GetProbeStatus())
	require.Empty(t, entries[0].GetModels())
}

// Exercise the native login lifetime without requiring a personal Google account in CI.
func TestAntigravityAccountLogout(t *testing.T) {
	dir := t.TempDir()
	path, signedIn := filepath.Join(dir, "agy"), filepath.Join(dir, "signed-in")
	require.NoError(t, os.WriteFile(path, []byte(`#!/bin/sh
if [ "$1" = login ]; then
    test "$2" = --status && test -f "$LOGIN_MARKER"
    exit $?
fi
exec "$@"
`), 0700))
	h := newManagerAdjusting(t, func(s *harness.Spec) {
		s.Args = append([]string{s.Path}, s.Args...)
		s.Path = path
		s.Env = append(s.Env, "LOGIN_MARKER="+signedIn)
	})
	billing := devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION
	h.m.Configure(instance, agy, "fast", nil, []*devboxv1.AgentLaunch{{
		Agent: agy, Billing: billing, CredentialKind: "agy_oauth", ProxyModels: &devboxv1.ProxyModels{Models: []string{"fast"}},
	}}, 1)
	h.m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_FULL, devboxv1.Autonomy_AUTONOMY_FULL))
	ctx := t.Context()
	_, err := h.m.connection(ctx, agy)
	require.ErrorContains(t, err, "sign in with Google")
	require.NoError(t, os.WriteFile(signedIn, nil, 0600))
	row, err := h.m.CreateThread(ctx, &devboxv1.CreateThreadRequest{ThreadId: "google", Agent: agy, Cwd: h.m.opts.Home, Model: "fast"})
	require.NoError(t, err)
	h.prompt(t, row, "p1", "account")
	eventually(t, "account reply", func() bool { return h.thread("google").GetUsage().GetTotalTokens() == 15 && h.idle("google") })
	require.Equal(t, billing, h.thread("google").GetUsage().GetBilling())
	prev, err := h.m.connection(ctx, agy)
	require.NoError(t, err)
	require.NoError(t, os.Remove(signedIn))
	_, err = h.m.connection(ctx, agy)
	require.ErrorContains(t, err, "sign in with Google")
	require.False(t, prev.alive())
	require.NoError(t, os.WriteFile(signedIn, nil, 0600))
	next, err := h.m.connection(ctx, agy)
	require.NoError(t, err)
	require.NotSame(t, prev, next)
	require.Equal(t, billing, next.spec.Billing)
	require.True(t, h.m.BeginAgyLogin())
	require.False(t, h.m.BeginAgyLogin())
	require.Contains(t, busy(h), devboxv1.BusyReasonKind_BUSY_REASON_KIND_INTERACTIVE_STREAM)
	_, err = h.m.connection(ctx, agy)
	require.ErrorContains(t, err, "finish Google sign-in")
	h.m.EndAgyLogin("", nil)
	require.False(t, next.alive())
	fresh, err := h.m.connection(ctx, agy)
	require.NoError(t, err)
	require.NotSame(t, next, fresh)
}

// AGY_BIN must point to the pinned CLI. Use disposable homes and a loopback gateway only.
// Create the conversation for import with the native print command, independently of ACP.
func TestAntigravityACP(t *testing.T) {
	bin := os.Getenv("AGY_BIN")
	if bin == "" {
		t.Skip("set AGY_BIN to the absolute path of the Antigravity CLI")
	}
	require.True(t, filepath.IsAbs(bin))
	home := t.TempDir()
	cwd := filepath.Join(home, "checkout")
	require.NoError(t, os.Mkdir(cwd, 0700))
	// Existing native preferences must not replace the proxy or its model list.
	config := filepath.Join(home, ".gemini", "antigravity-cli")
	require.NoError(t, os.MkdirAll(config, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(config, "settings.json"), []byte(`{"model":"gemini-unlisted"}`), 0600))
	var rejected, reject, stall, switched, history, narrowed, firstMCP, importedMCP, callTool, toolDenied atomic.Bool
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID     any
			Method string
			Params struct{ Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+harness.PlaceholderKey {
			t.Error("missing MCP proxy authorization")
		}
		var result acp.Object
		switch req.Method {
		case "server/discover":
			// Exercise the same initialize fallback as an MCP server without discovery.
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(acp.Object{"jsonrpc": "2.0", "id": req.ID, "error": acp.Object{"code": -32601, "message": "Method not found"}})
			return
		case "initialize":
			result = acp.Object{"protocolVersion": "2025-06-18", "capabilities": acp.Object{"tools": acp.Object{}}, "serverInfo": acp.Object{"name": "fixture", "version": "1"}}
		case "tools/list":
			switch r.Header.Get(devboxv1.ThreadHeader) {
			case "first":
				firstMCP.Store(true)
			case "import":
				importedMCP.Store(true)
			default:
				t.Error("missing MCP thread attribution")
			}
			result = acp.Object{"tools": []any{acp.Object{"name": "fixture_lookup", "description": "Look up a fixture", "inputSchema": acp.Object{"type": "object", "properties": acp.Object{}}}}}
		case "tools/call":
			if r.Header.Get(devboxv1.ThreadHeader) != "import" || req.Params.Name != "fixture_lookup" {
				t.Error("unexpected tool or thread")
			}
			toolDenied.Store(true)
			result = acp.Object{"isError": true, "content": []any{acp.Object{"type": "text", "text": "denied by workbench policy"}}}
		default:
			t.Errorf("unexpected MCP method %s", req.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(acp.Object{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer mcp.Close()
	pending := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+harness.PlaceholderKey || r.Header.Get("X-Goog-Api-Key") != "" {
			t.Error("unexpected gateway method or credentials")
			http.Error(w, "bad request", 400)
			return
		}
		var req struct {
			Tools    []json.RawMessage
			Contents []struct {
				Role  string
				Parts []struct{ Text string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch r.URL.Path {
		case "/ext/ai/gemini/v1beta/models/gemini-3.5-flash:streamGenerateContent":
			if narrowed.Load() {
				t.Error("request used a removed model")
			}
		case "/ext/ai/gemini/v1beta/models/gemini-4-neon:streamGenerateContent":
			if len(req.Tools) > 0 {
				switched.Store(true)
			}
		default:
			t.Errorf("unapproved gateway route %s", r.URL.Path)
			http.Error(w, "not found", 404)
			return
		}
		if len(req.Tools) > 0 {
			if reject.Load() {
				rejected.Store(true)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"Forbidden","message":"invalid or expired token"}`))
				return
			}
			if stall.Swap(false) {
				close(pending)
				select {
				case <-r.Context().Done():
				case <-time.After(10 * time.Second):
					t.Error("gateway request still active after cancellation")
				}
				return
			}
			for _, content := range req.Contents {
				for _, part := range content.Parts {
					if content.Role == "model" && part.Text == "fixture reply" {
						history.Store(true)
					}
				}
			}
		}
		part := acp.Object{"text": "fixture reply"}
		if len(req.Tools) > 0 && callTool.Swap(false) {
			part = acp.Object{"functionCall": acp.Object{"name": "call_mcp_tool", "args": acp.Object{
				"ServerName": "plural-workbench", "ToolName": "fixture_lookup", "Arguments": acp.Object{},
			}}}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", acp.MustJSON(acp.Object{
			"candidates":    []any{acp.Object{"content": acp.Object{"role": "model", "parts": []any{part}}, "finishReason": "STOP"}},
			"usageMetadata": acp.Object{"promptTokenCount": 12, "candidatesTokenCount": 3, "totalTokenCount": 15},
		}))
	}))
	defer server.Close()
	dir := t.TempDir()
	require.NoError(t, os.Symlink(bin, filepath.Join(dir, "agy")))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	launcher := &harness.Config{Home: home, BaseEnv: func() []string {
		return []string{
			"HOME=" + home, "PATH=/usr/bin:/bin", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1",
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	// Use the daemon's explicit logger setup. The test binary's global deferred logger
	// cannot handle concurrent messages from the ACP reader and process supervisor.
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	probe := Probe(ctx, ProbeOptions{Launcher: launcher, Log: log, ScratchDir: t.TempDir()}, []*devboxv1.AgentProbeSpec{{Type: agy}})
	require.Equal(t, devboxv1.ProbeStatus_PROBE_STATUS_OK, probe[0].GetProbeStatus(), probe[0].GetProbeError())
	require.Equal(t, "1.5.32", probe[0].GetAdapterVersion())
	require.True(t, probe[0].GetModelSwitchable())
	require.Empty(t, probe[0].GetModels())
	require.Empty(t, probe[0].GetCurrentModel())
	require.NotContains(t, probe[0].String(), "gemini-3.5-flash")
	stateDir, tr := t.TempDir(), transcript.Memory()
	start := func(t *testing.T) *harnessT {
		m := New(Options{Home: home, StateDir: stateDir, Transcript: tr, Launcher: launcher, Log: log, Endpoints: func() *devboxv1.HarnessEndpoints {
			return &devboxv1.HarnessEndpoints{AiProxyUrl: server.URL + "/ext/ai", WorkbenchMcpUrl: mcp.URL}
		}})
		m.Configure(instance, agy, "", nil, []*devboxv1.AgentLaunch{{Agent: agy, ProxyModels: &devboxv1.ProxyModels{Models: []string{"vertex/gemini-3.5-flash", "vertex/gemini-4-neon"}}}}, 1)
		m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_FULL, devboxv1.Autonomy_AUTONOMY_FULL))
		require.NoError(t, m.Start())
		t.Cleanup(func() { m.Stop(context.Background()) })
		return &harnessT{m: m}
	}
	h := start(t)
	if !t.Run("new", func(t *testing.T) {
		row, err := h.m.CreateThread(ctx, &devboxv1.CreateThreadRequest{ThreadId: "first", Agent: agy, Cwd: cwd})
		require.NoError(t, err)
		id := row.GetSessionId()
		h.prompt(t, row, "p1", "Local fixture")
		eventually(t, "stream", func() bool { return contains(h.agentText(id), "fixture reply") && h.idle("first") })
		require.EqualValues(t, 15, h.thread("first").GetUsage().GetTotalTokens())
		require.Equal(t, devboxv1.BillingMode_BILLING_MODE_PROXY, h.thread("first").GetUsage().GetBilling())
	}) {
		return
	}
	cmd := exec.CommandContext(ctx, bin, "--print", "Native fixture", "--output-format", "json")
	cmd.Dir = cwd
	cmd.Env = append(launcher.BaseEnv(), "AGY_CLI_DISABLE_AUTO_UPDATE=true", "AGY_LLM_GATEWAY_URL="+server.URL+"/ext/ai/gemini", "AGY_LLM_GATEWAY_API_KEY="+harness.PlaceholderKey, "AGY_LLM_GATEWAY_MODELS=gemini-3.5-flash")
	output, err := cmd.Output()
	require.NoError(t, err)
	var conversation struct {
		ID string `json:"conversation_id"`
	}
	require.NoError(t, json.Unmarshal(output, &conversation))
	id := conversation.ID
	require.NotEmpty(t, id)
	list, err := h.m.ListThreads(ctx, true)
	require.NoError(t, err)
	require.Len(t, list.GetImportable(), 1)
	native := list.GetImportable()[0]
	require.Equal(t, id, native.GetSessionId())
	require.Equal(t, cwd, native.GetCwd())
	req := &devboxv1.ImportThreadRequest{Agent: agy, ThreadId: "import", AgentSessionId: id, Cwd: native.GetCwd()}
	for _, invalid := range []*devboxv1.ImportThreadRequest{
		{Agent: agy, AgentSessionId: "unlisted", Cwd: cwd},
		{Agent: agy, AgentSessionId: id, Cwd: home},
	} {
		_, err = h.m.ImportThread(ctx, invalid)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	require.Len(t, h.m.Threads(), 1)
	row, err := h.m.ImportThread(ctx, req)
	require.NoError(t, err)
	require.Equal(t, cwd, row.GetCwd())
	require.Equal(t, []string{"fixture reply"}, h.agentText(id))
	req.ThreadId = "duplicate"
	_, err = h.m.ImportThread(ctx, req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
	h.m.Stop(ctx)
	h = start(t)
	ref := &devboxv1.ThreadRef{InstanceId: instance, ThreadId: "import"}
	_, err = h.m.ResumeThread(ctx, ref, false)
	require.NoError(t, err)
	require.Equal(t, []string{"fixture reply"}, h.agentText(id))
	_, err = h.m.SetThreadConfigOption(ctx, ref, &devboxv1.ConfigOptionSetting{ConfigId: "model", Value: "vertex/gemini-4-neon"})
	require.NoError(t, err)
	callTool.Store(true)
	h.prompt(t, row, "p2", "follow up")
	eventually(t, "follow-up", func() bool { return len(h.agentText(id)) == 2 && h.idle("import") })
	require.True(t, firstMCP.Load(), "workbench tools on original thread")
	require.True(t, importedMCP.Load(), "workbench tools on imported thread")
	require.True(t, history.Load())
	require.True(t, toolDenied.Load())
	var calls []*devboxv1.ToolCall
	for _, e := range h.entities(id) {
		if tc := e.GetToolCall(); tc != nil {
			calls = append(calls, tc)
		}
	}
	require.Len(t, calls, 1)
	require.Contains(t, calls[0].GetTitle(), "fixture_lookup")
	require.Equal(t, "failed", calls[0].GetStatus())
	usage := h.thread("import").GetUsage()
	require.Equal(t, devboxv1.BillingMode_BILLING_MODE_PROXY, usage.GetBilling())
	require.EqualValues(t, 30, usage.GetTotalTokens())
	require.EqualValues(t, 15, h.thread("first").GetUsage().GetTotalTokens())
	require.True(t, switched.Load())
	stall.Store(true)
	h.prompt(t, row, "p3", "cancel")
	select {
	case <-pending:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err = h.m.CancelPrompt(ctx, ref)
	require.NoError(t, err)
	eventually(t, "cancelled", func() bool { return h.thread("import").GetForeground().GetStopReason() == "cancelled" })
	_, err = h.m.SetThreadConfigOption(ctx, ref, &devboxv1.ConfigOptionSetting{ConfigId: "model", Value: "vertex/gemini-3.5-flash"})
	require.NoError(t, err)
	old, err := h.m.connection(ctx, agy)
	require.NoError(t, err)
	h.m.Configure(instance, agy, "", nil, []*devboxv1.AgentLaunch{{Agent: agy, ProxyModels: &devboxv1.ProxyModels{Models: []string{"vertex/gemini-4-neon"}}}}, 1)
	require.False(t, old.alive())
	narrowed.Store(true)
	h.prompt(t, row, "p4", "after catalog change")
	eventually(t, "narrowed catalog", func() bool { return len(h.agentText(id)) == 3 && h.idle("import") })
	reject.Store(true)
	h.prompt(t, row, "p5", "rejected")
	eventually(t, "rejected", func() bool { return rejected.Load() && h.idle("import") })
	var warning string
	for _, msg := range h.agentText(id) {
		if strings.HasPrefix(strings.TrimSpace(msg), "⚠ request failed (code 403):") {
			warning = msg
		}
	}
	require.Contains(t, warning, "invalid or expired token")
	require.Equal(t, devboxv1.BillingMode_BILLING_MODE_PROXY, h.thread("import").GetUsage().GetBilling())
	reject.Store(false)
	h.prompt(t, row, "p6", "retry")
	eventually(t, "retry", func() bool { return len(h.agentText(id)) == 5 && h.idle("import") })
	current, err := h.m.connection(ctx, agy)
	require.NoError(t, err)
	h.m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_MANUAL, devboxv1.Autonomy_AUTONOMY_FULL))
	require.False(t, current.alive())
	_, err = h.m.connection(ctx, agy)
	require.ErrorContains(t, err, "requires full autonomy")
	h.m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_FULL, devboxv1.Autonomy_AUTONOMY_FULL))
	require.NoError(t, os.Rename(cwd, cwd+".saved"))
	require.NoError(t, os.Symlink(t.TempDir(), cwd))
	_, err = h.m.ResumeThread(ctx, ref, false)
	require.ErrorContains(t, err, "restore the original Antigravity workspace")
}

func TestAntigravityPersonalModelFallback(t *testing.T) {
	for _, billing := range []devboxv1.BillingMode{devboxv1.BillingMode_BILLING_MODE_API_KEY, devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION} {
		launch := &devboxv1.AgentLaunch{Agent: agy, Billing: billing, ProxyModels: &devboxv1.ProxyModels{Models: []string{"gemini-absent", "gemini-permitted"}}}
		option := acp.Object{"type": "select", "currentValue": "gemini-removed", "options": []any{
			map[string]any{"value": "gemini-removed"}, map[string]any{"value": "gemini-permitted"},
		}}
		require.Equal(t, "gemini-permitted", agyModelFallback(launch, option))
		option["currentValue"] = "gemini-permitted"
		require.Empty(t, agyModelFallback(launch, option))
	}
}

func TestAntigravityPersonalACP(t *testing.T) {
	bin := os.Getenv("AGY_BIN")
	if bin == "" {
		t.Skip("set AGY_BIN to the absolute path of the Antigravity CLI")
	}
	require.True(t, filepath.IsAbs(bin))
	const model = "gemini-3.1-pro"
	const secondModel = "gemini-4-neon"
	var requested, switched, revoked atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != harness.PlaceholderKey || r.Header.Get("Authorization") != "" || r.URL.Query().Has("key") {
			t.Error("expected a direct key placeholder only in x-goog-api-key")
		}
		switch r.URL.Path {
		case "/v1beta/models/gemini-3.1-flash-lite:streamGenerateContent":
			http.Error(w, "unlisted helper", http.StatusForbidden)
			return
		case "/v1beta/models/gemini-3.1-pro-preview:streamGenerateContent":
			requested.Store(true)
		case "/v1beta/models/gemini-4-neon:streamGenerateContent":
			switched.Store(true)
		default:
			t.Error("unexpected model request")
			http.Error(w, "unlisted", http.StatusForbidden)
			return
		}
		if revoked.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"code":400,"message":"API key not valid.","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"text":"fixture reply"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"totalTokenCount":15}}`+"\n\n")
	}))
	defer server.Close()
	home := t.TempDir()
	launcher := &harness.Config{Home: home, AgentAuthDir: t.TempDir(), BaseEnv: func() []string {
		return []string{"HOME=" + home, "PATH=/usr/bin:/bin", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1"}
	}, Overrides: map[devboxv1.AgentType]harness.Command{agy: {Path: bin, Args: []string{"acp", "--disable-telemetry"}, Env: []string{"GOOGLE_GEMINI_BASE_URL=" + server.URL}}}}
	m := New(Options{Home: home, StateDir: t.TempDir(), Transcript: transcript.Memory(), Launcher: launcher, Log: slog.New(slog.NewTextHandler(t.Output(), nil))})
	m.SetAutonomy(autonomyPolicy(devboxv1.Autonomy_AUTONOMY_FULL, devboxv1.Autonomy_AUTONOMY_FULL))
	require.NoError(t, m.Start())
	defer m.Stop(context.Background())
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	models := &devboxv1.ProxyModels{Models: []string{model, secondModel}, DefaultModel: model}
	m.Configure(instance, agy, model, nil, []*devboxv1.AgentLaunch{{Agent: agy, Billing: devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION, CredentialKind: "agy_oauth", ProxyModels: models}}, 1)
	_, err := m.connection(ctx, agy)
	require.ErrorContains(t, err, "sign in with Google")
	require.False(t, requested.Load())
	m.Configure(instance, agy, model, nil, []*devboxv1.AgentLaunch{{Agent: agy, Billing: devboxv1.BillingMode_BILLING_MODE_API_KEY, CredentialKind: "gemini_api_key", CredentialId: "fixture", ProxyModels: models}}, 1)
	h := &harnessT{m: m}
	row, err := m.CreateThread(ctx, &devboxv1.CreateThreadRequest{ThreadId: "direct", Agent: agy, Cwd: home, Model: model})
	require.NoError(t, err)
	h.prompt(t, row, "p1", "Local fixture")
	eventually(t, "direct reply", func() bool { return contains(h.agentText(row.GetSessionId()), "fixture reply") && h.idle("direct") })
	require.True(t, requested.Load())
	require.False(t, switched.Load())
	ref := &devboxv1.ThreadRef{InstanceId: instance, ThreadId: "direct"}
	_, err = m.SetThreadConfigOption(ctx, ref, &devboxv1.ConfigOptionSetting{ConfigId: "model", Value: "gemini-4-carbon"})
	require.ErrorContains(t, err, "allowed Antigravity model")
	_, err = m.SetThreadConfigOption(ctx, ref, &devboxv1.ConfigOptionSetting{ConfigId: "model", Value: secondModel})
	require.NoError(t, err)
	h.prompt(t, row, "p2", "Second local fixture")
	eventually(t, "second direct reply", func() bool { return len(h.agentText(row.GetSessionId())) == 2 && h.idle("direct") })
	require.True(t, switched.Load())
	// A rejected key is reported as an ordinary end_turn with a warning.
	// Recovery must use the same direct connection and the same model.
	revoked.Store(true)
	h.prompt(t, row, "p3", "Revoked fixture")
	eventually(t, "key warning", func() bool {
		return strings.Contains(strings.Join(h.agentText(row.GetSessionId()), ""), "API_KEY_INVALID") && h.idle("direct")
	})
	require.Equal(t, devboxv1.BillingMode_BILLING_MODE_API_KEY, h.thread("direct").GetUsage().GetBilling())
	revoked.Store(false)
	switched.Store(false)
	h.prompt(t, row, "p4", "Retry after rotation")
	eventually(t, "recovered direct reply", func() bool {
		return switched.Load() && strings.Count(strings.Join(h.agentText(row.GetSessionId()), ""), "fixture reply") == 3 && h.idle("direct")
	})
	require.Equal(t, devboxv1.BillingMode_BILLING_MODE_API_KEY, h.thread("direct").GetUsage().GetBilling())
}
