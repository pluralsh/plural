package warmer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pluralsh/console/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/actors"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/core"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/homes"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

const atespace = "devbox-large"

type fakeActors struct {
	workers  []*ateapi.Worker
	selector map[string]string
	existing []*ateapi.Actor
	// place picks the node of the i-th boot.
	place     func(i int) string
	resumeErr error
	// onResume, when set, replaces Resume.
	onResume  func(ctx context.Context) error
	listErr   error
	deleteErr error
	// deleteErrs fail the next deletes, one each.
	deleteErrs []error
	// onList runs after the n-th ListWorkers call (from 1), before it returns.
	onList func(n int)
	lists  int

	boots   []actors.Spec
	deleted []string
}

func (f *fakeActors) ListWorkers(context.Context) ([]*ateapi.Worker, error) {
	f.lists++
	err := f.listErr
	if f.onList != nil {
		f.onList(f.lists)
	}
	return f.workers, err
}

func (f *fakeActors) ListActors(context.Context, string) ([]*ateapi.Actor, error) {
	return f.existing, nil
}

func (f *fakeActors) GetActorTemplate(context.Context, actors.Ref) (*ateapi.ActorTemplate, error) {
	return &ateapi.ActorTemplate{
		WorkerSelector: &ateapi.Selector{MatchLabels: f.selector},
		Resources:      &ateapi.ResourceRequirements{Limits: &ateapi.Resources{CpuMillicores: 4000, MemoryBytes: 16 << 30}},
	}, nil
}

func (f *fakeActors) CreateActor(_ context.Context, spec actors.Spec) (*ateapi.Actor, error) {
	f.boots = append(f.boots, spec)
	a := &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Name: spec.Ref.Name, Atespace: spec.Ref.Atespace, Uid: fmt.Sprintf("uid-%d", len(f.boots))}}
	f.existing = append(f.existing, a)
	return a, nil
}

func (f *fakeActors) GetActor(_ context.Context, ref actors.Ref) (*ateapi.Actor, error) {
	for _, a := range f.existing {
		if a.GetMetadata().GetName() == ref.Name {
			return a, nil
		}
	}
	return nil, status.Error(codes.NotFound, "no actor")
}

func (f *fakeActors) Resume(ctx context.Context, _ actors.Ref) error {
	if f.onResume != nil {
		return f.onResume(ctx)
	}
	return f.resumeErr
}

func (f *fakeActors) WaitState(context.Context, actors.Ref, ...ateapi.ActorState) (*ateapi.Actor, error) {
	node := f.place(len(f.boots) - 1)
	return &ateapi.Actor{Status: &ateapi.ActorStatus{
		State:            ateapi.ActorState_ACTOR_STATE_RUNNING,
		WorkerAssignment: &ateapi.WorkerAssignment{NodeName: node},
	}}, nil
}

func (f *fakeActors) DeleteActor(_ context.Context, ref actors.Ref) error {
	if len(f.deleteErrs) > 0 {
		err := f.deleteErrs[0]
		f.deleteErrs = f.deleteErrs[1:]
		return err
	}
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, ref.Name)
	f.existing = slices.DeleteFunc(f.existing, func(a *ateapi.Actor) bool { return a.GetMetadata().GetName() == ref.Name })
	return nil
}

func worker(node string, used int32, poolLabels map[string]string) *ateapi.Worker {
	return &ateapi.Worker{
		Metadata: &ateapi.ResourceMetadata{Name: "w-" + node},
		NodeName: node,
		Labels:   poolLabels,
		Status: &ateapi.WorkerStatus{
			State:           ateapi.WorkerState_WORKER_STATE_ACTIVE,
			RegisteredEpoch: 1,
			Capacity:        &ateapi.WorkerResources{CpuMillicores: 4000, MemoryBytes: 16 << 30, Actors: 100},
			Allocated:       &ateapi.WorkerResources{CpuMillicores: int64(used) * 4000, MemoryBytes: int64(used) * 16 << 30, Actors: used},
		},
	}
}

// sized is a worker with slots instance slots, used of them taken.
func sized(node, pool string, slots, used int32) *ateapi.Worker {
	w := worker(node, used, large)
	w.WorkerNamespace, w.WorkerPool = "ns", pool
	w.Status.Capacity.CpuMillicores *= int64(slots)
	w.Status.Capacity.MemoryBytes *= int64(slots)
	return w
}

type staticRunners []*core.Runner

func (s staticRunners) List(context.Context) ([]*core.Runner, error) { return s, nil }

func runner(template string) *core.Runner {
	return &core.Runner{Name: "devbox-large", Atespace: atespace, Template: template, GoldenTag: template + "-golden"}
}

var large = map[string]string{"pool": "large"}

func newWarmer(f *fakeActors, runners ...*core.Runner) *Warmer {
	return New(Config{}, Deps{Actors: f, Runners: staticRunners(runners), Log: logr.Discard()})
}

func mustPass(t *testing.T, w *Warmer) {
	t.Helper()
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFirstPassOnlyRecordsNodesAndRemovesStaleWarmActors(t *testing.T) {
	f := &fakeActors{
		workers:  []*ateapi.Worker{worker("node-a", 0, large)},
		selector: large,
		existing: []*ateapi.Actor{
			{Metadata: &ateapi.ResourceMetadata{Name: substrate.WarmActorPrefix + "left-behind"}},
			{Metadata: &ateapi.ResourceMetadata{Name: "dbx-instance"}},
		},
	}
	w := newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)
	mustPass(t, w)
	if len(f.boots) != 0 {
		t.Fatalf("booted %v on nodes that existed at startup", f.boots)
	}
	if len(f.deleted) != 1 || f.deleted[0] != substrate.WarmActorPrefix+"left-behind" {
		t.Fatalf("deleted %v, want only the stale warm actor", f.deleted)
	}
}

func TestWarmsANewNodeUntilAnActorLandsThere(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	w := newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.place = func(i int) string { return []string{"node-a", "node-b"}[i] }
	mustPass(t, w)
	if len(f.boots) != 2 {
		t.Fatalf("booted %d warm actors, want 2 (the first landed on the warm node)", len(f.boots))
	}
	spec := f.boots[0]
	if spec.Template != "devbox-large-r2" || spec.SourceTag != "devbox-large-r2-golden" || spec.Preview {
		t.Fatalf("warm actor spec %+v, want the template's golden tag", spec)
	}
	if !substrate.IsWarmActor(spec.Ref.Name) || spec.Ref.Atespace != atespace {
		t.Fatalf("warm actor %s isn't a warm actor of the runner's atespace", spec.Ref)
	}
	if len(f.deleted) != 2 {
		t.Fatalf("deleted %v, want every warm actor deleted", f.deleted)
	}

	mustPass(t, w)
	if len(f.boots) != 2 {
		t.Fatalf("warmed node-b again")
	}
}

func TestGivesUpOnANodeAfterItsAttempts(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	w := newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.place = func(int) string { return "node-a" }
	mustPass(t, w)
	mustPass(t, w)
	if len(f.boots) != defaultAttempts {
		t.Fatalf("booted %d warm actors, want %d", len(f.boots), defaultAttempts)
	}
}

func TestSkipsNodesTheTemplateAlreadyRunsOn(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	w := newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.existing = []*ateapi.Actor{{
		Metadata:      &ateapi.ResourceMetadata{Name: "dbx-instance"},
		ActorTemplate: &ateapi.ObjectRef{Name: "devbox-large-r2"},
		Status: &ateapi.ActorStatus{
			State:            ateapi.ActorState_ACTOR_STATE_RUNNING,
			WorkerAssignment: &ateapi.WorkerAssignment{NodeName: "node-b"},
		},
	}}
	mustPass(t, w)
	if len(f.boots) != 0 {
		t.Fatalf("booted %v on a node an instance already pulled the image on", f.boots)
	}
}

func TestSkipsWorkersOfOtherPoolsAndWorkersWithoutRoom(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	w := newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-small", 0, map[string]string{"pool": "small"}), worker("node-full", 1, large))
	mustPass(t, w)
	if len(f.boots) != 0 {
		t.Fatalf("booted %v for workers the template can't use now", f.boots)
	}

	f.workers[2] = worker("node-full", 0, large)
	f.place = func(int) string { return "node-full" }
	mustPass(t, w)
	if len(f.boots) != 1 {
		t.Fatalf("booted %d warm actors once the worker had room, want 1", len(f.boots))
	}
}

func TestWarmsANewTemplateOnExistingNodes(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{sized("node-a", "large", 2, 0)}, selector: large}
	r := runner("devbox-large-r2")
	w := newWarmer(f, r)
	mustPass(t, w)

	r.Template, r.GoldenTag = "devbox-large-r3", "devbox-large-r3-golden"
	r.Home.Storage = v1alpha1.DevboxHomeZeroFS
	f.place = func(int) string { return "node-a" }
	mustPass(t, w)
	if len(f.boots) != 1 || f.boots[0].Template != "devbox-large-r3" {
		t.Fatalf("boots %v, want one of the new revision", f.boots)
	}
	if f.boots[0].SourceTag != "" || !f.boots[0].Preview {
		t.Fatalf("an external-home template takes its default golden tag under preview, got %+v", f.boots[0])
	}
	if _, ok := w.templates[atespace+"/devbox-large-r2"]; ok {
		t.Fatal("kept the state of a template the runner no longer uses")
	}
}

func TestWarmsTheCurrentRevisionThenOlderOnesInstancesStillRun(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	r := runner("devbox-large-r7")
	r.Home.Storage = v1alpha1.DevboxHomeZeroFS
	r.Revisions = map[int64]core.RunnerRevision{
		5: {Template: "devbox-large-r5", GoldenTag: "devbox-large-r5-golden"},
		6: {Template: "devbox-large-r6", GoldenTag: "devbox-large-r6-golden", Home: core.Home{Storage: v1alpha1.DevboxHomeZeroFS}},
		7: {Template: "devbox-large-r7", GoldenTag: "devbox-large-r7-golden", Home: core.Home{Storage: v1alpha1.DevboxHomeZeroFS}},
	}
	f.existing = []*ateapi.Actor{{
		Metadata:      &ateapi.ResourceMetadata{Name: "dbx-instance"},
		ActorTemplate: &ateapi.ObjectRef{Name: "devbox-large-r6"},
		Status:        &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED},
	}}
	w := newWarmer(f, r)
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.place = func(int) string { return "node-b" }
	mustPass(t, w)
	var templates []string
	for _, b := range f.boots {
		templates = append(templates, b.Template)
	}
	if !slices.Equal(templates, []string{"devbox-large-r7", "devbox-large-r6"}) {
		t.Fatalf("warmed %v, want the current revision, then the one the suspended instance runs, and not r5", templates)
	}
	if !f.boots[0].Preview || f.boots[0].SourceTag != "" {
		t.Fatalf("an external-home revision boots its default golden tag under preview, got %+v", f.boots[0])
	}
}

func TestRetriesAFailedBootNextPass(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	w := newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.resumeErr = errors.New("no worker has room")
	mustPass(t, w)
	if len(f.boots) != 1 || len(f.deleted) != 1 {
		t.Fatalf("boots %d deleted %v, want one failed boot cleaned up", len(f.boots), f.deleted)
	}
	f.resumeErr = nil
	f.place = func(int) string { return "node-b" }
	mustPass(t, w)
	if len(f.boots) != 2 {
		t.Fatalf("booted %d warm actors, want a retry after the failure", len(f.boots))
	}
}

func TestRetriesAFailedDeleteNextPass(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	w := newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.place = func(int) string { return "node-b" }
	f.deleteErr = errors.New("atelet: connection refused")
	mustPass(t, w)
	if len(f.boots) != 1 || len(f.existing) != 1 {
		t.Fatalf("boots %d existing %d, want one warm actor whose delete failed", len(f.boots), len(f.existing))
	}

	f.deleteErr = nil
	mustPass(t, w)
	if len(f.existing) != 0 || len(f.deleted) != 1 || f.deleted[0] != f.boots[0].Ref.Name {
		t.Fatalf("deleted %v, existing %d, want the leaked warm actor deleted", f.deleted, len(f.existing))
	}
	if len(f.boots) != 1 {
		t.Fatalf("booted %d warm actors, want node-b left warm", len(f.boots))
	}
}

func TestRunStopsWhenListingWorkersIsUnimplemented(t *testing.T) {
	f := &fakeActors{listErr: status.Error(codes.Unimplemented, "nope")}
	w := newWarmer(f)
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// After a device starts, Substrate's API has no endpoints for a while: the warmer must try the first pass again
// soon, not a full interval later.
func TestRunRetriesTheFirstPassSoonWhileSubstrateIsUnavailable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &fakeActors{listErr: status.Error(codes.Unavailable, "name resolver error: produced zero addresses")}
	f.onList = func(n int) {
		switch n {
		case 3:
			f.listErr = nil
		case 4:
			cancel()
		}
	}
	w := newWarmer(f)
	w.cfg.Interval = time.Hour
	w.cfg.StartRetry = time.Millisecond
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the warmer waited for the interval instead of retrying the first pass")
	}
	if !w.seeded {
		t.Fatal("warmer never completed its first pass")
	}
}

// Once seeded, a failed pass waits for the next interval as before.
func TestRunWaitsTheIntervalAfterAFailedPassOnceSeeded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	f := &fakeActors{}
	f.onList = func(n int) {
		if n == 1 {
			f.listErr = status.Error(codes.Unavailable, "gone")
		}
	}
	w := newWarmer(f)
	w.cfg.Interval = time.Hour
	w.cfg.StartRetry = time.Millisecond
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if f.lists != 1 {
		t.Fatalf("listed workers %d times, want 1: a seeded warmer waits the interval", f.lists)
	}
}

type seededHomes struct{ seeded []string }

func (h *seededHomes) ClaimSeed(context.Context, string, string) error { return nil }
func (h *seededHomes) SeedVolume(_ context.Context, volumeID, seedID string, _ int64) error {
	h.seeded = append(h.seeded, volumeID+"<"+seedID)
	return nil
}
func (h *seededHomes) DeleteVolume(context.Context, string) error { return nil }

// A revision whose homes start from its golden home gets the warm actor's home seeded, as an instance's.
func TestSeedsTheHomeOfAWarmActorOfASeededRevision(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{sized("node-a", "large", 2, 0)}, selector: large}
	r := runner("devbox-large-r2")
	w := newWarmer(f, r)
	mustPass(t, w)

	h := &seededHomes{}
	w.deps.Homes = map[v1alpha1.DevboxHomeStorage]homes.Driver{v1alpha1.DevboxHomeBlock: h}
	r.Template, r.GoldenTag = "devbox-large-r3", "devbox-large-r3-golden"
	r.Home = core.Home{Storage: v1alpha1.DevboxHomeBlock, Class: "devbox-home.ates.21474836480", Bytes: 20 << 30, Seed: "golden.tmpl-uid"}
	f.place = func(int) string { return "node-a" }
	mustPass(t, w)
	if len(f.boots) != 1 || !slices.Equal(h.seeded, []string{"substrate-uid-1-home<golden.tmpl-uid"}) {
		t.Fatalf("boots %v seeded %v, want the warm actor's home seeded from the revision's golden home", f.boots, h.seeded)
	}

	// Without the driver the warm boot fails rather than restoring the golden memory over an empty home.
	w.deps.Homes = nil
	r.Template, r.GoldenTag = "devbox-large-r4", "devbox-large-r4-golden"
	mustPass(t, w)
	if len(f.boots) != 1 || len(h.seeded) != 1 {
		t.Fatalf("boots %d seeded %v, want no warm actor created without the driver", len(f.boots), h.seeded)
	}
}

// The operator grants the gateway global viewer after deploying it, so the first passes of a fresh install are
// denied; the warmer must keep going until the grant lands.
func TestRunRetriesWithoutPermissionToListWorkers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &fakeActors{listErr: status.Error(codes.PermissionDenied, "nope")}
	f.onList = func(n int) {
		switch n {
		case 2:
			f.listErr = nil
		case 3:
			cancel()
		}
	}
	w := newWarmer(f)
	w.cfg.Interval = time.Millisecond
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if f.lists < 3 {
		t.Fatalf("listed workers %d times, want the warmer to retry past PermissionDenied", f.lists)
	}
	if !w.seeded {
		t.Fatal("warmer never completed a pass after the grant")
	}
}

func TestYieldsToResumingInstances(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	busy := true
	w := New(Config{}, Deps{Actors: f, Runners: staticRunners{runner("devbox-large-r2")}, Log: logr.Discard(), Busy: func() bool { return busy }})
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.place = func(int) string { return "node-b" }
	mustPass(t, w)
	if len(f.boots) != 0 {
		t.Fatalf("booted %d warm actors while an instance was resuming", len(f.boots))
	}

	busy = false
	mustPass(t, w)
	if len(f.boots) != 1 {
		t.Fatalf("booted %d warm actors once the instance was done, want 1", len(f.boots))
	}
}

func TestStopsBootingWhenAnInstanceStartsResuming(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 0, large)}, selector: large}
	busy := false
	w := New(Config{}, Deps{Actors: f, Runners: staticRunners{runner("devbox-large-r2")}, Log: logr.Discard(), Busy: func() bool { return busy }})
	mustPass(t, w)

	f.workers = append(f.workers, worker("node-b", 0, large))
	f.place = func(int) string { busy = true; return "node-a" } // misses node-b, and an instance arrives meanwhile
	mustPass(t, w)
	if len(f.boots) != 1 {
		t.Fatalf("booted %d warm actors, want to stop after the first", len(f.boots))
	}
}

// One worker with two slots, one instance running: the other slot is the pool's only spare, kept for the next
// instance. Warming took it for minutes, revision after revision, and a box started meanwhile was turned away.
func TestLeavesThePoolsLastFreeSlotToInstances(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{sized("node-a", "large", 2, 1)}, selector: large}
	r := runner("devbox-large-r2")
	w := newWarmer(f, r)
	mustPass(t, w)

	r.Template, r.GoldenTag = "devbox-large-r3", "devbox-large-r3-golden"
	f.place = func(int) string { return "node-a" }
	mustPass(t, w)
	if len(f.boots) != 0 {
		t.Fatalf("booted %d warm actors in the only free slot", len(f.boots))
	}

	f.workers[0] = sized("node-a", "large", 2, 0)
	mustPass(t, w)
	if len(f.boots) != 1 {
		t.Fatalf("booted %d warm actors with a slot to spare, want 1", len(f.boots))
	}
}

// Warming every revision in use takes minutes, so an instance that starts meanwhile must be seen before the next boot.
func TestReadsRoomAgainBeforeEachBoot(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 1, large)}, selector: large}
	r := runner("devbox-large-r7")
	r.Revisions = map[int64]core.RunnerRevision{6: {Template: "devbox-large-r6", GoldenTag: "devbox-large-r6-golden"}}
	f.existing = []*ateapi.Actor{{
		Metadata:      &ateapi.ResourceMetadata{Name: "dbx-instance"},
		ActorTemplate: &ateapi.ObjectRef{Name: "devbox-large-r6"},
		Status:        &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED},
	}}
	w := newWarmer(f, r)
	mustPass(t, w)

	f.workers = []*ateapi.Worker{sized("node-b", "large", 2, 0)}
	f.place = func(int) string {
		f.workers = []*ateapi.Worker{sized("node-b", "large", 2, 1)} // an instance started during the first boot
		return "node-b"
	}
	mustPass(t, w)
	if len(f.boots) != 1 || f.boots[0].Template != "devbox-large-r7" {
		t.Fatalf("boots %v, want only the current revision, warmed before the instance took a slot", f.boots)
	}
}

// Slots are kept per zone, where instances' homes are: a zone down to its spare slot doesn't stop another's warming,
// and the warm actor is pinned so it can't land in the first.
func TestReservesSlotsPerZone(t *testing.T) {
	f := &fakeActors{selector: large}
	r := runner("devbox-large-r2")
	r.ZonePools = map[string]string{"ns/large-a": "zone-a", "ns/large-b": "zone-b"}
	w := newWarmer(f, r)
	mustPass(t, w)

	f.workers = []*ateapi.Worker{sized("node-a", "large-a", 2, 1), sized("node-b", "large-b", 2, 0)}
	f.place = func(int) string { return "node-b" }
	mustPass(t, w)
	if len(f.boots) != 1 || f.boots[0].Zone != "zone-b" {
		t.Fatalf("boots %+v, want one, pinned to zone-b", f.boots)
	}

	// Unpinned, it could land in either pool, so it waits.
	f = &fakeActors{selector: large}
	w = newWarmer(f, runner("devbox-large-r2"))
	mustPass(t, w)
	f.workers = []*ateapi.Worker{sized("node-a", "large-a", 2, 1), sized("node-b", "large-b", 2, 0)}
	mustPass(t, w)
	if len(f.boots) != 0 {
		t.Fatalf("booted %+v, which could take large-a's last slot", f.boots)
	}
}

func TestStopsABootingWarmActorWhenAnInstanceNeedsRoom(t *testing.T) {
	f := &fakeActors{workers: []*ateapi.Worker{worker("node-a", 1, large)}, selector: large}
	var waiting atomic.Bool
	w := New(Config{}, Deps{Actors: f, Runners: staticRunners{runner("devbox-large-r2")}, Log: logr.Discard(), Preempt: waiting.Load})
	mustPass(t, w)

	f.workers = []*ateapi.Worker{sized("node-b", "large", 2, 0)}
	f.place = func(int) string { return "node-b" }
	f.onResume = func(ctx context.Context) error {
		waiting.Store(true)
		select {
		case <-ctx.Done():
			// Substrate holds the actor's lease until it has unwound the resume.
			f.deleteErrs = []error{status.Error(codes.Aborted, "another operation is in progress for this actor")}
			return status.FromContextError(ctx.Err()).Err()
		case <-time.After(5 * time.Second):
			return errors.New("the warm actor kept its slot while an instance waited")
		}
	}
	mustPass(t, w)
	if len(f.boots) != 1 || len(f.deleted) != 1 || len(f.existing) != 0 {
		t.Fatalf("boots %d deleted %v existing %d, want the stopped warm actor deleted", len(f.boots), f.deleted, len(f.existing))
	}
	if tries := w.templates[atespace+"/devbox-large-r2"].tries["node-b"]; tries != 0 {
		t.Fatalf("a stopped boot counts as %d failed attempts on the node", tries)
	}

	waiting.Store(false)
	f.onResume = nil
	mustPass(t, w)
	if len(f.boots) != 2 {
		t.Fatalf("booted %d warm actors, want another once the instance has its slot", len(f.boots))
	}
}
