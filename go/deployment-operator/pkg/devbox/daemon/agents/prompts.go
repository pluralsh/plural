package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/derr"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/harness"
)

// stopReasonError is the foreground stop reason of a turn (or thread start) that failed; its error says why.
const stopReasonError = "error"

// cancelGrace is how long a cancelled turn may take to return its `cancelled` stop reason before the daemon
// abandons the request.  It outlasts claude-agent-acp's own 30s ceiling for forcing a wedged turn to return, since a
// response the daemon abandons takes the turn's usage with it, so a slow but healthy cancel would lose its tokens.
const cancelGrace = 40 * time.Second

// promptMessageID is the user_message entity ID for a prompt: deterministic, so a retried prompt maps to the
// same entity.
func promptMessageID(promptID string) string { return "prompt-" + promptID }

// Prompt accepts a prompt for a thread. A prompt to an idle thread under the running-thread limit is sent at
// once; otherwise it is held (QUEUED) and the thread shows WAITING while it's behind the limit. A repeated
// prompt_id is a no-op (DUPLICATE).
func (m *Manager) Prompt(ctx context.Context, req *devboxv1.PromptRequest) (*devboxv1.PromptResponse, error) {
	if req.GetPromptId() == "" {
		return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "prompt_id is required", nil)
	}
	if len(req.GetContent()) == 0 && len(req.GetAttachments()) == 0 {
		return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "prompt has no content", nil)
	}
	if _, err := acp.ContentBlocksJSON(req.GetContent()); err != nil {
		return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, err.Error(), nil)
	}
	m.mu.Lock()
	_, err := m.threadLocked(req.GetThread())
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	content, err := m.stageAttachments(req)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.threadLocked(req.GetThread())
	if err != nil {
		return nil, err
	}
	resp := &devboxv1.PromptResponse{PromptId: req.GetPromptId()}
	if msg, dup := t.prompts[req.GetPromptId()]; dup {
		resp.Disposition = devboxv1.PromptDisposition_PROMPT_DISPOSITION_DUPLICATE
		resp.MessageId = msg
		return resp, nil
	}
	if t.closed {
		t.closed = false
		t.dirty = true
	}
	qp := &queuedPrompt{promptID: req.GetPromptId(), messageID: promptMessageID(req.GetPromptId()), content: content, sentBy: req.GetSentBy(), queuedAt: m.clock.Now()}
	t.rememberPrompt(qp.promptID, qp.messageID)
	t.notePromptText(req.GetContent())
	m.dirty = true
	resp.MessageId = qp.messageID
	if m.enqueueLocked(t, qp) {
		resp.Disposition = devboxv1.PromptDisposition_PROMPT_DISPOSITION_SENT
	} else {
		resp.Disposition = devboxv1.PromptDisposition_PROMPT_DISPOSITION_QUEUED
	}
	return resp, nil
}

// enqueueLocked queues a prompt and starts it if the thread and the instance allow; reports whether it started.
func (m *Manager) enqueueLocked(t *thread, qp *queuedPrompt) bool {
	t.queue = append(t.queue, qp)
	t.dirty = true
	if t.running || t.waiting || !t.ready() {
		// a thread still starting runs its queue once it's ready; one whose start failed starts again
		m.beginStartLocked(t)
		return false
	}
	if m.running < m.opts.MaxRunning && len(m.waitQ) == 0 {
		m.startTurnLocked(t)
		return true
	}
	m.waitLocked(t)
	return false
}

func (m *Manager) waitLocked(t *thread) {
	if t.waiting {
		return
	}
	t.waiting = true
	t.dirty = true
	m.waitQ = append(m.waitQ, t)
}

func (m *Manager) removeFromWaitLocked(t *thread) {
	if !t.waiting {
		return
	}
	t.waiting = false
	t.dirty = true
	for i, w := range m.waitQ {
		if w == t {
			m.waitQ = append(m.waitQ[:i], m.waitQ[i+1:]...)
			break
		}
	}
}

// pumpLocked starts waiting threads, first come first served, while there is room under the limit.
func (m *Manager) pumpLocked() {
	for len(m.waitQ) > 0 && m.running < m.opts.MaxRunning {
		t := m.waitQ[0]
		m.waitQ = m.waitQ[1:]
		t.waiting = false
		t.dirty = true
		if t.open() && t.ready() && !t.running && len(t.queue) > 0 {
			m.startTurnLocked(t)
		}
	}
}

func (m *Manager) startTurnLocked(t *thread) {
	qp := t.queue[0]
	t.queue = t.queue[1:]
	t.running = true
	t.activePromptID = qp.promptID
	t.dirty = true
	m.running++
	ctx, cancel := context.WithCancel(m.ctx)
	t.turnCancel = cancel
	go m.runTurn(ctx, t, qp)
}

func (m *Manager) turnDoneLocked(t *thread) {
	if t.turnCancel != nil {
		t.turnCancel()
		t.turnCancel = nil
	}
	t.running = false
	t.activePromptID = ""
	t.dirty = true
	m.running--
	if len(t.queue) > 0 && t.open() {
		if m.running < m.opts.MaxRunning && len(m.waitQ) == 0 {
			m.startTurnLocked(t)
		} else {
			m.waitLocked(t)
		}
	}
	m.pumpLocked()
}

// reportPromptResultLocked uses the replayable event log. An idle foreground update is
// insufficient: by the time Console reads it another turn may have started.
func (m *Manager) reportPromptResultLocked(t *thread, promptID, reason, detail string) {
	m.emitLocked(&devboxv1.DaemonEvent{Event: &devboxv1.DaemonEvent_PromptResult{PromptResult: &devboxv1.PromptResult{
		ThreadId: t.id, PromptId: promptID, StopReason: reason, Error: detail,
	}}})
}

func (m *Manager) runTurn(ctx context.Context, t *thread, qp *queuedPrompt) {
	fail := func(err error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if t.session != nil {
			m.setForegroundLocked(t.session, &devboxv1.ForegroundState{
				State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, StopReason: stopReasonError,
				Error: agentErrorOf(err), UpdatedAt: timestamppb.New(m.clock.Now()),
			})
		}
		m.reportPromptResultLocked(t, qp.promptID, stopReasonError, err.Error())
		m.turnDoneLocked(t)
	}
	if err := m.PersistAcceptance(); err != nil {
		fail(err)
		return
	}
	c, err := m.connection(ctx, t.agent)
	if err != nil {
		fail(err)
		return
	}
	if err := m.ensureAttached(ctx, c, t, false); err != nil {
		fail(err)
		return
	}
	blocks, _ := acp.ContentBlocksJSON(qp.content)

	m.mu.Lock()
	s := t.session
	// A native session can restore a different model from the one configured at launch.
	if t.agent == devboxv1.AgentType_AGENT_TYPE_AGY {
		if t.autonomy != devboxv1.Autonomy_AUTONOMY_FULL || m.conns[t.agent] != c || !m.agyCurrentLocked(c) {
			m.mu.Unlock()
			fail(derr.InvalidAgentOrModel("Antigravity CLI requires full autonomy"))
			return
		}
		if !harness.AgyAllowsModel(m.launches[t.agent], currentModel(s)) {
			m.mu.Unlock()
			fail(derr.InvalidAgentOrModel("select an allowed Antigravity model before sending a prompt"))
			return
		}
	}
	c.norm.TurnStarted(s.id)
	e, _ := s.store.Apply(acp.Change{
		Kind: acp.ChangePatch, SessionID: s.id, EntityType: devboxv1.EntityType_ENTITY_TYPE_USER_MESSAGE, EntityID: qp.messageID,
		Patch: acp.Object{"content": blocks},
	}, m.clock.Now())
	e.PromptID, e.SentBy = qp.promptID, qp.sentBy
	// the prompt id too, so a live view can match the message to the prompt it sent without a full fetch
	payload := acp.Object{"sessionUpdate": "user_message", "messageId": qp.messageID, "content": blocks}
	if qp.promptID != "" {
		payload["promptId"] = qp.promptID
	}
	m.emitDeltaLocked(&devboxv1.Delta{
		SessionId: s.id, EntityType: e.Type, EntityId: e.ID, Position: e.Position, Op: devboxv1.DeltaOp_DELTA_OP_PATCH, PayloadJson: acp.MustJSON(payload),
	})
	m.settleLocked(s, e)
	s.lastActivity = m.clock.Now()
	s.inferredTurn, s.turnTools = false, nil
	s.promptTurn = true
	m.setForegroundLocked(s, &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING, UpdatedAt: timestamppb.New(m.clock.Now())})
	sid := s.id
	m.mu.Unlock()

	params := map[string]any{"sessionId": sid, "prompt": m.agentPrompt(c, t, qp.content)}
	if c.caps.protocolVersion >= 2 {
		params["messageId"] = qp.messageID
	}
	res, err := c.call(ctx, acp.MethodSessionPrompt, params)

	m.mu.Lock()
	defer m.mu.Unlock()
	s.promptTurn = false
	// a turn the agent started that our prompt folded into ended with it
	s.autonomousTurn, s.inferredTurn, s.turnTools = "", false, nil
	s.turnCompacting, s.turnWork = false, false
	fg := &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, UpdatedAt: timestamppb.New(m.clock.Now())}
	switch {
	case err != nil && (errors.Is(err, context.Canceled) || ctx.Err() != nil):
		fg.StopReason = "cancelled"
	case err != nil:
		fg.StopReason = stopReasonError
		fg.Error = agentErrorOf(err)
	default:
		fg.StopReason = acp.Str(res, "stopReason")
		if u := acp.Obj(res, "usage"); u != nil {
			// a new message, never an edit: rows already handed out (Threads, emitted events) share the old one
			usage := &devboxv1.Usage{}
			if s.usage != nil {
				usage = proto.Clone(s.usage).(*devboxv1.Usage)
			}
			usage.Meta = acp.StructOf(acp.Object{"lastTurn": u})
			addTurnTokens(usage, u)
			// an agent may never send a usage_update, and unmarked usage is charged to the workbench budget
			usage.Billing = c.spec.Billing
			s.usage = usage
		}
		fg.Meta = acp.MetaStruct(res)
	}
	m.cancelInteractionsLocked(t)
	m.reportPromptResultLocked(t, qp.promptID, fg.GetStopReason(), fg.GetError().GetMessage())
	m.setForegroundLocked(s, fg)
	for _, child := range m.childrenLocked(s.id) {
		if child.foreground.GetState() != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE {
			m.setForegroundLocked(child, &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, UpdatedAt: fg.UpdatedAt})
		}
	}
	m.turnDoneLocked(t)
}

// UpdateQueuedPrompt edits, drops or promotes a held prompt. A prompt that already started (or was dropped) is
// left alone and reported as not updated, so a stale shelf can't touch a turn in progress.
func (m *Manager) UpdateQueuedPrompt(ctx context.Context, req *devboxv1.UpdateQueuedPromptRequest) (*devboxv1.UpdateQueuedPromptResponse, error) {
	m.mu.Lock()
	t, err := m.threadLocked(req.GetThread())
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	i := t.queuedIndex(req.GetPromptId())
	if i < 0 {
		resp := &devboxv1.UpdateQueuedPromptResponse{QueuedPrompts: t.queuedProtos()}
		m.mu.Unlock()
		return resp, nil
	}
	var interrupt *agentConn
	switch req.GetAction() {
	case devboxv1.QueuedPromptAction_QUEUED_PROMPT_ACTION_EDIT:
		content := withText(t.queue[i].content, strings.TrimSpace(req.GetText()))
		if len(content) == 0 {
			m.mu.Unlock()
			return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "prompt has no content", nil)
		}
		t.queue[i].content = content
	case devboxv1.QueuedPromptAction_QUEUED_PROMPT_ACTION_CANCEL:
		m.reportPromptResultLocked(t, t.queue[i].promptID, "cancelled", "")
		t.queue = slices.Delete(t.queue, i, i+1)
		if len(t.queue) == 0 {
			m.removeFromWaitLocked(t)
			m.pumpLocked()
		}
	case devboxv1.QueuedPromptAction_QUEUED_PROMPT_ACTION_SEND_NOW:
		qp := t.queue[i]
		t.queue = append([]*queuedPrompt{qp}, slices.Delete(t.queue, i, i+1)...)
		switch {
		case t.running:
			// the turn's end starts the front of the queue
			interrupt = m.conns[t.agent]
		case !t.waiting && t.open():
			if m.running < m.opts.MaxRunning && len(m.waitQ) == 0 {
				m.startTurnLocked(t)
			} else {
				m.waitLocked(t)
			}
		}
	default:
		m.mu.Unlock()
		return nil, derr.New(codes.InvalidArgument, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED, "unknown queued prompt action", nil)
	}
	t.dirty = true
	m.dirty = true
	resp := &devboxv1.UpdateQueuedPromptResponse{Updated: true, QueuedPrompts: t.queuedProtos()}
	m.mu.Unlock()
	if interrupt != nil {
		if err := m.cancelTurn(ctx, interrupt, t); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// stopTimeout bounds how long the agent may take to stop its background tasks, within console's 30s for the call.
const stopTimeout = 20 * time.Second

// CancelPrompt stops what keeps the thread running: our prompt's turn, else a turn the agent started itself, else the
// commands it left running in the background. A turn goes first and alone, so interrupting one doesn't take down a dev
// server with it: the thread still shows running then, and cancelling again stops those. False when nothing ran.
func (m *Manager) CancelPrompt(ctx context.Context, ref *devboxv1.ThreadRef) (bool, error) {
	m.mu.Lock()
	t, err := m.threadLocked(ref)
	if err != nil {
		m.mu.Unlock()
		return false, err
	}
	c, s := m.conns[t.agent], t.session
	switch {
	case c == nil:
		m.mu.Unlock()
		return false, nil
	case t.running:
		m.mu.Unlock()
		return true, m.cancelTurn(ctx, c, t)
	case s == nil || !s.attached:
		m.mu.Unlock()
		return false, nil
	}
	now := m.clock.Now()
	turn, turnID := m.agentTurnLiveLocked(s, now), s.autonomousTurn
	background := m.backgroundItemsLocked(s)
	subagent := m.workingSubagentLocked(s, now) != nil
	m.mu.Unlock()

	switch {
	case turn && turnID != "":
		// stopping its task also reports the turn's end, which session/cancel leaves to the agent
		if stopped, err := m.stopTask(ctx, c, s.id, turnID); stopped && err == nil {
			return true, nil
		}
		return true, m.interruptAgent(ctx, c, t, s, turnID)
	case turn:
		return true, m.interruptAgent(ctx, c, t, s, turnID)
	case len(background) > 0:
		return m.stopBackground(ctx, c, s, background)
	case subagent:
		return true, m.interruptAgent(ctx, c, t, s, turnID)
	}
	return false, nil
}

// interruptAgent sends session/cancel for work the agent started itself, unless the thread has moved on from it (to a
// prompt, another turn or another session) since the caller looked: that isn't what was asked to stop.
func (m *Manager) interruptAgent(ctx context.Context, c *agentConn, t *thread, s *session, turnID string) error {
	m.mu.Lock()
	if t.session != s || t.running || s.autonomousTurn != turnID {
		m.mu.Unlock()
		return nil
	}
	m.cancelInteractionsLocked(t)
	m.mu.Unlock()
	if err := c.conn.Notify(ctx, acp.MethodSessionCancel, map[string]any{"sessionId": s.id}); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// an inferred turn has no end signal, and the tool calls it was interrupted in may never report theirs. Should the
	// agent go on after all, its output starts the turn again.
	if s.inferredTurn && s.autonomousTurn == "" {
		m.endAgentTurnLocked(s, "cancelled")
	}
	return nil
}

// stopTask asks the agent to stop one of its tasks. Tasks belong to the thread's session, whichever subagent runs them.
func (m *Manager) stopTask(ctx context.Context, c *agentConn, sessionID, taskID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	res, err := c.call(ctx, acp.MethodAsyncTaskStop, map[string]any{"sessionId": sessionID, "asyncTaskId": taskID})
	if err != nil {
		return false, err
	}
	stopped, _ := res["stopped"].(bool)
	return stopped, nil
}

// stopBackground stops the background commands of s's thread, and fails naming the ones that are still running.
func (m *Manager) stopBackground(ctx context.Context, c *agentConn, s *session, items []bgItem) (bool, error) {
	errs := make([]error, len(items))
	stopped := make([]bool, len(items))
	var wg sync.WaitGroup
	for i, it := range items {
		m.termMu.Lock()
		term := m.terms[it.id]
		m.termMu.Unlock()
		switch {
		case term != nil:
			term.kill()
			stopped[i] = true
		case strings.HasPrefix(it.id, v2BackgroundPrefix):
			// a v2 background item isn't an async task: there is no id to stop it by
		default:
			wg.Go(func() { stopped[i], errs[i] = m.stopTask(ctx, c, s.id, it.id) })
		}
	}
	wg.Wait()

	// one that ended by itself meanwhile isn't there to stop anymore
	m.mu.Lock()
	live := map[string]bool{}
	for _, it := range m.backgroundItemsLocked(s) {
		live[it.id] = true
	}
	m.mu.Unlock()
	var left []string
	var cause error
	for i, it := range items {
		if !stopped[i] && live[it.id] {
			left = append(left, it.label)
			cause = cmp.Or(cause, errs[i])
		}
	}
	if len(left) == 0 {
		return true, nil
	}
	m.log.Warn("background commands not stopped", "session", s.id, "count", len(left), "err", cause)
	if acp.IsMethodNotFound(cause) {
		return false, derr.Unsupported("stopping background commands")
	}
	why := "the agent can't stop"
	if errors.Is(cause, context.DeadlineExceeded) {
		why = "the agent didn't respond in time to stop"
	}
	return false, derr.New(codes.FailedPrecondition, devboxv1.ErrorReason_ERROR_REASON_UNSPECIFIED,
		fmt.Sprintf("%s: %s", why, strings.Join(left, ", ")), nil)
}

// cancelInteractionsLocked cancels what t's turn was waiting on a human for.
func (m *Manager) cancelInteractionsLocked(t *thread) {
	for _, in := range m.interactions {
		if in.proto.GetThreadId() == t.id && in.proto.GetState() == devboxv1.InteractionState_INTERACTION_STATE_PENDING {
			m.resolveInteractionLocked(in, devboxv1.InteractionState_INTERACTION_STATE_CANCELLED, nil, nil)
		}
	}
}

func (m *Manager) cancelTurn(ctx context.Context, c *agentConn, t *thread) error {
	m.mu.Lock()
	s := t.session
	m.cancelInteractionsLocked(t)
	cancel := t.turnCancel
	m.mu.Unlock()
	if s == nil {
		return nil
	}
	err := c.conn.Notify(ctx, acp.MethodSessionCancel, map[string]any{"sessionId": s.id})
	if cancel != nil {
		time.AfterFunc(cancelGrace, cancel)
	}
	return err
}
