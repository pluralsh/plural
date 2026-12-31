package agents

import (
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// Each prompt response reports its own turn, so the session's tokens are their sum, normalized so input is every
// prompt token sent and cached the cache reads within it.
func TestTurnTokensAddUp(t *testing.T) {
	u := &devboxv1.Usage{}
	// an Anthropic-style turn: total covers the cache counters beside the uncached input
	addTurnTokens(u, acp.Object{
		"inputTokens": float64(100), "outputTokens": float64(40), "thoughtTokens": float64(10),
		"cachedReadTokens": float64(700), "cachedWriteTokens": float64(50), "totalTokens": float64(890),
	})
	// no total and no cache: it is what the parts add up to; negatives count as nothing
	addTurnTokens(u, acp.Object{"inputTokens": float64(20), "outputTokens": float64(5), "thoughtTokens": float64(-3)})

	want := &devboxv1.Usage{InputTokens: 870, OutputTokens: 45, ReasoningTokens: 10, CachedTokens: 700, TotalTokens: 915}
	if !proto.Equal(u, want) {
		t.Fatalf("usage %v, want %v", u, want)
	}
}

func TestTurnTokensNormalizeAcrossAgents(t *testing.T) {
	cases := []struct {
		name string
		turn acp.Object
		want tokens
	}{
		{
			// a turn of this very session, as claude-agent-acp reports it: the prompts and tool results it sent arrive
			// as cache writes, the history it re-sent as cache reads, and only a sliver as input
			name: "claude",
			turn: acp.Object{
				"inputTokens": float64(18), "outputTokens": float64(10427), "cachedReadTokens": float64(4519940),
				"cachedWriteTokens": float64(15978), "totalTokens": float64(4546363),
			},
			want: tokens{input: 4535936, output: 10427, cacheRead: 4519940, total: 4546363},
		},
		{
			// codex-acp passes OpenAI's counts through: input already includes the cache reads
			name: "codex",
			turn: acp.Object{
				"inputTokens": float64(120000), "outputTokens": float64(3000), "thoughtTokens": float64(800),
				"cachedReadTokens": float64(100000), "totalTokens": float64(123000),
			},
			want: tokens{input: 120000, output: 3000, reasoning: 800, cacheRead: 100000, total: 123000},
		},
		{
			// a short claude turn whose cache writes outweigh its reads is still told apart by its total
			name: "claude, writes heavier than reads",
			turn: acp.Object{
				"inputTokens": float64(5), "outputTokens": float64(900), "cachedReadTokens": float64(2000),
				"cachedWriteTokens": float64(30000), "totalTokens": float64(32905),
			},
			want: tokens{input: 32005, output: 900, cacheRead: 2000, total: 32905},
		},
		{
			// no total: cache reads beyond the input can only sit beside it
			name: "no total, anthropic-style",
			turn: acp.Object{"inputTokens": float64(10), "outputTokens": float64(50), "cachedReadTokens": float64(9000), "cachedWriteTokens": float64(100)},
			want: tokens{input: 9110, output: 50, cacheRead: 9000, total: 9160},
		},
		{
			name: "no total, openai-style",
			turn: acp.Object{"inputTokens": float64(1000), "outputTokens": float64(50), "cachedReadTokens": float64(600)},
			want: tokens{input: 1000, output: 50, cacheRead: 600, total: 1050},
		},
		{
			name: "no cache at all",
			turn: acp.Object{"inputTokens": float64(300), "outputTokens": float64(20), "totalTokens": float64(320)},
			want: tokens{input: 300, output: 20, total: 320},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := turnTokens(c.turn)
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
			if got.cacheRead > got.input {
				t.Fatalf("cache reads must be a subset of input: %+v", got)
			}
		})
	}
}

// A usage_update only knows the context window and cost, so it must not reset the tokens counted so far.
func TestUsageUpdateKeepsTokens(t *testing.T) {
	prev := &devboxv1.Usage{Used: 10, InputTokens: 120, OutputTokens: 45, ReasoningTokens: 10, CachedTokens: 750, TotalTokens: 925}
	u := usageOf(acp.Object{"used": float64(2000), "size": float64(200000), "cost": map[string]any{"amount": 1.5, "currency": "USD"}})
	carryTokens(u, prev)

	if u.GetUsed() != 2000 || u.GetSize() != 200000 || u.GetCost().GetAmount() != 1.5 {
		t.Fatalf("context and cost not taken from the update: %v", u)
	}
	if u.GetInputTokens() != 120 || u.GetOutputTokens() != 45 || u.GetReasoningTokens() != 10 || u.GetCachedTokens() != 750 || u.GetTotalTokens() != 925 {
		t.Fatalf("tokens lost across a usage_update: %v", u)
	}

	fresh := usageOf(acp.Object{"used": float64(1)})
	carryTokens(fresh, nil)
	if fresh.GetTotalTokens() != 0 {
		t.Fatalf("tokens from nowhere: %v", fresh)
	}
}

// A cold boot restores the session's usage, so its tokens keep counting up instead of starting over.
func TestUsageSurvivesARestart(t *testing.T) {
	s := &session{
		id: "s1", store: acp.NewStore("s1", 0), createdAt: time.Unix(100, 0).UTC(), lastActivity: time.Unix(100, 0).UTC(),
		usage: &devboxv1.Usage{
			Used: 2000, Size: 200000, Cost: &devboxv1.Cost{Amount: 1.5, Currency: "USD"},
			Billing: devboxv1.BillingMode_BILLING_MODE_PROXY, InputTokens: 120, OutputTokens: 45, TotalTokens: 165,
		},
	}
	got := restoreSession(persistSession(s))
	if !proto.Equal(got.usage, s.usage) {
		t.Fatalf("restored usage %v, want %v", got.usage, s.usage)
	}
	if restored := restoreSession(persistSession(&session{id: "s2", store: acp.NewStore("s2", 0)})); restored.usage != nil {
		t.Fatalf("usage from nowhere: %v", restored.usage)
	}
}

// A turn's tokens reach the thread's row, turn after turn, marked with the agent's billing even when the agent
// never sends a usage_update: unmarked usage would be charged to the workbench's proxy budget.
func TestPromptUsageAccumulatesWithBilling(t *testing.T) {
	h := newManagerBilling(t, 4, subscription)
	s := h.create(t, "t1")
	h.prompt(t, s, "p1", "hello")
	eventually(t, "first turn's tokens", func() bool { return h.thread("t1").GetUsage().GetTotalTokens() == 15 })
	h.prompt(t, s, "p2", "again")
	eventually(t, "second turn's tokens", func() bool { return h.thread("t1").GetUsage().GetTotalTokens() == 30 })

	u := h.thread("t1").GetUsage()
	if u.GetInputTokens() != 20 || u.GetOutputTokens() != 10 {
		t.Fatalf("usage %v, want 20 input and 10 output tokens", u)
	}
	if u.GetBilling() != subscription {
		t.Fatalf("billing %v, want %v", u.GetBilling(), subscription)
	}
}
