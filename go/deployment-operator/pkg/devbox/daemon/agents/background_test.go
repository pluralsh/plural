package agents

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// gatedWorktrees holds every thread's worktrees until release, failing them with fail when it's set.
type gatedWorktrees struct {
	mu      sync.Mutex
	home    string
	release chan struct{}
	fail    error
}

func (g *gatedWorktrees) options(o *Options) {
	g.home = o.Home
	o.Checkouts = func() []*devboxv1.Checkout {
		return []*devboxv1.Checkout{{Name: "api", Path: filepath.Join(g.home, "api")}}
	}
	o.Worktrees = func(id string, _ []string) (string, error) {
		<-g.release
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.fail != nil {
			return "", g.fail
		}
		return filepath.Join(g.home, ".threads", id, "api"), nil
	}
}

func backgroundCreate(id, promptID, msg string) *devboxv1.CreateThreadRequest {
	return &devboxv1.CreateThreadRequest{
		InstanceId: instance, ThreadId: id, Agent: claude, Title: id, Background: true, Prompt: text(msg), PromptId: promptID,
	}
}

func TestBackgroundCreateAnswersBeforeTheSessionAndRunsTheFirstPrompt(t *testing.T) {
	g := &gatedWorktrees{release: make(chan struct{})}
	h := newManagerWith(t, 4, devboxv1.BillingMode_BILLING_MODE_PROXY, g.options)

	row, err := h.m.CreateThread(context.Background(), backgroundCreate("t1", "p1", "hello"))
	if err != nil {
		t.Fatal(err)
	}
	// answered while the worktrees are still held: no session, the first prompt queued, shown as running
	if row.GetSessionId() != "" || len(row.GetQueuedPrompts()) != 1 || row.GetQueuedPrompts()[0].GetPromptId() != "p1" ||
		row.GetForeground().GetState() != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		t.Fatalf("row while starting: %v", row)
	}
	if row.GetCwd() != filepath.Join(g.home, ".threads", "t1", "api") {
		t.Fatalf("planned cwd %q", row.GetCwd())
	}

	// a resend of the same create doesn't queue the prompt twice, and a prompt sent meanwhile queues behind it
	if _, err := h.m.CreateThread(context.Background(), backgroundCreate("t1", "p1", "hello")); err != nil {
		t.Fatal(err)
	}
	resp, err := h.m.Prompt(context.Background(), &devboxv1.PromptRequest{
		Thread: &devboxv1.ThreadRef{InstanceId: instance, ThreadId: "t1"}, PromptId: "p2", Content: text("again")})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetDisposition() != devboxv1.PromptDisposition_PROMPT_DISPOSITION_QUEUED {
		t.Fatalf("prompt to a starting thread: %v", resp.GetDisposition())
	}
	if got := h.thread("t1").GetQueuedPrompts(); len(got) != 2 {
		t.Fatalf("queue while starting: %v", got)
	}
	if n := len(h.calls(t, acp.MethodSessionNew)); n != 0 {
		t.Fatalf("session/new ran before the worktrees: %d", n)
	}

	close(g.release)
	eventually(t, "both prompts ran", func() bool {
		s := h.thread("t1")
		return s.GetSessionId() != "" && len(s.GetQueuedPrompts()) == 0 &&
			contains(h.agentText(s.GetSessionId()), "echo:hello") && contains(h.agentText(s.GetSessionId()), "echo:again")
	})
	if n := len(h.calls(t, acp.MethodSessionPrompt)); n != 2 {
		t.Fatalf("session/prompt calls: %d", n)
	}
}

func TestBackgroundStartFailureIsReportedAndRetriedByTheNextPrompt(t *testing.T) {
	g := &gatedWorktrees{release: make(chan struct{}), fail: errors.New("no space left on device")}
	close(g.release)
	h := newManagerWith(t, 4, devboxv1.BillingMode_BILLING_MODE_PROXY, g.options)

	if _, err := h.m.CreateThread(context.Background(), backgroundCreate("t1", "p1", "hello")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the failure", func() bool {
		fg := h.thread("t1").GetForeground()
		return fg.GetState() == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE && fg.GetError() != nil
	})
	// the prompt stays queued, so it isn't lost with the start
	if got := h.thread("t1").GetQueuedPrompts(); len(got) != 1 {
		t.Fatalf("queue after a failed start: %v", got)
	}

	g.mu.Lock()
	g.fail = nil
	g.mu.Unlock()
	if _, err := h.m.Prompt(context.Background(), &devboxv1.PromptRequest{
		Thread: &devboxv1.ThreadRef{InstanceId: instance, ThreadId: "t1"}, PromptId: "p2", Content: text("again")}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the retried start ran both prompts", func() bool {
		s := h.thread("t1")
		return s.GetSessionId() != "" && s.GetForeground().GetError() == nil &&
			contains(h.agentText(s.GetSessionId()), "echo:hello") && contains(h.agentText(s.GetSessionId()), "echo:again")
	})
}

func TestBackgroundStartOfADeletedThreadLeavesNoSession(t *testing.T) {
	g := &gatedWorktrees{release: make(chan struct{})}
	h := newManagerWith(t, 4, devboxv1.BillingMode_BILLING_MODE_PROXY, g.options)

	if _, err := h.m.CreateThread(context.Background(), backgroundCreate("t1", "p1", "hello")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.m.DeleteThread(context.Background(), &devboxv1.ThreadRef{InstanceId: instance, ThreadId: "t1"}); err != nil {
		t.Fatal(err)
	}
	close(g.release)
	eventually(t, "the start to finish", func() bool { return len(h.calls(t, acp.MethodSessionNew)) == 1 })
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if tt := h.m.threads["t1"]; tt == nil || !tt.deleted || tt.session != nil || len(h.m.sessions) != 0 {
		t.Fatalf("deleted thread after its start: %+v, sessions %v", tt, h.m.sessions)
	}
}
