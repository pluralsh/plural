package agents

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// maxBufferedUpdates bounds session/update notifications held for a session the daemon doesn't know yet. Agents
// may send updates (commands, config) for a new session before its session/new response arrives.
const maxBufferedUpdates = 256

type bufferedUpdate struct {
	conn   *agentConn
	params json.RawMessage
}

// onSessionUpdate handles one session/update notification. Notifications are delivered in order per connection.
func (m *Manager) onSessionUpdate(c *agentConn, params json.RawMessage) {
	p, err := acp.DecodeObject(params)
	if err != nil {
		m.log.Warn("bad session/update", "err", err)
		return
	}
	sid := acp.Str(p, "sessionId")
	update := acp.Obj(p, "update")
	if sid == "" || update == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, known := m.sessions[sid]; !known {
		if m.pending == nil {
			m.pending = map[string][]bufferedUpdate{}
		}
		if len(m.pending[sid]) < maxBufferedUpdates {
			m.pending[sid] = append(m.pending[sid], bufferedUpdate{conn: c, params: params})
		}
		return
	}
	m.applyUpdateLocked(c, sid, update)
}

// registerSessionLocked adds a session and applies updates that arrived before it was known.
func (m *Manager) registerSessionLocked(s *session) {
	m.sessions[s.id] = s
	buf := m.pending[s.id]
	delete(m.pending, s.id)
	for _, b := range buf {
		p, err := acp.DecodeObject(b.params)
		if err != nil {
			continue
		}
		m.applyUpdateLocked(b.conn, s.id, acp.Obj(p, "update"))
	}
}

func (m *Manager) applyUpdateLocked(c *agentConn, sid string, update acp.Object) {
	if c.norm == nil {
		return
	}
	now := m.clock.Now()
	if s := m.sessions[sid]; s != nil && m.agentStartsTurnLocked(c, s, update) {
		c.norm.TurnStarted(sid)
		s.inferredTurn, s.turnTools = true, nil
		s.turnCompacting, s.turnWork = false, false
		m.setForegroundLocked(s, &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING, UpdatedAt: timestamppb.New(now)})
	}
	for _, ch := range c.norm.Normalize(sid, update) {
		s := m.sessions[ch.SessionID]
		if s == nil && ch.Subagent != nil && !m.replayingLocked(m.sessions[ch.Subagent.ParentSessionID]) {
			if s = m.subagentLocked(c, ch.Subagent); s == nil {
				s = m.sessions[sid]
			}
		}
		if s == nil {
			continue
		}
		replaying := m.replayingLocked(s)
		if ch.SubagentAnnouncement != nil && !replaying {
			child := m.subagentLocked(c, ch.SubagentAnnouncement)
			if child != nil && ch.SubagentAnnouncement.Title != "" {
				child.title = ch.SubagentAnnouncement.Title
				child.dirty = true
			}
		}
		s.lastActivity = now
		switch ch.Kind {
		case acp.ChangeAppend, acp.ChangePatch:
			if replaying {
				continue
			}
			if m.applyEntityLocked(s, ch) {
				m.markDirtyLocked(s)
			}
			if ch.EntityType == devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL {
				m.metaTerminalLocked(s, ch.EntityID, update)
			}
			if ch.EntityType == devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL && ch.Complete {
				m.spawnerDoneLocked(s, ch.EntityID)
			}
			if agentTurnOpen(s) {
				m.noteTurnWorkLocked(s, ch)
			}
			if agentTurnOpen(s) && ch.EntityType == devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL {
				// an update without a status after the end (claude-agent-acp's compaction stats) leaves the call ended
				if ch.Complete || toolCallEnded(s, ch.EntityID) {
					delete(s.turnTools, ch.EntityID)
				} else {
					if s.turnTools == nil {
						s.turnTools = map[string]bool{}
					}
					s.turnTools[ch.EntityID] = true
				}
			}
		case acp.ChangeState:
			m.markDirtyLocked(s)
			m.applyStateLocked(s, ch)
		case acp.ChangeNotice:
			m.emitDeltaLocked(&devboxv1.Delta{SessionId: s.id, Op: devboxv1.DeltaOp_DELTA_OP_NOTICE, PayloadJson: acp.MustJSON(ch.Payload)})
		}
	}
}

// inferredTurnQuiet is how long an inferred turn (which has no end signal at all) may go without updates, and no
// tool call running, before it counts as ended; inferredTurnMax bounds how long a tool call that never reports its
// end can hold a turn the agent started open (see agentTurnLiveLocked).
var (
	inferredTurnQuiet = 30 * time.Second
	inferredTurnMax   = 30 * time.Minute
)

// asyncTaskMax is the backstop for an async task whose end never arrives and whose process the daemon couldn't find
// (verifyTasks drops one whose process it found once it's gone): claude-agent-acp drops a session's tasks
// unannounced when it replaces the session's Claude Code process, and Claude Code reports no end for a Monitor that
// times out. It's well past the Claude Code limits on a background command (2h) and a Monitor (1h); a real command
// still busy past it keeps the box awake through its CPU use.
var asyncTaskMax = 3 * time.Hour

// agentStartsTurnLocked is whether an update is a v1 agent starting a turn of its own on a thread's session: the
// agent's output with no prompt running and no announced turn. v2 adapters report their own state_update.
func (m *Manager) agentStartsTurnLocked(c *agentConn, s *session, update acp.Object) bool {
	if c.caps.protocolVersion >= 2 || s.thread == nil || s.thread.session != s || !s.attached || s.thread.running ||
		s.autonomousTurn != "" || s.inferredTurn || m.replayingLocked(s) {
		return false
	}
	// not tool_call_update: a call from an earlier turn (a backgrounded one) can still report after it
	switch acp.Str(update, "sessionUpdate") {
	case "agent_message_chunk", "agent_thought_chunk", "tool_call", "plan":
		return true
	}
	return false
}

// noteTurnWorkLocked records what an entity change of a turn the agent started does: compact the context, or work.
func (m *Manager) noteTurnWorkLocked(s *session, ch acp.Change) {
	switch ch.EntityType {
	case devboxv1.EntityType_ENTITY_TYPE_COMPACTION:
		s.turnCompacting = true
	case devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL:
		if isCompactionCall(s, ch) {
			s.turnCompacting = true
		} else {
			s.turnWork = true
		}
	case devboxv1.EntityType_ENTITY_TYPE_AGENT_MESSAGE, devboxv1.EntityType_ENTITY_TYPE_AGENT_THOUGHT,
		devboxv1.EntityType_ENTITY_TYPE_PLAN, devboxv1.EntityType_ENTITY_TYPE_TERMINAL:
		s.turnWork = true
	}
}

// isCompactionCall is whether a tool call change is claude-agent-acp's context compaction, which it reports as a tool
// call marked in its _meta (jetbrains.air.contextCompaction), on the call or on the change.
func isCompactionCall(s *session, ch acp.Change) bool {
	marked := func(o acp.Object) bool {
		return acp.Obj(acp.Obj(acp.Obj(acp.Obj(o, "_meta"), "jetbrains"), "air"), "contextCompaction") != nil
	}
	if marked(ch.Payload) || marked(ch.Patch) {
		return true
	}
	e := s.store.Get(devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL, ch.EntityID)
	return e != nil && marked(e.Body)
}

// toolCallEnded is whether s's tool call id has reached completed or failed.
func toolCallEnded(s *session, id string) bool {
	e := s.store.Get(devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL, id)
	if e == nil {
		return false
	}
	status := acp.Str(e.Body, "status")
	return status == acp.StatusCompleted || status == acp.StatusFailed
}

// endAgentTurnLocked ends the turn the agent started on s, if it runs one: announced, inferred or a v2 running state.
// A prompt of ours in flight goes on.
func (m *Manager) endAgentTurnLocked(s *session, stop string) {
	if !agentTurnOpen(s) {
		return
	}
	s.autonomousTurn = ""
	s.inferredTurn, s.turnTools = false, nil
	s.turnCompacting, s.turnWork = false, false
	m.markDirtyLocked(s)
	if s.foreground.GetState() == devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		m.setForegroundLocked(s, &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, StopReason: stop, UpdatedAt: timestamppb.New(m.clock.Now())})
	}
	m.busyChanged()
}

// replayingLocked is whether s or any ancestor is mid session/load replay: agents replay subagent history onto the
// child sessions too, which the transcript already has (or never had, for threads recorded before native subagents).
func (m *Manager) replayingLocked(s *session) bool {
	for seen := 0; s != nil && seen <= len(m.sessions); seen++ {
		if s.replaying {
			return true
		}
		s = m.sessions[s.parent]
	}
	return false
}

// subagentLocked returns (creating if needed) the child session described by a lineage record. It never invents
// a parent: a lineage pointing at an unknown parent is dropped and the update stays on the session it came on.
func (m *Manager) subagentLocked(c *agentConn, l *acp.Lineage) *session {
	if l.ChildSessionID == "" {
		return nil
	}
	if s := m.sessions[l.ChildSessionID]; s != nil {
		return s
	}
	parent := m.sessions[l.ParentSessionID]
	if parent == nil {
		return nil
	}
	now := m.clock.Now()
	title := l.Title
	if title == "" && l.ParentToolCallID != "" {
		if tc := parent.store.Get(devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL, l.ParentToolCallID); tc != nil {
			title = acp.Str(tc.Body, "title")
		}
	}
	s := &session{
		id: l.ChildSessionID, kind: devboxv1.SessionKind_SESSION_KIND_SUBAGENT, parent: parent.id, agent: parent.agent,
		thread: parent.thread, cwd: parent.cwd, title: title, parentToolCall: l.ParentToolCallID, store: acp.NewStore(l.ChildSessionID, 0),
		foreground: &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING, UpdatedAt: timestamppb.New(now)},
		createdAt:  now, lastActivity: now, attached: parent.attached, dirty: true,
	}
	meta := acp.Object{}
	if l.ParentToolCallID != "" {
		meta["parentToolCallId"] = l.ParentToolCallID
	}
	if len(l.Meta) > 0 {
		meta["lineage"] = l.Meta
	}
	if len(meta) > 0 {
		s.meta = acp.Object{"devbox": meta}
	}
	m.registerSessionLocked(s)
	m.dirty = true
	return s
}

// spawnerDoneLocked idles the subagents a finished tool call spawned: the agent reports no end of its own for them.
func (m *Manager) spawnerDoneLocked(parent *session, toolCallID string) {
	for _, child := range m.childrenLocked(parent.id) {
		if child.parentToolCall == toolCallID && child.foreground.GetState() != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE {
			m.setForegroundLocked(child, &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, UpdatedAt: timestamppb.New(m.clock.Now())})
		}
	}
}

// markDirtyLocked queues a session's index row (and its thread's) for the next flush.
func (m *Manager) markDirtyLocked(s *session) {
	s.dirty = true
	if s.thread != nil && s.thread.session == s {
		s.thread.dirty = true
	}
}

// applyEntityLocked applies a chunk or patch and reports whether it started a new entity (which changes the
// session's entity count).
func (m *Manager) applyEntityLocked(s *session, ch acp.Change) bool {
	m.externalizeImagesLocked(&ch)
	now := m.clock.Now()
	e, created := s.store.Apply(ch, now)
	if e.Type == devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL {
		m.notePlansLocked(s, e)
	}
	op := devboxv1.DeltaOp_DELTA_OP_PATCH
	if ch.Kind == acp.ChangeAppend {
		op = devboxv1.DeltaOp_DELTA_OP_APPEND
	}
	m.emitDeltaLocked(&devboxv1.Delta{
		SessionId: s.id, EntityType: e.Type, EntityId: e.ID, Position: e.Position, Op: op, PayloadJson: acp.MustJSON(ch.Payload),
	})
	if ch.Complete {
		m.settleLocked(s, e)
	}
	return created
}

// settleLocked settles one entity: its revision goes to the transcript on the next flush and live viewers get
// SETTLE.
func (m *Manager) settleLocked(s *session, e *acp.Entity) {
	ae := s.store.Settle(e, m.clock.Now())
	m.unwritten[entityRef{session: e.SessionID, typ: e.Type, id: e.ID}] = ae
	m.emitDeltaLocked(&devboxv1.Delta{
		SessionId: s.id, EntityType: e.Type, EntityId: e.ID, Position: e.Position, Op: devboxv1.DeltaOp_DELTA_OP_SETTLE, Entity: ae,
	})
}

// settleSessionLocked settles every in-flight entity of a session and its subagents (turn end, requires_action,
// suspend).
func (m *Manager) settleSessionLocked(s *session) {
	for _, e := range s.store.Unsettled() {
		m.settleLocked(s, e)
	}
	for _, child := range m.childrenLocked(s.id) {
		m.settleSessionLocked(child)
	}
}

func (m *Manager) childrenLocked(id string) []*session {
	var out []*session
	for _, s := range m.sessions {
		if s.parent == id {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

func (m *Manager) settleQuiet() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now()
	for _, s := range m.sessions {
		for _, e := range s.store.Quiet(now) {
			m.settleLocked(s, e)
		}
		// only a thread's own session: a subagent runs for its parent, whose turn ends it (spawnerDoneLocked, runTurn)
		if s.thread != nil && s.thread.session == s && s.attached && agentTurnOpen(s) && !m.agentTurnLiveLocked(s, now) {
			m.log.Info("agent-started turn went quiet; ending it", "session", s.id, "task", s.autonomousTurn, "inferred", s.inferredTurn)
			m.endAgentTurnLocked(s, "end_turn")
		}
		m.expireTasksLocked(s, now)
	}
}

// expireTasksLocked drops the async tasks of s whose end never came (see asyncTaskMax).
func (m *Manager) expireTasksLocked(s *session, now time.Time) {
	expired := false
	for id, seen := range s.taskSeen {
		if now.Sub(seen) < asyncTaskMax {
			continue
		}
		m.log.Warn("background task reported no end; dropping it", "session", s.id, "task", id, "label", s.tasks[id].label)
		delete(s.tasks, id)
		delete(s.taskSeen, id)
		expired = true
	}
	if expired {
		m.markDirtyLocked(s)
		m.busyChanged()
	}
}

// lastActivityTreeLocked is the last activity of s or any of its subagents.
func (m *Manager) lastActivityTreeLocked(s *session) time.Time {
	return m.lastActivityBelowLocked(s, len(m.sessions))
}

func (m *Manager) lastActivityBelowLocked(s *session, depth int) time.Time {
	last := s.lastActivity
	if depth <= 0 {
		return last
	}
	for _, child := range m.childrenLocked(s.id) {
		if t := m.lastActivityBelowLocked(child, depth-1); t.After(last) {
			last = t
		}
	}
	return last
}

// dropAgentWorkLocked forgets the work the agent ran for s and its subagents once no agent process runs it any more
// (the process exited, or the thread closed): background tasks, and turns the agent started on its own or without
// announcing. The rows go out again so console stops showing the thread running.
func (m *Manager) dropAgentWorkLocked(s *session, stop string) {
	m.endAgentTurnLocked(s, stop)
	s.tasks, s.taskSeen = nil, nil
	m.markDirtyLocked(s)
	m.busyChanged()
}

// dropTreeWorkLocked is dropAgentWorkLocked for s and its subagents.
func (m *Manager) dropTreeWorkLocked(s *session, stop string, depth int) {
	m.dropAgentWorkLocked(s, stop)
	if depth <= 0 {
		return
	}
	for _, child := range m.childrenLocked(s.id) {
		m.dropTreeWorkLocked(child, stop, depth-1)
	}
}

// SettleAll settles every in-flight entity (PrepareSuspend).
func (m *Manager) SettleAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		for _, e := range s.store.Unsettled() {
			m.settleLocked(s, e)
		}
	}
	m.flushLocked()
}

func (m *Manager) applyStateLocked(s *session, ch acp.Change) {
	p := ch.Payload
	now := m.clock.Now()
	switch ch.StateKind {
	case acp.StateUpdate:
		if acp.Has(p, "background") {
			m.backgroundLocked(s, acp.Arr(p, "background"))
		}
		fg := foregroundOf(p, now)
		// a v2 turn starts or ends here: the next one is judged on what it does itself
		if running := devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING; fg.GetState() != running || s.foreground.GetState() != running {
			s.turnCompacting, s.turnWork = false, false
		}
		m.setForegroundLocked(s, fg)
		return
	case acp.StateAsyncTask:
		// a replay re-announces tasks of past turns, which died with the process that ran them
		if !m.replayingLocked(s) {
			m.trackTaskLocked(s, p)
		}
		return
	case acp.StateConfigOptionUpdate:
		s.options = mergeConfigOptions(s.options, acp.Arr(p, "configOptions"))
		m.syncAutonomyLocked(s)
	case acp.StateCommandsUpdate:
		s.commands = nil
		for _, c := range acp.Arr(p, "availableCommands") {
			if o, ok := c.(map[string]any); ok {
				s.commands = append(s.commands, acp.CommandOf(o))
			}
		}
	case acp.StateSessionInfoUpdate:
		if acp.Has(p, "title") {
			s.title = acp.Str(p, "title")
		}
		if meta := acp.Obj(p, "_meta"); meta != nil {
			if s.meta == nil {
				s.meta = acp.Object{}
			}
			s.meta["agent"] = meta
		}
	case acp.StateUsageUpdate:
		u := usageOf(p)
		carryTokens(u, s.usage)
		s.usage = u
		if s.thread != nil {
			if c := m.conns[s.agent]; c != nil {
				s.usage.Billing = c.spec.Billing
			}
		}
	case acp.StateCurrentModeUpdate:
		mode := acp.Str(p, "currentModeId")
		s.modeUpdates++
		for _, o := range s.options {
			if o.synthetic == modeCategory {
				o.raw["currentValue"] = mode
			}
		}
		m.syncAutonomyLocked(s)
	}
	m.emitDeltaLocked(&devboxv1.Delta{SessionId: s.id, Op: devboxv1.DeltaOp_DELTA_OP_STATE, StateKind: ch.StateKind, PayloadJson: acp.MustJSON(p)})
}

// promptTurnRunning is whether a prompt of ours is in flight on s. That turn runs until session/prompt returns
// (runTurn): nothing the agent says about turns it started on its own ends it sooner.
func promptTurnRunning(s *session) bool { return s != nil && s.promptTurn }

// setForegroundLocked records a session's foreground state and emits a v2 state_update delta. Entering
// requires_action or idle settles everything in flight (section 4.6a item 4).
func (m *Manager) setForegroundLocked(s *session, fg *devboxv1.ForegroundState) {
	s.foreground = fg
	m.markDirtyLocked(s)
	m.busyChanged()
	payload := acp.Object{"sessionUpdate": acp.StateUpdate, "state": foregroundName(fg.GetState())}
	if fg.GetStopReason() != "" {
		payload["stopReason"] = fg.GetStopReason()
	}
	if fg.GetError() != nil {
		payload["error"] = acp.Object{"code": fg.GetError().GetCode(), "message": fg.GetError().GetMessage(), "reason": fg.GetError().GetDetail().GetReason().String()}
	}
	m.emitDeltaLocked(&devboxv1.Delta{SessionId: s.id, Op: devboxv1.DeltaOp_DELTA_OP_STATE, StateKind: acp.StateUpdate, PayloadJson: acp.MustJSON(payload)})
	if fg.GetState() != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING {
		m.settleSessionLocked(s)
	}
}

func (m *Manager) trackTaskLocked(s *session, p acp.Object) {
	id := acp.Str(p, "asyncTaskId")
	spawned := acp.Str(p, "sessionUpdate") == acp.AsyncTaskSpawned
	state := acp.Str(p, "state")
	// claude-agent-acp reports a turn it starts on its own as a task: it runs the foreground, like a prompt's turn
	if (spawned && acp.Str(p, "taskType") == "turn") || (id != "" && id == s.autonomousTurn) {
		switch {
		case spawned:
			s.autonomousTurn = id
			s.turnCompacting, s.turnWork = false, false
			m.setForegroundLocked(s, &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING, UpdatedAt: timestamppb.New(m.clock.Now())})
		case acp.AsyncTaskEnded(state):
			s.autonomousTurn = ""
			if promptTurnRunning(s) {
				// claude-agent-acp ends the task when a prompt of ours folds into the turn: the prompt's turn goes on
				m.markDirtyLocked(s)
				return
			}
			stop := "end_turn"
			switch state {
			case acp.StatusFailed:
				stop = stopReasonError
			case "stopped":
				stop = "cancelled"
			}
			m.setForegroundLocked(s, &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, StopReason: stop, UpdatedAt: timestamppb.New(m.clock.Now())})
		}
		return
	}
	if acp.AsyncTaskEnded(state) {
		delete(s.tasks, id)
		delete(s.taskSeen, id)
		m.markDirtyLocked(s)
		m.busyChanged()
		return
	}
	_, known := s.tasks[id]
	if !known && !spawned {
		return
	}
	// a running update proves the task alive (see asyncTaskMax)
	if s.taskSeen == nil {
		s.taskSeen = map[string]time.Time{}
	}
	s.taskSeen[id] = m.clock.Now()
	if known {
		// the output path can come after the spawn
		if task := s.tasks[id]; task.outputFile == "" && acp.Str(p, "outputFilePath") != "" {
			task.outputFile = acp.Str(p, "outputFilePath")
			s.tasks[id] = task
		}
		return
	}
	label := acp.Str(p, "description")
	if label == "" {
		label = acp.Str(p, "name")
	}
	if label == "" {
		label = "background task"
	}
	setTask(s, id, bgTask{label: label, toolCallID: acp.Str(p, "toolCallId"), outputFile: acp.Str(p, "outputFilePath")})
	m.markDirtyLocked(s)
	m.busyChanged()
}

func setTask(s *session, id string, task bgTask) {
	if s.tasks == nil {
		s.tasks = map[string]bgTask{}
	}
	s.tasks[id] = task
}

// v2BackgroundPrefix keys the tasks of a v2 state_update's background items, which each update lists in full.
const v2BackgroundPrefix = "background:"

// backgroundLocked replaces the session's v2 background items: terminals, tool calls and subagents that run on
// after the turn.
func (m *Manager) backgroundLocked(s *session, items []any) {
	for id := range s.tasks {
		if strings.HasPrefix(id, v2BackgroundPrefix) {
			delete(s.tasks, id)
		}
	}
	for _, it := range items {
		o, ok := it.(map[string]any)
		if !ok {
			continue
		}
		var id, label string
		var task bgTask
		switch acp.Str(o, "type") {
		case "terminal":
			id = acp.Str(o, "terminalId")
			label = "background command"
			task.terminalID = id
			if e := s.store.Get(devboxv1.EntityType_ENTITY_TYPE_TERMINAL, id); e != nil && acp.Str(e.Body, "command") != "" {
				label = acp.Str(e.Body, "command")
			}
		case "tool_call":
			id = acp.Str(o, "toolCallId")
			label = "background tool call"
			task.toolCallID = id
			if e := s.store.Get(devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL, id); e != nil && acp.Str(e.Body, "title") != "" {
				label = acp.Str(e.Body, "title")
			}
		case "subagent":
			id = acp.Str(o, "sessionId")
			label = "background subagent"
			if child := m.sessions[id]; child != nil && child.title != "" {
				label = child.title
			}
		}
		if id != "" {
			task.label = label
			setTask(s, v2BackgroundPrefix+acp.Str(o, "type")+":"+id, task)
		}
	}
	m.busyChanged()
}

func foregroundName(k devboxv1.ForegroundStateKind) string {
	switch k {
	case devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING:
		return stateRunning
	case devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION:
		return "requires_action"
	default:
		return "idle"
	}
}

// foregroundOf reads a v2 state_update.
func foregroundOf(p acp.Object, now time.Time) *devboxv1.ForegroundState {
	fg := &devboxv1.ForegroundState{UpdatedAt: timestamppb.New(now), StopReason: acp.Str(p, "stopReason"), Meta: acp.MetaStruct(p)}
	switch acp.Str(p, "state") {
	case stateRunning:
		fg.State = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING
	case "requires_action":
		fg.State = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION
	default:
		fg.State = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE
	}
	for _, k := range []string{"backgroundWork", "background"} {
		if acp.Has(p, k) {
			fg.BackgroundWork = acp.ValueOf(p[k], true)
		}
	}
	if e := acp.Obj(p, "error"); e != nil {
		code, _ := acp.Int(e, "code")
		fg.Error = &devboxv1.AgentError{Code: int32(code), Message: acp.Str(e, "message")}
		if acp.Has(e, "data") {
			fg.Error.Data = acp.ValueOf(e["data"], true)
		}
	}
	return fg
}

func usageOf(p acp.Object) *devboxv1.Usage {
	u := &devboxv1.Usage{Meta: acp.MetaStruct(p)}
	if v, ok := acp.Int(p, "used"); ok {
		u.Used = v
	}
	if v, ok := acp.Int(p, "size"); ok {
		u.Size = v
	}
	if c := acp.Obj(p, "cost"); c != nil {
		amt, _ := acp.Float(c, "amount")
		u.Cost = &devboxv1.Cost{Amount: amt, Currency: acp.Str(c, "currency")}
	}
	return u
}

// carryTokens keeps the session's consumed tokens across a usage_update, which only reports the context window
// and cost.
func carryTokens(u, prev *devboxv1.Usage) {
	if prev == nil {
		return
	}
	u.InputTokens, u.OutputTokens, u.CachedTokens = prev.GetInputTokens(), prev.GetOutputTokens(), prev.GetCachedTokens()
	u.ReasoningTokens, u.TotalTokens = prev.GetReasoningTokens(), prev.GetTotalTokens()
}

// addTurnTokens adds a prompt response's usage (the tokens of that turn) to the session's totals, normalized to
// one meaning whatever convention the agent reports in (see turnTokens).
func addTurnTokens(u *devboxv1.Usage, turn acp.Object) {
	t := turnTokens(turn)
	u.InputTokens += t.input
	u.OutputTokens += t.output
	u.ReasoningTokens += t.reasoning
	u.CachedTokens += t.cacheRead
	u.TotalTokens += t.total
}

type tokens struct{ input, output, reasoning, cacheRead, total int64 }

// turnTokens reads a prompt response's usage as: input is every prompt token the turn sent, whether new or served
// from the cache (so the user's prompts, tool results and the agent's own earlier replies, which the agent caches as
// it sends them, are all input); cacheRead is the part of input read back from the cache, so it never exceeds input;
// and the total is input + output. That's how billing counts them too.
//
// ACP leaves open whether inputTokens includes cached tokens, and agents differ: OpenAI-style agents (codex) report
// it inclusive of cache reads with totalTokens = input + output, while Anthropic-style agents (claude) report only
// the uncached remainder, with cache reads and writes beside it and totalTokens = input + output + both.  A turn
// whose total covers its cache counters beside its input is the second kind; one with no total is taken to be the
// second kind when its cache reads exceed its input, which the first kind's can't.
func turnTokens(turn acp.Object) tokens {
	count := func(k string) int64 {
		v, _ := acp.Int(turn, k)
		return max(v, 0)
	}
	input, output, thought := count("inputTokens"), count("outputTokens"), count("thoughtTokens")
	read, write, total := count("cachedReadTokens"), count("cachedWriteTokens"), count("totalTokens")

	cacheBeside := read+write > 0 && (total >= input+output+read+write || (total == 0 && read > input))
	if cacheBeside {
		input += read + write
	}
	read = min(read, input)
	return tokens{input: input, output: output, reasoning: thought, cacheRead: read, total: max(total, input+output)}
}

// mergeConfigOptions replaces the agent-reported options and keeps synthetic (v1 models/modes) options the agent
// doesn't report itself.
func mergeConfigOptions(cur []*cfgOption, reported []any) []*cfgOption {
	var out []*cfgOption
	seen := map[string]bool{}
	for _, r := range reported {
		o, ok := r.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, &cfgOption{raw: o})
		seen[acp.Str(o, "id")] = true
		seen["category:"+acp.Str(o, "category")] = true
	}
	for _, o := range cur {
		if o.synthetic != "" && !seen[o.id()] && !seen["category:"+o.category()] {
			out = append(out, o)
		}
	}
	return out
}

// ImagesDir is where inline images in agent updates are saved, under the home: the transcript links them (see
// acp.ExternalizeImages) rather than carrying their bytes.
const ImagesDir = ".devbox/images"

// externalizeImagesLocked moves a change's inline images out to files under ImagesDir, from both the entity patch
// and the live delta's payload, and writes them off the lock: a home that hangs mustn't hold up every session.
func (m *Manager) externalizeImagesLocked(ch *acp.Change) {
	if m.opts.Home == "" {
		return
	}
	dir := filepath.Join(m.opts.Home, ImagesDir)
	saved := acp.ExternalizeImages(ch.Patch, dir)
	saved = append(saved, acp.ExternalizeImages(ch.Payload, dir)...)
	if len(saved) == 0 {
		return
	}
	go func() {
		if err := saveImages(dir, saved); err != nil {
			m.log.Warn("save transcript images", "err", err)
		}
	}()
}

// saveImages writes images not already there, each named by its content's hash, through a temp file so a reader
// never sees one half written.
func saveImages(dir string, images []acp.SavedImage) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, img := range images {
		path := filepath.Join(dir, img.Name)
		if _, err := os.Stat(path); err == nil {
			continue
		}
		tmp, err := os.CreateTemp(dir, ".tmp-*")
		if err != nil {
			return err
		}
		_, werr := tmp.Write(img.Data)
		cerr := tmp.Close()
		if werr != nil || cerr != nil {
			_ = os.Remove(tmp.Name())
			return errors.Join(werr, cerr)
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			_ = os.Remove(tmp.Name())
			return err
		}
	}
	return nil
}
