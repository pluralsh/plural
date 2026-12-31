package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/require"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/harness"
)

const consentLink = "https://accounts.google.com/o/oauth2/auth?redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&code_challenge_method=S256&code_challenge=fixture"

func loginBox(t *testing.T, path string) *running {
	t.Helper()
	root := t.TempDir()
	cfg := testConfig(t, root)
	const agy = devboxv1.AgentType_AGENT_TYPE_AGY
	if path == "" {
		path = filepath.Join(root, "agy")
		require.NoError(t, os.WriteFile(path, []byte(`#!/bin/sh
set -eu
[ "$1" = login ]
if [ "$2" = --status ]; then
  echo 'private account metadata'
  test -f "$HOME/authorized"
  exit
fi
[ "$2" = --no-browser ]
echo '  `+consentLink+`' >&2
read -r code
echo "$code" >&2
case "$code" in
  no-plan) echo "Error: no plan found for this account; launch 'antigravity' for other billing options" >&2; exit 1 ;;
  ineligible) echo "Error: This account is not eligible for Antigravity." >&2; exit 1 ;;
  unknown) echo 'Error: private@example.invalid' >&2; exit 1 ;;
  unverified) echo 'Signed in as private@example.invalid (g1-ultra-tier).'; exit 0 ;;
  fixture) ;;
  *) exit 1 ;;
esac
touch "$HOME/authorized"
`), 0700))
	}
	cfg.AgentOverrides[agy] = harness.Command{Path: path}
	box := start(t, cfg)
	box.d.agents.Configure("test", agy, "", nil, []*devboxv1.AgentLaunch{{
		Agent: agy, Billing: devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION, CredentialKind: "agy_oauth",
		ProxyModels: &devboxv1.ProxyModels{Models: []string{"gemini-4-neon"}},
	}}, 1)
	return box
}

func loginSocket(t *testing.T, box *running, action string) (*websocket.Conn, loginReply) {
	t.Helper()
	ctx := ctxT(t)
	conn, _, err := websocket.Dial(ctx, "ws://"+box.addr+"/agy/login", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.CloseNow() })
	require.NoError(t, wsjson.Write(ctx, conn, map[string]string{"action": action}))
	var reply loginReply
	require.NoError(t, wsjson.Read(ctx, conn, &reply))
	return conn, reply
}

func TestAgyLogin(t *testing.T) {
	box := loginBox(t, "")
	_, reply := loginSocket(t, box, "status")
	require.Equal(t, loginReply{State: "signed_out"}, reply)
	c, reply := loginSocket(t, box, "start")
	require.Equal(t, loginReply{State: "authorize", URL: consentLink}, reply)
	_, reply = loginSocket(t, box, "start")
	require.Equal(t, loginReply{State: "busy"}, reply)
	require.NoError(t, c.CloseNow())
	// Retry immediately, even while the daemon may still be reaping the old CLI.
	for _, tc := range []struct{ code, state string }{{"bad\nsecond", "error"}, {"incorrect", "login_failed"}, {"unknown", "login_failed"}, {"ineligible", "account_ineligible"}, {"no-plan", "no_plan"}, {"unverified", "status_failed"}, {"fixture", "signed_in"}} {
		conn, auth := loginSocket(t, box, "start")
		require.Equal(t, "authorize", auth.State)
		require.NoError(t, wsjson.Write(ctxT(t), conn, map[string]string{"code": tc.code}))
		var result loginReply
		require.NoError(t, wsjson.Read(ctxT(t), conn, &result))
		require.Equal(t, loginReply{State: tc.state}, result)
	}
	_, reply = loginSocket(t, box, "status")
	require.Equal(t, loginReply{State: "signed_in"}, reply)
	require.FileExists(t, filepath.Join(box.d.cfg.AgentAuthDir, "agy", "authorized"))
	require.NoFileExists(t, filepath.Join(box.d.cfg.Home, "authorized"))
	box.d.agents.Configure("test", claude, "", nil, nil, 1)
	_, resp, err := websocket.Dial(ctxT(t), "ws://"+box.addr+"/agy/login", nil)
	require.Error(t, err)
	require.Equal(t, 403, resp.StatusCode)
}

func TestAgyConsentURL(t *testing.T) {
	for _, bad := range []string{"http://accounts.google.com", "https://accounts.google.com.invalid", "https://user@accounts.google.com", "https://accounts.google.com:443"} {
		require.Empty(t, agyConsentURL(strings.NewReader(strings.Replace(consentLink, "https://accounts.google.com", bad, 1))))
	}
	require.Empty(t, agyConsentURL(strings.NewReader(consentLink+"&redirect_uri=other")))
	require.Empty(t, agyConsentURL(strings.NewReader(strings.ReplaceAll(consentLink, "antigravity.google", "invalid.example"))))
}

func TestAgyLoginCLI(t *testing.T) {
	bin := os.Getenv("AGY_BIN")
	if bin == "" {
		t.Skip("set AGY_BIN for the headless CLI handshake")
	}
	require.True(t, filepath.IsAbs(bin))
	box := loginBox(t, bin)
	_, status := loginSocket(t, box, "status")
	require.Equal(t, "signed_out", status.State)
	c, reply := loginSocket(t, box, "start")
	require.Equal(t, "authorize", reply.State)
	require.True(t, strings.HasPrefix(reply.URL, "https://accounts.google.com/o/oauth2/auth?"))
	require.NoError(t, c.CloseNow())
}

func TestAgyLoginSelectPlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy")
	require.NoError(t, os.WriteFile(path, []byte(`#!/bin/sh
set -eu
if [ "$2" = --status ]; then test -f "$HOME/authorized"; exit; fi
echo '`+consentLink+`'
read -r code
[ "$code" = fixture ]
echo 'Select a plan for private@example.invalid:'
echo '  1. g1-pro-tier'
printf 'Enter plan number (1-1, or q to cancel): '
read -r plan
[ "$plan" = 1 ]
echo 'Signed in as private@example.invalid (g1-pro-tier).'
touch "$HOME/authorized"
mkdir -p "$HOME/.gemini/antigravity-cli"
touch "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified"
`), 0700))
	box := loginBox(t, path)
	for _, n := range []int{0, 2, 1} {
		conn, _ := loginSocket(t, box, "start")
		require.NoError(t, wsjson.Write(ctxT(t), conn, map[string]string{"code": "fixture"}))
		var response map[string]any
		require.NoError(t, wsjson.Read(ctxT(t), conn, &response))
		require.Equal(t, map[string]any{"state": "select_plan", "plans": []any{"Google AI Pro"}}, response)
		require.NoError(t, wsjson.Write(ctxT(t), conn, map[string]int{"plan": n}))
		var result loginReply
		require.NoError(t, wsjson.Read(ctxT(t), conn, &result))
		if n == 1 {
			require.Equal(t, loginReply{State: "signed_in", Plan: "Google AI Pro"}, result)
			_, status := loginSocket(t, box, "status")
			require.Equal(t, result, status)
			// A separate CLI login between status checks invalidates the hint.
			file := filepath.Join(box.d.cfg.AgentAuthDir, "agy", ".gemini", "antigravity-cli", "antigravity-oauth-token-unified")
			require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
			_, status = loginSocket(t, box, "status")
			require.Equal(t, loginReply{State: "signed_in"}, status)
			flag := filepath.Join(box.d.cfg.AgentAuthDir, "agy", "authorized")
			require.NoError(t, os.Remove(flag))
			_, status = loginSocket(t, box, "status")
			require.Equal(t, loginReply{State: "signed_out"}, status)
			require.NoError(t, os.WriteFile(flag, nil, 0600))
			_, status = loginSocket(t, box, "status")
			require.Equal(t, loginReply{State: "signed_in"}, status)
		} else {
			require.Equal(t, loginError, result.State)
		}
	}
}

func TestAgyPlanPrompt(t *testing.T) {
	agyPlanPrompt := func(r *strings.Reader) []string {
		menu := make(chan []string, 1)
		readAgyLoginResult(r, menu)
		close(menu)
		return <-menu
	}
	const prompt = "Paste the code: Select a plan for private@example.invalid:\r\n  1. Free\n  2. g1-pro-tier\n  Enter plan number (1-2, or q to cancel): "
	require.Equal(t, []string{"Free", "Google AI Pro"}, agyPlanPrompt(strings.NewReader(prompt)))
	require.Equal(t, []string{"Free", "Google AI Plus"}, agyPlanPrompt(strings.NewReader(strings.Replace(prompt, "g1-pro-tier", "g1-plus-tier", 1))))
	anonymous := strings.Replace(prompt, " for private@example.invalid", "", 1)
	require.Equal(t, []string{"Free", "Google AI Pro"}, agyPlanPrompt(strings.NewReader(anonymous)))
	licenses := strings.NewReplacer("1. Free", "1. Team Standard (Project: private-a, Location: global)",
		"2. g1-pro-tier", "2. Team Premium (Project: private-b, Location: global)").Replace(prompt)
	require.Equal(t, []string{"Team Standard", "Team Premium"}, agyPlanPrompt(strings.NewReader(licenses)))
	duplicate := strings.Replace(licenses, "Team Premium", "Team Standard", 1)
	require.Equal(t, []string{"Team Standard", ""}, agyPlanPrompt(strings.NewReader(duplicate)))
	for _, label := range []string{"private@example.invalid", "Free"} {
		require.Equal(t, []string{"Free", ""}, agyPlanPrompt(strings.NewReader(strings.Replace(prompt, "g1-pro-tier", label, 1))))
	}
	for _, invalid := range []string{"1-3", "1-1"} {
		require.Empty(t, agyPlanPrompt(strings.NewReader(strings.Replace(prompt, "1-2", invalid, 1))))
	}
}

func TestAgyLoginNoPlan(t *testing.T) {
	// The CLI includes argv[0] in its error. Golden boot installs it as agy.
	for _, name := range []string{"agy", "antigravity"} {
		line := "Paste code: Error: no plan found for this account; launch '" + name + "' for other billing options"
		result := readAgyLoginResult(strings.NewReader(line), make(chan []string, 1))
		require.Equal(t, agyLoginResult{failure: "no_plan"}, result)
	}
}

func TestAgyLoginEligibility(t *testing.T) {
	for _, line := range []string{
		"Paste code: Error: Your account is not eligible for this service.",
		"Error: This account is not eligible for Antigravity.",
		"Error: Your account is not eligible for Gemini Code Assist at this time.",
	} {
		result := readAgyLoginResult(strings.NewReader(line), make(chan []string, 1))
		require.Equal(t, agyLoginResult{failure: "account_ineligible"}, result)
	}
}

func TestAgyLoginConfirmation(t *testing.T) {
	for _, tc := range []struct{ output, plan string }{
		{"Signed in as private@example.invalid (g1-ultra-tier).", "Google AI Ultra"},
		{"Signed in as private@example.invalid (g1-plus-tier).", "Google AI Plus"},
		{"Signed in as private@example.invalid (Google AI Plus).", "Google AI Plus"},
		{"Signed in as private@example.invalid (ws-paygo-starter-tier).", "Google Workspace pay-as-you-go Starter"},
		{"Signed in as private@example.invalid (ws-paygo-standard-tier).", "Google Workspace pay-as-you-go Standard"},
		{"Signed in as private@example.invalid (ws-gemini-teams-standard-tier).", "Team Standard"},
		{"Signed in as private@example.invalid (ws-gemini-teams-premium-tier).", "Team Premium"},
		{"Signed in as private@example.invalid (ws-ai-ultra-business-tier).", "Google AI Ultra for Business"},
		{"Signed in (ws-paygo-standard-tier).", "Google Workspace pay-as-you-go Standard"},
		{"Signed in (private@example.invalid).", ""},
		{"Signed in as private@example.invalid (Team Standard (Project: private-a, Location: global)).", "Team Standard"},
		{"Signed in as private@example.invalid (Workspace Pay-As-You-Go).", "Google Workspace pay-as-you-go"},
		{"Signed in as private@example.invalid (Unknown (Project: private-a, Location: global)).", ""},
		{"Signed in as private@example.invalid (Google OAuth).", ""},
		{"Signed in as private@example.invalid (unknown-tier).", ""},
		{"Select a plan for private@example.invalid:\n  1. g1-pro-tier\nEnter plan number (1-1, or q to cancel): ", ""},
		{"Error: private@example.invalid", ""},
	} {
		result := readAgyLoginResult(strings.NewReader(tc.output), make(chan []string, 1))
		require.Equal(t, agyLoginResult{plan: tc.plan}, result)
	}
}
