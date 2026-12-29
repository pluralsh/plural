package core

import (
	"context"
	"time"

	devboxv1 "github.com/pluralsh/console/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

// The health loop reconciles every instance with its actor's state on Substrate, whatever touches the instance.
// Lifecycle operations only see the actor they act on, and the unresponsive backstop waits UnresponsiveAfter and
// defers to leases, so a box that crashed while nobody suspended or resumed it stayed RUNNING, with console's
// threads stuck mid-turn and every call through the router failing. Substrate has no watch: the loop lists each
// atespace's actors every HealthInterval, and the forwarder asks for an immediate check when its daemon stream
// breaks.
//
// What each divergence gets, under the instance's op lock (a lifecycle operation in flight handles its own actor,
// so the loop skips instances it holds and looks again next pass):
//
//	actor CRASHED or REVERTING      revert to the last snapshot, record SUSPENDED, reset console's index
//
// Each pass also retries an index reset console hasn't confirmed yet.
//	actor SUSPENDED, record awake   record SUSPENDED (Substrate suspended it, draining a worker say)
//	actor RUNNING, record SUSPENDED adopt it: initialize the daemon, record RUNNING, forward its events
//	actor RESUMING or SUSPENDING    after StuckAfter, finish suspending it
//	actor gone                      fail the instance

// healthCheckSpacing is the least time between two immediate checks of one instance.
const healthCheckSpacing = 5 * time.Second

func (g *Gateway) runHealth(ctx context.Context) {
	t := time.NewTicker(g.cfg.HealthInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		g.healthPass(ctx)
	}
}

// healthPass reconciles every instance that has an actor, listing each atespace once.
func (g *Gateway) healthPass(ctx context.Context) {
	byAtespace := map[string][]*Instance{}
	for _, inst := range g.list() {
		// adoption owns an instance loaded after a restart until it has seen the actor: the record may be stale (a
		// running box recorded as suspended), and adoption retries while Substrate doesn't answer
		if !hasActor(inst.status()) || inst.isAdopting() {
			continue
		}
		g.retryReset(inst)
		g.retryReport(inst)
		ref := inst.ref()
		// an empty atespace lists every atespace's actors
		if ref.Name == "" || ref.Atespace == "" {
			continue
		}
		byAtespace[ref.Atespace] = append(byAtespace[ref.Atespace], inst)
	}
	for atespace, insts := range byAtespace {
		list, err := g.deps.Actors.ListActors(ctx, atespace)
		if err != nil {
			g.log.Error(err, "listing actors for the health check", "atespace", atespace)
			continue
		}
		found := make(map[string]*ateapi.Actor, len(list))
		for _, a := range list {
			found[a.GetMetadata().GetName()] = a
		}
		for _, inst := range insts {
			g.reconcileActor(inst, found[inst.ref().Name])
		}
	}
}

// checkActor reconciles one instance with its actor right away, at most once per healthCheckSpacing.
func (g *Gateway) checkActor(inst *Instance) {
	now := g.now()
	inst.mu.Lock()
	if !hasActor(inst.rec.status()) || inst.adopting || now.Sub(inst.actorChecked) < healthCheckSpacing {
		inst.mu.Unlock()
		return
	}
	inst.actorChecked = now
	inst.mu.Unlock()
	g.goBackground(func(ctx context.Context) {
		a, err := g.deps.Actors.GetActor(ctx, inst.ref())
		if err != nil && !substrate.IsNotFound(err) {
			g.log.V(1).Info("checking actor", "instance", inst.ID, "error", err.Error())
			return
		}
		g.reconcileActor(inst, a)
	})
}

// hasActor is whether an instance in this status has an actor the health loop watches: provisioning creates it,
// and an ended instance's is deleted.
func hasActor(s devboxv1.InstanceStatus) bool {
	switch s {
	case devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING, devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED,
		devboxv1.InstanceStatus_INSTANCE_STATUS_SNAPSHOTTING:
		return true
	}
	return false
}

// reconcileActor compares an instance with its actor (nil when it doesn't exist) and, when they diverge, repairs
// it in the background unless a lifecycle operation holds the instance.
func (g *Gateway) reconcileActor(inst *Instance, a *ateapi.Actor) {
	now := g.now()
	state := a.GetStatus().GetState()
	inst.mu.Lock()
	if state != inst.actorState || inst.actorStateSince.IsZero() {
		inst.actorState, inst.actorStateSince = state, now
	}
	since := inst.actorStateSince
	st := inst.rec.status()
	inst.mu.Unlock()
	if !hasActor(st) || !diverged(st, a, now.Sub(since), g.cfg) {
		return
	}
	if !inst.op.TryLock() {
		return
	}
	g.goBackground(func(ctx context.Context) {
		defer inst.op.Unlock()
		// the list can be a pass old and the lock was free for anything in between: decide on a fresh read
		a, err := g.deps.Actors.GetActor(ctx, inst.ref())
		if err != nil && !substrate.IsNotFound(err) {
			g.log.Error(err, "reading actor for the health check", "instance", inst.ID)
			return
		}
		inst.mu.Lock()
		since := inst.actorStateSince
		inst.mu.Unlock()
		if st := inst.status(); hasActor(st) && diverged(st, a, g.now().Sub(since), g.cfg) {
			g.repairLocked(ctx, inst, a)
		}
	})
}

// diverged is whether an instance in status st needs repair given its actor (nil when gone), which has been in
// its state for held.
func diverged(st devboxv1.InstanceStatus, a *ateapi.Actor, held time.Duration, cfg Config) bool {
	if a == nil {
		return true
	}
	switch a.GetStatus().GetState() {
	case ateapi.ActorState_ACTOR_STATE_CRASHED, ateapi.ActorState_ACTOR_STATE_REVERTING:
		return true
	case ateapi.ActorState_ACTOR_STATE_SUSPENDED:
		return awake(st)
	case ateapi.ActorState_ACTOR_STATE_RUNNING:
		// a resume holds the op lock until it records RUNNING; one seen running for a whole pass was woken by
		// someone else (atenet-router resumes actors for their traffic)
		return st == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED && held >= cfg.HealthInterval
	case ateapi.ActorState_ACTOR_STATE_RESUMING, ateapi.ActorState_ACTOR_STATE_SUSPENDING:
		return held >= cfg.StuckAfter
	}
	return false
}

// repairLocked brings an instance in line with its actor. Called with inst.op held.
func (g *Gateway) repairLocked(ctx context.Context, inst *Instance, a *ateapi.Actor) {
	st := inst.status()
	ref := inst.ref()
	if a == nil {
		g.log.Info("the instance's actor no longer exists; failing it", "instance", inst.ID, "actor", ref.String())
		if err := g.endLocked(ctx, inst, devboxv1.InstanceStatus_INSTANCE_STATUS_FAILED, "the instance's actor no longer exists"); err != nil {
			g.log.Error(err, "failing instance whose actor is gone", "instance", inst.ID)
		}
		return
	}
	switch state := a.GetStatus().GetState(); state {
	case ateapi.ActorState_ACTOR_STATE_CRASHED, ateapi.ActorState_ACTOR_STATE_REVERTING:
		g.recoverCrashLocked(ctx, inst, a)
	case ateapi.ActorState_ACTOR_STATE_SUSPENDED:
		g.log.Info("actor was suspended under a running instance; recording it suspended", "instance", inst.ID)
		inst.stopForwarder()
		g.setStatus(ctx, inst, statusUpdate{
			status:  devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED,
			reason:  devboxv1.SuspendReason_SUSPEND_REASON_EVICTION,
			message: "the box was suspended by its host",
		})
	case ateapi.ActorState_ACTOR_STATE_RUNNING:
		g.log.Info("actor is running under a suspended instance; adopting it", "instance", inst.ID)
		if err := g.wake(ctx, inst); err != nil {
			g.log.Error(err, "initializing an actor woken outside the gateway", "instance", inst.ID)
			return
		}
		g.setStatus(ctx, inst, statusUpdate{status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING})
		g.startForwarder(inst)
	default:
		g.log.Info("actor stuck; finishing its suspend", "instance", inst.ID, "state", state.String(), "status", st.String())
		inst.stopForwarder()
		sctx, cancel := context.WithTimeout(ctx, g.cfg.SuspendTimeout)
		defer cancel()
		if err := g.deps.Actors.Suspend(sctx, ref, true); err != nil {
			if msg, ok := g.recoverSuspend(ctx, inst, err); ok {
				g.setStatus(ctx, inst, statusUpdate{status: devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED, reason: devboxv1.SuspendReason_SUSPEND_REASON_DAEMON_UNRESPONSIVE, message: msg})
				return
			}
			g.log.Error(err, "suspending a stuck actor", "instance", inst.ID)
			if awake(st) {
				g.startForwarder(inst)
			}
			return
		}
		if awake(st) {
			g.setStatus(ctx, inst, statusUpdate{
				status:  devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED,
				reason:  devboxv1.SuspendReason_SUSPEND_REASON_DAEMON_UNRESPONSIVE,
				message: "the box was stuck " + actorStateName(state) + " and was suspended",
			})
		}
	}
}

// recoverCrashLocked reverts a crashed actor to its last snapshot and records the instance suspended. A failed
// revert still leaves it suspended: the actor isn't running, and the next resume re-enters the revert.
func (g *Gateway) recoverCrashLocked(ctx context.Context, inst *Instance, a *ateapi.Actor) {
	crash := a.GetStatus().GetCrash().GetMessage()
	inst.stopForwarder()
	g.markReverted(ctx, inst)
	if err := g.deps.Actors.Revert(ctx, inst.ref()); err != nil {
		g.log.Error(err, "reverting crashed actor; the next resume retries it", "instance", inst.ID, "crash", crash)
	} else {
		g.log.Info("actor crashed; reverted to its last snapshot", "instance", inst.ID, "crash", crash)
	}
	g.setStatus(ctx, inst, statusUpdate{
		status:  devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED,
		reason:  devboxv1.SuspendReason_SUSPEND_REASON_DAEMON_UNRESPONSIVE,
		message: crashedMessage(crash),
		crash:   crashReason(crash),
	})
}

// crashReason is what console records about a crash: Substrate's message, or a generic one, never empty, so console
// can tell a crash's report from the others.
func crashReason(crash string) string {
	if crash == "" {
		return "the box crashed"
	}
	return crash
}

// markReverted records, before a revert is attempted, that the actor goes back to an earlier snapshot, so console
// resets the index it holds for it (see Record.IndexReset). It persists the record: a reset lost to a restart
// leaves console dropping every update of the restored box as stale.
func (g *Gateway) markReverted(ctx context.Context, inst *Instance) {
	inst.mu.Lock()
	inst.rec.IndexReset = true
	inst.reverts++
	inst.mu.Unlock()
	if err := g.save(ctx, inst); err != nil {
		g.log.Error(err, "persisting instance record", "instance", inst.ID)
	}
}

// resetIndex has console reset its index of inst when a revert left that pending, and reports whether none is
// pending any more.
func (g *Gateway) resetIndex(ctx context.Context, inst *Instance) bool {
	inst.resetting.Lock()
	defer inst.resetting.Unlock()
	return g.resetIndexLocked(ctx, inst)
}

// retryReset retries a pending index reset in the background, unless one is already being sent: the forwarder
// only asks for one when it has events to send, and a suspended instance not at all.
func (g *Gateway) retryReset(inst *Instance) {
	inst.mu.Lock()
	pending := inst.rec.IndexReset
	inst.mu.Unlock()
	if !pending || !inst.resetting.TryLock() {
		return
	}
	g.goBackground(func(ctx context.Context) {
		defer inst.resetting.Unlock()
		g.resetIndexLocked(ctx, inst)
	})
}

// resetIndexLocked resends inst's current status with index_reset. Its generation is taken under inst.mu like
// setStatus's, so it can't land after, and undo, a newer status. Called with inst.resetting held.
func (g *Gateway) resetIndexLocked(ctx context.Context, inst *Instance) bool {
	inst.mu.Lock()
	if !inst.rec.IndexReset {
		inst.mu.Unlock()
		return true
	}
	rec, reverts := inst.rec, inst.reverts
	req := statusReport(&rec, inst.idle)
	req.IndexReset, req.Generation = true, g.nextGeneration()
	inst.mu.Unlock()
	if !g.report(ctx, req) {
		return false
	}
	inst.mu.Lock()
	if inst.reverts == reverts {
		inst.rec.IndexReset = false
	}
	rec = inst.rec
	inst.mu.Unlock()
	if err := g.save(ctx, inst); err != nil {
		g.log.Error(err, "persisting instance record", "instance", inst.ID)
	}
	return !rec.IndexReset
}

func actorStateName(s ateapi.ActorState) string {
	switch s {
	case ateapi.ActorState_ACTOR_STATE_RESUMING:
		return "resuming"
	case ateapi.ActorState_ACTOR_STATE_SUSPENDING:
		return "suspending"
	}
	return s.String()
}
