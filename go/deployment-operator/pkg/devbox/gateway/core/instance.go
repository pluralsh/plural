package core

import (
	"encoding/json"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	devboxv1 "github.com/pluralsh/console/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/actors"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

// Record is the durable state of an instance (see Records), so a restarted gateway can reconcile with console's
// RegisterGateway summaries.
type Record struct {
	InstanceID  string `json:"instanceId"`
	DevboxID    string `json:"devboxId"`
	WorkbenchID string `json:"workbenchId,omitempty"`
	OwnerID     string `json:"ownerId,omitempty"`
	Runner      string `json:"runner"`

	Atespace         string `json:"atespace"`
	Actor            string `json:"actor"`
	Template         string `json:"template,omitempty"`
	TemplateRevision int64  `json:"templateRevision,omitempty"`
	ImageDigest      string `json:"imageDigest,omitempty"`
	// DaemonVersion is the devbox-daemon of TemplateRevision's runtime sidecar.
	DaemonVersion string `json:"daemonVersion,omitempty"`

	// Rebase is set from when the actor is pointed at another revision's template until it has started there
	// once. It is how to get back if it doesn't start.
	Rebase *RebaseIntent `json:"rebase,omitempty"`
	// RebaseState, RebaseMessage and RebaseRevision describe the last move to another revision (RebaseState).
	RebaseState    string `json:"rebaseState,omitempty"`
	RebaseMessage  string `json:"rebaseMessage,omitempty"`
	RebaseRevision int64  `json:"rebaseRevision,omitempty"`
	// SkipRevision is a revision the instance didn't start on; the runner's onResume policy won't try it again.
	SkipRevision int64 `json:"skipRevision,omitempty"`
	// UpdateDeadline is when the runner's forceAfter restarts the instance onto the current revision, while it's
	// behind it (see runUpdatePolicy).
	UpdateDeadline *time.Time `json:"updateDeadline,omitempty"`

	// Zone is the zone the actor is pinned to, where its home lives.
	Zone string `json:"zone,omitempty"`

	Status          string    `json:"status"`
	SuspendReason   string    `json:"suspendReason,omitempty"`
	Message         string    `json:"message,omitempty"`
	RestoredFrom    string    `json:"restoredFrom,omitempty"`
	RestoreFidelity string    `json:"restoreFidelity,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
	SuspendedAt     time.Time `json:"suspendedAt,omitempty"`
	// AwakeSince is when the box's current run, or its last one, started. It's recorded so a gateway restart doesn't
	// start the awake ceiling over.
	AwakeSince time.Time `json:"awakeSince,omitempty"`
	// CeilingDue is set when the daemon's request to suspend at the awake ceiling was ignored (see tooSoon). The
	// daemon asks once a run, so the backstop then enforces the ceiling even while someone is viewing the box.
	CeilingDue bool `json:"ceilingDue,omitempty"`
	// IndexReset is set, durably, before the actor is reverted to an earlier snapshot and cleared once console has
	// reset the index it holds for it; until then the forwarder sends console nothing (see resetIndex).
	IndexReset bool `json:"indexReset,omitempty"`

	// RepositoryScope is set only at birth and cleared if the instance's access widens.
	// An absent value includes legacy instances with unknown repository history.
	RepositoryScope string `json:"repositoryScope,omitempty"`

	// Request is the protojson CreateInstanceRequest, kept current with allowlist and billing changes.
	Request json.RawMessage `json:"request"`
}

// RebaseIntent is the revision an instance was on before its actor was pointed at another template.
type RebaseIntent struct {
	FromTemplate      string `json:"fromTemplate"`
	FromRevision      int64  `json:"fromRevision"`
	FromImageDigest   string `json:"fromImageDigest,omitempty"`
	FromDaemonVersion string `json:"fromDaemonVersion,omitempty"`
	ToTemplate        string `json:"toTemplate"`
	ToRevision        int64  `json:"toRevision"`
}

func (r *Record) rebaseState() devboxv1.RebaseState {
	return devboxv1.RebaseState(devboxv1.RebaseState_value[r.RebaseState])
}

// failRebase records that the move to revision failed.
func (r *Record) failRebase(revision int64, message string) {
	r.RebaseState = devboxv1.RebaseState_REBASE_STATE_FAILED.String()
	r.RebaseMessage = message
	r.RebaseRevision = revision
}

// ActorID is "<atespace>/<actor>".
func (r *Record) ActorID() string { return r.Atespace + "/" + r.Actor }

func (r *Record) status() devboxv1.InstanceStatus {
	return devboxv1.InstanceStatus(devboxv1.InstanceStatus_value[r.Status])
}

// awake is whether an instance in this status has its daemon up.
func awake(s devboxv1.InstanceStatus) bool {
	return s == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING || s == devboxv1.InstanceStatus_INSTANCE_STATUS_SNAPSHOTTING
}

func (r *Record) request() *devboxv1.CreateInstanceRequest {
	req := &devboxv1.CreateInstanceRequest{}
	_ = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(r.Request, req)
	return req
}

func (r *Record) setRequest(req *devboxv1.CreateInstanceRequest) {
	data, _ := protojson.Marshal(req)
	r.Request = data
}

// Instance is one devbox instance managed by this gateway.
type Instance struct {
	ID string

	// op serializes lifecycle operations (provision, suspend, resume, snapshot, cancel).
	op sync.Mutex

	// saving orders writes of the record (see Gateway.save). Taken before mu.
	saving sync.Mutex

	mu       sync.Mutex
	rec      Record
	req      *devboxv1.CreateInstanceRequest
	runner   *Runner
	leases   []*devboxv1.Lease
	leaseGen uint64
	idle     *devboxv1.IdleState
	// idleDirty is an idle state console hasn't been sent; idleReporting, that a reportIdle loop is sending it
	idleDirty, idleReporting bool
	conditions               map[string]*devboxv1.ErrorDetail
	aggregate                *devboxv1.InstanceAggregate
	lastContact              time.Time
	fwd                      *forwarder
	suspending               bool
	// probing is set while confirmUnresponsive checks a silent daemon.
	probing bool
	// actorState is the actor's state as the health loop last saw it, since actorStateSince; actorChecked is when
	// checkActor last looked.
	actorState      ateapi.ActorState
	actorStateSince time.Time
	actorChecked    time.Time
	// resetting serializes index-reset reports, so a late retry can't reset console's index after the forwarder
	// started filling it again; reverts counts markReverted, so a report only clears the reset it carried.
	resetting sync.Mutex
	reverts   uint64
	// pendingReport is a status report console didn't acknowledge that nothing else would repair (see
	// reportSuspended): the health loop resends it until console accepts it or a newer status supersedes it.
	// retryingReport keeps those resends from overlapping.
	pendingReport  *devboxv1.ReportInstanceStatusRequest
	retryingReport sync.Mutex
	// homeRemounted is when remountHome last resumed the instance.
	homeRemounted time.Time
	// waking is the resume in flight, shared by every caller that needs the instance running.
	waking     *wakeOp
	sharedSnap bool
	// scmHosts are the hosts of the box's SCM connections as console reports them; nil until fetched.
	scmHosts []string
	// egressApplied is egressInputs of the runner the actor's egress policy was last applied from; nil until this
	// gateway applies one, since the actor may hold a policy from an older runner or gateway.
	egressApplied any
	// adopting is set from loading the instance's record until adoption has reconciled it with its actor; until
	// then the record's status may be stale (a running box recorded as suspended).
	adopting bool
}

// isAdopting reports whether adoption hasn't yet reconciled the instance with its actor.
func (i *Instance) isAdopting() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.adopting
}

// adoptedInstance is an instance loaded from its record, to be adopted.
func adoptedInstance(rec Record) *Instance {
	inst := newInstance(rec)
	inst.adopting = true
	return inst
}

func newInstance(rec Record) *Instance {
	inst := &Instance{ID: rec.InstanceID, rec: rec, conditions: map[string]*devboxv1.ErrorDetail{}}
	inst.req = rec.request()
	inst.leases = inst.req.GetLeases()
	return inst
}

func (i *Instance) ActorID() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.rec.ActorID()
}

func (i *Instance) ref() actors.Ref {
	i.mu.Lock()
	defer i.mu.Unlock()
	return actors.Ref{Atespace: i.rec.Atespace, Name: i.rec.Actor}
}

func (i *Instance) status() devboxv1.InstanceStatus {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.rec.status()
}

func (i *Instance) record() Record {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.rec
}

func (i *Instance) request() *devboxv1.CreateInstanceRequest {
	i.mu.Lock()
	defer i.mu.Unlock()
	return proto.Clone(i.req).(*devboxv1.CreateInstanceRequest)
}

func (i *Instance) updateRequest(fn func(*devboxv1.CreateInstanceRequest)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	fn(i.req)
	i.rec.setRequest(i.req)
}

// inUse reports whether the instance is running and its daemon hasn't reported it idle.
func (i *Instance) inUse() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.rec.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING && !i.idle.GetIdle()
}

func (i *Instance) idlePolicy() *devboxv1.IdlePolicy {
	i.mu.Lock()
	defer i.mu.Unlock()
	if p := i.req.GetIdlePolicy(); p != nil {
		return p
	}
	if i.runner != nil && i.runner.IdlePolicy != nil {
		return i.runner.IdlePolicy
	}
	return defaultIdlePolicy
}

func (i *Instance) forwarder() *forwarder {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.fwd
}

func (i *Instance) stopForwarder() {
	i.mu.Lock()
	f := i.fwd
	i.fwd = nil
	i.mu.Unlock()
	if f != nil {
		f.stop()
	}
}

func terminal(s devboxv1.InstanceStatus) bool {
	return devboxv1.TerminalInstanceStatus(s)
}

// activeLease reports whether a viewer or deferral lease is in force.
func (i *Instance) activeLease(now time.Time) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, l := range i.leases {
		if l.GetExpiresAt() == nil || l.GetExpiresAt().AsTime().After(now) {
			return true
		}
	}
	return false
}
