package agents

import (
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// A thread's activity is what its row reports as the foreground state: the one thing console groups threads by.
// threadActivityLocked decides it, from what the daemon can check itself (a prompt call in flight, the wait queue,
// pending interactions, processes) before what agents say (a turn they started, a task they run). Every row, the
// instance aggregate and the busy reasons read it, so they can't disagree.
//
// Agents' claims only hold while something backs them: a turn the agent started while its session keeps producing
// output (agentTurnQuiet), and a background task while its process lives (verifyTasks) or, when no process was
// found for it, until asyncTaskMax.

// activityCause is why a thread is running or needs action.
type activityCause int

const (
	causeNone activityCause = iota
	causeInteraction
	causePrompt
	causeStarting
	causeQueued
	causeAgentTurn
	causeSubagent
	causeBackground
)

func (c activityCause) String() string {
	switch c {
	case causeInteraction:
		return "interaction"
	case causePrompt:
		return "prompt"
	case causeStarting:
		return "starting"
	case causeQueued:
		return "queued"
	case causeAgentTurn:
		return "agent_turn"
	case causeSubagent:
		return "subagent"
	case causeBackground:
		return "background"
	default:
		return "idle"
	}
}

// turn is whether the cause is a turn (or one about to start) rather than work left running after one.
func (c activityCause) turn() bool {
	switch c {
	case causePrompt, causeStarting, causeQueued, causeAgentTurn, causeSubagent:
		return true
	}
	return false
}

// activity is a thread's foreground state, why, and the background commands it still runs.
type activity struct {
	state  devboxv1.ForegroundStateKind
	cause  activityCause
	detail string
	// background are the thread's live background commands (its sessions' tasks and its client terminals), shown
	// as the row's background work whatever the state.
	background []bgItem
}

type bgItem struct {
	id, label string
}

// reason is the activity as one line, for the row's meta and logs.
func (a activity) reason() string {
	if a.detail == "" {
		return a.cause.String()
	}
	return a.cause.String() + ": " + a.detail
}

func idleActivity() activity {
	return activity{state: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE}
}

func runningActivity(cause activityCause, detail string) activity {
	return activity{state: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING, cause: cause, detail: detail}
}

// agentTurnQuiet is how long a turn the agent announced itself (claude-agent-acp's autonomous turn task, a v2
// state_update saying running) may go without output in its session or subagents, with none of its tool calls in
// flight, before it counts as ended: the agent's end of it can be lost, and sometimes no turn runs at all (a task
// notification Claude Code absorbs without calling the model). Long enough that a turn thinking without streaming
// doesn't flicker idle. inferredTurnMax bounds a tool call of the turn that never reports its end.
var agentTurnQuiet = 150 * time.Second

func (m *Manager) threadActivityLocked(t *thread) activity {
	if !t.open() {
		return idleActivity()
	}
	s := t.session
	a := idleActivity()
	pending := m.pendingInteractionLocked(t)
	switch {
	case pending != "":
		a = activity{state: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION, cause: causeInteraction, detail: pending}
	case s != nil && s.attached && s.foreground.GetState() == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION:
		a = activity{state: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION, cause: causeInteraction, detail: "agent"}
	case t.running:
		a = runningActivity(causePrompt, t.activePromptID)
	case t.starting && len(t.queue) > 0:
		a = runningActivity(causeStarting, "")
	case t.waiting:
		a = runningActivity(causeQueued, "")
	case s != nil && m.agentTurnLiveLocked(s, m.clock.Now()) && !housekeeping(s):
		a = runningActivity(causeAgentTurn, s.autonomousTurn)
	case s != nil:
		if child := m.workingSubagentLocked(s, m.clock.Now()); child != nil {
			a = runningActivity(causeSubagent, child.id)
		}
	}
	if s != nil {
		a.background = m.backgroundItemsLocked(s)
	}
	if a.state == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE && len(a.background) > 0 {
		a.state, a.cause, a.detail = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING, causeBackground, a.background[0].label
	}
	return a
}

// subagentActivityLocked is a subagent row's activity: what the agent says, while its process runs.
func (m *Manager) subagentActivityLocked(s *session) activity {
	a := idleActivity()
	if s.attached {
		switch s.foreground.GetState() {
		case devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION:
			a = activity{state: s.foreground.GetState(), cause: causeInteraction, detail: "agent"}
		case devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING:
			a = runningActivity(causeAgentTurn, "")
		}
		a.background = sessionBackground(s, nil)
		sort.Slice(a.background, func(i, j int) bool { return a.background[i].id < a.background[j].id })
	}
	if a.state == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE && len(a.background) > 0 {
		a.state, a.cause, a.detail = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING, causeBackground, a.background[0].label
	}
	return a
}

// pendingInteractionLocked is the id of an interaction of t's waiting on a human, if any.
func (m *Manager) pendingInteractionLocked(t *thread) string {
	var ids []string
	for id, in := range m.interactions {
		if !in.reviewing && in.proto.GetThreadId() == t.id && in.proto.GetState() == devboxv1.InteractionState_INTERACTION_STATE_PENDING {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	sort.Strings(ids)
	return ids[0]
}

// agentTurnOpen is whether s runs a turn the agent started (no prompt of ours in flight on it): announced as a task,
// inferred from its output, or a v2 state_update saying running.
func agentTurnOpen(s *session) bool {
	return !s.promptTurn && (s.autonomousTurn != "" || s.inferredTurn ||
		s.foreground.GetState() == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING)
}

// agentTurnLiveLocked is whether a turn the agent started on s still runs: the session's process is up, and the turn
// shows output within its quiet spell or has a tool call in flight (for at most inferredTurnMax).
func (m *Manager) agentTurnLiveLocked(s *session, now time.Time) bool {
	if !s.attached || !agentTurnOpen(s) {
		return false
	}
	quietLimit := agentTurnQuiet
	if s.inferredTurn && s.autonomousTurn == "" {
		quietLimit = inferredTurnQuiet
	}
	quiet := now.Sub(m.lastActivityTreeLocked(s))
	if quiet < quietLimit {
		return true
	}
	return len(s.turnTools) > 0 && quiet < inferredTurnMax
}

// housekeeping is whether the turn the agent started on s has only compacted its context so far.
func housekeeping(s *session) bool { return s.turnCompacting && !s.turnWork }

// housekeepingLocked is whether t's agent is compacting its context on its own: not work on the thread, but work on
// the box, which keeps it awake.
func (m *Manager) housekeepingLocked(t *thread) bool {
	s := t.session
	return t.open() && s != nil && housekeeping(s) && m.agentTurnLiveLocked(s, m.clock.Now())
}

// workingSubagentLocked is a subagent of s that the agent reports running and that showed output within
// agentTurnQuiet: a subagent working on after its parent's turn (a background agent).
func (m *Manager) workingSubagentLocked(s *session, now time.Time) *session {
	for _, child := range m.childrenLocked(s.id) {
		if child.attached && child.foreground.GetState() == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING &&
			now.Sub(m.lastActivityTreeLocked(child)) < agentTurnQuiet {
			return child
		}
		if w := m.workingSubagentLocked(child, now); w != nil {
			return w
		}
	}
	return nil
}

// backgroundItemsLocked are the live background commands of s's thread: tasks of s and its subagents, and client
// terminals they started that haven't exited.
func (m *Manager) backgroundItemsLocked(s *session) []bgItem {
	var out []bgItem
	ids := map[string]bool{}
	for _, child := range m.sessionTreeLocked(s) {
		ids[child.id] = true
		// a detached session's agent process, and so its tasks, are gone
		if child.attached {
			out = sessionBackground(child, out)
		}
	}
	m.termMu.Lock()
	for id, term := range m.terms {
		if !ids[term.session] {
			continue
		}
		select {
		case <-term.done:
		default:
			out = append(out, bgItem{id: id, label: strings.Join(term.cmd.Args, " ")})
		}
	}
	m.termMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

func sessionBackground(s *session, out []bgItem) []bgItem {
	for id, task := range s.tasks {
		out = append(out, bgItem{id: id, label: task.label})
	}
	return out
}

// sessionTreeLocked is s and every subagent below it.
func (m *Manager) sessionTreeLocked(s *session) []*session {
	out := []*session{s}
	for i := 0; i < len(out) && i <= len(m.sessions); i++ {
		out = append(out, m.childrenLocked(out[i].id)...)
	}
	return out
}

// activityKey is what of an activity its row shows.
func activityKey(a activity) string {
	var b strings.Builder
	b.WriteString(a.state.String())
	b.WriteString("|")
	b.WriteString(a.reason())
	for _, it := range a.background {
		b.WriteString("|")
		b.WriteString(it.id)
	}
	return b.String()
}

// withActivity is fg (the agent's last word: stop reason, error, meta) reporting a's state and background work. A
// running or blocked thread reports no stop reason or error: those belong to a turn that ended.
func withActivity(fg *devboxv1.ForegroundState, a activity) *devboxv1.ForegroundState {
	out := &devboxv1.ForegroundState{}
	if fg != nil {
		out = proto.Clone(fg).(*devboxv1.ForegroundState)
	}
	out.State = a.state
	if a.state != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE {
		out.StopReason, out.Error = "", nil
	}
	out.BackgroundWork = nil
	if len(a.background) > 0 {
		items := make([]any, 0, len(a.background))
		for _, it := range a.background {
			items = append(items, map[string]any{"id": it.id, "label": it.label})
		}
		out.BackgroundWork = acp.ValueOf(items, true)
	}
	if out.Meta == nil {
		out.Meta = &structpb.Struct{Fields: map[string]*structpb.Value{}}
	}
	if out.Meta.Fields == nil {
		out.Meta.Fields = map[string]*structpb.Value{}
	}
	out.Meta.Fields[activityMetaKey] = structpb.NewStringValue(a.reason())
	return out
}

// activityMetaKey is the foreground meta field saying why the thread is in its state.
const activityMetaKey = "devboxActivity"
