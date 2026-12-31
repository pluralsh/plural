package daemon

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/harness"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/proc"
)

const loginError = "error"

type loginReply struct {
	State string   `json:"state"`
	URL   string   `json:"url,omitempty"`
	Plans []string `json:"plans,omitempty"`
	Plan  string   `json:"plan,omitempty"`
}

// Each socket handles a status check or one login. Never forward a terminal,
// CLI output, account details or a process error to the browser or the logs.
func (d *Daemon) serveAgyLogin(w http.ResponseWriter, r *http.Request) {
	launch := d.agents.Launch(devboxv1.AgentType_AGENT_TYPE_AGY)
	if launch.GetBilling() != devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION {
		http.Error(w, "personal Google account required", http.StatusForbidden)
		return
	}
	spec, err := d.harness.Spec(launch, d.endpoints(), "")
	if err != nil || os.MkdirAll(filepath.Join(d.cfg.AgentAuthDir, "agy"), 0700) != nil {
		http.Error(w, "Google sign-in unavailable", http.StatusServiceUnavailable)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(4096)
	// Allow five minutes for the code, two for plan selection and time for CLI calls.
	ctx, cancel := context.WithTimeout(d.ctx, 9*time.Minute)
	defer cancel()
	reply := d.agyLogin(ctx, conn, spec)
	_ = wsjson.Write(ctx, conn, reply)
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

func (d *Daemon) agyLogin(ctx context.Context, conn *websocket.Conn, spec *harness.Spec) loginReply {
	var req struct {
		Action string `json:"action"`
	}
	first, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if wsjson.Read(first, conn, &req) != nil {
		return loginReply{State: loginError}
	}
	if prior := d.agents.AgyLoginDone(); prior != nil {
		select {
		case <-prior:
		case <-time.After(2 * time.Second):
			return loginReply{State: "busy"}
		case <-ctx.Done():
			return loginReply{State: loginError}
		}
	}
	switch req.Action {
	case "status":
		ok, err := spec.AgySignedIn(ctx)
		if err != nil {
			return loginReply{State: "status_failed"}
		}
		if !ok {
			d.agents.AgyLoginPlan(nil)
			return loginReply{State: "signed_out"}
		}
		return loginReply{State: "signed_in", Plan: d.agents.AgyLoginPlan(d.agyLoginFile())}
	case "start":
		if !d.agents.BeginAgyLogin() {
			return loginReply{State: "busy"}
		}
		var reply loginReply
		defer func() { d.agents.EndAgyLogin(reply.Plan, d.agyLoginFile()) }()
		reply = runAgyLogin(ctx, conn, spec)
		return reply
	default:
		return loginReply{State: loginError}
	}
}

// agy uses this file in its private home. Other storage layouts
// fall back to the owner-only badge on the next status check.
func (d *Daemon) agyLoginFile() os.FileInfo {
	info, err := os.Lstat(filepath.Join(d.cfg.AgentAuthDir, "agy", ".gemini", "antigravity-cli", "antigravity-oauth-token-unified"))
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

// Keep the PKCE verifier in the CLI that generated the URL. Only that process
// receives the code, once, on stdin. The code is never an argument or env var.
func runAgyLogin(parent context.Context, conn *websocket.Conn, spec *harness.Spec) loginReply {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := proc.CommandContext(ctx, spec.Path, "login", "--no-browser")
	cmd.Env, cmd.Dir = spec.Env, spec.Dir
	cmd.WaitDelay = time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		return loginReply{State: loginError}
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return loginReply{State: loginError}
	}
	cmd.Stderr = cmd.Stdout
	if proc.Start(cmd, nil) != nil {
		return loginReply{State: loginError}
	}
	// Drain all output before Wait. A disconnect or a timeout must also reap
	// the child when it is blocked waiting for the user.
	var processErr error
	var result agyLoginResult
	done := make(chan struct{})
	urls := make(chan string, 1)
	plans := make(chan []string, 1)
	go func() {
		urls <- agyConsentURL(output)
		result = readAgyLoginResult(output, plans)
		_, _ = io.Copy(io.Discard, output)
		processErr = proc.Wait(cmd)
		close(done)
		cancel()
	}()
	defer func() {
		cancel()
		_ = output.Close()
		<-done
	}()
	select {
	case link := <-urls:
		if link == "" || wsjson.Write(ctx, conn, loginReply{State: "authorize", URL: link}) != nil {
			return loginReply{State: loginError}
		}
	case <-time.After(15 * time.Second):
		return loginReply{State: loginError}
	case <-ctx.Done():
		return loginReply{State: loginError}
	}
	var reply struct {
		Code string `json:"code"`
	}
	entry, stop := context.WithTimeout(ctx, 5*time.Minute)
	defer stop()
	if wsjson.Read(entry, conn, &reply) != nil || !validAgyCode(reply.Code) {
		return loginReply{State: loginError}
	}
	if _, err := io.WriteString(input, reply.Code+"\n"); err != nil {
		return loginReply{State: loginError}
	}
	// The socket reader lives through the final status check. Its read uses
	// the handler context because cancelling a pending read closes the socket
	// before the handler can send the final reply.
	connected, disconnect := context.WithCancel(parent)
	defer disconnect()
	choice := make(chan int, 1)
	go func() {
		defer disconnect()
		var reply struct {
			Plan int `json:"plan"`
		}
		if wsjson.Read(parent, conn, &reply) == nil {
			choice <- reply.Plan
			<-conn.CloseRead(parent).Done()
		}
	}()
	if failure := completeAgyLogin(connected, conn, input, plans, choice, done); failure != "" {
		return loginReply{State: failure}
	}
	if processErr != nil {
		if result.failure != "" {
			return loginReply{State: result.failure}
		}
		return loginReply{State: "login_failed"}
	}
	ok, err := spec.AgySignedIn(connected)
	if err != nil || !ok {
		return loginReply{State: "status_failed"}
	}
	return loginReply{State: "signed_in", Plan: result.plan}
}

// Some accounts go straight to signed in. Others must select a billing plan,
// even when only one is offered. Never pick one on the owner's behalf.
func completeAgyLogin(ctx context.Context, conn *websocket.Conn, input io.WriteCloser, plans <-chan []string, choice <-chan int, done <-chan struct{}) string {
	select {
	case <-done:
		return ""
	case <-ctx.Done():
		return loginError
	case <-choice:
		return loginError
	case <-time.After(30 * time.Second):
		return "verification_timeout"
	case options := <-plans:
		if len(options) == 0 || slices.Contains(options, "") {
			return "unsupported_plan"
		}
		if wsjson.Write(ctx, conn, loginReply{State: "select_plan", Plans: options}) != nil {
			return loginError
		}
		select {
		case n := <-choice:
			if n < 1 || n > len(options) {
				return loginError
			}
			if _, err := fmt.Fprintln(input, n); err != nil {
				return loginError
			}
		case <-ctx.Done():
			return loginError
		case <-time.After(2 * time.Minute):
			return "plan_timeout"
		case <-done:
			return loginError
		}
	}
	_ = input.Close()
	select {
	case <-done:
		return ""
	case <-ctx.Done():
		return loginError
	case <-time.After(30 * time.Second):
		return "verification_timeout"
	}
}

// Keep only known labels from the final confirmation, never the account,
// the code, or a proposed plan that the user may have declined.
type agyLoginResult struct {
	plan    string
	failure string
}

// The plan prompt has no trailing newline. Keep reading after the user
// chooses a plan to distinguish confirmation from a failed CLI exit.
func readAgyLoginResult(r io.Reader, menu chan<- []string) agyLoginResult {
	reader := bufio.NewReader(io.LimitReader(r, 32<<10))
	var result agyLoginResult
	var plans []string
	var line strings.Builder
	inMenu := false
	for {
		c, err := reader.ReadByte()
		if err == nil && c != '\n' {
			line.WriteByte(c)
			if c == ':' && inMenu && len(plans) > 0 && strings.TrimSpace(line.String()) == "Enter plan number (1-"+strconv.Itoa(len(plans))+", or q to cancel):" {
				menu <- plans
				inMenu = false
				line.Reset()
			}
			continue
		}
		text := strings.TrimSpace(line.String())
		line.Reset()
		result.observe(text)
		if err != nil {
			return result
		}
		if !inMenu {
			inMenu = len(plans) == 0 && (strings.HasSuffix(text, "Select a plan:") ||
				(strings.Contains(text, "Select a plan for ") && strings.HasSuffix(text, ":")))
			continue
		}
		if text == "" {
			continue
		}
		label, ok := strings.CutPrefix(text, strconv.Itoa(len(plans)+1)+". ")
		if !ok || len(plans) >= 10 {
			menu <- nil
			return result
		}
		label = agyPlanName(label)
		if slices.Contains(plans, label) {
			label = ""
		}
		plans = append(plans, label)
	}
}

func (r *agyLoginResult) observe(line string) {
	// A code prompt can precede the error on the same line. Only expose
	// known outcomes. An arbitrary failure does not identify a Workspace user.
	switch {
	case strings.HasSuffix(line, "Error: no plan found for this account; launch 'agy' for other billing options"),
		strings.HasSuffix(line, "Error: no plan found for this account; launch 'antigravity' for other billing options"):
		r.failure = "no_plan"
	case strings.HasSuffix(line, "Error: This account is not eligible for Antigravity."),
		strings.HasSuffix(line, "Error: Your account is not eligible for this service."),
		strings.HasSuffix(line, "Error: Your account is not eligible for Gemini Code Assist at this time."):
		r.failure = "account_ineligible"
	}
	// The CLI omits the account when Google returns no email.
	confirmation, ok := strings.CutSuffix(line, ").")
	if !ok {
		return
	}
	if _, label, ok := strings.Cut(confirmation, "Signed in ("); ok {
		r.plan = agyPlanName(label)
	} else if _, tail, ok := strings.Cut(confirmation, "Signed in as "); ok {
		if _, label, ok := strings.Cut(tail, " ("); ok {
			r.plan = agyPlanName(label)
		}
	}
}

// Keep account names, project IDs and unrecognized CLI output off the wire.
func agyPlanName(label string) string {
	// Business licenses may append a private project and location. Two
	// licenses with the same public name remain ambiguous in the menu.
	if name, _, ok := strings.Cut(label, " (Project: "); ok && strings.HasSuffix(label, ")") {
		label = name
	}
	switch label {
	case "g1-plus-tier", "Google AI Plus":
		return "Google AI Plus"
	case "g1-pro-tier", "Google AI Pro":
		return "Google AI Pro"
	case "g1-ultra-tier", "Google AI Ultra":
		return "Google AI Ultra"
	case "g1-ultra-lite-tier":
		return "Google AI Ultra Lite"
	case "Workspace Pay-As-You-Go", "Workspace pay-as-you-go", "Google Workspace Pay-As-You-Go":
		return "Google Workspace pay-as-you-go"
	case "ws-paygo-starter-tier":
		return "Google Workspace pay-as-you-go Starter"
	case "ws-paygo-standard-tier":
		return "Google Workspace pay-as-you-go Standard"
	case "ws-gemini-teams-standard-tier", "Team Standard":
		return "Team Standard"
	case "ws-gemini-teams-premium-tier", "Team Premium":
		return "Team Premium"
	case "ws-ai-ultra-business-tier", "Google AI Ultra for Business":
		return "Google AI Ultra for Business"
	case "ge-workspace-business-standard-tier":
		return "Workspace Business Standard"
	case "agy-business-paygo-tier":
		return "Antigravity Business pay-as-you-go"
	case "gcp-ge-standard-tier":
		return "Google Cloud Gemini Enterprise Standard"
	case "gcp-ge-plus-tier":
		return "Google Cloud Gemini Enterprise Plus"
	case "gcp-enterprise-tier":
		return "Google Cloud Enterprise"
	case "gcp-standard-tier":
		return "Google Cloud Standard"
	case "gcp-ge-ultra-tier":
		return "Google Cloud Gemini Enterprise Ultra"
	case "free-tier", "Free":
		return "Free"
	default:
		return ""
	}
}

func validAgyCode(s string) bool {
	if len(s) == 0 || len(s) > 2048 {
		return false
	}
	for _, c := range s {
		if c < '!' || c > '~' {
			return false
		}
	}
	return true
}

// Only expose the pinned CLI's Google authorization endpoint and callback.
// Treat every other line (including error messages) as private.
func agyConsentURL(r io.Reader) string {
	lines := bufio.NewScanner(io.LimitReader(r, 32<<10))
	for lines.Scan() {
		raw := strings.TrimSpace(lines.Text())
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host != "accounts.google.com" || u.User != nil ||
			u.EscapedPath() != "/o/oauth2/auth" || u.Fragment != "" {
			continue
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err == nil && len(q["redirect_uri"]) == 1 && q.Get("redirect_uri") == "https://antigravity.google/oauth-callback" &&
			q.Get("response_type") == "code" && q.Get("code_challenge_method") == "S256" && q.Get("code_challenge") != "" {
			return raw
		}
	}
	return ""
}
