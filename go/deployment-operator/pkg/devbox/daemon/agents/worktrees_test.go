package agents

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

func TestThreadsGetTheirOwnWorktrees(t *testing.T) {
	var (
		mu      sync.Mutex
		home    string
		created = map[string][]string{}
		// whether the boot-time worktree reconcile would keep a thread's worktrees while they're being made
		knows      func(string) bool
		knownEarly = map[string]bool{}
	)
	h := newManagerWith(t, 4, devboxv1.BillingMode_BILLING_MODE_PROXY, func(o *Options) {
		home = o.Home
		o.Checkouts = func() []*devboxv1.Checkout {
			return []*devboxv1.Checkout{
				{Name: "api", Path: filepath.Join(home, "api")},
				{Name: "console", Path: filepath.Join(home, "console")},
				{Name: "console", Path: filepath.Join(home, ".threads", "old", "console"), WorktreeThreadId: "old"},
			}
		}
		o.Worktrees = func(id string, repos []string) (string, error) {
			known := knows(id)
			mu.Lock()
			created[id] = repos
			knownEarly[id] = known
			mu.Unlock()
			return filepath.Join(home, ".threads", id), nil
		}
	})
	knows = h.m.KnowsThread

	s := h.create(t, "t1")
	mu.Lock()
	got := created["t1"]
	early := knownEarly["t1"]
	mu.Unlock()
	if !early || !h.m.KnowsThread("t1") || h.m.KnowsThread("nope") {
		t.Fatalf("KnowsThread: while creating %v, after %v, unknown id %v", early, h.m.KnowsThread("t1"), h.m.KnowsThread("nope"))
	}
	if !slices.Equal(got, []string{"api", "console"}) {
		t.Fatalf("t1 got worktrees of %v, want every main checkout", got)
	}
	if !slices.Equal(s.GetWorktreeRepos(), []string{"api", "console"}) || s.GetCwd() != filepath.Join(home, ".threads", "t1") {
		t.Fatalf("t1 runs in %q with worktrees %v", s.GetCwd(), s.GetWorktreeRepos())
	}

	pinned, err := h.m.CreateThread(context.Background(), &devboxv1.CreateThreadRequest{InstanceId: instance, ThreadId: "t2", Agent: claude, Cwd: "~/console"})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	_, made := created["t2"]
	mu.Unlock()
	if made || pinned.GetCwd() != filepath.Join(home, "console") || len(pinned.GetWorktreeRepos()) != 0 {
		t.Fatalf("a thread given a directory got worktrees: cwd %q, worktrees %v", pinned.GetCwd(), pinned.GetWorktreeRepos())
	}

	mention := `look at <plrl-devbox-file path="` + filepath.Join(home, "console", "lib") + `/"></plrl-devbox-file> and ` +
		`<plrl-devbox-file path="` + filepath.Join(home, "notes.md") + `"></plrl-devbox-file>`
	link := "file://" + filepath.Join(home, "api", "main.go")
	_, err = h.m.Prompt(context.Background(), &devboxv1.PromptRequest{
		Thread: &devboxv1.ThreadRef{InstanceId: instance, ThreadId: "t1", SessionId: s.GetSessionId()}, PromptId: "p1",
		Content: []*devboxv1.ContentBlock{
			{Block: &devboxv1.ContentBlock_Text{Text: &devboxv1.TextContent{Text: mention}}},
			{Block: &devboxv1.ContentBlock_ResourceLink{ResourceLink: &devboxv1.ResourceLink{Uri: link, Name: "main.go"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the prompt", func() bool { return len(h.calls(t, acp.MethodSessionPrompt)) == 1 })
	sent, _ := json.Marshal(h.calls(t, acp.MethodSessionPrompt)[0]["prompt"])
	for _, want := range []string{
		filepath.Join(home, ".threads", "t1", "console", "lib") + `/`,
		"file://" + filepath.Join(home, ".threads", "t1", "api", "main.go"),
		filepath.Join(home, "notes.md"),
	} {
		if !strings.Contains(string(sent), want) {
			t.Fatalf("prompt sent to the agent lacks %s: %s", want, sent)
		}
	}
	if strings.Contains(string(sent), filepath.Join(home, "console", "lib")) {
		t.Fatalf("prompt still points at the main checkout: %s", sent)
	}

	eventually(t, "idle", func() bool { return h.idle("t1") })
	msg := h.entities(s.GetSessionId())["ENTITY_TYPE_USER_MESSAGE/prompt-p1"]
	if msg == nil || msg.GetMessage().GetContent()[0].GetText().GetText() != mention {
		t.Fatalf("the stored message isn't what the user wrote: %v", msg)
	}
}

func TestListPlansAttributesPlansToTheirThread(t *testing.T) {
	var home string
	h := newManagerWith(t, 4, devboxv1.BillingMode_BILLING_MODE_PROXY, func(o *Options) { home = o.Home })
	a, b := h.create(t, "a"), h.create(t, "b")

	// a shared plan directory: only the thread whose tool call touched a plan owns it
	shared := filepath.Join(home, ".claude", "plans")
	mine, theirs, stray := filepath.Join(shared, "mine.md"), filepath.Join(shared, "theirs.md"), filepath.Join(shared, "stray.md")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{mine: "# Mine", theirs: "# Theirs", stray: "# Nobody's"} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// a thread's own .plans needs no tool call
	own := filepath.Join(home, ".threads", "b", ".plans")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "own.md"), []byte("# Own"), 0o644); err != nil {
		t.Fatal(err)
	}

	h.m.mu.Lock()
	for sid, path := range map[string]string{a.GetSessionId(): mine, b.GetSessionId(): theirs} {
		h.m.sessions[sid].store.Apply(acp.Change{
			Kind: acp.ChangePatch, SessionID: sid, EntityType: devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL, EntityID: "call-" + sid,
			Patch: acp.Object{"locations": []any{map[string]any{"path": path}}},
		}, time.Now())
	}
	h.m.mu.Unlock()

	owners := func(threadID string) map[string]string {
		resp, err := h.m.ListPlans(context.Background(), &devboxv1.ListPlansRequest{ThreadId: threadID})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, p := range resp.GetPlans() {
			out[filepath.Base(p.GetPath())] = p.GetThreadId() + ":" + p.GetTitle()
		}
		return out
	}
	all := owners("")
	want := map[string]string{"mine.md": "a:Mine", "theirs.md": "b:Theirs", "own.md": "b:Own"}
	if !maps.Equal(all, want) {
		t.Fatalf("all plans %v, want %v (stray.md belongs to no thread)", all, want)
	}
	if got := owners("a"); !maps.Equal(got, map[string]string{"mine.md": "a:Mine"}) {
		t.Fatalf("thread a's plans %v", got)
	}
}

func TestListPlansSurvivesEvictionAndRestart(t *testing.T) {
	var home string
	h := newManagerWith(t, 4, devboxv1.BillingMode_BILLING_MODE_PROXY, func(o *Options) { home = o.Home })
	a := h.create(t, "a")
	plan := filepath.Join(home, ".claude", "plans", "kept.md")
	if err := os.MkdirAll(filepath.Dir(plan), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plan, []byte("# Kept"), 0o644); err != nil {
		t.Fatal(err)
	}

	h.m.mu.Lock()
	sess := h.m.sessions[a.GetSessionId()]
	h.m.applyEntityLocked(sess, acp.Change{
		Kind: acp.ChangePatch, SessionID: sess.id, EntityType: devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL, EntityID: "write",
		Patch: acp.Object{"locations": []any{map[string]any{"path": plan}}},
	})
	// the store forgets the entity, as it does for old ones and after a restart
	sess.store = acp.NewStore(sess.id, sess.store.NextPosition())
	h.m.mu.Unlock()

	resp, err := h.m.ListPlans(context.Background(), &devboxv1.ListPlansRequest{ThreadId: "a"})
	if err != nil || len(resp.GetPlans()) != 1 || resp.GetPlans()[0].GetPath() != plan {
		t.Fatalf("plans %v err %v, want the one the thread wrote", resp.GetPlans(), err)
	}
}
