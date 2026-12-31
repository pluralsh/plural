// Package agents is the daemon's ACP session service (DBX-41, DBX-48): one ACP connection per agent type, shared
// by that agent's threads; threads mapped onto ACP's session built-ins; the prompt lifecycle with the
// per-instance running-thread limit; permission and elicitation interactions; config options (models included);
// slash commands; subagent lineage; and the live entity store whose normalized, v2-shaped changes are appended
// to the daemon's event log, with settled entities written to the box's transcript.
package agents

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/cgroup"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/harness"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/clock"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/fsutil"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/proc"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/transcript"
)

// DefaultMaxRunningThreads is the per-instance running-thread limit (section 4.6b).
const DefaultMaxRunningThreads = 4

// Version is the daemon version sent as ACP clientInfo.
var Version = "dev"

// PendingInteractionBusy is how long a pending interaction keeps the box awake (section 4.3a).
const PendingInteractionBusy = 15 * time.Minute

// activityInterval is how stale a session row's last activity may get before activity alone re-emits it.
const activityInterval = 10 * time.Second

// Emitter appends events to the daemon's event log.
type Emitter interface {
	Emit(ev *devboxv1.DaemonEvent)
}

// EmitterFunc adapts a function to Emitter.
type EmitterFunc func(ev *devboxv1.DaemonEvent)

// Emit implements Emitter.
func (f EmitterFunc) Emit(ev *devboxv1.DaemonEvent) { f(ev) }

// Launcher builds an agent's launch spec.
type Launcher interface {
	Spec(launch *devboxv1.AgentLaunch, endpoints *devboxv1.HarnessEndpoints, bootModel string) (*harness.Spec, error)
}

// WorktreeFunc creates per-thread worktrees and returns the session cwd.
type WorktreeFunc func(threadID string, repos []string) (string, error)

// Options configure a Manager.
type Options struct {
	Home     string
	StateDir string
	Emitter  Emitter
	// Head is the event log's latest offset, which timeline pages report as their delta offset.
	Head func() uint64
	// Transcript stores settled entities; in memory when nil.
	Transcript *transcript.Store
	Launcher   Launcher
	// Supervisor runs the harness processes.
	Supervisor *proc.Supervisor
	// Workload is the capped cgroup harness processes start in, with every command they run (nil: uncapped).
	Workload   *cgroup.Placement
	Clock      clock.Clock
	Log        *slog.Logger
	MaxRunning int
	// Endpoints returns the harness endpoints from Initialize.
	Endpoints func() *devboxv1.HarnessEndpoints
	// Worktrees creates thread worktrees (workspace package).
	Worktrees WorktreeFunc
	// Checkouts lists the workspace's checkouts for the instance aggregate.
	Checkouts func() []*devboxv1.Checkout
	// ExtraMCPServers are added to every session (e.g. the Playwright MCP driving the sandbox browser).
	ExtraMCPServers func() []any
	// OnAgentProcess is told about every harness process start and stop (credential managers hook in here).
	OnAgentProcess func(agent devboxv1.AgentType, started bool)
	// ReviewClient calls the AI proxy's decisions route for reviewed AUTO; http.DefaultClient when nil.
	ReviewClient *http.Client
	// OnBusyChange is told BusyReasons may have changed (a background command started or ended). It's called
	// under the manager's locks, so it must not block or call back in.
	OnBusyChange func()
	// MemoryCurrent reports whether this process's state may be written to the home. It's false once the box was
	// restored from an older memory snapshot than the home's state: flushing then would overwrite the home's
	// threads, transcript and revisions with older ones. Nil means always.
	MemoryCurrent func() bool
	// TaskProcesses finds the processes of agents' async tasks (ScanTaskProcesses when nil).
	TaskProcesses TaskProcesses
}

// Manager owns every agent connection, thread and subagent session in the instance.
type Manager struct {
	managed atomic.Bool
	opts    Options
	log     *slog.Logger
	clock   clock.Clock

	ctx    context.Context
	cancel context.CancelFunc

	mu           sync.Mutex
	agyLoginDone chan struct{}
	agyPlan      *agyPlanHint
	instanceID   string
	defaultAgent devboxv1.AgentType
	defaultModel string
	defaultOpts  []*devboxv1.ConfigOptionSetting
	// autonomyDefault and autonomyMax are the runner's autonomy policy; unset means AUTO.
	autonomyDefault devboxv1.Autonomy
	autonomyMax     devboxv1.Autonomy
	// probe lists AUTO on proxy billing too, since the catalog covers subscription-billed instances as well.
	probe bool
	// decisionReview is whether the AI proxy serves decisions, so AUTO can run reviewed by the daemon.
	decisionReview bool
	launches       map[devboxv1.AgentType]*devboxv1.AgentLaunch
	conns          map[devboxv1.AgentType]*agentConn
	starting       map[devboxv1.AgentType]chan struct{}
	threads        map[string]*thread
	// creating counts CreateThread calls per id that may have made worktrees but not yet recorded the thread.
	creating     map[string]int
	sessions     map[string]*session
	interactions map[string]*interaction
	running      int
	waitQ        []*thread
	pending      map[string][]bufferedUpdate
	aggRevision  uint64
	lastAgg      string
	dirty        bool
	// unwritten are settled revisions not yet in the transcript; timelines merge them in until the next flush.
	unwritten map[entityRef]*devboxv1.AcpEntity
	// inflight are revisions taken from unwritten that a Flush is writing outside mu; timelines merge them in too.
	inflight map[entityRef]*devboxv1.AcpEntity
	// ioMu serializes Flush's writes (transcript and thread state) so they land in order, without holding mu over
	// disk I/O and state encoding. Lock order: ioMu, then mu; never wait on ioMu while holding mu.
	ioMu sync.Mutex
	// flushNow asks the background flusher to write now rather than at its next tick.
	flushNow chan struct{}
	// stream names this run's numbering of seqs, each session's last Delta.seq.
	stream string
	seqs   map[string]uint64

	termMu sync.Mutex
	terms  map[string]*clientTerminal

	// lastTaskScan is when verifyTasks last looked for the tasks' processes.
	lastTaskScan time.Time
}

// New returns a Manager. Call Start to load persisted threads and run background work.
func New(opts Options) *Manager {
	if opts.Clock == nil {
		opts.Clock = clock.Real{}
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.MaxRunning <= 0 {
		opts.MaxRunning = DefaultMaxRunningThreads
	}
	if opts.Endpoints == nil {
		opts.Endpoints = func() *devboxv1.HarnessEndpoints { return &devboxv1.HarnessEndpoints{} }
	}
	if opts.ReviewClient == nil {
		opts.ReviewClient = http.DefaultClient
	}
	if opts.Supervisor == nil {
		opts.Supervisor = proc.NewSupervisor(opts.Log)
	}
	if opts.Transcript == nil {
		opts.Transcript = transcript.Memory()
	}
	if opts.Head == nil {
		opts.Head = func() uint64 { return 0 }
	}
	if opts.TaskProcesses == nil {
		opts.TaskProcesses = ScanTaskProcesses
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		opts: opts, log: opts.Log.With("component", "agents"), clock: opts.Clock, ctx: ctx, cancel: cancel,
		launches: map[devboxv1.AgentType]*devboxv1.AgentLaunch{}, conns: map[devboxv1.AgentType]*agentConn{},
		starting: map[devboxv1.AgentType]chan struct{}{}, threads: map[string]*thread{}, sessions: map[string]*session{},
		creating: map[string]int{}, interactions: map[string]*interaction{}, unwritten: map[entityRef]*devboxv1.AcpEntity{},
		stream: uuid.NewString(), seqs: map[string]uint64{}, flushNow: make(chan struct{}, 1),
	}
}

// entityRef identifies an entity across the instance's sessions.
type entityRef struct {
	session string
	typ     devboxv1.EntityType
	id      string
}

// SetManagedRun enables durable admission for harness-owned prompts.
func (m *Manager) SetManagedRun(managed bool) { m.managed.Store(managed) }

// PersistAcceptance records pending and active prompt IDs before an RPC acknowledges
// them or a managed turn begins. ioMu orders this checkpoint with background flushes.
func (m *Manager) PersistAcceptance() error {
	if !m.managed.Load() {
		return nil
	}
	m.ioMu.Lock()
	defer m.ioMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.memoryCurrent() {
		return errors.New("devbox home changed during prompt admission")
	}
	return m.saveLocked()
}

// Configure applies the instance configuration from Initialize.
func (m *Manager) Configure(instanceID string, agent devboxv1.AgentType, model string, options []*devboxv1.ConfigOptionSetting, launches []*devboxv1.AgentLaunch, maxRunning int) {
	m.mu.Lock()
	// Reinitialization may remove the agent or narrow its gateway catalog.
	delete(m.launches, devboxv1.AgentType_AGENT_TYPE_AGY)
	if m.instanceID != instanceID {
		m.agyPlan = nil
	}
	m.instanceID = instanceID
	m.defaultAgent, m.defaultModel, m.defaultOpts = agent, model, options
	for _, l := range launches {
		m.launches[l.GetAgent()] = l
	}
	if m.launches[devboxv1.AgentType_AGENT_TYPE_AGY].GetBilling() != devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION {
		m.agyPlan = nil
	}
	if maxRunning > 0 {
		m.opts.MaxRunning = maxRunning
	}
	m.dirty = true
	old := m.detachStaleAgyLocked()
	m.mu.Unlock()
	if old != nil {
		old.stop(0)
	}
}

// The gateway model list (including the helper model) is fixed at process start.
// Detach before stopping so no new session can use the superseded policy.
func (m *Manager) detachStaleAgyLocked() *agentConn {
	const agent = devboxv1.AgentType_AGENT_TYPE_AGY
	if c := m.conns[agent]; c != nil && !m.agyCurrentLocked(c) {
		delete(m.conns, agent)
		m.detachSessionsLocked(agent)
		return c
	}
	return nil
}

func (m *Manager) agyCurrentLocked(c *agentConn) bool {
	return m.checkAutonomyLocked(c.agent) == nil && proto.Equal(c.launch, m.launches[c.agent])
}

// Start loads persisted threads, re-resumes open threads in the background and runs the settle sweeper and
// index flusher.
func (m *Manager) Start() error {
	if err := m.load(); err != nil {
		return err
	}
	m.recoverStarts()
	go m.background()
	return nil
}

// recoverStarts picks up threads whose background start a restart interrupted: one with prompts queued starts
// again, others report the interruption and start on their next prompt or resume.
func (m *Manager) recoverStarts() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.threads {
		if !t.open() {
			continue
		}
		if t.session != nil {
			if len(t.queue) > 0 {
				m.waitLocked(t)
			}
			continue
		}
		t.start = &startSpec{cwd: m.resolveCwd(t.cwd), repos: t.worktrees, model: t.model, autonomy: t.autonomy}
		if t.autonomy == devboxv1.Autonomy_AUTONOMY_UNSPECIFIED {
			t.start.autonomy = m.autonomyDefaultLocked()
		}
		if len(t.worktrees) > 0 {
			t.start.cwd = m.opts.Home
		}
		if len(t.queue) > 0 {
			m.beginStartLocked(t)
		} else {
			t.startErr = errors.New("the box restarted before this thread's session started; send a prompt to start it")
			t.dirty, m.dirty = true, true
		}
	}
	m.pumpLocked()
}

// Stop stops every agent connection.
func (m *Manager) Stop(ctx context.Context) {
	m.cancel()
	m.mu.Lock()
	conns := make([]*agentConn, 0, len(m.conns))
	for _, c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	for _, c := range conns {
		c.stop(2 * time.Second)
	}
	m.Flush()
}

func (m *Manager) background() {
	settle := m.clock.NewTicker(time.Second)
	flush := m.clock.NewTicker(300 * time.Millisecond)
	defer settle.Stop()
	defer flush.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-settle.C():
			m.verifyTasksDue()
			m.settleQuiet()
		case <-flush.C():
			m.Flush()
		case <-m.flushNow:
			m.Flush()
		}
	}
}

// emitLocked appends an event to the log. Called with m.mu held so log order matches state order.
func (m *Manager) emitLocked(ev *devboxv1.DaemonEvent) {
	if m.opts.Emitter != nil {
		// Records are snapshots; the live objects keep changing.
		m.opts.Emitter.Emit(proto.Clone(ev).(*devboxv1.DaemonEvent))
	}
}

// emitDeltaLocked numbers a delta in its session's sequence (notices are live-only and stay unnumbered) and emits it.
func (m *Manager) emitDeltaLocked(d *devboxv1.Delta) {
	d.InstanceId = m.instanceID
	if d.GetSessionId() != "" && d.GetOp() != devboxv1.DeltaOp_DELTA_OP_NOTICE {
		m.seqs[d.GetSessionId()]++
		d.Seq, d.Stream = m.seqs[d.GetSessionId()], m.stream
	}
	m.emitLocked(&devboxv1.DaemonEvent{Event: &devboxv1.DaemonEvent_Delta{Delta: d}})
}

func (m *Manager) emitConditionLocked(typ, severity, msg string, active bool) {
	m.emitLocked(&devboxv1.DaemonEvent{Event: &devboxv1.DaemonEvent_Condition{Condition: &devboxv1.DaemonCondition{
		Type: typ, Severity: severity, Message: msg, Active: active,
	}}})
}

// Flush emits dirty session rows and the instance aggregate, then writes settled entities to the transcript and
// persists thread state. The writes run outside mu, so prompts and agent updates don't wait on the disk.
func (m *Manager) Flush() {
	m.ioMu.Lock()
	defer m.ioMu.Unlock()
	m.mu.Lock()
	m.emitRowsLocked()
	w := m.takeWritesLocked()
	m.mu.Unlock()
	m.write(w)
}

// flushLocked emits dirty rows and the aggregate now, and has the background flusher write them out.
func (m *Manager) flushLocked() {
	m.emitRowsLocked()
	if len(m.unwritten) > 0 || m.dirty {
		select {
		case m.flushNow <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) memoryCurrent() bool {
	return m.opts.MemoryCurrent == nil || m.opts.MemoryCurrent()
}

// pendingWrites are what one Flush writes outside mu.
type pendingWrites struct {
	entities []*devboxv1.AcpEntity
	state    []byte
}

// takeWritesLocked moves unwritten entities to inflight and encodes thread state if it changed. Requires ioMu.
func (m *Manager) takeWritesLocked() pendingWrites {
	var w pendingWrites
	if !m.memoryCurrent() {
		return w
	}
	if len(m.unwritten) > 0 {
		w.entities = make([]*devboxv1.AcpEntity, 0, len(m.unwritten))
		for _, e := range m.unwritten {
			w.entities = append(w.entities, e)
		}
		m.inflight, m.unwritten = m.unwritten, map[entityRef]*devboxv1.AcpEntity{}
	}
	if m.dirty && m.opts.StateDir != "" {
		data, err := m.encodeStateLocked()
		if err != nil {
			m.log.Error("persist threads", "err", err)
		} else {
			m.dirty = false
			w.state = data
		}
	}
	return w
}

// write performs a Flush's writes. Requires ioMu, not mu.
func (m *Manager) write(w pendingWrites) {
	if len(w.entities) > 0 {
		// Stop's final flush runs after the manager's context is cancelled.
		err := m.opts.Transcript.Append(context.WithoutCancel(m.ctx), w.entities)
		m.mu.Lock()
		if err != nil {
			m.log.Error("writing transcript", "entities", len(w.entities), "err", err)
			// retried next flush; a newer revision taken meanwhile wins
			for k, e := range m.inflight {
				if _, ok := m.unwritten[k]; !ok {
					m.unwritten[k] = e
				}
			}
		}
		m.inflight = nil
		m.mu.Unlock()
	}
	if w.state != nil {
		if err := fsutil.WriteFileAtomic(m.statePath(), w.state, 0o600); err != nil {
			m.log.Error("persist threads", "err", err)
			m.mu.Lock()
			m.dirty = true
			m.mu.Unlock()
		}
	}
}

func (m *Manager) emitRowsLocked() {
	if !m.memoryCurrent() {
		return
	}
	now := m.clock.Now()
	// Revisions and entity positions must stay monotonic across restarts, so a flush that moves them persists.
	// Rows go dirty whenever their session gains an entity, so this covers positions too.
	for _, t := range m.threads {
		key := activityKey(m.threadActivityLocked(t))
		if t.dirty || activityDue(t.session) || key != t.reportedActivity {
			t.dirty = false
			t.rev++
			m.dirty = true
			t.reportedActivity = key
			m.emitLocked(&devboxv1.DaemonEvent{Event: &devboxv1.DaemonEvent_Session{Session: m.threadRowLocked(t)}})
			reported(t.session)
		}
	}
	for _, s := range m.sessions {
		if s.kind == devboxv1.SessionKind_SESSION_KIND_SUBAGENT && (s.dirty || activityDue(s)) {
			s.dirty = false
			s.rev++
			m.dirty = true
			m.emitLocked(&devboxv1.DaemonEvent{Event: &devboxv1.DaemonEvent_Session{Session: m.subagentRowLocked(s)}})
			reported(s)
		}
	}
	for id, in := range m.interactions {
		if in.proto.GetState() != devboxv1.InteractionState_INTERACTION_STATE_PENDING && now.Sub(in.proto.GetAnsweredAt().AsTime()) > 10*time.Minute {
			delete(m.interactions, id)
		}
	}
	agg := m.aggregateLocked()
	key := acp.MustJSON(map[string]any{"f": agg.Foreground, "r": agg.RunningThreads, "w": agg.WaitingThreads, "c": connKey(agg.Connections), "k": checkoutKey(agg.Checkouts)})
	if string(key) != m.lastAgg {
		m.lastAgg = string(key)
		m.aggRevision++
		m.dirty = true
		agg.Revision = m.aggRevision
		m.emitLocked(&devboxv1.DaemonEvent{Event: &devboxv1.DaemonEvent_Aggregate{Aggregate: agg}})
	}
}

// activityDue is whether a session's only change, its last activity, has drifted far enough from the last emitted
// row to be worth re-emitting.
func activityDue(s *session) bool {
	return s != nil && s.lastActivity.Sub(s.reportedActivity) >= activityInterval
}

func reported(s *session) {
	if s != nil {
		s.reportedActivity = s.lastActivity
	}
}

func connKey(cs []*devboxv1.AgentConnection) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.GetAgent().String()+":"+c.GetState()+":"+c.GetBilling().String())
	}
	return out
}

func checkoutKey(cs []*devboxv1.Checkout) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.GetPath()+"@"+c.GetHeadSha()+c.GetBranch())
	}
	return out
}

func (m *Manager) aggregateLocked() *devboxv1.InstanceAggregate {
	agg := &devboxv1.InstanceAggregate{
		Foreground:     devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE,
		RunningThreads: int32(m.running),
		WaitingThreads: int32(len(m.waitQ)),
		Connections:    m.connectionsLocked(),
	}
	for _, t := range m.threads {
		switch m.threadActivityLocked(t).state {
		case devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION:
			agg.Foreground = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION
		case devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING:
			if agg.Foreground != devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_REQUIRES_ACTION {
				agg.Foreground = devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_RUNNING
			}
		}
	}
	if m.opts.Checkouts != nil {
		agg.Checkouts = m.opts.Checkouts()
	}
	return agg
}

// Connections returns the live agent connections.
func (m *Manager) Connections() []*devboxv1.AgentConnection {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connectionsLocked()
}

func (m *Manager) connectionsLocked() []*devboxv1.AgentConnection {
	out := make([]*devboxv1.AgentConnection, 0, len(m.conns))
	for _, c := range m.conns {
		out = append(out, c.info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetAgent() < out[j].GetAgent() })
	return out
}

func (m *Manager) threadRowLocked(t *thread) *devboxv1.Session {
	row := &devboxv1.Session{
		ThreadId:      t.id,
		Kind:          devboxv1.SessionKind_SESSION_KIND_THREAD,
		Agent:         t.agent,
		Cwd:           t.cwd,
		WorktreeRepos: t.worktrees,
		Status:        t.status(),
		CreatedBy:     t.createdBy,
		CreatedAt:     timestamppb.New(t.createdAt),
		Imported:      t.imported,
		Revision:      t.rev,
		Title:         t.title,
		QueuedPrompts: t.queuedProtos(),
	}
	if s := t.session; s != nil {
		fillSessionRow(row, s)
	} else {
		row.Foreground = startingForeground(t, m.clock.Now())
	}
	row.Foreground = withActivity(row.Foreground, m.threadActivityLocked(t))
	return row
}

// startingForeground is the foreground of a thread with no session yet, with the error of a start that failed.
func startingForeground(t *thread, now time.Time) *devboxv1.ForegroundState {
	fg := &devboxv1.ForegroundState{State: devboxv1.ForegroundStateKind_FOREGROUND_STATE_KIND_IDLE, UpdatedAt: timestamppb.New(now)}
	if t.startErr != nil {
		fg.StopReason, fg.Error = stopReasonError, agentErrorOf(t.startErr)
	}
	return fg
}

func (m *Manager) subagentRowLocked(s *session) *devboxv1.Session {
	row := &devboxv1.Session{
		Kind:             devboxv1.SessionKind_SESSION_KIND_SUBAGENT,
		ParentSessionId:  s.parent,
		ParentToolCallId: s.parentToolCall,
		Agent:            s.agent,
		Cwd:              s.cwd,
		Status:           devboxv1.ThreadStatus_THREAD_STATUS_ACTIVE,
		CreatedAt:        timestamppb.New(s.createdAt),
		Revision:         s.rev,
	}
	fillSessionRow(row, s)
	row.Foreground = withActivity(row.Foreground, m.subagentActivityLocked(s))
	return row
}

func fillSessionRow(row *devboxv1.Session, s *session) {
	row.SessionId = s.id
	if s.title != "" {
		row.Title = s.title
	}
	row.LastActivityAt = timestamppb.New(s.lastActivity)
	row.EntityCount = s.store.Count()
	row.Foreground = s.foreground
	row.ConfigOptions = s.configProtos()
	row.AvailableCommands = s.commands
	row.Usage = s.usage
	row.Meta = acp.StructOf(s.meta)
}

// BusyReasons reports agent activity for idle detection: running turns and fresh pending interactions. A turn
// that has waited on an answer for PendingInteractionBusy without its transcript moving isn't running: nothing
// happens until someone answers, the box suspends with the turn intact, and answering wakes it.
func (m *Manager) BusyReasons(now time.Time) []*devboxv1.BusyReason {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*devboxv1.BusyReason
	if m.agyLoginDone != nil {
		out = append(out, &devboxv1.BusyReason{Kind: devboxv1.BusyReasonKind_BUSY_REASON_KIND_INTERACTIVE_STREAM, Detail: "Google sign-in"})
	}
	unanswered := map[*thread]bool{}
	for _, in := range m.interactions {
		if in.proto.GetState() != devboxv1.InteractionState_INTERACTION_STATE_PENDING {
			continue
		}
		created := in.proto.GetCreatedAt().AsTime()
		if now.Sub(created) < PendingInteractionBusy {
			out = append(out, &devboxv1.BusyReason{
				Kind: devboxv1.BusyReasonKind_BUSY_REASON_KIND_PENDING_INTERACTION, Detail: in.proto.GetTitle(),
				ThreadId: in.proto.GetThreadId(), Until: timestamppb.New(created.Add(PendingInteractionBusy)),
			})
		} else if in.session != nil && in.session.thread != nil {
			unanswered[in.session.thread] = true
		}
	}
	for _, t := range m.threads {
		if t.running && unanswered[t] && now.Sub(m.lastChangeLocked(t)) >= PendingInteractionBusy {
			continue
		}
		// background commands are reported on their own (commandReasonsLocked)
		if t.running || t.waiting || len(t.queue) > 0 || m.threadActivityLocked(t).cause.turn() || m.housekeepingLocked(t) {
			out = append(out, &devboxv1.BusyReason{Kind: devboxv1.BusyReasonKind_BUSY_REASON_KIND_AGENT_TURN, Detail: t.displayTitle(), ThreadId: t.id})
		}
	}
	out = append(out, m.commandReasonsLocked()...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].GetThreadId() != out[j].GetThreadId() {
			return out[i].GetThreadId() < out[j].GetThreadId()
		}
		return out[i].GetTerminalId() < out[j].GetTerminalId()
	})
	return out
}

func (m *Manager) busyChanged() {
	if m.opts.OnBusyChange != nil {
		m.opts.OnBusyChange()
	}
}

// commandReasonsLocked reports the commands agents still run, which outlive turns: background tasks (a backgrounded
// command or a Monitor, after which the agent wakes itself) and terminals agents started through the client.
func (m *Manager) commandReasonsLocked() []*devboxv1.BusyReason {
	var out []*devboxv1.BusyReason
	command := func(s *session, id string, task bgTask) {
		r := &devboxv1.BusyReason{Kind: devboxv1.BusyReasonKind_BUSY_REASON_KIND_TERMINAL_JOB, Detail: task.label,
			TerminalId: id, ToolCallId: task.toolCallID}
		// a terminal's own id, so console can find its output in the transcript
		if task.terminalID != "" {
			r.TerminalId = task.terminalID
		}
		if s != nil && s.thread != nil {
			r.ThreadId = s.thread.id
		}
		out = append(out, r)
	}
	for _, s := range m.sessions {
		if !s.attached {
			continue
		}
		for id, task := range s.tasks {
			command(s, id, task)
		}
	}
	m.termMu.Lock()
	defer m.termMu.Unlock()
	for id, t := range m.terms {
		select {
		case <-t.done:
		default:
			command(m.sessions[t.session], id, bgTask{label: strings.Join(t.cmd.Args, " "), terminalID: id})
		}
	}
	return out
}

// lastChangeLocked is when anything in the thread's transcript, or its subagents', last changed.
func (m *Manager) lastChangeLocked(t *thread) time.Time {
	var last time.Time
	for _, s := range m.sessions {
		if s.thread == t && s.store != nil && s.store.LastChange().After(last) {
			last = s.store.LastChange()
		}
	}
	return last
}

func (m *Manager) statePath() string { return filepath.Join(m.opts.StateDir, "threads.json") }
