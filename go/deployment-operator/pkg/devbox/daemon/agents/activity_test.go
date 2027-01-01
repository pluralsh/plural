package agents

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// fakeProcs stands in for the /proc scan: the task ids whose processes run, and whether the scan works at all.
type fakeProcs struct {
	mu     sync.Mutex
	held   map[string]bool
	broken bool
}

func (f *fakeProcs) set(id string, running bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]bool{}
	}
	f.held[id] = running
}

func (f *fakeProcs) scan(tasks []TaskRef) (map[string][]ProcID, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken {
		return nil, false
	}
	out := map[string][]ProcID{}
	for i, t := range tasks {
		if f.held[t.ID] {
			out[t.ID] = []ProcID{{PID: 1000 + i, Start: 1}}
		}
	}
	return out, true
}

// idleThreadWithProcs is idleThread with the task process scan faked.
func idleThreadWithProcs(t *testing.T) (*harnessT, *devboxv1.Session, *fakeProcs) {
	t.Helper()
	procs := &fakeProcs{}
	h := newManagerWith(t, 4, devboxv1.BillingMode_BILLING_MODE_PROXY, func(o *Options) { o.TaskProcesses = procs.scan })
	s := h.create(t, "t1")
	h.prompt(t, s, "p1", "slow:0")
	eventually(t, "turn end", func() bool {
		return len(h.m.BusyReasons(time.Now())) == 0 && contains(h.agentText(s.GetSessionId()), "slept 0")
	})
	return h, s, procs
}

// state is the activity console has for t1: the last emitted row's state and reason.
func state(t *testing.T, h *harnessT) (devboxv1.ForegroundStateKind, string) {
	t.Helper()
	h.m.Flush()
	fg := lastRow(h).GetForeground()
	checkRowsAgree(t, h)
	return fg.GetState(), fg.GetMeta().GetFields()[activityMetaKey].GetStringValue()
}

// checkRowsAgree fails when an emitted row shows background work on an idle thread: console counts background work
// as running, so such a row would read running there and idle here.
func checkRowsAgree(t *testing.T, h *harnessT) {
	t.Helper()
	for _, ev := range h.rec.snapshot() {
		fg := ev.GetSession().GetForeground()
		if ev.GetSession().GetStatus() == devboxv1.ThreadStatus_THREAD_STATUS_ACTIVE && fg.GetBackgroundWork() != nil &&
			fg.GetState() == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE {
			t.Fatalf("row %s is idle with background work %v", ev.GetSession().GetThreadId(), fg.GetBackgroundWork())
		}
	}
}

func spawnMonitor(h *harnessT, s *devboxv1.Session, id string) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	h.m.applyStateLocked(h.m.sessions[s.GetSessionId()], acp.Change{Kind: acp.ChangeState, StateKind: acp.StateAsyncTask,
		Payload: acp.Object{"sessionUpdate": acp.AsyncTaskSpawned, "asyncTaskId": id, "taskType": "monitor",
			"description": "Monitor: CI checks", "state": "running", "outputFilePath": "/tmp/claude-1000/p/s/tasks/" + id + ".output"}})
	h.m.flushLocked()
}

const (
	running        = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING
	idle           = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE
	requiresAction = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION
)

// A background command keeps its thread running after the turn, and the thread goes idle once its process exits,
// though the agent never reports the end (a Monitor that expires).
func TestBackgroundTaskRunsTheThreadUntilItsProcessExits(t *testing.T) {
	h, s, procs := idleThreadWithProcs(t)
	procs.set("mon-1", true)
	spawnMonitor(h, s, "mon-1")
	if st, why := state(t, h); st != running || why != "background: Monitor: CI checks" {
		t.Fatalf("thread with a live Monitor: %v (%s)", st, why)
	}
	h.m.verifyTasks()
	if st, _ := state(t, h); st != running {
		t.Fatalf("a Monitor whose process runs: %v", st)
	}

	procs.set("mon-1", false)
	h.m.verifyTasks()
	if st, why := state(t, h); st != idle {
		t.Fatalf("a Monitor whose process exited still runs the thread: %v (%s)", st, why)
	}
	if got := busy(h); len(got) != 0 {
		t.Fatalf("still keeps the box awake: %v", got)
	}
}

// Not finding a task's process is no proof that it ended: a task whose process was never found runs until the
// agent ends it (or asyncTaskMax), and a scan that fails drops nothing.
func TestTaskWithoutAFoundProcessIsTakenAtTheAgentsWord(t *testing.T) {
	h, s, procs := idleThreadWithProcs(t)
	spawnMonitor(h, s, "mon-1")
	h.m.verifyTasks()
	h.m.verifyTasks()
	if st, _ := state(t, h); st != running {
		t.Fatalf("a task whose process was never found was dropped: %v", st)
	}

	procs.set("mon-2", true)
	spawnMonitor(h, s, "mon-2")
	h.m.verifyTasks()
	procs.mu.Lock()
	procs.broken = true
	procs.mu.Unlock()
	procs.set("mon-2", false)
	h.m.verifyTasks()
	h.m.mu.Lock()
	n := len(h.m.sessions[s.GetSessionId()].tasks)
	h.m.mu.Unlock()
	if n != 2 {
		t.Fatalf("a failed scan dropped tasks: %d left", n)
	}

	asyncTask(h, s, acp.AsyncTaskStateUpdate, "mon-1", "monitor", "completed")
	asyncTask(h, s, acp.AsyncTaskStateUpdate, "mon-2", "monitor", "completed")
	if st, _ := state(t, h); st != idle {
		t.Fatalf("after the agent ended its tasks: %v", st)
	}
}

// A turn the agent announced but never ran (Claude Code absorbing a task notification without calling the model)
// ends once its session stays quiet, well before the old 30 minute backstop.
func TestAgentTurnWithNoOutputEndsAfterTheQuietSpell(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "autonomous-turn-1", "turn", "running")
	if st, why := state(t, h); st != running || why != "agent_turn: autonomous-turn-1" {
		t.Fatalf("an agent's own turn: %v (%s)", st, why)
	}
	age(h, s, agentTurnQuiet-10*time.Second)
	h.m.settleQuiet()
	if st, _ := state(t, h); st != running {
		t.Fatalf("ended within the quiet spell: %v", st)
	}
	age(h, s, 20*time.Second)
	h.m.settleQuiet()
	if st, why := state(t, h); st != idle {
		t.Fatalf("a quiet agent turn still runs: %v (%s)", st, why)
	}
	if got := busy(h); len(got) != 0 {
		t.Fatalf("still busy: %v", got)
	}
}

// A tool call of an agent's own turn holds it open through a quiet spell, and output after the turn was ended
// starts it again.
func TestAgentTurnToolCallHoldsItOpen(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	apply := func(u acp.Object) {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		h.m.applyUpdateLocked(h.m.conns[claude], s.GetSessionId(), u)
		h.m.flushLocked()
	}
	asyncTask(h, s, acp.AsyncTaskSpawned, "autonomous-turn-1", "turn", "running")
	apply(acp.Object{"sessionUpdate": "tool_call", "toolCallId": "tc-long", "title": "make test", "kind": "execute", "status": "in_progress"})
	age(h, s, agentTurnQuiet+time.Minute)
	h.m.settleQuiet()
	if st, _ := state(t, h); st != running {
		t.Fatalf("an agent turn with a tool call in flight ended: %v", st)
	}

	apply(acp.Object{"sessionUpdate": "tool_call_update", "toolCallId": "tc-long", "status": "completed"})
	age(h, s, agentTurnQuiet+time.Second)
	h.m.settleQuiet()
	if st, _ := state(t, h); st != idle {
		t.Fatalf("after its tool call ended and a quiet spell: %v", st)
	}

	// the agent goes on after all: its output runs the thread again
	apply(acp.Object{"sessionUpdate": "agent_message_chunk", "content": acp.Object{"type": "text", "text": "more"}})
	if st, _ := state(t, h); st != running {
		t.Fatalf("output after the turn was ended doesn't run the thread: %v", st)
	}
}

// A v2 agent's running state doesn't outlive its process.
func TestAgentRunningStateEndsWithItsProcess(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	h.m.mu.Lock()
	h.m.applyStateLocked(h.m.sessions[s.GetSessionId()], acp.Change{Kind: acp.ChangeState, StateKind: acp.StateUpdate,
		Payload: acp.Object{"sessionUpdate": acp.StateUpdate, "state": "running"}})
	h.m.mu.Unlock()
	if st, _ := state(t, h); st != running {
		t.Fatalf("the agent's running state: %v", st)
	}
	h.m.mu.Lock()
	h.m.detachSessionsLocked(claude)
	h.m.mu.Unlock()
	if st, why := state(t, h); st != idle {
		t.Fatalf("after the agent process exited: %v (%s)", st, why)
	}
}

// A thread waiting for a run slot is running as far as console is concerned, as it was through its status.
func TestQueuedThreadRuns(t *testing.T) {
	h := newManager(t, 1)
	s1 := h.create(t, "t1")
	s2 := h.create(t, "t2")
	h.prompt(t, s1, "p1", "block")
	eventually(t, "t1 running", func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.threads["t1"].running
	})
	h.prompt(t, s2, "p2", "slow:0")
	h.m.Flush()
	row := h.thread("t2")
	if row.GetStatus() != devboxv1.ThreadStatus_THREAD_STATUS_WAITING || row.GetForeground().GetState() != running ||
		row.GetForeground().GetMeta().GetFields()[activityMetaKey].GetStringValue() != "queued" {
		t.Fatalf("waiting thread row: %v", row)
	}
}

// A permission request is the thread's state while it's pending, whatever else runs.
func TestPendingInteractionNeedsAction(t *testing.T) {
	h, s, procs := idleThreadWithProcs(t)
	procs.set("mon-1", true)
	spawnMonitor(h, s, "mon-1")
	h.m.mu.Lock()
	h.m.interactions["i1"] = &interaction{proto: &devboxv1.Interaction{InteractionId: "i1", ThreadId: "t1",
		State: devboxv1.InteractionState_INTERACTION_STATE_PENDING}, session: h.m.sessions[s.GetSessionId()]}
	h.m.threads["t1"].dirty = true
	h.m.mu.Unlock()
	if st, why := state(t, h); st != requiresAction || why != "interaction: i1" {
		t.Fatalf("thread with a pending interaction: %v (%s)", st, why)
	}
}

// The real scan finds a command's processes by the output file Claude Code gives it, keeps them (and what they
// start) after they stop holding it, and stops finding them when they exit.
func TestScanTaskProcessesFollowsACommandsProcesses(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	dir := filepath.Join(t.TempDir(), "sess", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "bxyz12345.output")
	// holds the output file for a second, then runs on with its output elsewhere
	cmd := exec.Command("/bin/sh", "-c", "exec >"+out+"; sleep 1; exec sleep 30 >/dev/null 2>&1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	task := TaskRef{ID: "bxyz12345"}
	other := TaskRef{ID: "bother", OutputFile: filepath.Join(dir, "bother.output")}
	eventually(t, "the command's process", func() bool {
		live, ok := ScanTaskProcesses([]TaskRef{task, other})
		task.Procs = live[task.ID]
		return ok && len(live[task.ID]) > 0 && len(live[other.ID]) == 0
	})
	if live, _ := ScanTaskProcesses([]TaskRef{{ID: "other", OutputFile: out}}); len(live["other"]) == 0 {
		t.Fatal("not found by its output path")
	}

	// once it no longer holds the file, it's still found by what the last scan found
	time.Sleep(1500 * time.Millisecond)
	live, ok := ScanTaskProcesses([]TaskRef{{ID: "bxyz12345", OutputFile: "/nonexistent"}})
	if !ok || len(live["bxyz12345"]) != 0 {
		t.Fatalf("setup: the command still holds its output file: %v", live)
	}
	live, _ = ScanTaskProcesses([]TaskRef{task})
	if len(live[task.ID]) == 0 {
		t.Fatal("a command that redirected its output was lost")
	}
	task.Procs = live[task.ID]

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if live, ok := ScanTaskProcesses([]TaskRef{task}); !ok || len(live[task.ID]) != 0 {
		t.Fatalf("an exited command is still found: %v %v", live, ok)
	}
}

// A command that exited but that its parent hasn't reaped yet no longer runs its task.
func TestProcStatSkipsZombies(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	cmd := exec.Command("/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	// not waited on yet, so it stays a zombie once it exits
	eventually(t, "the exited command", func() bool {
		_, _, ok := procStat(pid)
		return !ok
	})
	_ = cmd.Wait()
}

func TestProcStatReadsParentAndStart(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	ppid, start, ok := procStat(os.Getpid())
	if !ok || ppid != os.Getppid() || start == 0 {
		t.Fatalf("procStat(self) = %d %d %v", ppid, start, ok)
	}
}

// A background subagent working on after its parent's turn runs the thread while it shows output, and the row goes
// out again once it falls quiet, though nothing but time changed.
func TestWorkingSubagentRunsTheThreadWhileItShowsOutput(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	h.m.mu.Lock()
	child := h.m.subagentLocked(h.m.conns[claude], &acp.Lineage{ChildSessionID: "sub-1", ParentSessionID: s.GetSessionId()})
	h.m.mu.Unlock()
	if child == nil {
		t.Fatal("setup: no subagent")
	}
	if st, why := state(t, h); st != running || why != "subagent: sub-1" {
		t.Fatalf("thread with a working subagent: %v (%s)", st, why)
	}
	h.m.mu.Lock()
	child.lastActivity = child.lastActivity.Add(-agentTurnQuiet - time.Second)
	h.m.mu.Unlock()
	if st, why := state(t, h); st != idle {
		t.Fatalf("thread whose subagent fell quiet: %v (%s)", st, why)
	}
}

// A turn the agent started that does more than compact its context is work on the thread: it runs.
func TestAgentTurnThatWorksAfterCompactingRuns(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	apply := func(u acp.Object) {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		h.m.applyUpdateLocked(h.m.conns[claude], s.GetSessionId(), u)
		h.m.flushLocked()
	}
	compaction := acp.Object{"jetbrains": map[string]any{"air": map[string]any{"version": 1, "contextCompaction": map[string]any{"version": 1}}}}
	apply(acp.Object{"sessionUpdate": "tool_call", "toolCallId": "compact-1", "title": "Compact conversation", "kind": "think", "status": "in_progress", "_meta": compaction})
	if st, why := state(t, h); st != idle {
		t.Fatalf("compacting alone: %v (%s)", st, why)
	}
	apply(acp.Object{"sessionUpdate": "tool_call_update", "toolCallId": "compact-1", "status": "completed"})
	apply(acp.Object{"sessionUpdate": "agent_message_chunk", "content": acp.Object{"type": "text", "text": "picking up where I left off"}})
	if st, why := state(t, h); st != running || why != "agent_turn" {
		t.Fatalf("a turn that works after compacting: %v (%s)", st, why)
	}
}

// Each v2 turn is judged on what it does: a compaction-only turn's housekeeping doesn't hide the next turn, and an
// earlier turn's work doesn't make a later compaction-only turn run the thread.
func TestV2TurnsAreJudgedOnTheirOwn(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	setState := func(state string) {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		h.m.applyStateLocked(h.m.sessions[s.GetSessionId()], acp.Change{Kind: acp.ChangeState, StateKind: acp.StateUpdate,
			Payload: acp.Object{"sessionUpdate": acp.StateUpdate, "state": state}})
	}
	apply := func(u acp.Object) {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		h.m.applyUpdateLocked(h.m.conns[claude], s.GetSessionId(), u)
		h.m.flushLocked()
	}
	compaction := acp.Object{"jetbrains": map[string]any{"air": map[string]any{"version": 1, "contextCompaction": map[string]any{"version": 1}}}}

	setState("running")
	apply(acp.Object{"sessionUpdate": "tool_call", "toolCallId": "compact-1", "title": "Compact conversation", "kind": "think", "status": "in_progress", "_meta": compaction})
	apply(acp.Object{"sessionUpdate": "tool_call_update", "toolCallId": "compact-1", "status": "completed"})
	if st, why := state(t, h); st != idle {
		t.Fatalf("compaction-only turn: %v (%s)", st, why)
	}
	setState("idle")
	setState("running")
	if st, why := state(t, h); st != running {
		t.Fatalf("the turn after a compaction-only one: %v (%s)", st, why)
	}

	apply(acp.Object{"sessionUpdate": "agent_message_chunk", "content": acp.Object{"type": "text", "text": "working"}})
	setState("idle")
	setState("running")
	apply(acp.Object{"sessionUpdate": "tool_call", "toolCallId": "compact-2", "title": "Compact conversation", "kind": "think", "status": "in_progress", "_meta": compaction})
	if st, why := state(t, h); st != idle {
		t.Fatalf("a compaction-only turn after one that worked: %v (%s)", st, why)
	}
}

func cancelThread(t *testing.T, h *harnessT, s *devboxv1.Session) (bool, error) {
	t.Helper()
	return h.m.CancelPrompt(context.Background(), &devboxv1.ThreadRef{InstanceId: instance, ThreadId: s.GetThreadId()})
}

func stopCalls(t *testing.T, h *harnessT) int {
	t.Helper()
	return len(h.calls(t, acp.MethodAsyncTaskStop))
}

// The thread shows running for a turn the agent started itself, so cancelling must stop it, though no prompt of ours
// runs. The background command behind it goes on until the thread is cancelled again.
func TestCancelStopsTheAgentsOwnTurnThenItsBackgroundCommands(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "bg-1", "local_bash", "running")
	asyncTask(h, s, acp.AsyncTaskSpawned, "autonomous-turn-1", "turn", "running")

	if ok, err := cancelThread(t, h, s); err != nil || !ok {
		t.Fatalf("cancelling the agent's turn: %v %v", ok, err)
	}
	eventually(t, "only the background command to run", func() bool {
		st, why := state(t, h)
		return st == running && strings.HasPrefix(why, "background")
	})
	if n := stopCalls(t, h); n != 1 {
		t.Fatalf("%d stop calls after the first cancel, want the turn's alone", n)
	}

	if ok, err := cancelThread(t, h, s); err != nil || !ok {
		t.Fatalf("cancelling the background command: %v %v", ok, err)
	}
	eventually(t, "the thread to go idle", func() bool { st, _ := state(t, h); return st == idle })

	if ok, err := cancelThread(t, h, s); err != nil || ok {
		t.Fatalf("cancelling an idle thread: %v %v", ok, err)
	}
}

// A turn with no task of its own can only be interrupted, and nothing reports its end: it ends with the interrupt, even
// with a tool call in flight, so the next cancel reaches the background command.
func TestCancelInterruptsAnUnannouncedTurn(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "bg-1", "local_bash", "running")
	h.m.mu.Lock()
	h.m.applyUpdateLocked(h.m.conns[claude], s.GetSessionId(), acp.Object{"sessionUpdate": "tool_call", "toolCallId": "tc-long", "title": "make test", "kind": "execute", "status": "in_progress"})
	h.m.mu.Unlock()
	if ok, err := cancelThread(t, h, s); err != nil || !ok {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	eventually(t, "session/cancel", func() bool { return len(h.calls(t, acp.MethodSessionCancel)) == 1 })
	if st, why := state(t, h); st != running || !strings.HasPrefix(why, "background") {
		t.Fatalf("after the interrupt: %v (%s)", st, why)
	}
	if ok, err := cancelThread(t, h, s); err != nil || !ok {
		t.Fatalf("cancelling the background command: %v %v", ok, err)
	}
	eventually(t, "the thread to go idle", func() bool { st, _ := state(t, h); return st == idle })
}

// A prompt that starts while the agent is still answering the stop isn't what was asked to stop.
func TestCancelLeavesAPromptThatStartedMeanwhile(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	asyncTask(h, s, acp.AsyncTaskSpawned, "slow-turn-1", "turn", "running")
	done := make(chan error, 1)
	go func() {
		_, err := h.m.CancelPrompt(context.Background(), &devboxv1.ThreadRef{InstanceId: instance, ThreadId: s.GetThreadId()})
		done <- err
	}()
	eventually(t, "the stop call", func() bool { return stopCalls(t, h) == 1 })
	asyncTask(h, s, acp.AsyncTaskStateUpdate, "slow-turn-1", "turn", "completed")
	h.prompt(t, s, "p-new", "block")
	eventually(t, "the new prompt's turn", func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return promptTurnRunning(h.m.sessions[s.GetSessionId()])
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// calls reach the agent in order, so a session/cancel would be logged before this one
	if _, err := h.m.conns[claude].call(context.Background(), acp.MethodSessionList, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if n := len(h.calls(t, acp.MethodSessionCancel)); n != 0 {
		t.Fatalf("the new prompt was cancelled (%d session/cancel)", n)
	}
	if ok, err := cancelThread(t, h, s); err != nil || !ok {
		t.Fatalf("cancelling the prompt itself: %v %v", ok, err)
	}
}

// terminal/kill reaches what a command left in its process group after exiting.
func TestTerminalKillReachesTheGroupOfAnExitedCommand(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc")
	}
	h, s, _ := idleThreadWithProcs(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	res, rerr := h.m.createClientTerminal(acp.Object{"sessionId": s.GetSessionId(), "command": "sh",
		"args": []any{"-c", "sleep 60 >/dev/null 2>&1 & echo $! > " + pidFile}})
	if rerr != nil {
		t.Fatal(rerr)
	}
	id := res.(map[string]any)["terminalId"].(string)
	h.m.termMu.Lock()
	term := h.m.terms[id]
	h.m.termMu.Unlock()
	<-term.done
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	alive := func() bool {
		stat, err := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/stat")
		return err == nil && !strings.Contains(string(stat), ") Z ")
	}
	if !alive() {
		t.Fatal("the child didn't outlive its shell")
	}
	if _, rerr := h.m.clientTerminal(context.Background(), nil, acp.MethodTerminalKill, acp.MustJSON(acp.Object{"terminalId": id})); rerr != nil {
		t.Fatal(rerr)
	}
	eventually(t, "the child to die", func() bool { return !alive() })
}

// What the agent can't stop is an error naming it, not a silent success, and the rest is stopped anyway.
func TestCancelNamesTheCommandsItCouldNotStop(t *testing.T) {
	h, s, _ := idleThreadWithProcs(t)
	spawnMonitor(h, s, "mon-1")
	asyncTask(h, s, acp.AsyncTaskSpawned, "bg-1", "local_bash", "running")
	ok, err := cancelThread(t, h, s)
	if err == nil || ok || !strings.Contains(err.Error(), "can't stop") {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	eventually(t, "the other command to stop", func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		tasks := h.m.sessions[s.GetSessionId()].tasks
		_, mon := tasks["mon-1"]
		return mon && len(tasks) == 1
	})
}
