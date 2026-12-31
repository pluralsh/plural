package core

import (
	"context"
	"strings"
	"testing"
	"time"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/substrate/ateapi"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A box that crashes while nobody suspends or resumes it, even with a viewer watching, is reverted on the next
// pass and recorded suspended, and console is told to reset its index before the box runs again.
func TestHealthLoopRevertsACrashedBoxAndResetsTheIndex(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	inst.mu.Lock()
	inst.leases = []*devboxv1.Lease{{Kind: devboxv1.LeaseKind_LEASE_KIND_VIEWER, ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}}
	inst.mu.Unlock()
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")

	h.g.healthPass(context.Background())

	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		t.Fatalf("actor state = %s", got)
	}
	last := h.ingest.lastStatus()
	if !last.GetIndexReset() || !strings.Contains(last.GetMessage(), "work since then was lost") {
		t.Fatalf("status = %v", last)
	}
	// console records the crash, so the people in the box can be told why their work is gone
	h.ingest.mu.Lock()
	crashes := 0
	for _, s := range h.ingest.statuses {
		if s.GetCrash() != "" {
			crashes++
		}
	}
	h.ingest.mu.Unlock()
	if crashes != 1 {
		t.Fatalf("%d reports carry the crash, want the revert's alone", crashes)
	}
	if inst.forwarder() != nil {
		t.Fatal("forwarder still running for a crashed box")
	}
	if inst.record().IndexReset {
		t.Fatal("index reset still pending after console acknowledged it")
	}

	resp, err := h.g.ResumeInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("resume = %v, %v", resp, err)
	}
	if h.ingest.lastStatus().GetIndexReset() {
		t.Fatal("index reset sent twice")
	}
	if crash := h.ingest.lastStatus().GetCrash(); crash != "" {
		t.Fatalf("a later report repeats the crash: %q", crash)
	}
}

// A crash noticed by a lifecycle operation (here a suspend) also has console reset its index.
func TestCrashDuringSuspendResetsTheIndex(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_USER}); err != nil {
		t.Fatal(err)
	}
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if !h.ingest.lastStatus().GetIndexReset() {
		t.Fatalf("status = %v", h.ingest.lastStatus())
	}
}

// A reset console never confirmed survives in the record and is retried by the health loop, even for a box that
// stays suspended.
func TestUnconfirmedIndexResetIsKeptAndRetried(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ingest.mu.Lock()
	h.ingest.refuseResets = true
	h.ingest.mu.Unlock()
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")

	h.g.healthPass(context.Background())

	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	h.eventually("reset given up", func() bool { return inst.resetting.TryLock() })
	inst.resetting.Unlock()
	if rec, err := h.records.Get(context.Background(), "inst-1"); err != nil || !rec.IndexReset {
		t.Fatalf("persisted record = %+v, %v", rec, err)
	}

	h.ingest.mu.Lock()
	h.ingest.refuseResets = false
	h.ingest.mu.Unlock()
	h.g.healthPass(context.Background())

	h.eventually("reset confirmed", func() bool { return !inst.record().IndexReset })
	if !h.ingest.lastStatus().GetIndexReset() || h.ingest.lastStatus().GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("status = %v", h.ingest.lastStatus())
	}
	// the retry runs in the background and persists after clearing the reset in memory
	h.eventually("reset persisted", func() bool {
		rec, err := h.records.Get(context.Background(), "inst-1")
		return err == nil && !rec.IndexReset
	})
}

// The forwarder of a restored box sends console nothing, and acknowledges nothing, until console has reset its
// index: console would skip the box's lower revisions and the daemon trim them.
func TestForwarderWaitsForTheIndexReset(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ingest.mu.Lock()
	h.ingest.refuseResets = true
	h.ingest.mu.Unlock()
	h.g.markReverted(context.Background(), inst)

	ev := &devboxv1.DaemonEvent{Offset: 1, Event: &devboxv1.DaemonEvent_Session{Session: &devboxv1.Session{ThreadId: "th-1", SessionId: "s1", Revision: 1}}}
	h.daemon.events <- ev
	time.Sleep(300 * time.Millisecond)
	h.ingest.mu.Lock()
	indexed := len(h.ingest.indexes)
	h.ingest.refuseResets = false
	h.ingest.mu.Unlock()
	if _, _, _, acks := h.daemon.snapshot(); indexed != 0 || len(acks) != 0 {
		t.Fatalf("forwarded before the reset: %d upserts, acks %v", indexed, acks)
	}
	// what the daemon replays from its acknowledged offset once the forwarder resubscribes
	h.daemon.events <- ev

	h.eventually("indexed", func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		return len(h.ingest.indexes) > 0
	})
	h.ingest.mu.Lock()
	log := strings.Join(h.ingest.log, ",")
	h.ingest.mu.Unlock()
	if !strings.HasSuffix(log, "status:INSTANCE_STATUS_RUNNING,index") || inst.record().IndexReset {
		t.Fatalf("ingest log = %s", log)
	}
}

// A resume that finds the actor crashed has Substrate revert it before resuming, inside Actors.Resume; console
// still hears of the rollback.
func TestResumeOfACrashedActorResetsTheIndex(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_USER}); err != nil {
		t.Fatal(err)
	}
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")

	resp, err := h.g.ResumeInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1"})
	if err != nil || resp.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("resume = %v, %v", resp, err)
	}
	last := h.ingest.lastStatus()
	if !last.GetIndexReset() || last.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING || inst.record().IndexReset {
		t.Fatalf("status = %v", last)
	}
}

// The forwarder's broken stream asks for a check right away instead of waiting for a pass.
func TestCheckActorRecoversACrashRightAway(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")

	// the forwarder checks the actor itself when its stream breaks, which a loaded runner can make it do before the
	// crash: past the spacing between checks, this one runs whatever it already saw
	h.clock.advance(healthCheckSpacing)
	h.g.checkActor(inst)

	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		t.Fatalf("actor state = %s", got)
	}
}

func TestHealthLoopRecordsAnActorSuspendedUnderneath(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_SUSPENDED, "")

	h.g.healthPass(context.Background())

	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if last := h.ingest.lastStatus(); last.GetSuspendReason() != devboxv1.SuspendReason_SUSPEND_REASON_EVICTION || last.GetIndexReset() {
		t.Fatalf("status = %v", last)
	}
}

// An actor woken outside the gateway (atenet-router resumes actors for their traffic) is adopted once it has been
// running for a whole pass: initialized, recorded running, and forwarded.
func TestHealthLoopAdoptsAnActorWokenOutsideTheGateway(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	if _, err := h.g.SuspendInstance(context.Background(), &devboxv1.InstanceActionRequest{InstanceId: "inst-1", Reason: devboxv1.SuspendReason_SUSPEND_REASON_USER}); err != nil {
		t.Fatal(err)
	}
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	inits, _, _, _ := h.daemon.snapshot()
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_RUNNING, "worker-1")

	h.g.healthPass(context.Background())
	if inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatal("adopted an actor seen running only once")
	}
	// then pass once per interval, as the live loop does, until it adopts the actor: a single pass isn't guaranteed to,
	// since the suspend can still hold the instance's lock (passes skip a held instance) and a background actor check
	// that read the actor before it woke can land late and restart how long it has been seen running
	h.eventually("running", func() bool {
		h.clock.advance(h.g.cfg.HealthInterval)
		h.g.healthPass(context.Background())
		return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING && inst.forwarder() != nil
	})
	if after, _, _, _ := h.daemon.snapshot(); after <= inits {
		t.Fatal("adopted daemon wasn't initialized")
	}
}

func TestHealthLoopFailsAnInstanceWhoseActorIsGone(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	if err := h.g.deps.Actors.DeleteActor(context.Background(), inst.ref()); err != nil {
		t.Fatal(err)
	}

	h.g.healthPass(context.Background())

	h.eventually("failed", func() bool { return h.g.get("inst-1") == nil })
	if last := h.ingest.lastStatus(); last.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_FAILED {
		t.Fatalf("status = %v", last)
	}
}

func TestHealthLoopFinishesAStuckSuspend(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_SUSPENDING, "worker-1")

	h.g.healthPass(context.Background())
	if inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatal("acted on an actor that only just started suspending")
	}
	h.clock.advance(h.g.cfg.StuckAfter)
	h.g.healthPass(context.Background())

	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })
	if got := h.ate.State(testAtespace, "dbx-inst-1"); got != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		t.Fatalf("actor state = %s", got)
	}
}

// A healthy instance, and one a lifecycle operation holds, are left alone.
func TestHealthLoopLeavesHealthyAndBusyInstancesAlone(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	before := len(h.ingest.statusList())

	h.g.healthPass(context.Background())

	inst.op.Lock()
	h.ate.SetState(testAtespace, "dbx-inst-1", ateapi.ActorState_ACTOR_STATE_CRASHED, "")
	h.g.healthPass(context.Background())
	time.Sleep(50 * time.Millisecond)
	inst.op.Unlock()

	if got := len(h.ingest.statusList()); got != before || inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("statuses %d -> %d, status %s", before, got, inst.status())
	}
}

// TestHealthLeavesAnAdoptingInstanceToAdoption: until adoption has seen the actor, an instance's record may be
// stale (a running box recorded as suspended), and adoption is retrying; the health loop mustn't reconcile it too.
func TestHealthLeavesAnAdoptingInstanceToAdoption(t *testing.T) {
	h := newHarness(t, nil)
	g2, adopted := restartUnadopted(t, h)
	inst := g2.get("inst-1")
	seen := func() bool {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		return !inst.actorStateSince.IsZero()
	}

	g2.healthPass(context.Background())
	g2.checkActor(inst)
	if seen() {
		t.Fatal("the health loop reconciled an instance adoption hasn't finished with")
	}

	h.ate.SetFailGet(nil, 0)
	waitAdopted(t, adopted)
	g2.healthPass(context.Background())
	if !seen() {
		t.Fatal("the health loop skipped an adopted instance")
	}
}

// Console answers a report older than one it has applied without applying it, index_reset included, and the gateway
// takes that answer as the reset applied. A status report sent while a reset report is in flight would get a newer
// generation and could land first, so the reset would be skipped and the restored box's events dropped: status
// reports wait for the reset report instead, and land after it with a newer generation.
func TestStatusReportsWaitForAResetInFlight(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	inst.mu.Lock()
	inst.rec.IndexReset = true
	inst.mu.Unlock()
	h.ingest.mu.Lock()
	h.ingest.holdResets, h.ingest.resetHeld = make(chan struct{}), make(chan struct{}, 1)
	release := h.ingest.holdResets
	h.ingest.mu.Unlock()

	resetDone := make(chan bool, 1)
	go func() { resetDone <- h.g.resetIndex(context.Background(), inst) }()
	<-h.ingest.resetHeld

	statusDone := make(chan struct{})
	go func() {
		h.g.setStatus(context.Background(), inst, statusUpdate{status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING, message: "after the reset"})
		close(statusDone)
	}()
	resumingDone := make(chan struct{})
	go func() {
		h.g.reportResuming(context.Background(), inst)
		close(resumingDone)
	}()
	select {
	case <-statusDone:
		t.Fatal("a status report went out while a reset report was in flight")
	case <-resumingDone:
		t.Fatal("a resuming report went out while a reset report was in flight")
	case <-time.After(200 * time.Millisecond):
	}

	h.ingest.mu.Lock()
	h.ingest.holdResets = nil
	h.ingest.mu.Unlock()
	close(release)
	if !<-resetDone {
		t.Fatal("the reset wasn't acknowledged")
	}
	<-statusDone
	<-resumingDone

	h.ingest.mu.Lock()
	defer h.ingest.mu.Unlock()
	var reset uint64
	for _, s := range h.ingest.statuses {
		switch {
		case s.GetIndexReset():
			reset = s.GetGeneration()
		case s.GetMessage() == "after the reset" || s.GetMessage() == resumingMessage:
			if reset == 0 || s.GetGeneration() <= reset {
				t.Fatalf("a status report (generation %d) landed before or below the reset (generation %d)", s.GetGeneration(), reset)
			}
		}
	}
	if reset == 0 {
		t.Fatal("no reset report reached console")
	}
}
