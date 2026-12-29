package block

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const spareSeed = "golden.tmpl-1"

var spareClass = map[string]string{ParamUID: "1000", "type": "gp3", ParamGroup: "ns", ParamSize: "10737418240"}

// failingStore fails the next write of a volume or the next delete of a spare's record.
type failingStore struct {
	Store
	putVolume, deleteSpare error
	// written makes the failing volume write go through all the same, as one whose response is lost does.
	written bool
}

func (f *failingStore) PutVolume(ctx context.Context, rec *VolumeRecord) error {
	if err := f.putVolume; err != nil {
		f.putVolume = nil
		if f.written {
			_ = f.Store.PutVolume(ctx, rec)
		}
		return err
	}
	return f.Store.PutVolume(ctx, rec)
}

func (f *failingStore) DeleteSpare(ctx context.Context, name string) error {
	if err := f.deleteSpare; err != nil {
		f.deleteSpare = nil
		return err
	}
	return f.Store.DeleteSpare(ctx, name)
}

func spareController(t *testing.T) (*Controller, *fakeDisks, *failingStore) {
	t.Helper()
	d := newFakeDisks()
	d.workers = map[string][]string{"ns/pool": {"node-a"}}
	c := newController(d)
	store := &failingStore{Store: c.Store}
	c.Store, c.Spares = store, 1
	if err := c.Store.PutSeed(context.Background(), &SeedRecord{Name: spareSeed, Claim: "gone", SnapshotID: "snap-1", Group: "ns"}); err != nil {
		t.Fatal(err)
	}
	return c, d, store
}

func planned(seed string) SparePlans {
	return func(context.Context) ([]SparePlan, error) {
		return []SparePlan{{SpareHomes: SpareHomes{Seed: seed, WorkerPools: []string{"ns/pool"}}, Group: "ns", Params: map[string]string{"type": "gp3"}, CapacityBytes: 10 << 30}}, nil
	}
}

func keepSpares(t *testing.T, c *Controller, plans SparePlans) []*SpareRecord {
	t.Helper()
	if err := c.ReconcileSpares(context.Background(), plans); err != nil {
		t.Fatal(err)
	}
	return listSpares(t, c)
}

func listSpares(t *testing.T, c *Controller) []*SpareRecord {
	t.Helper()
	spares, err := c.Store.ListSpares(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return spares
}

// newHome makes the volume of a new instance's home the way the gateway and then Substrate do.
func newHome(t *testing.T, c *Controller, name, seed string) {
	t.Helper()
	if err := preseed(t, c, name, seed); err != nil {
		t.Fatal(err)
	}
	if _, err := create(t, c, name, spareClass); err != nil {
		t.Fatal(err)
	}
}

func diskOf(t *testing.T, c *Controller, volume string) string {
	t.Helper()
	rec, err := c.Store.GetVolume(context.Background(), volume)
	if err != nil || rec == nil {
		t.Fatalf("volume %s: %v, %v", volume, rec, err)
	}
	return rec.DiskID
}

func TestANewHomeTakesTheSpareDiskOnItsNode(t *testing.T) {
	c, d, _ := spareController(t)
	spares := keepSpares(t, c, planned(spareSeed))
	if len(spares) != 1 || !spares[0].Ready || d.attached[spares[0].Name] != "node-a" {
		t.Fatalf("want one spare attached to node-a, got %+v attached %v", spares, d.attached)
	}
	if spec := d.creates[0].spec; spec.Snapshot != "snap-1" || spec.Node != "node-a" || spec.Params["type"] != "gp3" || spec.CapacityBytes != 10<<30 {
		t.Fatalf("a spare should be the disk a new home would get, got %+v", spec)
	}
	spare := spares[0].Name
	if keepSpares(t, c, planned(spareSeed)); len(d.creates) != 1 {
		t.Fatalf("a node with its spare gets no other, got %d disks", len(d.creates))
	}

	newHome(t, c, "substrate-s1-home", spareSeed)
	pub, err := publish(c, "substrate-s1-home", "node-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.creates) != 1 || diskOf(t, c, "substrate-s1-home") != spare {
		t.Fatalf("the home should take spare %s without a disk being created, got %d creates", spare, len(d.creates))
	}
	if ctx := pub.GetPublishContext(); ctx[PublishContextBlank] != "false" || !strings.Contains(ctx[PublishContextSource], spare) {
		t.Fatalf("publish context should point at the seeded spare, got %v", ctx)
	}
	select {
	case <-c.spareKicks():
	default:
		t.Fatal("taking a spare should ask for another")
	}

	// The next pass makes another and leaves the home's disk alone.
	spares = keepSpares(t, c, planned(spareSeed))
	if len(spares) != 1 || spares[0].Name == spare || slices.Contains(d.deleted, spare) {
		t.Fatalf("want a new spare and the home's disk kept, got %+v deleted %v", spares, d.deleted)
	}
	deleteVolume(t, c, "substrate-s1-home")
	if _, ok := d.disks[spare]; ok {
		t.Fatal("deleting the home should delete the disk it took")
	}
}

func TestAHomeOnlyTakesASpareItWouldHaveBeenCreatedAs(t *testing.T) {
	for name, tc := range map[string]struct {
		seed, node string
		change     func(*SpareRecord)
	}{
		"another revision's seed":    {seed: "golden.tmpl-old", node: "node-a"},
		"another node":               {seed: spareSeed, node: "node-a2"},
		"other provider parameters":  {seed: spareSeed, node: "node-a", change: func(s *SpareRecord) { s.Params = map[string]string{"type": "io2"} }},
		"the other volume mode":      {seed: spareSeed, node: "node-a", change: func(s *SpareRecord) { s.RawDevice = true }},
		"too small a disk":           {seed: spareSeed, node: "node-a", change: func(s *SpareRecord) { s.CapacityBytes = 1 << 30 }},
		"one still being attached":   {seed: spareSeed, node: "node-a", change: func(s *SpareRecord) { s.Ready = false }},
		"one another volume claimed": {seed: spareSeed, node: "node-a", change: func(s *SpareRecord) { s.ClaimedBy = "substrate-other-home" }},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _ := spareController(t)
			ctx := context.Background()
			if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.tmpl-old", Claim: "gone", SnapshotID: "snap-old", Group: "ns"}); err != nil {
				t.Fatal(err)
			}
			spare := keepSpares(t, c, planned(spareSeed))[0]
			if tc.change != nil {
				tc.change(spare)
				if err := c.Store.PutSpare(ctx, spare); err != nil {
					t.Fatal(err)
				}
			}
			newHome(t, c, "substrate-n-home", tc.seed)
			if _, err := publish(c, "substrate-n-home", tc.node); err != nil {
				t.Fatal(err)
			}
			if got := diskOf(t, c, "substrate-n-home"); got != diskName("substrate-n-home", 0) {
				t.Fatalf("the home should get a disk of its own, got %s", got)
			}
			if len(listSpares(t, c)) != 1 {
				t.Fatal("the spare should be left")
			}
		})
	}
}

// A claim cut short after the volume's record names the disk must never cost the home its disk.
func TestASpareAHomeOwnsIsNeverDeleted(t *testing.T) {
	c, d, store := spareController(t)
	spare := keepSpares(t, c, planned(spareSeed))[0].Name
	newHome(t, c, "substrate-o-home", spareSeed)
	store.deleteSpare = errors.New("the API server went away")
	if _, err := publish(c, "substrate-o-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if len(listSpares(t, c)) != 1 || diskOf(t, c, "substrate-o-home") != spare {
		t.Fatal("the spare's record should outlive the claim here")
	}

	// Neither replacing it, nor running out of attach slots, nor turning spares off touches the disk.
	d.limits = map[string]int{"node-a": 1}
	c.makeRoom(context.Background(), "substrate-x-home", "node-a")
	d.limits = nil
	c.Spares = 0
	if left := keepSpares(t, c, planned(spareSeed)); len(left) != 0 {
		t.Fatalf("the leftover record should go, got %+v", left)
	}
	if len(d.deleted) != 0 || d.attached[spare] != "node-a" {
		t.Fatalf("the home's disk was deleted or detached: deleted %v attached %v", d.deleted, d.attached)
	}
}

// The write naming the disk on the volume may fail or only seem to. Either way no other home may get the disk.
func TestAnUncertainClaimKeepsTheSpareForItsVolume(t *testing.T) {
	for name, written := range map[string]bool{"lost": false, "written": true} {
		t.Run(name, func(t *testing.T) {
			c, d, store := spareController(t)
			spare := keepSpares(t, c, planned(spareSeed))[0].Name
			newHome(t, c, "substrate-u-home", spareSeed)
			newHome(t, c, "substrate-v-home", spareSeed)
			store.putVolume, store.written = errors.New("timed out"), written
			if _, err := publish(c, "substrate-u-home", "node-a"); status.Code(err) != codes.Internal {
				t.Fatalf("the attach should fail for Substrate to retry, got %v", err)
			}

			keepSpares(t, c, planned(spareSeed))
			if slices.Contains(d.deleted, spare) {
				t.Fatal("the claimed spare was deleted before its volume's fate was known")
			}
			if _, err := publish(c, "substrate-v-home", "node-a"); err != nil {
				t.Fatal(err)
			}
			if _, err := publish(c, "substrate-u-home", "node-a"); err != nil {
				t.Fatal(err)
			}
			if u, v := diskOf(t, c, "substrate-u-home"), diskOf(t, c, "substrate-v-home"); u != spare || v == spare {
				t.Fatalf("the retry should take spare %s and the other home another disk, got %s and %s", spare, u, v)
			}
		})
	}
}

func TestAClaimedSpareGoesOnceItsVolumeGotAnotherDisk(t *testing.T) {
	c, d, store := spareController(t)
	spare := keepSpares(t, c, planned(spareSeed))[0].Name
	newHome(t, c, "substrate-w-home", spareSeed)
	store.putVolume = errors.New("timed out")
	if _, err := publish(c, "substrate-w-home", "node-a"); err == nil {
		t.Fatal("the attach should fail")
	}
	if _, err := publish(c, "substrate-w-home", "node-b"); err != nil {
		t.Fatal(err)
	}
	keepSpares(t, c, planned(spareSeed))
	if !slices.Contains(d.deleted, spare) || diskOf(t, c, "substrate-w-home") == spare {
		t.Fatalf("the abandoned spare should be deleted, got %v", d.deleted)
	}
}

func TestSparesFollowTheCurrentSeedAndTheWorkers(t *testing.T) {
	c, d, _ := spareController(t)
	ctx := context.Background()
	first := keepSpares(t, c, planned(spareSeed))[0].Name

	// A failure to read what's wanted deletes nothing.
	d.workersErr = errors.New("the API server went away")
	if err := c.ReconcileSpares(ctx, planned(spareSeed)); err == nil {
		t.Fatal("want the failure reported")
	}
	if err := c.ReconcileSpares(ctx, func(context.Context) ([]SparePlan, error) { return nil, errors.New("no") }); err == nil {
		t.Fatal("want the failure reported")
	}
	d.workersErr = nil
	if len(d.deleted) != 0 {
		t.Fatalf("deleted %v without knowing what's wanted", d.deleted)
	}

	// A seed that isn't captured yet has nothing to make spares from.
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.tmpl-2", Claim: "golden", Group: "ns"}); err != nil {
		t.Fatal(err)
	}
	if spares := keepSpares(t, c, planned("golden.tmpl-2")); len(spares) != 0 || !slices.Contains(d.deleted, first) {
		t.Fatalf("the old seed's spare should go, got %+v", spares)
	}
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.tmpl-2", Claim: "golden", SnapshotID: "snap-2", Group: "ns"}); err != nil {
		t.Fatal(err)
	}
	d.workers["ns/pool"] = []string{"node-a", "node-b"}
	spares := keepSpares(t, c, planned("golden.tmpl-2"))
	nodes := map[string]bool{}
	for _, s := range spares {
		nodes[s.Node] = s.Ready && s.SnapshotID == "snap-2"
	}
	if !maps.Equal(nodes, map[string]bool{"node-a": true, "node-b": true}) {
		t.Fatalf("want a spare of the new seed on each node, got %+v", spares)
	}

	// node-b lost its worker.
	d.workers["ns/pool"] = []string{"node-a"}
	if spares = keepSpares(t, c, planned("golden.tmpl-2")); len(spares) != 1 || spares[0].Node != "node-a" {
		t.Fatalf("only node-a's spare should be left, got %+v", spares)
	}
	c.Spares = 0
	if spares = keepSpares(t, c, planned("golden.tmpl-2")); len(spares) != 0 || len(d.disks) != 0 {
		t.Fatalf("turned off, no spare is left, got %+v disks %v", spares, d.disks)
	}
}

// Another runner's group may not start homes from the seed, nor get spares of it.
func TestSparesOnlyStartFromTheirGroupsSeed(t *testing.T) {
	c, d, _ := spareController(t)
	if err := c.Store.PutSeed(context.Background(), &SeedRecord{Name: spareSeed, Claim: "gone", SnapshotID: "snap-1", Group: "other"}); err != nil {
		t.Fatal(err)
	}
	if keepSpares(t, c, planned(spareSeed)); len(d.creates) != 0 {
		t.Fatalf("made %+v", d.creates)
	}
}

func TestSparesGiveUpTheirAttachSlotToHomes(t *testing.T) {
	c, d, _ := spareController(t)
	d.limits = map[string]int{"node-a": 1}
	if keepSpares(t, c, planned(spareSeed)); len(d.creates) != 0 {
		t.Fatal("a spare took the node's last attach slot")
	}
	d.limits["node-a"] = 2
	spare := keepSpares(t, c, planned(spareSeed))[0].Name

	// One home is released but still attached, and an older one resumes: the spare goes, not the released disk.
	c.DetachDelay = time.Hour
	for _, v := range []string{"substrate-r1-home", "substrate-r2-home"} {
		if _, err := create(t, c, v, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := publish(c, "substrate-r1-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	unpublish(t, c, "substrate-r1-home", "node-a")
	if _, err := publish(c, "substrate-r2-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(d.deleted, spare) || d.attached[diskName("substrate-r1-home", 0)] != "node-a" {
		t.Fatalf("the spare should make room before a released home does: deleted %v attached %v", d.deleted, d.attached)
	}
	if keepSpares(t, c, planned(spareSeed)); len(listSpares(t, c)) != 0 {
		t.Fatal("a spare came back to a full node")
	}
}

// Two runners share a node with two free slots: only one of their spares fits, however their jobs interleave.
func TestSparesOfTwoRunnersLeaveANodesLastSlot(t *testing.T) {
	for range 10 {
		c, d, _ := spareController(t)
		d.attachTakes = 5 * time.Millisecond
		d.limits = map[string]int{"node-a": 2}
		if err := c.Store.PutSeed(context.Background(), &SeedRecord{Name: "golden.other", Claim: "gone", SnapshotID: "snap-other", Group: "ns"}); err != nil {
			t.Fatal(err)
		}
		both := func(ctx context.Context) ([]SparePlan, error) {
			a, _ := planned(spareSeed)(ctx)
			b, _ := planned("golden.other")(ctx)
			return append(a, b...), nil
		}
		spares := keepSpares(t, c, both)
		if len(spares) != 1 || !spares[0].Ready || len(d.attached) != 1 || len(d.disks) != 1 {
			t.Fatalf("want one spare and one free slot, got %+v attached %v", spares, d.attached)
		}
	}
}

func TestAnUnfinishedSpareChecksForRoomAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		attached bool
		limit    int
		kept     bool
	}{
		"not attached, room left":           {false, 2, true},
		"not attached, last slot":           {false, 1, false},
		"attached, one slot left":           {true, 2, true},
		"attached, in the last slot itself": {true, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, d, _ := spareController(t)
			spare := keepSpares(t, c, planned(spareSeed))[0]
			spare.Ready = false
			if err := c.Store.PutSpare(context.Background(), spare); err != nil {
				t.Fatal(err)
			}
			if !tc.attached {
				delete(d.attached, spare.Name)
			}
			d.limits = map[string]int{"node-a": tc.limit}
			spares := keepSpares(t, c, planned(spareSeed))
			if tc.kept && (len(spares) != 1 || spares[0].Name != spare.Name || !spares[0].Ready) {
				t.Fatalf("the spare should be finished, got %+v", spares)
			}
			if _, left := d.disks[spare.Name]; !tc.kept && (len(spares) != 0 || left || len(d.attached) != 0) {
				t.Fatalf("the spare should go, got %+v attached %v", spares, d.attached)
			}
		})
	}
}

func TestSparePlansComeFromTheRunnersClass(t *testing.T) {
	class := func(name, provisioner, spares string) *storagev1.StorageClass {
		sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: provisioner, Parameters: spareClass}
		if spares != "" {
			sc.Annotations = map[string]string{AnnotationSpares: spares}
		}
		return sc
	}
	value := `{"seed":"golden.tmpl-1","workerPools":["ns/pool"]}`
	c := fake.NewClientBuilder().WithObjects(class("runner", DriverName, value), class("older", DriverName, ""), class("foreign", "disk.example.com", value)).Build()
	plans, err := KubeSparePlans(c)(context.Background())
	if err != nil || len(plans) != 1 {
		t.Fatalf("want the one annotated class of this driver, got %+v, %v", plans, err)
	}
	p := plans[0]
	if p.Seed != spareSeed || !slices.Equal(p.WorkerPools, []string{"ns/pool"}) || p.Group != "ns" || p.CapacityBytes != 10<<30 || !maps.Equal(p.Params, map[string]string{"type": "gp3"}) {
		t.Fatalf("plan %+v", p)
	}
}

func TestKubeDisksFindAPoolsNodes(t *testing.T) {
	pod := func(name, namespace, node, pool string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{workerPoolLabel: pool}},
			Spec: corev1.PodSpec{NodeName: node}, Status: corev1.PodStatus{Phase: phase}}
	}
	c := fake.NewClientBuilder().WithObjects(
		pod("w1", "ns", "node-b", "pool", corev1.PodRunning), pod("w2", "ns", "node-a", "pool", corev1.PodRunning), pod("w3", "ns", "node-a", "pool", corev1.PodRunning),
		pod("starting", "ns", "node-c", "pool", corev1.PodPending), pod("other", "ns", "node-d", "other", corev1.PodRunning), pod("elsewhere", "ns2", "node-e", "pool", corev1.PodRunning),
	).Build()
	k := &KubeDisks{Client: c, Log: logr.Discard()}
	nodes, err := k.WorkerNodes(context.Background(), "ns/pool")
	if err != nil || !slices.Equal(nodes, []string{"node-a", "node-b"}) {
		t.Fatalf("got %v, %v", nodes, err)
	}
}

func TestKubeStoreKeepsSpares(t *testing.T) {
	ctx := context.Background()
	k := &KubeStore{Client: fake.NewClientBuilder().Build(), Namespace: "ate-system"}
	want := &SpareRecord{Name: "devbox-spare-x", Node: "node-a", SnapshotID: "snap-1", Params: map[string]string{"type": "gp3"}, CapacityBytes: 1, Ready: true}
	if err := errors.Join(k.PutSpare(ctx, want), k.PutSeed(ctx, &SeedRecord{Name: "s"}), k.PutVolume(ctx, &VolumeRecord{Name: "v"})); err != nil {
		t.Fatal(err)
	}
	list, err := k.ListSpares(ctx)
	if err != nil || len(list) != 1 || list[0].Name != want.Name || !list[0].fits("snap-1", want.Params, false, 1) {
		t.Fatalf("got %+v, %v", list, err)
	}
	if err := k.DeleteSpare(ctx, want.Name); err != nil {
		t.Fatal(err)
	}
	if got, err := k.GetSpare(ctx, want.Name); got != nil || err != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestKubeDisksFindADisksAttachment(t *testing.T) {
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-1"}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "disk", Namespace: "ate-system"}, Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-1"}}
	va := &storagev1.VolumeAttachment{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: storagev1.VolumeAttachmentSpec{NodeName: "node-a", Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: &pv.Name}}}
	k := &KubeDisks{Client: fake.NewClientBuilder().WithObjects(pv, pvc, va).Build(), Namespace: "ate-system", Log: logr.Discard()}
	for node, want := range map[string]bool{"node-a": true, "node-b": false} {
		if got, err := k.Attached(context.Background(), "disk", node); err != nil || got != want {
			t.Fatalf("attached to %s = %v, %v, want %v", node, got, err, want)
		}
	}
}
