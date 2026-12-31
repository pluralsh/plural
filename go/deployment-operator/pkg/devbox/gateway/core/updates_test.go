package core

import (
	"context"
	"testing"
	"time"

	"github.com/samber/lo"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

// policy makes revision 3 current with the given update policy, ready at ready.
func (h *harness) policy(onIdle bool, forceAfter time.Duration, ready time.Time) {
	h.t.Helper()
	h.release(true)
	runners := h.g.deps.Runners.(StaticRunners)
	next := *runners[testRunner]
	next.UpdateOnIdle, next.ForceAfter, next.RevisionReady = onIdle, forceAfter, ready
	runners[testRunner] = &next
}

func setIdle(inst *Instance, idle bool) {
	inst.mu.Lock()
	inst.idle = &devboxv1.IdleState{Idle: idle}
	inst.mu.Unlock()
}

// onIdle moves a running instance once it's idle, and leaves it alone while it's in use.
func TestUpdatePolicyOnIdleMovesIdleInstances(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.policy(true, 0, time.Time{})

	setIdle(inst, false)
	h.g.updatePass(context.Background())
	time.Sleep(50 * time.Millisecond)
	if rec := inst.record(); rec.TemplateRevision != 2 || rec.rebaseState() != devboxv1.RebaseState_REBASE_STATE_UNSPECIFIED {
		t.Fatalf("an instance in use was touched: %+v", rec)
	}

	setIdle(inst, true)
	h.g.updatePass(context.Background())
	h.eventually("running on revision 3", func() bool {
		rec := inst.record()
		return rec.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING && rec.TemplateRevision == 3 &&
			rec.rebaseState() == devboxv1.RebaseState_REBASE_STATE_SUCCEEDED
	})
}

// onResume alone never moves a running instance, idle or not.
func TestUpdatePolicyOnResumeLeavesRunningInstances(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.policy(false, 0, time.Time{})
	setIdle(inst, true)
	h.g.updatePass(context.Background())
	time.Sleep(50 * time.Millisecond)
	if rec := inst.record(); rec.TemplateRevision != 2 {
		t.Fatalf("onResume moved a running instance: %+v", rec)
	}
}

// Before forceAfter has passed, the instance's status carries the deadline; after, it moves even while in use.
func TestUpdatePolicyForceAfter(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	setIdle(inst, false)
	ready := h.g.now()
	h.policy(false, time.Hour, ready)

	h.g.updatePass(context.Background())
	want := ready.Add(time.Hour)
	if rec := inst.record(); rec.UpdateDeadline == nil || !rec.UpdateDeadline.Equal(want) || rec.TemplateRevision != 2 {
		t.Fatalf("record = %+v, want deadline %s and no move yet", rec, want)
	}
	if got := h.ingest.lastStatus().GetUpdateDeadline().AsTime(); !got.Equal(want) {
		t.Fatalf("reported deadline = %s, want %s", got, want)
	}

	h.policy(false, time.Hour, ready.Add(-2*time.Hour))
	h.g.updatePass(context.Background())
	h.eventually("forced onto revision 3", func() bool {
		rec := inst.record()
		return rec.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING && rec.TemplateRevision == 3
	})
	if rec := inst.record(); rec.UpdateDeadline != nil {
		t.Fatalf("the deadline outlived the update: %+v", rec)
	}
	if h.ingest.lastStatus().GetUpdateDeadline() != nil {
		t.Fatalf("the last report still carries a deadline: %v", h.ingest.lastStatus())
	}
}

// A passed deadline applies on resume even in manual mode.
func TestUpdatePolicyForcedOnResumeInManualMode(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.suspended(inst)
	h.policy(false, time.Minute, h.g.now().Add(-time.Hour))
	runners := h.g.deps.Runners.(StaticRunners)
	runners[testRunner].UpdateOnResume = false

	if _, err := h.g.ResumeInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: inst.ID}); err != nil {
		t.Fatal(err)
	}
	if rec := inst.record(); rec.TemplateRevision != 3 || h.template(testActor) != "tmpl-r3" {
		t.Fatalf("a forced update didn't apply on resume: %+v", rec)
	}
}

// A suspended instance is never woken for an update, forced or not.
func TestUpdatePolicyDoesntWakeSuspendedInstances(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.suspended(inst)
	h.policy(true, time.Minute, h.g.now().Add(-time.Hour))
	mark := len(h.ate.CallsSnapshot())
	h.g.updatePass(context.Background())
	time.Sleep(50 * time.Millisecond)
	if rec := inst.record(); rec.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED || rec.TemplateRevision != 2 {
		t.Fatalf("record = %+v", rec)
	}
	for _, c := range h.calls(mark) {
		if c == "ResumeActor" || c == "UpdateActor" {
			t.Fatalf("a suspended instance was touched: %v", h.calls(mark))
		}
	}
}

// An agent run's box is never moved by policy, and carries no deadline.
func TestUpdatePolicySkipsAgentRuns(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	inst.updateRequest(func(req *devboxv1.CreateInstanceRequest) { req.AgentRun = true })
	setIdle(inst, true)
	h.policy(true, time.Minute, h.g.now().Add(-time.Hour))
	h.g.updatePass(context.Background())
	time.Sleep(50 * time.Millisecond)
	if rec := inst.record(); rec.TemplateRevision != 2 || rec.UpdateDeadline != nil {
		t.Fatalf("record = %+v", rec)
	}
}

// The policy starts no more moves at once than Config.UpdateMoves, and doesn't retry an instance too soon.
func TestUpdatePolicyBoundsItsMoves(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	setIdle(inst, true)
	h.policy(true, 0, time.Time{})
	for range cap(h.g.updateSlots) {
		h.g.updateSlots <- struct{}{}
	}
	h.g.updatePass(context.Background())
	time.Sleep(50 * time.Millisecond)
	if rec := inst.record(); rec.TemplateRevision != 2 {
		t.Fatalf("moved without a free slot: %+v", rec)
	}
	for range cap(h.g.updateSlots) {
		<-h.g.updateSlots
	}

	h.g.updateAttempts.Store(inst.ID, h.g.now())
	h.g.updatePass(context.Background())
	time.Sleep(50 * time.Millisecond)
	if rec := inst.record(); rec.TemplateRevision != 2 {
		t.Fatalf("retried within UpdateRetry: %+v", rec)
	}
	h.g.updateAttempts.Delete(inst.ID)
	h.g.updatePass(context.Background())
	h.eventually("moved once a slot is free", func() bool { return inst.record().TemplateRevision == 3 })
}

// The gateway reads the runner's policy from its spec, and counts forceAfter from when the current revision became
// ready (or, for revisions from before readyAt, from when it was created).
func TestRunnerFromCRDUpdatePolicy(t *testing.T) {
	ready, created := metav1.NewTime(time.Unix(2000, 0)), metav1.NewTime(time.Unix(1000, 0))
	runner := &v1alpha1.DevboxRunner{
		Spec: v1alpha1.DevboxRunnerSpec{InstanceUpdatePolicy: &v1alpha1.DevboxInstanceUpdatePolicy{
			Mode:       lo.ToPtr(v1alpha1.DevboxInstanceUpdateOnIdle),
			ForceAfter: &metav1.Duration{Duration: time.Hour},
		}},
		Status: v1alpha1.DevboxRunnerStatus{
			TemplateRevision: lo.ToPtr(int64(3)),
			Revisions:        []v1alpha1.DevboxRevision{{Revision: 3, Name: "r3", CreatedAt: &created, ReadyAt: &ready}},
		},
	}
	r := RunnerFromCRD(runner)
	if !r.UpdateOnResume || !r.UpdateOnIdle || r.ForceAfter != time.Hour || !r.RevisionReady.Equal(ready.Time) {
		t.Fatalf("runner = %+v", r)
	}
	if d, ok := r.forceDeadline(); !ok || !d.Equal(ready.Add(time.Hour)) {
		t.Fatalf("deadline = %s, %v", d, ok)
	}

	runner.Status.Revisions[0].ReadyAt = nil
	runner.Spec.InstanceUpdatePolicy = &v1alpha1.DevboxInstanceUpdatePolicy{Mode: lo.ToPtr(v1alpha1.DevboxInstanceUpdateManual)}
	r = RunnerFromCRD(runner)
	if r.UpdateOnResume || r.UpdateOnIdle || !r.RevisionReady.Equal(created.Time) {
		t.Fatalf("runner = %+v", r)
	}
	if _, ok := r.forceDeadline(); ok {
		t.Fatal("a deadline without forceAfter")
	}
}

// Idle reports and a deadline set concurrently: the newest report console applies (the highest generation) always
// carries the deadline the gateway holds, so the countdown never disappears.
func TestIdleReportsNeverOvertakeANewerDeadline(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	f := &forwarder{g: h.g, inst: inst}
	for i := range 50 {
		deadline := h.g.now().Add(time.Duration(i+1) * time.Minute)
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.setIdle(&devboxv1.IdleState{Idle: i%2 == 0, IdleSince: timestamppb.New(time.Unix(int64(i), 0))})
		}()
		h.g.setUpdateDeadline(context.Background(), inst, &deadline)
		<-done
		h.eventually("idle reported", func() bool {
			inst.mu.Lock()
			defer inst.mu.Unlock()
			return !inst.idleReporting
		})
		h.ingest.mu.Lock()
		var newest *devboxv1.ReportInstanceStatusRequest
		for _, s := range h.ingest.statuses {
			if s.GetInstanceId() == inst.ID && (newest == nil || s.GetGeneration() > newest.GetGeneration()) {
				newest = s
			}
		}
		h.ingest.mu.Unlock()
		if got := newest.GetUpdateDeadline().AsTime(); !got.Equal(deadline) {
			t.Fatalf("round %d: the newest report carries deadline %s, want %s", i, got, deadline)
		}
	}
}
