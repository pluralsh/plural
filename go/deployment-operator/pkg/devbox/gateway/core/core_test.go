package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pluralsh/console/go/deployment-operator/api/v1alpha1"
	devboxv1 "github.com/pluralsh/console/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/actors"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/egress"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/homes"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/probe"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

func entity(session, id string, pos, rev uint64, text string) *devboxv1.AcpEntity {
	return &devboxv1.AcpEntity{
		Key:      &devboxv1.EntityKey{SessionId: session, Type: devboxv1.EntityType_ENTITY_TYPE_AGENT_MESSAGE, Id: id},
		Position: pos,
		Revision: rev,
		Settled:  true,
		AcpJson:  []byte(`{"content":{"type":"text","text":"` + text + `"}}`),
	}
}

func reasonOf(err error) devboxv1.ErrorReason {
	for _, d := range status.Convert(err).Details() {
		if ed, ok := d.(*devboxv1.ErrorDetail); ok {
			return ed.GetReason()
		}
	}
	return devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED
}

func TestCreateInstanceProvisionsAndInitializes(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")

	ref := inst.ref()
	if ref.Atespace != testAtespace || ref.Name != "dbx-inst-1" {
		t.Fatalf("actor = %s", ref)
	}
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatalf("actor state = %s", got)
	}
	policy := h.ate.Policy(testAtespace, "dbx-inst-1")
	if policy == nil || len(policy.GetRules()) == 0 {
		t.Fatal("no egress policy applied")
	}
	var hosts []string
	for _, r := range policy.GetRules() {
		if https := r.GetHttps(); https != nil {
			hosts = append(hosts, https.GetHostnames()...)
		}
	}
	for _, want := range []string{"github.com", "pypi.org", "console.example.com"} {
		if !slices.Contains(hosts, want) {
			t.Errorf("egress policy hosts %v lack %s", hosts, want)
		}
	}

	h.daemon.mu.Lock()
	init := h.daemon.initialized[0]
	h.daemon.mu.Unlock()
	if init.GetInstanceId() != "inst-1" || init.GetEndpoints().GetDevboxMcpUrl() != "http://devbox-gateway.ns.svc:8080/mcp" ||
		init.GetEndpoints().GetAiProxyUrl() != "https://console.example.com/ext/ai" {
		t.Fatalf("unexpected Initialize: %v", init)
	}
	if got := h.ingest.statusList(); !slices.Equal(got, []string{"PROVISIONING", "RUNNING"}) {
		t.Fatalf("status reports = %v", got)
	}

	// Idempotent on instance_id.
	resp, err := h.g.CreateInstance(context.Background(), &devboxv1.CreateInstanceRequest{InstanceId: "inst-1", RunnerName: testRunner})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING || resp.GetActorId() != testAtespace+"/dbx-inst-1" {
		t.Fatalf("repeat CreateInstance = %v, %v", resp, err)
	}

	// The egress resolver knows the actor.
	info, err := h.g.ResolveActor(context.Background(), testAtespace+"/dbx-inst-1")
	if err != nil || info.InstanceID != "inst-1" || !slices.Contains(info.SCMHosts, "github.com") || info.ConsoleHost != "console.example.com" {
		t.Fatalf("ResolveActor = %+v, %v", info, err)
	}
	if info.AgentBilling["AGENT_TYPE_CLAUDE"] != "BILLING_MODE_PROXY" {
		t.Fatalf("billing = %v", info.AgentBilling)
	}
}

// A restore routed to a worker that just went away fails Unavailable; provisioning retries instead of failing the
// instance.
func TestProvisionRetriesUnavailableResume(t *testing.T) {
	h := newHarness(t, nil)
	h.ate.FailResume = status.Error(codes.Unavailable, "dial unix /var/lib/ate/workers/w/worker.sock: connect: no such file or directory")
	h.ate.FailResumeTimes = 2
	h.running("inst-1")

	resumes := 0
	for _, c := range h.ate.CallsSnapshot() {
		if strings.HasPrefix(c, "ResumeActor") {
			resumes++
		}
	}
	if resumes != 3 {
		t.Fatalf("want 3 resume attempts, got %d", resumes)
	}
	if got := h.ingest.statusList(); !slices.Equal(got, []string{"PROVISIONING", "RUNNING"}) {
		t.Fatalf("status reports = %v", got)
	}
}

// SCM connection hosts come from console, so egress allows and injects for a self-hosted SCM before any repository
// on it is named; the devbox MCP / SandboxCredentials rule stays a cleartext http rule, which Substrate serves as
// HTTP/1.1 and h2c (gRPC).
func TestEgressPolicyUsesBoxSCMHostsAndH2CGatewayRule(t *testing.T) {
	egress.SetGatewayEndpoint(egress.GatewayEndpoint{Host: "devbox-gateway.ns.svc", Port: egress.DefaultMCPPort})
	t.Cleanup(func() { egress.SetGatewayEndpoint(egress.GatewayEndpoint{}) })
	h := newHarness(t, nil)
	h.ingest.mu.Lock()
	h.ingest.scmHosts = []string{"gitlab.example.com", "https://ghe.example.com/api/v3"}
	h.ingest.mu.Unlock()
	h.running("inst-1")

	var https []string
	var gw *ateapi.HttpRule
	var gwHosts []string
	for _, r := range h.ate.Policy(testAtespace, "dbx-inst-1").GetRules() {
		if r.GetHttps() != nil {
			https = append(https, r.GetHttps().GetHostnames()...)
		}
		if r.GetHttp() != nil {
			if gw == nil {
				gw = r.GetHttp()
			}
			gwHosts = append(gwHosts, r.GetHttp().GetHostnames()...)
		}
	}
	if !slices.Contains(gwHosts, "devbox-gateway.ns.svc.cluster.local") {
		t.Errorf("gateway hosts %v lack the name sandbox DNS resolves", gwHosts)
	}
	for _, want := range []string{"gitlab.example.com", "ghe.example.com", "github.com"} {
		if !slices.Contains(https, want) {
			t.Errorf("egress policy hosts %v lack %s", https, want)
		}
	}
	if gw == nil || !slices.Equal(gw.GetHostnames(), []string{"devbox-gateway.ns.svc"}) || !slices.Equal(gw.GetPorts().GetNumbers(), []int32{8080}) {
		t.Fatalf("gateway rule = %v, want http devbox-gateway.ns.svc:8080", gw)
	}
	if hdr := gw.GetEffects().GetReplaceHeaders(); len(hdr) != 1 || hdr[0].GetActorJwt() == nil {
		t.Fatalf("gateway rule must inject the actor JWT: %v", hdr)
	}

	info, err := h.g.ResolveActor(context.Background(), testAtespace+"/dbx-inst-1")
	if err != nil || !slices.Contains(info.SCMHosts, "gitlab.example.com") {
		t.Fatalf("ResolveActor = %+v, %v", info, err)
	}
	h.ingest.mu.Lock()
	lookups := h.ingest.scmLookups
	h.ingest.mu.Unlock()
	if lookups != 1 {
		t.Fatalf("SCM hosts looked up %d times, want once (cached on the instance)", lookups)
	}

	// A new SCM connection on the box reaches the policy once console invalidates the allowlist.
	h.ingest.mu.Lock()
	h.ingest.scmHosts = append(h.ingest.scmHosts, "bitbucket.example.com")
	h.ingest.mu.Unlock()
	if _, err := h.g.InvalidateAllowlist(context.Background(), &devboxv1.InvalidateAllowlistRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	info, err = h.g.ResolveActor(context.Background(), testAtespace+"/dbx-inst-1")
	if err != nil || !slices.Contains(info.SCMHosts, "bitbucket.example.com") {
		t.Fatalf("after InvalidateAllowlist, ResolveActor = %+v, %v", info, err)
	}
}

func TestForwardingAndResumeIfSuspended(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(devboxv1.RequestTokenMetadataKey, "tok-1"))
	prompt := &devboxv1.PromptRequest{Thread: &devboxv1.ThreadRef{InstanceId: "inst-1", ThreadId: "th-1"}, PromptId: "p1"}
	if _, err := h.g.Prompt(ctx, prompt); err != nil {
		t.Fatal(err)
	}
	h.daemon.mu.Lock()
	tokens, targets := slices.Clone(h.daemon.tokens), slices.Clone(h.daemon.targets)
	h.daemon.mu.Unlock()
	if !slices.Contains(tokens, "tok-1") {
		t.Fatalf("request token not forwarded: %v", tokens)
	}
	if !slices.Contains(targets, testAtespace+"/dbx-inst-1") {
		t.Fatalf("target actor not set: %v", targets)
	}

	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		t.Fatalf("actor state = %s", got)
	}
	if last := h.ingest.lastStatus(); last.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED ||
		last.GetSuspendReason() != devboxv1.SuspendReason_SUSPEND_REASON_USER {
		t.Fatalf("last status = %v", last)
	}

	// Without resume_if_suspended the call fails without touching the sandbox.
	_, err := h.g.Prompt(ctx, prompt)
	if status.Code(err) != codes.FailedPrecondition || reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_SUSPENDED {
		t.Fatalf("Prompt on suspended = %v", err)
	}
	if _, err := h.g.ListFiles(ctx, &devboxv1.ListFilesRequest{InstanceId: "inst-1"}); reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_SUSPENDED {
		t.Fatalf("ListFiles on suspended = %v", err)
	}
	// History lives on the box: reading it doesn't wake it unless asked to. CancelPrompt is a no-op.
	if _, err := h.g.ListThreads(ctx, &devboxv1.ListThreadsRequest{InstanceId: "inst-1"}); reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_SUSPENDED {
		t.Fatalf("ListThreads on suspended = %v", err)
	}
	if _, err := h.g.GetSessions(ctx, &devboxv1.GetSessionsRequest{InstanceId: "inst-1"}); reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_SUSPENDED {
		t.Fatalf("GetSessions on suspended = %v", err)
	}
	if _, err := h.g.GetTimeline(ctx, &devboxv1.GetTimelineRequest{InstanceId: "inst-1", SessionId: "s1"}); reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_SUSPENDED {
		t.Fatalf("GetTimeline on suspended = %v", err)
	}
	if resp, err := h.g.CancelPrompt(ctx, &devboxv1.CancelPromptRequest{Thread: prompt.Thread}); err != nil || resp.GetCancelled() {
		t.Fatalf("CancelPrompt on suspended = %v, %v", resp, err)
	}
	inits, prompts, _, _ := h.daemon.snapshot()
	if inits != 1 || prompts != 1 {
		t.Fatalf("suspended instance was touched: inits=%d prompts=%d", inits, prompts)
	}

	prompt.ResumeIfSuspended = true
	if _, err := h.g.Prompt(ctx, prompt); err != nil {
		t.Fatal(err)
	}
	inits, prompts, _, _ = h.daemon.snapshot()
	if inits != 2 || prompts != 2 {
		t.Fatalf("resume-on-prompt: inits=%d prompts=%d", inits, prompts)
	}
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatalf("actor state after resume = %s", got)
	}

	if _, err := h.g.Prompt(ctx, &devboxv1.PromptRequest{Thread: &devboxv1.ThreadRef{InstanceId: "nope"}}); reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_NOT_FOUND {
		t.Fatalf("unknown instance = %v", err)
	}
}

// policyHosts are the https hosts of an instance's applied egress policy.
func (h *harness) policyHosts(actor string) []string {
	var hosts []string
	for _, r := range h.ate.Policy(testAtespace, actor).GetRules() {
		hosts = append(hosts, r.GetHttps().GetHostnames()...)
	}
	return hosts
}

// allow edits the test runner's allowlist, as an edit to the DevboxRunner would.
func (h *harness) allow(host string) {
	runners := h.g.deps.Runners.(StaticRunners)
	edited := *runners[testRunner]
	edited.HTTPAllowlist = append(slices.Clone(edited.HTTPAllowlist), egress.AllowEntry{Host: host, Port: 443})
	runners[testRunner] = &edited
}

func TestPublicEgressOpensEveryHostWithoutShadowingInjection(t *testing.T) {
	runner := RunnerFromCRD(&v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{AllowPublicEgress: new(true)}})
	policy := egress.BuildPolicy(egress.InstanceInfo{
		InstanceID: "i-1", ConsoleHost: "console.example.com", SCMHosts: []string{"github.com"},
		HTTPAllowlist: runner.HTTPAllowlist,
	})
	var passthrough, http, injected bool
	for _, r := range policy.Rules {
		switch {
		case r.Host == "*" && r.Port == 443:
			passthrough = r.Scheme == egress.SchemeTLSPassthrough
		case r.Host == "*" && r.Port == 80:
			http = r.Scheme == egress.SchemeHTTP
		case r.Host == "console.example.com":
			injected = r.Scheme == egress.SchemeHTTPS && r.SecretURI != ""
		}
	}
	if !passthrough || !http || !injected {
		t.Fatalf("want * tunneled on 443 and plain on 80, and console still injected; got %+v", policy.Rules)
	}

	if off := RunnerFromCRD(&v1alpha1.DevboxRunner{}); slices.ContainsFunc(off.HTTPAllowlist, func(e egress.AllowEntry) bool { return e.Host == "*" }) {
		t.Fatalf("public egress is off by default: %+v", off.HTTPAllowlist)
	}
}

func TestRunningBoxesPickUpAllowlistEdits(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	if slices.Contains(h.policyHosts("dbx-inst-1"), "oidc.plural.sh") {
		t.Fatal("the host is allowed before the edit")
	}

	h.allow("oidc.plural.sh")
	h.eventually("the edited allowlist applied", func() bool {
		h.g.backstops(context.Background()) // skips the box while another operation holds it, as the loop's next pass would retry
		return slices.Contains(h.policyHosts("dbx-inst-1"), "oidc.plural.sh")
	})
}

func TestAllowlistEditsSurviveARunnerRefreshWithoutEgress(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")

	h.allow("oidc.plural.sh")
	h.g.refreshRunner(context.Background(), inst) // as a wake does before Initialize
	h.eventually("the edited allowlist applied", func() bool {
		h.g.backstops(context.Background()) // skips the box while another operation holds it, as the loop's next pass would retry
		return slices.Contains(h.policyHosts("dbx-inst-1"), "oidc.plural.sh")
	})
}

func TestAdoptedBoxesPickUpAllowlistEditsMadeBeforeTheRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	h.allow("oidc.plural.sh")

	g2, err := New(h.g.cfg, h.g.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer g2.Shutdown()
	h.ingest.mu.Lock()
	h.ingest.register = &devboxv1.RegisterGatewayResponse{ClusterId: "cluster-9", HeartbeatIntervalSeconds: 1, Instances: []*devboxv1.InstanceSummary{
		{InstanceId: "inst-1", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING},
	}}
	h.ingest.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go g2.runIngest(ctx)
	h.eventually("adopted", func() bool {
		inst := g2.get("inst-1")
		return inst != nil && inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING
	})
	if slices.Contains(h.policyHosts("dbx-inst-1"), "oidc.plural.sh") {
		t.Fatal("the host is allowed before the new gateway re-applied egress")
	}

	h.eventually("the edited allowlist applied", func() bool {
		g2.backstops(context.Background()) // adoption may still hold the box's operation lock
		return slices.Contains(h.policyHosts("dbx-inst-1"), "oidc.plural.sh")
	})
}

// restartUnadopted starts a second gateway on h's records while Substrate's API doesn't answer, as after a node
// restart, and returns it once adoption of inst-1 has failed at least once; inst-1's record says it was suspended an
// hour ago, although its actor runs. adopted receives the instance's ID once adoption is done.
func restartUnadopted(t *testing.T, h *harness) (g2 *Gateway, adopted chan string) {
	t.Helper()
	h.running("inst-1")
	rec := h.g.get("inst-1").record()
	rec.Status = devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED.String()
	rec.SuspendedAt = time.Now().Add(-time.Hour)
	if err := h.g.deps.Records.Put(context.Background(), &rec); err != nil {
		t.Fatal(err)
	}
	h.ate.SetFailGet(status.Error(codes.Unavailable, "name resolver error: produced zero addresses"), 0)

	cfg := h.g.cfg
	cfg.AdoptRetry, cfg.AdoptRetryMax = 5*time.Millisecond, 20*time.Millisecond
	g2, err := New(cfg, h.g.deps)
	if err != nil {
		t.Fatal(err)
	}
	adopted = make(chan string, 1)
	g2.adopted = func(id string) { adopted <- id }
	t.Cleanup(g2.Shutdown)
	h.ingest.mu.Lock()
	h.ingest.register = &devboxv1.RegisterGatewayResponse{ClusterId: "cluster-9", HeartbeatIntervalSeconds: 1, Instances: []*devboxv1.InstanceSummary{
		{InstanceId: "inst-1", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED},
	}}
	h.ingest.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	failed := h.ate.FailedGets()
	go g2.runIngest(ctx)
	h.eventually("a failed adoption", func() bool { return g2.get("inst-1") != nil && h.ate.FailedGets() > failed })
	return g2, adopted
}

func waitAdopted(t *testing.T, adopted chan string) {
	t.Helper()
	select {
	case <-adopted:
	case <-time.After(5 * time.Second):
		t.Fatal("adoption didn't finish")
	}
}

// TestAdoptionWaitsForSubstrate: adoption is tried again until Substrate answers, so a running box isn't left
// showing its record's status.
func TestAdoptionWaitsForSubstrate(t *testing.T) {
	h := newHarness(t, nil)
	g2, adopted := restartUnadopted(t, h)
	failed := h.ate.FailedGets()
	h.eventually("another failed try", func() bool { return h.ate.FailedGets() > failed })
	if st := g2.get("inst-1").status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("status %v while Substrate doesn't answer, want the record's SUSPENDED", st)
	}

	h.ate.SetFailGet(nil, 0)
	waitAdopted(t, adopted)
	if st := g2.get("inst-1").status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("status %v once Substrate answers, want RUNNING", st)
	}
}

// TestAdoptionStopsForAnEndedInstance: an instance cancelled while adoption waits keeps its final status; adopting
// it again would find its actor gone and report it FAILED.
func TestAdoptionStopsForAnEndedInstance(t *testing.T) {
	h := newHarness(t, nil)
	g2, adopted := restartUnadopted(t, h)
	inst := g2.get("inst-1")
	if _, err := g2.CancelInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}

	h.ate.SetFailGet(nil, 0)
	waitAdopted(t, adopted)
	if st := inst.status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_CANCELLED {
		t.Fatalf("status %v after cancelling during adoption, want CANCELLED", st)
	}
}

// TestUnadoptedInstancesAreNotCompleted: the completion backstop leaves an instance alone until adoption has
// checked its actor, since a record saying suspended for longer than completeAfter may be stale.
func TestUnadoptedInstancesAreNotCompleted(t *testing.T) {
	h := newHarness(t, nil)
	g2, adopted := restartUnadopted(t, h)
	inst := g2.get("inst-1")
	if err := g2.completeStale(context.Background(), inst, time.Minute); err != nil {
		t.Fatal(err)
	}
	if st := inst.status(); terminal(st) {
		t.Fatalf("completed an instance before adopting it: %v", st)
	}
	// Nor do suspend and resume requests act on it meanwhile.
	for name, call := range map[string]func(context.Context, *devboxv1.InstanceActionRequest) (*devboxv1.InstanceActionResponse, error){
		"suspend": g2.SuspendInstance, "resume": g2.ResumeInstance,
	} {
		if _, err := call(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); status.Code(err) != codes.Unavailable {
			t.Fatalf("%s during adoption: %v, want Unavailable (still starting)", name, err)
		}
	}
	h.ate.SetFailGet(nil, 0)
	waitAdopted(t, adopted)
	if st := inst.status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("status %v after adoption, want RUNNING", st)
	}
}

// TestAdoptionRetriesOtherErrors: an error Substrate gives while it comes up (auth not ready) doesn't end adoption
// with the record unchecked.
func TestAdoptionRetriesOtherErrors(t *testing.T) {
	h := newHarness(t, nil)
	g2, adopted := restartUnadopted(t, h)
	h.ate.SetFailGet(status.Error(codes.Unauthenticated, "token not yet valid"), 2)
	waitAdopted(t, adopted)
	if st := g2.get("inst-1").status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("status %v, want RUNNING", st)
	}
}

// TestShutdownStopsAdoption: a gateway shutting down while adoption waits doesn't hang on it.
func TestShutdownStopsAdoption(t *testing.T) {
	h := newHarness(t, nil)
	g2, adopted := restartUnadopted(t, h)
	done := make(chan struct{})
	go func() { g2.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown hung on an adoption waiting for Substrate")
	}
	select {
	case <-adopted:
		t.Fatal("adoption reported done although Substrate never answered")
	default:
	}
}

func TestResumedBoxesPickUpAllowlistEdits(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}

	h.allow("oidc.plural.sh")
	if _, err := h.g.ResumeInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	if hosts := h.policyHosts("dbx-inst-1"); !slices.Contains(hosts, "oidc.plural.sh") {
		t.Fatalf("resumed box's egress hosts %v lack the edited allowlist", hosts)
	}
}

func TestIdlenessDoesNotOutliveASuspend(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	inst := h.g.get("inst-1")
	inst.mu.Lock()
	inst.idle = &devboxv1.IdleState{Idle: true, SuspendAt: timestamppb.Now()}
	inst.mu.Unlock()

	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.g.ResumeInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	if last := h.ingest.lastStatus(); last.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING || last.GetIdle() != nil {
		t.Fatalf("resume reported the suspended run's idleness: %v", last)
	}
	inst.mu.Lock()
	idle := inst.idle
	inst.mu.Unlock()
	if idle != nil {
		t.Fatalf("heartbeats would still carry the suspended run's idleness: %v", idle)
	}
}

func TestBusyReasonChangesReachConsoleInOrder(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	f := &forwarder{g: h.g, inst: h.g.get("inst-1")}
	reports := func() []*devboxv1.ReportInstanceStatusRequest {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		var out []*devboxv1.ReportInstanceStatusRequest
		for _, s := range h.ingest.statuses {
			if s.GetIdle() != nil {
				out = append(out, s)
			}
		}
		return out
	}
	wait := func(n int) []*devboxv1.ReportInstanceStatusRequest {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if got := reports(); len(got) >= n {
				return got
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d idle reports, want %d", len(reports()), n)
			}
		}
	}
	task := func(id string, until time.Time) *devboxv1.BusyReason {
		return &devboxv1.BusyReason{Kind: devboxv1.BusyReasonKind_BUSY_REASON_KIND_TERMINAL_JOB, ThreadId: "t1", TerminalId: id,
			Until: timestamppb.New(until)}
	}
	now := time.Now()
	f.setIdle(&devboxv1.IdleState{BusyReasons: []*devboxv1.BusyReason{task("bg-1", now)}})
	wait(1)
	// still busy, but the shelf gained a command: console hears it without waiting for a heartbeat
	f.setIdle(&devboxv1.IdleState{BusyReasons: []*devboxv1.BusyReason{task("bg-1", now), task("bg-2", now)}})
	wait(2)
	// a moving deadline alone isn't news
	f.setIdle(&devboxv1.IdleState{BusyReasons: []*devboxv1.BusyReason{task("bg-1", now.Add(time.Minute)), task("bg-2", now)}})
	for i := range 5 {
		f.setIdle(&devboxv1.IdleState{BusyReasons: []*devboxv1.BusyReason{task("bg-"+strconv.Itoa(i+3), now)}})
	}
	f.setIdle(&devboxv1.IdleState{Idle: true})
	time.Sleep(200 * time.Millisecond)
	got := reports()
	if last := got[len(got)-1]; !last.GetIdle().GetIdle() || len(last.GetIdle().GetBusyReasons()) != 0 {
		t.Fatalf("console was left with %v, not the newest state", last.GetIdle())
	}
	for _, r := range got[2:] {
		if rs := r.GetIdle().GetBusyReasons(); len(rs) == 2 && rs[0].GetUntil().AsTime().After(now) {
			t.Fatal("a moved deadline was reported")
		}
	}
}

func TestPromptResultsSurviveBatching(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	for i, reason := range []string{"cancelled", "end_turn"} {
		h.daemon.events <- &devboxv1.DaemonEvent{Offset: uint64(i + 1), Event: &devboxv1.DaemonEvent_PromptResult{PromptResult: &devboxv1.PromptResult{
			ThreadId: "same-thread", PromptId: fmt.Sprintf("prompt-%d", i), StopReason: reason,
		}}}
	}
	h.eventually("both prompt results delivered without session rows", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		var ids []string
		for _, req := range h.ingest.indexes {
			for _, r := range req.GetPromptResults() {
				ids = append(ids, r.GetPromptId())
			}
		}
		return slices.Equal(ids, []string{"prompt-0", "prompt-1"})
	})
}

func TestManagedRunRequiresGatewayPolicyAndCompatibleDaemon(t *testing.T) {
	h := newHarness(t, nil)
	repo := "https://github.com/pluralsh/console"
	req := &devboxv1.StartFromSnapshotRequest{Instance: &devboxv1.CreateInstanceRequest{
		InstanceId: "managed", AgentRun: true, RunnerName: testRunner, AllowedRepositories: []string{repo},
		Repositories: []*devboxv1.RepositorySpec{{Url: repo}},
	}}
	if _, err := h.g.CreateAgentRunInstance(context.Background(), req); status.Code(err) != codes.FailedPrecondition || h.g.get("managed") != nil {
		t.Fatalf("provisioned without managed egress: %v", err)
	}
	h.g.cfg.EgressAuthzRegistered = true
	req.Snapshot = &devboxv1.SnapshotRef{SnapshotId: "legacy", Tag: "older"}
	if _, err := h.g.CreateAgentRunInstance(context.Background(), req); status.Code(err) != codes.FailedPrecondition || h.g.get("managed") != nil {
		t.Fatalf("admitted an unscoped snapshot: %v", err)
	}
	req.Snapshot = nil
	if _, err := h.g.CreateAgentRunInstance(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	h.eventually("older daemon rejected", func() bool { return h.g.get("managed").status() == devboxv1.InstanceStatus_INSTANCE_STATUS_FAILED })
}

func TestEventForwardingAckOrdering(t *testing.T) {
	h := newHarness(t, nil)
	h.daemon.mu.Lock()
	h.daemon.acked = 1
	h.daemon.mu.Unlock()
	h.running("inst-1")

	type ackCheck struct {
		offset       uint64
		indexedFirst bool
	}
	checks := make(chan ackCheck, 16)
	h.daemon.mu.Lock()
	h.daemon.onAck = func(off uint64) {
		h.ingest.mu.Lock()
		indexed := slices.Contains(h.ingest.log, "index")
		h.ingest.mu.Unlock()
		checks <- ackCheck{offset: off, indexedFirst: indexed}
	}
	h.daemon.mu.Unlock()

	// The forwarder resumes from the offset the daemon says was acknowledged.
	h.eventually("subscribed", func() bool {
		_, _, subs, _ := h.daemon.snapshot()
		return len(subs) > 0
	})
	if _, _, subs, _ := h.daemon.snapshot(); subs[0] != 1 {
		t.Fatalf("subscribed from %d", subs[0])
	}

	now := timestamppb.Now()
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 2, Event: &devboxv1.DaemonEvent_Session{Session: &devboxv1.Session{ThreadId: "th-1", SessionId: "s1", Revision: 1, CreatedAt: now}}}
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 3, Event: &devboxv1.DaemonEvent_Delta{Delta: &devboxv1.Delta{
		SessionId: "s1", EntityType: devboxv1.EntityType_ENTITY_TYPE_AGENT_MESSAGE, EntityId: "m2", Position: 2,
		Op: devboxv1.DeltaOp_DELTA_OP_APPEND, PayloadJson: []byte(`{"content":{"type":"text","text":"wor"}}`),
	}}}
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 4, Event: &devboxv1.DaemonEvent_Delta{Delta: &devboxv1.Delta{
		SessionId: "s1", EntityType: devboxv1.EntityType_ENTITY_TYPE_AGENT_MESSAGE, EntityId: "m2", Position: 2,
		Op: devboxv1.DeltaOp_DELTA_OP_APPEND, PayloadJson: []byte(`{"content":{"type":"text","text":"ld"}}`),
	}}}
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 5, Event: &devboxv1.DaemonEvent_Aggregate{Aggregate: &devboxv1.InstanceAggregate{Revision: 1, Connections: []*devboxv1.AgentConnection{{State: "running"}}}}}
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 5, Event: &devboxv1.DaemonEvent_Heartbeat{Heartbeat: &devboxv1.DaemonHeartbeat{HeadOffset: 5}}}

	var last ackCheck
	h.eventually("ack through offset 5", func() bool {
		for {
			select {
			case c := <-checks:
				if !c.indexedFirst {
					t.Fatalf("AckEvents(%d) before console indexed it", c.offset)
				}
				last = c
			default:
				return last.offset == 5
			}
		}
	})

	h.eventually("deltas pushed", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		return len(h.ingest.deltas) == 2
	})
	h.ingest.mu.Lock()
	var deltas []*devboxv1.Delta
	deltas = append(deltas, h.ingest.deltas...)
	var indexed []*devboxv1.UpsertInstanceIndexRequest
	indexed = append(indexed, h.ingest.indexes...)
	h.ingest.mu.Unlock()
	if len(deltas) != 2 || deltas[0].GetInstanceId() != "inst-1" || deltas[0].GetOffset() != 3 {
		t.Fatalf("deltas = %v", deltas)
	}
	var sessions, aggregates int
	for _, ix := range indexed {
		sessions += len(ix.GetSessions())
		if ix.GetAggregate() != nil {
			aggregates++
		}
	}
	if sessions != 1 || aggregates != 1 {
		t.Fatalf("index upserts: sessions=%d aggregates=%d", sessions, aggregates)
	}

	// History is served by the box.
	tl, err := h.g.GetTimeline(context.Background(), &devboxv1.GetTimelineRequest{InstanceId: "inst-1", SessionId: "s1", Limit: 50})
	if err != nil || len(tl.GetEntities()) != 1 || tl.GetDeltaOffset() != 5 {
		t.Fatalf("timeline = %v, %v", tl, err)
	}
	h.daemon.mu.Lock()
	proxied := h.daemon.timelines[len(h.daemon.timelines)-1]
	h.daemon.mu.Unlock()
	if proxied.GetSessionId() != "s1" || proxied.GetLimit() != 50 {
		t.Fatalf("proxied request = %v", proxied)
	}
	sess, err := h.g.GetSessions(context.Background(), &devboxv1.GetSessionsRequest{InstanceId: "inst-1"})
	if err != nil || len(sess.GetSessions()) != 1 || len(sess.GetConnections()) != 1 {
		t.Fatalf("GetSessions = %v, %v", sess, err)
	}

	// A broken subscription resumes from the acknowledged offset.
	h.daemon.breakSub <- struct{}{}
	h.eventually("resubscribe", func() bool {
		_, _, subs, _ := h.daemon.snapshot()
		return len(subs) >= 2 && subs[len(subs)-1] == 5
	})
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 6, Event: &devboxv1.DaemonEvent_Session{Session: &devboxv1.Session{ThreadId: "th-1", SessionId: "s1", Revision: 2, CreatedAt: now}}}
	h.eventually("ack 6", func() bool {
		_, _, _, acks := h.daemon.snapshot()
		return slices.Contains(acks, 6)
	})
}

func TestInteractionsFlushWithoutWaitingForTheTick(t *testing.T) {
	h := newHarness(t, nil)
	h.g.cfg.FlushInterval = time.Hour
	h.running("inst-1")

	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 1, Event: &devboxv1.DaemonEvent_Session{Session: &devboxv1.Session{ThreadId: "th-1", SessionId: "s1", Revision: 1}}}
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 2, Event: &devboxv1.DaemonEvent_Interaction{Interaction: &devboxv1.Interaction{
		InteractionId: "int-1", SessionId: "s1", State: devboxv1.InteractionState_INTERACTION_STATE_PENDING, Revision: 1,
	}}}

	h.eventually("the interaction indexed", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		for _, ix := range h.ingest.indexes {
			if len(ix.GetInteractions()) == 1 && len(ix.GetSessions()) == 1 {
				return true
			}
		}
		return false
	})
}

func TestSuspendDrainsEventsBeforeSuspending(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	h.clock.advance(5 * time.Minute)

	stateAtAck := make(chan ateapi.ActorState, 4)
	h.daemon.mu.Lock()
	h.daemon.settled = 7
	h.daemon.onPrepare = func() {
		if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_RUNNING {
			t.Errorf("PrepareSuspend after the actor was suspended (%s)", got)
		}
		h.daemon.events <- &devboxv1.DaemonEvent{Offset: 7, Event: &devboxv1.DaemonEvent_Session{Session: &devboxv1.Session{ThreadId: "th-1", SessionId: "s1", Revision: 2}}}
	}
	h.daemon.onAck = func(off uint64) {
		if off == 7 {
			stateAtAck <- h.ate.State(testAtespace, "dbx-inst-1")
		}
	}
	h.daemon.mu.Unlock()

	resp, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_IDLE})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("SuspendInstance = %v, %v", resp, err)
	}
	select {
	case st := <-stateAtAck:
		if st != ateapi.ActorState_ACTOR_STATE_RUNNING {
			t.Fatalf("offset 7 acknowledged after suspend (actor %s)", st)
		}
	default:
		t.Fatal("offset 7 was never acknowledged")
	}
	if modes := h.ate.SuspendModesSnapshot(); len(modes) != 1 || modes[0] != ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS {
		t.Fatalf("suspend modes = %v", modes)
	}
	// Opening a suspended instance's timeline wakes the box, which serves it.
	tl, err := h.g.GetTimeline(context.Background(), &devboxv1.GetTimelineRequest{InstanceId: "inst-1", SessionId: "s1", ResumeIfSuspended: true})
	if err != nil || len(tl.GetEntities()) != 1 || tl.GetDeltaOffset() != 7 {
		t.Fatalf("timeline = %v, %v", tl, err)
	}
	if h.ate.State(testAtespace, "dbx-inst-1") != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatal("GetTimeline with resume_if_suspended left the box suspended")
	}
}

func TestBusyBoxRefusesAutomaticSuspends(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.clock.advance(25 * time.Hour)
	h.daemon.mu.Lock()
	h.daemon.busy = true
	h.daemon.mu.Unlock()

	for _, reason := range []devboxv1.SuspendReason{devboxv1.SuspendReason_SUSPEND_REASON_IDLE, devboxv1.SuspendReason_SUSPEND_REASON_MAX_CONTINUOUS_AWAKE} {
		resp, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: reason})
		if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
			t.Fatalf("%s suspend of a busy box = %v, %v", reason, resp, err)
		}
	}
	if st := h.ate.State(testAtespace, "dbx-inst-1"); st != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatalf("actor %s after refused suspends", st)
	}
	// Still forwarding events.
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 1, Event: &devboxv1.DaemonEvent_Session{Session: &devboxv1.Session{ThreadId: "th-1", SessionId: "s1", Revision: 1}}}
	h.eventually("events still acknowledged", func() bool {
		h.daemon.mu.Lock()
		defer h.daemon.mu.Unlock()
		return h.daemon.acked >= 1
	})

	// The user's own suspend isn't refused.
	resp, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_USER})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("user suspend = %v, %v", resp, err)
	}
	if inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("status %s", inst.status())
	}
}

// A box that can't answer PrepareSuspend in time may be busy (a build saturating it): an automatic suspend waits
// for the next request rather than cutting it off, while the user's own suspend still goes through.
func TestAutomaticSuspendWaitsWhenTheBoxCantAnswer(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.clock.advance(25 * time.Hour)
	h.daemon.mu.Lock()
	h.daemon.prepareErr = status.Error(codes.Unavailable, "deadline exceeded")
	h.daemon.mu.Unlock()

	for _, reason := range []devboxv1.SuspendReason{devboxv1.SuspendReason_SUSPEND_REASON_IDLE, devboxv1.SuspendReason_SUSPEND_REASON_MAX_CONTINUOUS_AWAKE} {
		resp, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: reason})
		if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
			t.Fatalf("%s suspend of a box that couldn't answer = %v, %v", reason, resp, err)
		}
	}
	if st := h.ate.State(testAtespace, "dbx-inst-1"); st != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatalf("actor %s after unconfirmed automatic suspends", st)
	}

	resp, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_USER})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("user suspend = %v, %v", resp, err)
	}
	if inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("status %s", inst.status())
	}
}

// A box restored from its golden snapshot can count the snapshot's age as time awake, and a request can be left from
// a run before the last suspend: neither may suspend a box that just woke, which cut off its first boot's clones.
func TestABoxThatJustWokeIgnoresAutomaticSuspends(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	request := func(offset uint64, reason devboxv1.SuspendReason) {
		t.Helper()
		h.daemon.events <- &devboxv1.DaemonEvent{Offset: offset, Event: &devboxv1.DaemonEvent_SuspendRequested{SuspendRequested: &devboxv1.SuspendRequested{Reason: reason}}}
		h.eventually("request handled", func() bool {
			h.daemon.mu.Lock()
			acked := h.daemon.acked >= offset
			h.daemon.mu.Unlock()
			inst.mu.Lock()
			defer inst.mu.Unlock()
			return acked && !inst.suspending
		})
	}
	ignored := func(when string) {
		t.Helper()
		if st := inst.status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
			t.Fatalf("%s: status %s", when, st)
		}
		h.daemon.mu.Lock()
		defer h.daemon.mu.Unlock()
		for _, p := range h.daemon.prepares {
			if automatic(p.GetReason()) {
				t.Fatalf("%s: prepared a suspend for %s", when, p.GetReason())
			}
		}
	}
	idle, ceiling := devboxv1.SuspendReason_SUSPEND_REASON_IDLE, devboxv1.SuspendReason_SUSPEND_REASON_MAX_CONTINUOUS_AWAKE
	request(1, ceiling)
	request(2, idle)
	ignored("fresh box")

	// awake long enough to be idle, not to be past the ceiling
	h.clock.advance(10 * time.Minute)
	request(3, ceiling)
	ignored("before the ceiling")

	// a new run starts over
	action := &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_USER}
	if _, err := h.g.SuspendInstance(context.Background(), action); err != nil {
		t.Fatal(err)
	}
	if _, err := h.g.ResumeInstance(context.Background(), action); err != nil {
		t.Fatal(err)
	}
	request(4, idle)
	ignored("resumed box")
}

// The daemon asks to be suspended at the awake ceiling once a run, so one ignored request must not let an open
// workbench keep the box awake forever, even across a gateway restart.
func TestAnIgnoredCeilingRequestIsEnforcedLater(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	viewer := []*devboxv1.Lease{{Kind: devboxv1.LeaseKind_LEASE_KIND_VIEWER}}
	if _, err := h.g.SetInstanceLeases(context.Background(), &devboxv1.SetInstanceLeasesRequest{InstanceId: "inst-1", Generation: 1, Leases: viewer}); err != nil {
		t.Fatal(err)
	}
	ceiling := devboxv1.SuspendReason_SUSPEND_REASON_MAX_CONTINUOUS_AWAKE
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 1, Event: &devboxv1.DaemonEvent_SuspendRequested{SuspendRequested: &devboxv1.SuspendRequested{Reason: ceiling}}}
	h.eventually("the request ignored, durably", func() bool {
		rec, err := h.g.loadRecord(context.Background(), "inst-1")
		return err == nil && rec != nil && rec.CeilingDue
	})
	started := inst.record().AwakeSince

	h.clock.advance(20 * time.Hour)
	g2 := restartRunning(t, h, viewer)
	inst = g2.get("inst-1")
	if got := inst.record().AwakeSince; !got.Equal(started) {
		t.Fatalf("the restart moved the start of the run from %s to %s", started, got)
	}
	g2.backstops(context.Background())
	time.Sleep(50 * time.Millisecond)
	if st := inst.status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("before the ceiling: status %s", st)
	}

	h.clock.advance(5 * time.Hour)
	inst.mu.Lock()
	inst.lastContact = h.clock.now()
	inst.mu.Unlock()
	h.eventually("suspended at the ceiling", func() bool {
		g2.backstops(context.Background()) // skipped while another operation holds the box
		return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED
	})
	if r := inst.record().SuspendReason; r != ceiling.String() {
		t.Fatalf("reason = %s", r)
	}

	// the next run owes nothing
	if _, err := g2.ResumeInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	if rec := inst.record(); rec.CeilingDue || !rec.AwakeSince.After(started) {
		t.Fatalf("a new run kept the last one's: due %v, awake since %s", rec.CeilingDue, rec.AwakeSince)
	}
}

// slowRecords holds up its first write until release is closed.
type slowRecords struct {
	Records
	writes           atomic.Int32
	started, release chan struct{}
}

func (s *slowRecords) Put(ctx context.Context, rec *Record) error {
	if s.writes.Add(1) == 1 {
		close(s.started)
		<-s.release
	}
	return s.Records.Put(ctx, rec)
}

// The update loop reports records without the operation lock, so its write can overlap any other.
func TestOverlappingRecordWritesKeepTheLatest(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	slow := &slowRecords{Records: h.g.deps.Records, started: make(chan struct{}), release: make(chan struct{})}
	h.g.deps.Records = slow

	var wg sync.WaitGroup
	wg.Go(func() { h.g.reportRecord(context.Background(), inst) })
	<-slow.started
	wg.Go(func() { h.g.markCeilingDue(context.Background(), inst) })
	h.eventually("the request recorded", func() bool { return inst.record().CeilingDue })
	time.Sleep(50 * time.Millisecond) // long enough to write, were it not waiting its turn
	close(slow.release)
	wg.Wait()
	if rec, err := h.g.loadRecord(context.Background(), "inst-1"); err != nil || !rec.CeilingDue {
		t.Fatalf("an older copy of the record overwrote the request: %+v, %v", rec, err)
	}
}

// A gateway restart doesn't make a box's own ceiling request look too soon.
func TestACeilingRequestAfterAGatewayRestartSuspends(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	h.clock.advance(25 * time.Hour)
	g2 := restartRunning(t, h, []*devboxv1.Lease{{Kind: devboxv1.LeaseKind_LEASE_KIND_VIEWER}})
	inst := g2.get("inst-1")
	g2.requestSuspend(inst, devboxv1.SuspendReason_SUSPEND_REASON_MAX_CONTINUOUS_AWAKE)
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
}

// restartRunning replaces h's gateway with a new one that has adopted inst-1, which kept running.
func restartRunning(t *testing.T, h *harness, leases []*devboxv1.Lease) *Gateway {
	t.Helper()
	h.g.Shutdown()
	g2, err := New(h.g.cfg, h.g.deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g2.Shutdown)
	g2.now = h.g.now
	adopted := make(chan string, 1)
	g2.adopted = func(id string) { adopted <- id }
	g2.reconcile(context.Background(), []*devboxv1.InstanceSummary{
		{InstanceId: "inst-1", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING, Leases: leases, LeaseGeneration: 2},
	})
	waitAdopted(t, adopted)
	return g2
}

func TestSuspendRequestedEvent(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.clock.advance(5 * time.Minute)
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 1, Event: &devboxv1.DaemonEvent_SuspendRequested{SuspendRequested: &devboxv1.SuspendRequested{Reason: devboxv1.SuspendReason_SUSPEND_REASON_IDLE}}}
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if r := inst.record().SuspendReason; r != devboxv1.SuspendReason_SUSPEND_REASON_IDLE.String() {
		t.Fatalf("reason = %s", r)
	}
}

func TestHomeErrorRemountsTheHome(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	homeSuspends := func() (n int) {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		for _, s := range h.ingest.statuses {
			if s.GetSuspendReason() == devboxv1.SuspendReason_SUSPEND_REASON_HOME_UNAVAILABLE {
				n++
			}
		}
		return n
	}
	failing := func() {
		h.daemon.events <- &devboxv1.DaemonEvent{Event: &devboxv1.DaemonEvent_Heartbeat{
			Heartbeat: &devboxv1.DaemonHeartbeat{HomeError: "writing to the home: input/output error"}}}
	}

	failing()
	h.eventually("suspended and resumed", func() bool {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		return !inst.homeRemounted.IsZero() && inst.rec.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING
	})
	if n := homeSuspends(); n != 1 {
		t.Fatalf("home suspends = %d", n)
	}
	inst.mu.Lock()
	cond := inst.conditions[homeCondition]
	inst.mu.Unlock()
	if cond.GetMessage() == "" {
		t.Fatal("no home condition for console")
	}

	// The error the daemon reported before the suspend, until its next probe clears it.
	failing()
	time.Sleep(50 * time.Millisecond)
	if n := homeSuspends(); n != 1 {
		t.Fatalf("remounted again within the grace period: %d", n)
	}

	// Failing again soon after: suspended, not resumed into the same failure.
	h.clock.advance(homeRemountGrace + time.Minute)
	failing()
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	time.Sleep(50 * time.Millisecond)
	if st := inst.status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("status = %s", st)
	}
}

func TestEvictionSuspendsSynchronously(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ate.SetWorker("worker-1", ateapi.WorkerState_WORKER_STATE_DRAINING)
	if !h.g.evictions(context.Background()) {
		t.Fatal("eviction watch disabled")
	}
	h.eventually("evicted", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if r := inst.record().SuspendReason; r != devboxv1.SuspendReason_SUSPEND_REASON_EVICTION.String() {
		t.Fatalf("reason = %s", r)
	}
	h.eventually("suspend mode recorded", func() bool { return len(h.ate.SuspendModesSnapshot()) == 1 })
	if h.ate.SuspendModesSnapshot()[0] != ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS {
		t.Fatalf("suspend mode = %v", h.ate.SuspendModesSnapshot())
	}
}

func TestBackstops(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")

	// A viewer lease keeps the box past maxContinuousAwake.
	if _, err := h.g.SetInstanceLeases(context.Background(), &devboxv1.SetInstanceLeasesRequest{
		InstanceId: "inst-1", Generation: 1,
		Leases: []*devboxv1.Lease{{Kind: devboxv1.LeaseKind_LEASE_KIND_VIEWER, ExpiresAt: timestamppb.New(time.Now().Add(48 * time.Hour))}},
	}); err != nil {
		t.Fatal(err)
	}
	h.clock.advance(25 * time.Hour)
	inst.mu.Lock()
	inst.lastContact = h.clock.now()
	inst.mu.Unlock()
	h.g.backstops(context.Background())
	time.Sleep(50 * time.Millisecond)
	if inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatal("suspended despite a viewer lease")
	}

	if _, err := h.g.SetInstanceLeases(context.Background(), &devboxv1.SetInstanceLeasesRequest{InstanceId: "inst-1", Generation: 2}); err != nil {
		t.Fatal(err)
	}
	h.g.backstops(context.Background())
	h.eventually("max awake suspend", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if r := inst.record().SuspendReason; r != devboxv1.SuspendReason_SUSPEND_REASON_MAX_CONTINUOUS_AWAKE.String() {
		t.Fatalf("reason = %s", r)
	}

	h.clock.advance(15 * 24 * time.Hour)
	h.g.backstops(context.Background())
	h.eventually("completed", func() bool { return h.g.get("inst-1") == nil })
	if last := h.ingest.lastStatus(); last.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_COMPLETED {
		t.Fatalf("last status = %v", last)
	}
	if st := h.ate.State(testAtespace, "dbx-inst-1"); st != ateapi.ActorState_ACTOR_STATE_UNSPECIFIED {
		t.Fatalf("actor not deleted: %s", st)
	}
	if rec, _ := h.g.loadRecord(context.Background(), "inst-1"); rec == nil || rec.Status != devboxv1.InstanceStatus_INSTANCE_STATUS_COMPLETED.String() {
		t.Fatalf("record = %+v", rec)
	}
}

func TestCompleteAfterBackstopLosesToResume(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.clock.advance(25 * time.Hour)
	inst.mu.Lock()
	inst.lastContact = h.clock.now()
	inst.mu.Unlock()
	h.g.backstops(context.Background())
	h.eventually("max awake suspend", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })

	// The backstop sees a stale suspended instance while a resume holds the operation lock.
	h.clock.advance(15 * 24 * time.Hour)
	inst.op.Lock()
	h.g.backstops(context.Background())
	_, err := h.g.resumeLocked(context.Background(), inst, true)
	inst.op.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	time.Sleep(100 * time.Millisecond)
	if h.g.get("inst-1") == nil || inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("resumed instance was completed: %s", inst.status())
	}
	if st := h.ate.State(testAtespace, "dbx-inst-1"); st == ateapi.ActorState_ACTOR_STATE_UNSPECIFIED {
		t.Fatal("resumed instance's actor was deleted")
	}
}

func fastProbes(t *testing.T) {
	interval := unresponsiveProbeInterval
	unresponsiveProbeInterval = time.Millisecond
	t.Cleanup(func() { unresponsiveProbeInterval = interval })
}

func TestUnresponsiveDaemonBackstop(t *testing.T) {
	fastProbes(t)
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.daemon.mu.Lock()
	h.daemon.unhealthy = true
	h.daemon.mu.Unlock()
	h.clock.advance(10 * time.Minute)
	h.g.backstops(context.Background())
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if r := inst.record().SuspendReason; r != devboxv1.SuspendReason_SUSPEND_REASON_DAEMON_UNRESPONSIVE.String() {
		t.Fatalf("reason = %s", r)
	}
	h.daemon.mu.Lock()
	prepares := len(h.daemon.prepares)
	h.daemon.mu.Unlock()
	if prepares != 0 {
		t.Fatal("PrepareSuspend called on an unresponsive daemon")
	}
}

func TestSilentStreamToAHealthyDaemonIsNotSuspended(t *testing.T) {
	fastProbes(t)
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.clock.advance(10 * time.Minute)
	h.g.backstops(context.Background())
	h.eventually("contact refreshed", func() bool {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		return h.clock.now().Sub(inst.lastContact) < time.Minute && !inst.probing
	})
	if inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("healthy daemon suspended: %s", inst.status())
	}
	if n := len(h.ate.SuspendModesSnapshot()); n != 0 {
		t.Fatalf("suspended %d times", n)
	}
	h.daemon.events <- &devboxv1.DaemonEvent{Offset: 1, Event: &devboxv1.DaemonEvent_Session{Session: &devboxv1.Session{ThreadId: "th-1", SessionId: "s1", Revision: 1}}}
	h.eventually("restarted forwarder delivers events", func() bool {
		h.daemon.mu.Lock()
		defer h.daemon.mu.Unlock()
		return h.daemon.acked >= 1
	})
}

func TestSilentStreamWithAHungHomeRemountsIt(t *testing.T) {
	fastProbes(t)
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.daemon.mu.Lock()
	h.daemon.homeError = "a write to the home hasn't returned in 2m0s"
	h.daemon.mu.Unlock()
	h.clock.advance(10 * time.Minute)
	h.g.backstops(context.Background())
	h.eventually("suspended and resumed", func() bool {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		return !inst.homeRemounted.IsZero() && inst.rec.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING
	})
	h.ingest.mu.Lock()
	defer h.ingest.mu.Unlock()
	reasons := []devboxv1.SuspendReason{}
	for _, s := range h.ingest.statuses {
		if s.GetStatus() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
			reasons = append(reasons, s.GetSuspendReason())
		}
	}
	if len(reasons) != 1 || reasons[0] != devboxv1.SuspendReason_SUSPEND_REASON_HOME_UNAVAILABLE {
		t.Fatalf("suspend reasons = %v", reasons)
	}
}

func TestCrashDuringSuspendReportsLostWork(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.clock.advance(5 * time.Minute)
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_IDLE}); err != nil {
		t.Fatal(err)
	}
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if msg := h.ingest.lastStatus().GetMessage(); !strings.Contains(msg, "work since then was lost") {
		t.Fatalf("status message = %q", msg)
	}
}

// A worker drained under a box crashes it, and the revert can die with the node's atelet; the box isn't running,
// so it's suspended, and the next resume finishes the revert.
func TestACrashedBoxWhoseRevertDiesIsSuspendedAndResumes(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")
	h.ate.FailRevert = status.Error(codes.Internal, `workflow failed at step DiscardWorker: selected atelet "ate-system/atelet-r6zbb" has no assigned IPs`)
	h.ate.FailRevertTimes = 1

	req := &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_EVICTION}
	if _, err := h.g.SuspendInstance(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_REVERTING {
		t.Fatalf("actor state = %s", got)
	}

	resp, err := h.g.ResumeInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("resume = %v, %v", resp, err)
	}
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatalf("actor state = %s", got)
	}
}

func TestResumeWaitsForADaemonRestartingToLoadItsHome(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	req := &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}
	if _, err := h.g.SuspendInstance(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	h.daemon.mu.Lock()
	h.daemon.restarts = 1
	before := len(h.daemon.initialized)
	h.daemon.mu.Unlock()

	resp, err := h.g.ResumeInstance(context.Background(), req)
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("resume = %v, %v", resp, err)
	}
	h.daemon.mu.Lock()
	defer h.daemon.mu.Unlock()
	if h.daemon.restarts != 0 || len(h.daemon.initialized) != before+1 {
		t.Fatalf("restarts left %d, initialized %d times after the resume", h.daemon.restarts, len(h.daemon.initialized)-before)
	}
}

func TestUnavailableAnswersExplainThemselves(t *testing.T) {
	err := explainUnavailable(status.Error(codes.Unavailable, "actor dbx-1 unavailable: AssignWorker prerequisite not met"))
	if d := detailOf(err, 0); status.Code(err) != codes.Unavailable || d.GetMessage() != "actor dbx-1 unavailable: AssignWorker prerequisite not met" {
		t.Fatalf("err = %v, detail = %v", err, d)
	}
	starting := errStarting("inst-1")
	if got := explainUnavailable(starting); detailOf(got, 0).GetReason() != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_STARTING {
		t.Fatalf("an explained Unavailable was replaced: %v", got)
	}
	if got := explainUnavailable(status.Error(codes.Internal, "boom")); len(status.Convert(got).Details()) != 0 {
		t.Fatalf("a non-Unavailable error gained a detail: %v", got)
	}
}

func TestSetInstanceLeasesClampsAndRelays(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	far := time.Now().Add(72 * time.Hour)
	resp, err := h.g.SetInstanceLeases(context.Background(), &devboxv1.SetInstanceLeasesRequest{
		InstanceId: "inst-1", Generation: 5,
		Leases: []*devboxv1.Lease{{Kind: devboxv1.LeaseKind_LEASE_KIND_DEFERRAL, ExpiresAt: timestamppb.New(far)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.GetLeases()[0]
	if !got.GetExpiresAt().AsTime().Before(time.Now().Add(13*time.Hour)) || !got.GetRequestedUntil().AsTime().Equal(far.Truncate(time.Nanosecond)) {
		t.Fatalf("lease not clamped to maxDeferral: %v", got)
	}
	h.daemon.mu.Lock()
	relayed := len(h.daemon.leases)
	h.daemon.mu.Unlock()
	if relayed != 1 {
		t.Fatalf("relayed %d lease sets", relayed)
	}
	// Older generations are ignored.
	resp, err = h.g.SetInstanceLeases(context.Background(), &devboxv1.SetInstanceLeasesRequest{InstanceId: "inst-1", Generation: 4})
	if err != nil || len(resp.GetLeases()) != 1 {
		t.Fatalf("stale generation applied: %v, %v", resp, err)
	}
}

// A relay goes through the router, which resumes a suspended actor: it waits for a lifecycle operation, or one that
// raced a suspend would wake the instance right after it.
func TestSetInstanceLeasesRelaysAfterAnOperation(t *testing.T) {
	relayed := func(h *harness) int {
		h.daemon.mu.Lock()
		defer h.daemon.mu.Unlock()
		return len(h.daemon.leases)
	}

	t.Run("relayed once it ends with the instance running", func(t *testing.T) {
		h := newHarness(t, nil)
		inst := h.running("inst-1")
		inst.op.Lock()
		_, err := h.g.SetInstanceLeases(context.Background(), &devboxv1.SetInstanceLeasesRequest{InstanceId: "inst-1", Generation: 1})
		during := relayed(h)
		inst.op.Unlock() // before any Fatal: the waiting relay would block the harness's shutdown
		if err != nil {
			t.Fatal(err)
		}
		if during != 0 {
			t.Fatalf("relayed %d lease sets during an operation", during)
		}
		h.eventually("leases relayed", func() bool { return relayed(h) == 1 })
	})

	t.Run("dropped once the instance is suspended or has newer leases", func(t *testing.T) {
		h := newHarness(t, nil)
		inst := h.running("inst-1")
		if _, err := h.g.SetInstanceLeases(context.Background(), &devboxv1.SetInstanceLeasesRequest{InstanceId: "inst-1", Generation: 2}); err != nil {
			t.Fatal(err)
		}
		before := relayed(h)
		if resp := h.g.relayLeases(context.Background(), inst, 1); resp != nil || relayed(h) != before {
			t.Fatal("relayed replaced leases")
		}
		h.suspended(inst)
		if resp := h.g.relayLeases(context.Background(), inst, 2); resp != nil || relayed(h) != before {
			t.Fatal("relayed leases to a suspended instance")
		}
	})
}

func TestSnapshotAndStartFromSnapshot(t *testing.T) {
	h := newHarness(t, nil)
	h.g.cfg.EgressAuthzRegistered = true
	h.running("inst-1")
	if _, err := h.g.SnapshotInstance(context.Background(), &devboxv1.SnapshotInstanceRequest{InstanceId: "inst-1", SnapshotId: "snap-1", Shared: true}); err != nil {
		t.Fatal(err)
	}
	var report *devboxv1.ReportSnapshotRequest
	h.eventually("snapshot report", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		if len(h.ingest.snapshots) > 0 {
			report = h.ingest.snapshots[0]
		}
		return report != nil
	})
	if report.GetSnapshot().GetRepositoryScope() != "https://github.com/pluralsh/console" {
		t.Fatalf("snapshot scope = %q", report.GetSnapshot().GetRepositoryScope())
	}
	if report.GetState() != devboxv1.SnapshotState_SNAPSHOT_STATE_SUCCEEDED || report.GetSnapshot().GetTag() != testAtespace+"/snap-snap-1" ||
		report.GetSnapshot().GetFidelity() != devboxv1.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY || report.GetSnapshot().GetTemplateRevision() != 2 {
		t.Fatalf("snapshot report = %v", report)
	}
	h.eventually("running again", func() bool { return h.g.get("inst-1").status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING })
	statuses := h.ingest.statusList()
	if !slices.Contains(statuses, "SNAPSHOTTING") || statuses[len(statuses)-1] != "RUNNING" {
		t.Fatalf("statuses = %v", statuses)
	}
	h.daemon.mu.Lock()
	prep := h.daemon.prepares[0]
	h.daemon.mu.Unlock()
	if prep.GetReason() != devboxv1.SuspendReason_SUSPEND_REASON_SNAPSHOT || !prep.GetSharedSnapshot() {
		t.Fatalf("PrepareSuspend = %v", prep)
	}
	if h.ate.SuspendModesSnapshot()[0] != ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS {
		t.Fatalf("snapshot suspend mode = %v", h.ate.SuspendModesSnapshot())
	}

	// Start from a snapshot taken on an older template revision: seeded from the old template, moved to the
	// current one, cold boot.
	resp, err := h.g.StartFromSnapshot(context.Background(), &devboxv1.StartFromSnapshotRequest{
		Instance: &devboxv1.CreateInstanceRequest{InstanceId: "inst-2", RunnerName: testRunner},
		Snapshot: &devboxv1.SnapshotRef{SnapshotId: "old", Tag: testAtespace + "/snap-old", TemplateRevision: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_PROVISIONING {
		t.Fatalf("StartFromSnapshot = %v", resp)
	}
	inst2 := h.g.get("inst-2")
	h.eventually("inst-2 running", func() bool { return inst2.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING })
	h.ate.CallsSnapshot()
	if !slices.Contains(h.ate.CallsSnapshot(), "UpdateActor "+testAtespace+"/dbx-inst-2") {
		t.Fatalf("actor not moved to the current template: %v", h.ate.CallsSnapshot())
	}
	if rec := inst2.record(); rec.Template != "tmpl-r2" || rec.RestoreFidelity != devboxv1.SnapshotFidelity_SNAPSHOT_FIDELITY_FILESYSTEM.String() {
		t.Fatalf("record = %+v", rec)
	}
	h.daemon.mu.Lock()
	init := h.daemon.initialized[len(h.daemon.initialized)-1]
	h.daemon.mu.Unlock()
	if !init.GetRestoredFromSnapshot() || init.GetRestoreFidelity() != devboxv1.SnapshotFidelity_SNAPSHOT_FIDELITY_FILESYSTEM {
		t.Fatalf("Initialize = %v", init)
	}
}

// fakeHomes is the JuiceFS controller: seeded maps the volumes it cloned to their seeds, and missing seeds are
// NotFound.
type fakeHomes struct {
	mu      sync.Mutex
	saved   map[string]string
	deleted []string
	failErr error
	seeded  map[string]string
	missing bool
}

func (f *fakeHomes) ClaimSeed(context.Context, string, string) error { return nil }

func (f *fakeHomes) SeedVolume(_ context.Context, volumeID, seedID string, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return status.Errorf(codes.NotFound, "the source of volume %s doesn't exist", volumeID)
	}
	if f.seeded == nil {
		f.seeded = map[string]string{}
	}
	f.seeded[volumeID] = seedID
	return nil
}

func (f *fakeHomes) DeleteVolume(context.Context, string) error { return nil }

func (f *fakeHomes) SaveSeed(_ context.Context, seedID, volumeID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return f.failErr
	}
	if f.saved == nil {
		f.saved = map[string]string{}
	}
	f.saved[seedID] = volumeID
	return nil
}

func (f *fakeHomes) DeleteSeed(_ context.Context, seedID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, seedID)
	return nil
}

var juiceFSHome = Home{Storage: v1alpha1.DevboxHomeJuiceFS, Class: "devbox-juicefs", Bytes: 20 << 30, Seed: "golden.tmpl-uid"}

func TestJuiceFSHomes(t *testing.T) {
	h := newHarness(t, nil)
	h.g.deps.Runners.(StaticRunners)[testRunner].Home = juiceFSHome
	seeds := &fakeHomes{}
	h.g.deps.Seeds = seeds
	h.g.deps.Homes = map[v1alpha1.DevboxHomeStorage]homes.Driver{v1alpha1.DevboxHomeJuiceFS: seeds}
	h.ate.ExternalHomes = true
	ctx := context.Background()

	h.running("inst-1")
	ref := actors.Ref{Atespace: testAtespace, Name: "dbx-inst-1"}
	actor, err := h.g.deps.Actors.GetActor(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if actor.GetSourceTag() != nil || !h.ate.Preview(ref.Atespace, ref.Name) {
		t.Fatalf("the actor must take the template's golden tag with the preview header: source %v", actor.GetSourceTag())
	}
	home := "substrate-" + actor.GetMetadata().GetUid() + "-home"
	seeds.mu.Lock()
	seeded := maps.Clone(seeds.seeded)
	seeds.mu.Unlock()
	if want := map[string]string{home: juiceFSHome.Seed}; !maps.Equal(seeded, want) {
		t.Fatalf("seeded homes = %v, want %v", seeded, want)
	}

	snapshot := func(id string) *devboxv1.ReportSnapshotRequest {
		t.Helper()
		if _, err := h.g.SnapshotInstance(ctx, &devboxv1.SnapshotInstanceRequest{InstanceId: "inst-1", SnapshotId: id}); err != nil {
			t.Fatal(err)
		}
		var report *devboxv1.ReportSnapshotRequest
		h.eventually("snapshot "+id, func() bool {
			h.ingest.mu.Lock()
			defer h.ingest.mu.Unlock()
			for _, r := range h.ingest.snapshots {
				if r.GetSnapshotId() == id {
					report = r
				}
			}
			return report != nil
		})
		h.eventually("running again", func() bool { return h.g.get("inst-1").status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING })
		return report
	}
	if r := snapshot("snap-1"); r.GetState() != devboxv1.SnapshotState_SNAPSHOT_STATE_SUCCEEDED {
		t.Fatalf("snapshot report = %v", r)
	}
	seeds.mu.Lock()
	saved := maps.Clone(seeds.saved)
	seeds.mu.Unlock()
	if want := map[string]string{testAtespace + ".tag.snap-snap-1": home}; !maps.Equal(saved, want) {
		t.Fatalf("seeds = %v, want %v", saved, want)
	}

	_, err = h.g.StartFromSnapshot(ctx, &devboxv1.StartFromSnapshotRequest{
		Instance: &devboxv1.CreateInstanceRequest{InstanceId: "inst-2", RunnerName: testRunner},
		Snapshot: &devboxv1.SnapshotRef{SnapshotId: "snap-1", Tag: testAtespace + "/snap-snap-1", TemplateRevision: 2},
	})
	if status.Code(err) != codes.Unimplemented || detailOf(err, 0).GetReason() != devboxv1.ErrorReason_ERROR_REASON_UNSUPPORTED {
		t.Fatalf("StartFromSnapshot = %v, want UNSUPPORTED", err)
	}
	if h.g.get("inst-2") != nil {
		t.Fatal("a rejected start registered an instance")
	}

	if _, err := h.g.DeleteSnapshot(ctx, &devboxv1.DeleteSnapshotRequest{Snapshot: &devboxv1.SnapshotRef{Tag: testAtespace + "/snap-snap-1"}}); err != nil {
		t.Fatal(err)
	}
	seeds.mu.Lock()
	deleted := slices.Clone(seeds.deleted)
	seeds.failErr = errors.New("juicefs controller unavailable")
	seeds.mu.Unlock()
	if !slices.Equal(deleted, []string{testAtespace + ".tag.snap-snap-1"}) {
		t.Fatalf("deleted seeds = %v", deleted)
	}

	if r := snapshot("snap-2"); r.GetState() != devboxv1.SnapshotState_SNAPSHOT_STATE_FAILED {
		t.Fatalf("a snapshot whose home wasn't saved = %v, want FAILED", r)
	}
	if _, err := h.g.deps.Actors.GetTag(ctx, actors.Ref{Atespace: testAtespace, Name: "snap-snap-2"}); status.Code(err) != codes.NotFound {
		t.Fatalf("the failed snapshot's tag is left behind: %v", err)
	}
}

// Without the revision's golden home, an instance fails before its first resume instead of crashing on restore.
func TestJuiceFSHomesNeedTheGoldenHome(t *testing.T) {
	for name, tc := range map[string]struct {
		home  Home
		homes *fakeHomes
		want  string
	}{
		"the seed wasn't captured":  {home: juiceFSHome, homes: &fakeHomes{missing: true}, want: probe.ErrHomeSeedMissing},
		"the gateway has no driver": {home: juiceFSHome, want: "no JuiceFS controller address"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.g.deps.Runners.(StaticRunners)[testRunner].Home = tc.home
			if tc.homes != nil {
				h.g.deps.Homes = map[v1alpha1.DevboxHomeStorage]homes.Driver{v1alpha1.DevboxHomeJuiceFS: tc.homes}
			}
			h.ate.ExternalHomes = true
			if _, err := h.g.CreateInstance(context.Background(), &devboxv1.CreateInstanceRequest{InstanceId: "inst-1", RunnerName: testRunner}); err != nil {
				t.Fatal(err)
			}
			inst := h.g.get("inst-1")
			h.eventually("instance failed", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_FAILED })
			if msg := inst.record().Message; !strings.Contains(msg, tc.want) {
				t.Errorf("message = %q, want it to name %q", msg, tc.want)
			}
			if a, err := h.g.deps.Actors.GetActor(context.Background(), actors.Ref{Atespace: testAtespace, Name: "dbx-inst-1"}); err == nil &&
				a.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_RUNNING {
				t.Error("the actor was resumed without its home")
			}
		})
	}
}

func TestCancelDeletesActorAndCollectsTheRecord(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	if _, err := h.g.CancelInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	if h.ate.State(testAtespace, "dbx-inst-1") != ateapi.ActorState_ACTOR_STATE_UNSPECIFIED || h.ate.Policy(testAtespace, "dbx-inst-1") != nil {
		t.Fatal("actor or egress policy left behind")
	}
	h.egress.mu.Lock()
	invalidated := slices.Contains(h.egress.invalidated, "inst-1")
	h.egress.mu.Unlock()
	if !invalidated {
		t.Fatal("egress caches not invalidated")
	}

	// The terminal record outlives the actor until console has seen the end.
	ctx := context.Background()
	h.g.reconcile(ctx, []*devboxv1.InstanceSummary{{InstanceId: "inst-1", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING}})
	if rec, _ := h.g.loadRecord(ctx, "inst-1"); rec == nil || rec.Status != devboxv1.InstanceStatus_INSTANCE_STATUS_CANCELLED.String() {
		t.Fatalf("record = %+v", rec)
	}
	h.g.reconcile(ctx, []*devboxv1.InstanceSummary{{InstanceId: "inst-1", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_CANCELLED}})
	if rec, _ := h.g.loadRecord(ctx, "inst-1"); rec != nil {
		t.Fatalf("record not collected: %+v", rec)
	}
}

func TestRegistrationReconcilesAndHeartbeats(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")

	// A second gateway process over the same records and Substrate adopts the running instance.
	g2, err := New(h.g.cfg, h.g.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer g2.Shutdown()
	h.ingest.mu.Lock()
	h.ingest.register = &devboxv1.RegisterGatewayResponse{ClusterId: "cluster-9", HeartbeatIntervalSeconds: 1, Instances: []*devboxv1.InstanceSummary{
		{InstanceId: "inst-1", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING, LeaseGeneration: 3,
			Leases: []*devboxv1.Lease{{Kind: devboxv1.LeaseKind_LEASE_KIND_VIEWER}}},
		{InstanceId: "ghost", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING},
	}}
	h.ingest.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go g2.runIngest(ctx)

	h.eventually("adopted", func() bool {
		inst := g2.get("inst-1")
		return inst != nil && inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING && inst.forwarder() != nil
	})
	if g2.cluster() != "cluster-9" {
		t.Fatalf("cluster = %s", g2.cluster())
	}
	if inst := g2.get("inst-1"); inst.leaseGen != 3 {
		t.Fatalf("lease generation = %d", inst.leaseGen)
	}
	h.eventually("ghost reported failed", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		for _, s := range h.ingest.statuses {
			if s.GetInstanceId() == "ghost" && s.GetStatus() == devboxv1.InstanceStatus_INSTANCE_STATUS_FAILED {
				return true
			}
		}
		return false
	})
	h.eventually("heartbeat", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		for _, hb := range h.ingest.heartbeat {
			if len(hb.GetInstances()) == 1 && hb.GetInstances()[0].GetInstanceId() == "inst-1" {
				return true
			}
		}
		return false
	})
}

func TestEndpointsScopeWorkbenchMCPToTheInstance(t *testing.T) {
	g := &Gateway{cfg: Config{WorkbenchMCPURL: "https://console.example.com/mcp/workbench/"}}
	if got := g.endpoints("inst-1", "wb-1").GetWorkbenchMcpUrl(); got != "https://console.example.com/mcp/workbench/devboxes/inst-1" {
		t.Fatalf("workbench mcp = %q", got)
	}
	if got := g.endpoints("inst-1", "").GetWorkbenchMcpUrl(); got != "" {
		t.Fatalf("workbench mcp without a workbench = %q", got)
	}
	if got := g.endpoints("", "wb-1").GetWorkbenchMcpUrl(); got != "" {
		t.Fatalf("workbench mcp without an instance = %q", got)
	}
}

// A checkpoint cut off by its deadline leaves the actor SUSPENDING; the instance is recorded suspended and the next
// resume finishes the suspend instead of failing "AssignWorker prerequisite not met (got: ACTOR_STATE_SUSPENDING)".
func TestResumeAfterASuspendCutOffMidway(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	h.ate.FailSuspend = status.Error(codes.DeadlineExceeded, "workflow failed at step CallAteletSuspend: while calling atelet Checkpoint: context deadline exceeded")
	h.ate.FailSuspendTimes = 1

	req := &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}
	resp, err := h.g.SuspendInstance(context.Background(), req)
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("suspend = %v, %v", resp, err)
	}
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_SUSPENDING {
		t.Fatalf("actor state = %s", got)
	}

	resp, err = h.g.ResumeInstance(context.Background(), req)
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("resume = %v, %v", resp, err)
	}
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatalf("actor state = %s", got)
	}
}

// Console calls SuspendInstance with a 30s deadline, shorter than a prepare, drain and memory checkpoint can take;
// the suspend carries on past it rather than abandoning the checkpoint midway.
func TestSuspendOutlivesTheCallersDeadline(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	// substrate is busy for the first attempts (backing off 5+10+20+40ms)
	h.ate.FailSuspend = status.Error(codes.Aborted, "another operation is in progress for this actor")
	h.ate.FailSuspendTimes = 4

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	resp, err := h.g.SuspendInstance(ctx, &devboxv1.InstanceActionRequest{InstanceId: "inst-1"})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("an impatient suspend = %v, %v", resp, err)
	}
	h.eventually("the suspend to land", func() bool {
		return h.ate.State(testAtespace, "dbx-inst-1") == ateapi.ActorState_ACTOR_STATE_SUSPENDED &&
			slices.Contains(h.ingest.statusList(), "SUSPENDED")
	})
}

func TestResumeAnswersBeforeTheCallersDeadline(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	h.ate.FailResume = status.Error(codes.Unavailable, "worker gone")
	h.ate.FailResumeTimes = 1 << 20

	deadline := time.Now().Add(time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	_, err := h.g.ResumeInstance(ctx, &devboxv1.InstanceActionRequest{InstanceId: "inst-1"})
	if reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_STARTING {
		t.Fatalf("resume = %v", err)
	}
	if left := time.Until(deadline); left < 50*time.Millisecond {
		t.Fatalf("answered %s before the deadline, too late to make it back through a proxy", left)
	}
}

// Calls through the KAS tunnel carry console's deadline as metadata, not as a context deadline: the gateway answers
// by it, and the wake carries on.
func TestResumeAnswersByTheTimeoutKASForwards(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	h.ate.FailResume = status.Error(codes.Unavailable, "worker gone")
	h.ate.FailResumeTimes = 1 << 20

	start := time.Now()
	md := metadata.Pairs(devboxv1.TimeoutMetadataKey, "1000")
	ctx := withReplyBy(metadata.NewIncomingContext(context.Background(), md), start)
	_, err := h.g.ResumeInstance(ctx, &devboxv1.InstanceActionRequest{InstanceId: "inst-1"})
	if reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_STARTING {
		t.Fatalf("resume = %v", err)
	}
	if took := time.Since(start); took > 950*time.Millisecond {
		t.Fatalf("answered after %s, too late for a 1s timeout", took)
	}
	if ctx.Err() != nil {
		t.Fatal("the forwarded timeout must not cancel the call's context")
	}
}

func TestReplyByIgnoresMissingAndMalformedTimeouts(t *testing.T) {
	for _, md := range []metadata.MD{nil, metadata.Pairs(devboxv1.TimeoutMetadataKey, "soon"), metadata.Pairs(devboxv1.TimeoutMetadataKey, "-5")} {
		ctx := withReplyBy(metadata.NewIncomingContext(context.Background(), md), time.Now())
		if _, ok := replyBy(ctx); ok {
			t.Fatalf("metadata %v set a reply deadline", md)
		}
	}

	now := time.Now()
	huge := withReplyBy(metadata.NewIncomingContext(context.Background(), metadata.Pairs(devboxv1.TimeoutMetadataKey, "9223372036854775807")), now)
	if at, ok := replyBy(huge); !ok || !at.Equal(now.Add(maxReplyBy)) {
		t.Fatalf("an overflowing timeout must be capped at %s, got %v", maxReplyBy, at)
	}
}

// A server built with ServerOptions hands its handlers the timeout KAS forwards. An unknown method goes through the
// stream interceptors to UnknownServiceHandler, which is enough to see what the chain put in the context.
func TestServerOptionsInstallReplyBy(t *testing.T) {
	seen := make(chan bool, 1)
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(append(ServerOptions(), grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		_, ok := replyBy(stream.Context())
		seen <- ok
		return status.Error(codes.Unimplemented, "test")
	}))...)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := metadata.AppendToOutgoingContext(context.Background(), devboxv1.TimeoutMetadataKey, "5000")
	_ = conn.Invoke(ctx, "/test.Unknown/Call", &emptypb.Empty{}, &emptypb.Empty{})
	if !<-seen {
		t.Fatal("the handler didn't see the reply-by the server options should set")
	}
}

// A call that has to wait for an operation in flight (here provisioning) answers that the instance is starting
// before console gives up, rather than holding the call until the operation ends.
func TestRunningAnswersStartingWhileAnOperationRuns(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	inst := h.g.get("inst-1")
	inst.mu.Lock()
	inst.rec.Status = devboxv1.InstanceStatus_INSTANCE_STATUS_PROVISIONING.String()
	inst.mu.Unlock()
	inst.op.Lock()
	defer inst.op.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	_, _, err := h.g.running(ctx, "inst-1", true)
	if reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_STARTING {
		t.Fatalf("running = %v", err)
	}
	if took := time.Since(start); took > 950*time.Millisecond {
		t.Fatalf("answered after %s", took)
	}
}

func TestResumeOutlivesTheCallersDeadline(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}); err != nil {
		t.Fatal(err)
	}
	// a slow restore: substrate is unavailable for the first attempts (backing off 5+10+20+40ms)
	h.ate.FailResume = status.Error(codes.Unavailable, "worker gone")
	h.ate.FailResumeTimes = 4

	req := &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := h.g.ResumeInstance(ctx, req)
	if status.Code(err) != codes.Unavailable || reasonOf(err) != devboxv1.ErrorReason_ERROR_REASON_INSTANCE_STARTING {
		t.Fatalf("an impatient resume = %v", err)
	}
	// a second caller joins the wake in flight rather than starting another
	resp, err := h.g.ResumeInstance(context.Background(), req)
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("joined resume = %v, %v", resp, err)
	}
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_RUNNING {
		t.Fatalf("actor state = %s", got)
	}
	if inits, _, _, _ := h.daemon.snapshot(); inits != 2 {
		t.Fatalf("the daemon should be initialized once per wake, got %d inits", inits)
	}
}

func TestZeroFSHomes(t *testing.T) {
	h := newHarness(t, nil)
	runner := h.g.deps.Runners.(StaticRunners)[testRunner]
	home := Home{Storage: v1alpha1.DevboxHomeZeroFS, Class: "devbox-zerofs", Bytes: 20 << 30, Seed: "golden.tmpl-r2-uid"}
	runner.Home = home
	runner.Revisions[2] = RunnerRevision{Template: "tmpl-r2", GoldenTag: "golden-r2", Home: home}
	// The JuiceFS seed client must never see a ZeroFS volume; the ZeroFS driver seeds the home.
	seeds := &fakeHomes{failErr: errors.New("not a JuiceFS volume")}
	zerofs := &fakeHomes{}
	h.g.deps.Seeds = seeds
	h.g.deps.Homes = map[v1alpha1.DevboxHomeStorage]homes.Driver{v1alpha1.DevboxHomeJuiceFS: seeds, v1alpha1.DevboxHomeZeroFS: zerofs}
	h.ate.ExternalHomes = true
	ctx := context.Background()

	h.running("inst-1")
	ref := actors.Ref{Atespace: testAtespace, Name: "dbx-inst-1"}
	actor, err := h.g.deps.Actors.GetActor(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if actor.GetSourceTag() != nil || !h.ate.Preview(ref.Atespace, ref.Name) {
		t.Fatalf("the actor must take the template's golden tag with the preview header: source %v", actor.GetSourceTag())
	}
	zerofs.mu.Lock()
	seeded := maps.Clone(zerofs.seeded)
	zerofs.mu.Unlock()
	if want := map[string]string{"substrate-" + actor.GetMetadata().GetUid() + "-home": home.Seed}; !maps.Equal(seeded, want) {
		t.Fatalf("ZeroFS homes seeded = %v, want %v", seeded, want)
	}

	// As after a restart whose adopt couldn't read the runner.
	inst := h.g.get("inst-1")
	inst.mu.Lock()
	inst.runner = nil
	inst.mu.Unlock()
	if _, err := h.g.SnapshotInstance(ctx, &devboxv1.SnapshotInstanceRequest{InstanceId: "inst-1", SnapshotId: "snap-1"}); err != nil {
		t.Fatal(err)
	}
	var report *devboxv1.ReportSnapshotRequest
	h.eventually("snapshot", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		for _, r := range h.ingest.snapshots {
			if r.GetSnapshotId() == "snap-1" {
				report = r
			}
		}
		return report != nil
	})
	if report.GetState() != devboxv1.SnapshotState_SNAPSHOT_STATE_SUCCEEDED {
		t.Fatalf("snapshot report = %v", report)
	}
	seeds.mu.Lock()
	saved := len(seeds.saved)
	seeds.mu.Unlock()
	if saved != 0 {
		t.Fatalf("a ZeroFS home was saved as a JuiceFS seed: %v", seeds.saved)
	}

	_, err = h.g.StartFromSnapshot(ctx, &devboxv1.StartFromSnapshotRequest{
		Instance: &devboxv1.CreateInstanceRequest{InstanceId: "inst-2", RunnerName: testRunner},
		Snapshot: &devboxv1.SnapshotRef{SnapshotId: "snap-1", Tag: testAtespace + "/snap-snap-1", TemplateRevision: 2},
	})
	if status.Code(err) != codes.Unimplemented || !strings.Contains(err.Error(), "ZeroFS") {
		t.Fatalf("StartFromSnapshot = %v, want Unimplemented for ZeroFS homes", err)
	}
}

func TestAntigravitySnapshotRestore(t *testing.T) {
	automatic, pinned := "", "1.5.30"
	for _, tc := range []struct {
		name                 string
		from, to             *string
		imageChanged, reject bool
	}{
		{"added", nil, &automatic, false, true},
		{"removed", &automatic, nil, false, true},
		{"changed pin", &automatic, &pinned, false, true},
		{"changed image", &automatic, &automatic, true, true},
		{"matching installation", &pinned, &pinned, false, false},
		{"other agents", nil, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			runner := h.g.deps.Runners.(StaticRunners)[testRunner]
			obj := &v1alpha1.DevboxRunner{}
			obj.Status.Revisions = []v1alpha1.DevboxRevision{
				{Revision: 2, Name: "tmpl-r2", Image: "original", AgyAdapterPin: tc.to},
				{Revision: 1, Name: "tmpl-r1", Image: "original", AgyAdapterPin: tc.from},
			}
			if tc.imageChanged {
				obj.Status.Revisions[0].Image = "replacement"
			}
			runner.Revisions = RunnerFromCRD(obj).Revisions
			_, err := h.g.StartFromSnapshot(t.Context(), &devboxv1.StartFromSnapshotRequest{
				Instance: &devboxv1.CreateInstanceRequest{InstanceId: "restore", RunnerName: testRunner},
				Snapshot: &devboxv1.SnapshotRef{SnapshotId: "old", Tag: testAtespace + "/snap-old", TemplateRevision: 1},
			})
			if tc.reject {
				if status.Code(err) != codes.FailedPrecondition || h.g.get("restore") != nil {
					t.Fatalf("expected rejection before provisioning, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAntigravityPersonalSnapshot(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	inst := h.g.get("inst-1")
	for _, mode := range []devboxv1.BillingMode{devboxv1.BillingMode_BILLING_MODE_API_KEY, devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION} {
		inst.updateRequest(func(req *devboxv1.CreateInstanceRequest) {
			req.Agents = []*devboxv1.AgentLaunch{{Agent: devboxv1.AgentType_AGENT_TYPE_AGY, Billing: mode}}
		})
		_, err := h.g.SnapshotInstance(t.Context(), &devboxv1.SnapshotInstanceRequest{InstanceId: "inst-1", SnapshotId: "private"})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("personal mode %s snapshot: %v", mode, err)
		}
	}
}

func TestManagedSnapshotRepositoryScope(t *testing.T) {
	const repo = "https://git.example/team/task.git"
	const other = "https://git.example/team/other.git"
	req := &devboxv1.CreateInstanceRequest{
		AllowedRepositories: []string{repo},
		Repositories:        []*devboxv1.RepositorySpec{{Url: repo}},
	}
	runner := &Runner{Repositories: []string{repo}}
	source := &startSource{snapshot: &devboxv1.SnapshotRef{RepositoryScope: "git@git.example:team/task.git"}}
	if got := repositoryScope(req, runner, source); got != repo {
		t.Fatalf("matching snapshot scope = %q", got)
	}
	for _, scope := range []string{"", other} {
		source.snapshot.RepositoryScope = scope
		if got := repositoryScope(req, runner, source); got != "" {
			t.Fatalf("accepted snapshot scope %q", scope)
		}
	}
	runner.Repositories = append(runner.Repositories, other)
	if got := repositoryScope(req, runner, nil); got != "" {
		t.Fatal("accepted out-of-scope template preclone")
	}
}

func TestWideningScopePermanentlyDisqualifiesSnapshots(t *testing.T) {
	h := newHarness(t, nil)
	const repo = "https://git.example/team/task.git"
	rec := Record{InstanceID: "scoped", RepositoryScope: repo}
	rec.setRequest(&devboxv1.CreateInstanceRequest{InstanceId: rec.InstanceID, AllowedRepositories: []string{repo}})
	inst := newInstance(rec)
	for _, allowed := range [][]string{{repo, "https://git.example/team/other.git"}, {repo}} {
		if err := h.g.updateRepositoryAllowlist(context.Background(), inst, allowed); err != nil {
			t.Fatal(err)
		}
	}
	// A status report that started before the allowlist change can arrive late.
	if err := h.g.persist(context.Background(), &rec); err != nil {
		t.Fatal(err)
	}
	saved, err := h.g.loadRecord(context.Background(), inst.ID)
	if err != nil || saved == nil || saved.RepositoryScope != "" {
		t.Fatalf("expected durably cleared scope, got %+v, %v", saved, err)
	}
}
