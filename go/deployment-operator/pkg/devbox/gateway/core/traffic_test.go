package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

// Every box's deltas go up in one PushInstanceDeltas per interval, not one per box: each call is a request KAS
// proxies, so per-box pushes multiplied its load by the number of boxes streaming at once.
func TestDeltasOfEveryBoxShareOnePush(t *testing.T) {
	h := newHarness(t, nil)
	h.g.cfg.DeltaInterval = time.Hour // pushed by hand below
	one, two := h.running("inst-1"), h.running("inst-2")
	// running() returns once an instance reports RUNNING, which it does just before starting its forwarder, and once
	// any forwarder subscribed (inst-1's already counts for inst-2): wait for both forwarders themselves
	h.eventually("both forwarders started", func() bool { return one.forwarder() != nil && two.forwarder() != nil })
	for i, id := range []string{"inst-1", "inst-2", "inst-1"} {
		h.g.get(id).forwarder().deltas <- &devboxv1.Delta{InstanceId: id, Offset: uint64(i + 1)}
	}

	batch := h.g.drainDeltas()
	if len(batch) != 3 {
		t.Fatalf("drained %d deltas, want 3", len(batch))
	}
	var first []uint64
	for _, d := range batch {
		if d.GetInstanceId() == "inst-1" {
			first = append(first, d.GetOffset())
		}
	}
	if len(first) != 2 || first[0] != 1 || first[1] != 3 {
		t.Fatalf("inst-1 deltas out of order: %v", first)
	}
	h.g.sendDeltas(context.Background(), batch)
	h.ingest.mu.Lock()
	pushes, sent := h.ingest.pushes, len(h.ingest.deltas)
	h.ingest.mu.Unlock()
	if pushes != 1 || sent != 3 {
		t.Fatalf("pushes = %d with %d deltas, want 1 with 3", pushes, sent)
	}
	if left := h.g.drainDeltas(); len(left) != 0 {
		t.Fatalf("deltas left behind: %v", left)
	}
}

// Console hears "resuming" when a wake starts, so viewer pings and resume_if_suspended calls stop asking for more
// resumes while it runs, and the suspend reason again (with why) when it fails.
func TestResumeReportsResumingAndFailure(t *testing.T) {
	h := newHarness(t, nil)
	h.running("inst-1")
	req := &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}
	if _, err := h.g.SuspendInstance(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := h.g.ResumeInstance(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	got := h.ingest.statusList()
	if n := len(got); n < 2 || got[n-2] != "PROVISIONING" || got[n-1] != "RUNNING" {
		t.Fatalf("statuses = %v, want PROVISIONING then RUNNING last", got)
	}
	h.ingest.mu.Lock()
	resuming := h.ingest.statuses[len(h.ingest.statuses)-2]
	h.ingest.mu.Unlock()
	if resuming.GetMessage() != resumingMessage {
		t.Fatalf("resuming report = %v", resuming)
	}
	if st := h.g.get("inst-1").status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		t.Fatalf("gateway status = %s", st)
	}

	if _, err := h.g.SuspendInstance(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	h.ate.FailResume = status.Error(codes.InvalidArgument, "template is gone")
	h.ate.FailResumeTimes = 1 << 20
	if _, err := h.g.ResumeInstance(context.Background(), req); err == nil {
		t.Fatal("resume succeeded")
	}
	last := h.ingest.lastStatus()
	if last.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED ||
		last.GetSuspendReason() != devboxv1.SuspendReason_SUSPEND_REASON_USER ||
		!strings.HasPrefix(last.GetMessage(), "resume failed: ") {
		t.Fatalf("last status after a failed resume = %v", last)
	}
	if st := h.g.get("inst-1").status(); st != devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		t.Fatalf("gateway status = %s", st)
	}
}

// Console hears "resuming" when a wake starts, and only the failure report brings it back. If console misses that
// report, the health loop resends it until console takes it: nothing else would (heartbeats don't carry the status,
// and an explicit resume of a "resuming" instance doesn't reach the gateway), leaving it "resuming" for good.
func TestAFailedResumeReportConsoleMissedIsResent(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	req := &devboxv1.InstanceActionRequest{InstanceId: "inst-1"}
	if _, err := h.g.SuspendInstance(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	h.eventually("suspended", func() bool { return inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED })

	failure := func(r *devboxv1.ReportInstanceStatusRequest) bool {
		return r.GetStatus() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED && strings.HasPrefix(r.GetMessage(), "resume failed")
	}
	reported := func() bool {
		h.ingest.mu.Lock()
		defer h.ingest.mu.Unlock()
		for _, s := range h.ingest.statuses {
			if failure(s) {
				return true
			}
		}
		return false
	}
	h.ingest.mu.Lock()
	h.ingest.refuseReport = failure
	h.ingest.mu.Unlock()
	h.ate.FailResume = status.Error(codes.InvalidArgument, "template is gone")
	h.ate.FailResumeTimes = 1 << 20
	if _, err := h.g.ResumeInstance(context.Background(), req); err == nil {
		t.Fatal("resume succeeded")
	}
	if last := h.ingest.lastStatus(); last.GetStatus() != devboxv1.InstanceStatus_INSTANCE_STATUS_PROVISIONING || last.GetMessage() != resumingMessage {
		t.Fatalf("console's last status = %v, want it stuck at resuming", last)
	}

	// console comes back: the next health passes resend the failure
	h.ingest.mu.Lock()
	h.ingest.refuseReport = nil
	h.ingest.mu.Unlock()
	h.eventually("the failure resent", func() bool {
		h.g.healthPass(context.Background())
		return reported()
	})
	if last := h.ingest.lastStatus(); !failure(last) || last.GetSuspendReason() != devboxv1.SuspendReason_SUSPEND_REASON_USER {
		t.Fatalf("console's last status = %v", last)
	}
	// cleared by the resend's goroutine once console acknowledged it
	h.eventually("the delivered report no longer pending", func() bool {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		return inst.pendingReport == nil
	})
}

// A newer status supersedes a report still pending, so a late resend can't put console back on an older one.
func TestANewerStatusSupersedesAPendingReport(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	inst.mu.Lock()
	inst.pendingReport = &devboxv1.ReportInstanceStatusRequest{InstanceId: "inst-1", Status: devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED}
	inst.mu.Unlock()

	h.g.setStatus(context.Background(), inst, statusUpdate{status: devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING})

	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.pendingReport != nil {
		t.Fatal("a newer status left an older report pending")
	}
}
