package agents

import (
	"context"
	"testing"
	"time"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// idleThread starts thread t1 and waits for its first turn to end with nothing busy.
func idleThread(t *testing.T) (*harnessT, *devboxv1.Session) {
	t.Helper()
	h := newManager(t, 4)
	s := h.create(t, "t1")
	h.prompt(t, s, "p1", "slow:0")
	eventually(t, "turn end", func() bool {
		return len(h.m.BusyReasons(time.Now())) == 0 && contains(h.agentText(s.GetSessionId()), "slept 0")
	})
	return h, s
}

// asyncTask applies an async task update to the thread's session the way claude-agent-acp reports it.
func asyncTask(h *harnessT, s *devboxv1.Session, update, id, taskType, state string) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	h.m.applyStateLocked(h.m.sessions[s.GetSessionId()], acp.Change{Kind: acp.ChangeState, StateKind: acp.StateAsyncTask,
		Payload: acp.Object{"sessionUpdate": update, "asyncTaskId": id, "taskType": taskType, "description": "Monitor: CI checks", "state": state}})
	h.m.flushLocked()
}

// age moves a session's clocks back by d: its task sightings and its activity.
func age(h *harnessT, s *devboxv1.Session, d time.Duration) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	sess := h.m.sessions[s.GetSessionId()]
	for id, seen := range sess.taskSeen {
		sess.taskSeen[id] = seen.Add(-d)
	}
	sess.lastActivity = sess.lastActivity.Add(-d)
}

func busy(h *harnessT) []devboxv1.BusyReasonKind {
	var out []devboxv1.BusyReasonKind
	for _, r := range h.m.BusyReasons(time.Now()) {
		out = append(out, r.GetKind())
	}
	return out
}

// lastRow is the last thread row emitted for t1, which is what console has.
func lastRow(h *harnessT) *devboxv1.Session {
	var row *devboxv1.Session
	for _, ev := range h.rec.snapshot() {
		if ev.GetSession().GetThreadId() == "t1" {
			row = ev.GetSession()
		}
	}
	return row
}

func TestAsyncTaskWithoutAnEndExpires(t *testing.T) {
	h, s := idleThread(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "mon-1", "monitor", "running")
	if len(busy(h)) != 1 {
		t.Fatalf("a fresh task isn't busy: %v", busy(h))
	}

	age(h, s, asyncTaskMax-time.Minute)
	h.m.settleQuiet()
	if len(busy(h)) != 1 {
		t.Fatalf("a task within asyncTaskMax expired: %v", busy(h))
	}
	// a running update proves it alive again
	asyncTask(h, s, acp.AsyncTaskStateUpdate, "mon-1", "monitor", "running")
	age(h, s, asyncTaskMax-time.Minute)
	h.m.settleQuiet()
	if len(busy(h)) != 1 {
		t.Fatalf("a task seen again recently expired: %v", busy(h))
	}

	age(h, s, 2*time.Minute)
	h.m.settleQuiet()
	if got := busy(h); len(got) != 0 {
		t.Fatalf("a task unreported for asyncTaskMax still keeps the box awake: %v", got)
	}
	h.m.Flush()
	if lastRow(h).GetForeground().GetBackgroundWork() != nil {
		t.Fatalf("console still has the expired task: %v", lastRow(h).GetForeground().GetBackgroundWork())
	}
}

func TestAutonomousTurnWithoutAnEndEndsAfterQuiet(t *testing.T) {
	h, s := idleThread(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "turn-1", "turn", "running")
	if h.thread("t1").GetForeground().GetState() != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		t.Fatal("the agent's own turn doesn't run the thread")
	}

	age(h, s, agentTurnQuiet-time.Minute)
	h.m.settleQuiet()
	if h.thread("t1").GetForeground().GetState() != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		t.Fatal("the agent's own turn ended before agentTurnQuiet")
	}

	age(h, s, 2*time.Minute)
	h.m.settleQuiet()
	if st := h.thread("t1").GetForeground().GetState(); st != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE {
		t.Fatalf("a quiet turn the agent never ended still runs: %v", st)
	}
	if got := busy(h); len(got) != 0 {
		t.Fatalf("still busy: %v", got)
	}
}

func TestAgentExitReemitsTheRowWithoutItsTasks(t *testing.T) {
	h, s := idleThread(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "mon-1", "monitor", "running")
	h.m.Flush()
	if lastRow(h).GetForeground().GetBackgroundWork() == nil {
		t.Fatal("setup: the emitted row has no background work")
	}

	h.m.mu.Lock()
	h.m.detachSessionsLocked(claude)
	h.m.mu.Unlock()
	h.m.Flush()
	if len(busy(h)) != 0 {
		t.Fatalf("busy after the agent exited: %v", busy(h))
	}
	if lastRow(h).GetForeground().GetBackgroundWork() != nil {
		t.Fatal("console still shows the dead process's task running: the row wasn't emitted again")
	}
}

func TestReopenedThreadDoesNotResurrectItsTasks(t *testing.T) {
	h, s := idleThread(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "mon-1", "monitor", "running")
	if _, err := h.m.CloseThread(context.Background(), &devboxv1.ThreadRef{ThreadId: "t1"}); err != nil {
		t.Fatal(err)
	}
	h.m.mu.Lock()
	c, th := h.m.conns[claude], h.m.threads["t1"]
	h.m.mu.Unlock()
	if err := h.m.ensureAttached(context.Background(), c, th, false); err != nil {
		t.Fatalf("reattach: %v", err)
	}
	if got := busy(h); len(got) != 0 {
		t.Fatalf("the reopened thread reports its closed session's task: %v", got)
	}
	if h.thread("t1").GetForeground().GetBackgroundWork() != nil {
		t.Fatal("the reopened thread's row shows the closed session's task")
	}
}

// An idle compaction is a turn the adapter starts on its own: a compaction tool call, its completion, then an update
// that carries only the compaction's stats, no status (as claude-agent-acp 0.112 reports it). It keeps the box awake
// without running the thread, and that last update must not reopen the finished call, or the box stays awake until
// inferredTurnMax.
func TestIdleCompactionEndsAfterQuiet(t *testing.T) {
	h, s := idleThread(t)
	apply := func(u acp.Object) {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		h.m.applyUpdateLocked(h.m.conns[claude], s.GetSessionId(), u)
		h.m.flushLocked()
	}
	compaction := acp.Object{"jetbrains": map[string]any{"air": map[string]any{"version": 1, "contextCompaction": map[string]any{"version": 1}}}}
	apply(acp.Object{"sessionUpdate": "tool_call", "toolCallId": "compact-1", "title": "Compact conversation", "kind": "think", "status": "in_progress", "_meta": compaction})
	// the agent's housekeeping, not work on the thread: idle, but the box stays awake while it runs
	if st := h.thread("t1").GetForeground().GetState(); st != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE {
		t.Fatalf("an idle compaction runs the thread: %v", st)
	}
	if got := busy(h); len(got) != 1 || got[0] != devboxv1.BusyReasonKind_BUSY_REASON_KIND_AGENT_TURN {
		t.Fatalf("an idle compaction doesn't keep the box awake: %v", got)
	}
	apply(acp.Object{"sessionUpdate": "usage_update", "size": 1000000, "used": 337919})
	apply(acp.Object{"sessionUpdate": "tool_call_update", "toolCallId": "compact-1", "status": "completed"})
	apply(acp.Object{"sessionUpdate": "tool_call_update", "toolCallId": "compact-1", "_meta": acp.Object{"jetbrains": map[string]any{"air": map[string]any{
		"contextCompaction": map[string]any{"version": 1, "trigger": "idle", "preTokens": 337919, "postTokens": 12358, "durationMs": 54902}}}}})
	apply(acp.Object{"sessionUpdate": "usage_update", "size": 1000000, "used": 12358})

	age(h, s, inferredTurnQuiet+time.Second)
	h.m.settleQuiet()
	if st := h.thread("t1").GetForeground().GetState(); st != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE {
		t.Fatalf("a finished compaction still runs the thread after the quiet spell: %v", st)
	}
	if got := busy(h); len(got) != 0 {
		t.Fatalf("still busy: %v", got)
	}
}

// claude-agent-acp ends the task of a turn it started on its own when a prompt of ours folds into that turn: the
// prompt's turn goes on, so the thread must keep reading as running until session/prompt returns.
func TestPromptFoldedIntoAutonomousTurnKeepsRunning(t *testing.T) {
	h, s := idleThread(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "turn-1", "turn", "running")
	h.prompt(t, s, "p2", "slow:1500")
	eventually(t, "prompt turn", func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return promptTurnRunning(h.m.sessions[s.GetSessionId()])
	})

	asyncTask(h, s, acp.AsyncTaskStateUpdate, "turn-1", "turn", "completed")
	h.m.Flush()
	if st := lastRow(h).GetForeground().GetState(); st != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		t.Fatalf("console has the thread %v while its prompt runs", st)
	}

	eventually(t, "turn end", func() bool { return contains(h.agentText(s.GetSessionId()), "slept 1500") })
	eventually(t, "idle row", func() bool {
		h.m.Flush()
		return lastRow(h).GetForeground().GetState() == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE
	})
}

// Whatever sets a thread's session idle mid-turn, the row console gets reads running while a prompt is in flight.
func TestRowRunsWhilePromptInFlight(t *testing.T) {
	h, s := idleThread(t)
	h.prompt(t, s, "p2", "slow:1500")
	eventually(t, "prompt turn", func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return promptTurnRunning(h.m.sessions[s.GetSessionId()])
	})

	h.m.mu.Lock()
	h.m.setForegroundLocked(h.m.sessions[s.GetSessionId()], &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, StopReason: "end_turn"})
	h.m.mu.Unlock()
	h.m.Flush()
	if st := lastRow(h).GetForeground().GetState(); st != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		t.Fatalf("console has the thread %v while its prompt runs", st)
	}
	h.m.mu.Lock()
	agg := h.m.aggregateLocked()
	h.m.mu.Unlock()
	if agg.GetForeground() != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		t.Fatalf("the aggregate is %v while a prompt runs", agg.GetForeground())
	}
}
