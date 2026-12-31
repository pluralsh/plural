package core

import (
	"context"
	"fmt"
	"time"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

// ---- the runners' instance update policies (PROD-5487) ----
//
// The gateway applies its runners' spec.instanceUpdatePolicy to its own instances, from memory: console only shows
// what it reports and passes on an owner's "Update instance" (RebaseInstance).
//
//	onResume   a suspended instance behind its runner's revision moves to it when it's resumed (updateOnResume)
//	onIdle     onResume, and a running instance moves once its daemon reports it idle
//	forceAfter whatever the mode, an instance still behind the revision forceAfter after it became ready moves even
//	           while in use; until then its status carries that deadline, which console shows its users
//
// A suspended instance is never woken for an update: it moves when it's resumed. Moves run at most
// Config.UpdateMoves at a time, and an instance a move didn't happen for isn't tried again for Config.UpdateRetry.

func (g *Gateway) runUpdatePolicy(ctx context.Context) {
	t := time.NewTicker(g.cfg.UpdateInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		g.updatePass(ctx)
	}
}

// updatePass applies the update policy to every instance once.
func (g *Gateway) updatePass(ctx context.Context) {
	now := g.now()
	for _, inst := range g.list() {
		if inst.isAdopting() {
			continue
		}
		g.applyUpdatePolicy(ctx, inst, now)
	}
}

// updateDecision is what the policy does with one instance.
type updateDecision struct {
	to       revisionTarget
	deadline *time.Time
	// move: now, forced past the deadline or idle under onIdle
	move, forced bool
}

// decideUpdate applies the runner's policy to an instance: the deadline its status should carry and whether to move
// it now.
func (g *Gateway) decideUpdate(ctx context.Context, inst *Instance, now time.Time) (updateDecision, bool) {
	var d updateDecision
	req := inst.request()
	if req.GetAgentRun() {
		// see RebaseInstance: an agent run's box stays on its revision
		return d, false
	}
	rec := inst.record()
	st := rec.status()
	if st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING && st != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		return d, false
	}
	runner, err := g.deps.Runners.Get(ctx, rec.Runner)
	if err != nil {
		return d, false
	}
	to, err := runner.target(0)
	if err != nil || to.revision <= rec.TemplateRevision || to.revision == rec.SkipRevision {
		return d, true
	}
	d.to = to
	// A forced update goes ahead without an agent the instance was offered, as an owner's does; an unattended one
	// keeps them (see RebaseInstance).
	if deadline, ok := runner.forceDeadline(); ok && runner.movable(rec.TemplateRevision, nil, to) == nil {
		d.deadline = &deadline
		d.forced = !now.Before(deadline)
	}
	if st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING || rec.Rebase != nil ||
		rec.rebaseState() == devboxv1.RebaseState_REBASE_STATE_IN_PROGRESS {
		return d, true
	}
	switch {
	case d.forced:
		d.move = true
	case runner.UpdateOnIdle && !inst.inUse():
		d.move = runner.movable(rec.TemplateRevision, req.GetAgents(), to) == nil
	}
	return d, true
}

// forceDeadline is when instances behind the runner's current revision are moved even while in use.
func (r *Runner) forceDeadline() (time.Time, bool) {
	if r.ForceAfter <= 0 || r.RevisionReady.IsZero() {
		return time.Time{}, false
	}
	return r.RevisionReady.Add(r.ForceAfter), true
}

// forcedNow reports whether the runner's forceAfter has passed for its current revision.
func (r *Runner) forcedNow(now time.Time) bool {
	deadline, ok := r.forceDeadline()
	return ok && !now.Before(deadline)
}

func (g *Gateway) applyUpdatePolicy(ctx context.Context, inst *Instance, now time.Time) {
	d, ok := g.decideUpdate(ctx, inst, now)
	if !ok {
		return
	}
	g.setUpdateDeadline(ctx, inst, d.deadline)
	if !d.move {
		return
	}
	if last, ok := g.updateAttempts.Load(inst.ID); ok && now.Sub(last.(time.Time)) < g.cfg.UpdateRetry {
		return
	}
	select {
	case g.updateSlots <- struct{}{}:
	default:
		return // every slot is busy: a later pass
	}
	g.updateAttempts.Store(inst.ID, now)
	reason := "the runner's onIdle update policy"
	if d.forced {
		reason = fmt.Sprintf("forced update, deadline %s", d.deadline.UTC().Format(time.RFC3339))
	}
	g.log.Info("updating instance by policy", "instance", inst.ID, "revision", d.to.revision, "forced", d.forced)
	g.goBackground(func(ctx context.Context) {
		defer func() { <-g.updateSlots }()
		g.rebase(ctx, inst, d.to, reason, !d.forced)
	})
}

// setUpdateDeadline records and reports the deadline the instance's status carries, when it changed.
func (g *Gateway) setUpdateDeadline(ctx context.Context, inst *Instance, deadline *time.Time) {
	inst.mu.Lock()
	cur := inst.rec.UpdateDeadline
	same := (cur == nil && deadline == nil) || (cur != nil && deadline != nil && cur.Equal(*deadline))
	if !same {
		inst.rec.UpdateDeadline = deadline
	}
	inst.mu.Unlock()
	if !same {
		g.reportRecord(ctx, inst)
	}
}
