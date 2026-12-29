package block

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type fakeDisk struct {
	DiskSpec
	zone string
	size int64
}

type createCall struct {
	name string
	spec DiskSpec
}

// fakeDisks plays the provider: disks live in their first node's zone, and attach anywhere in it.
type fakeDisks struct {
	zones     map[string]string // node -> zone
	creates   []createCall
	expands   map[string]int64
	disks     map[string]*fakeDisk
	attached  map[string]string // disk -> node
	deleted   []string
	failDel   map[string]int  // disk -> deletes that fail
	snapshots map[string]int  // snapshot -> polls until ready
	stuck     map[string]bool // snapshot -> never ready
	snapDel   []string
	// snapAttached are the disks snapshotted while still attached to a node.
	snapAttached []string
	limits       map[string]int // node -> attach limit; none: unlimited
	noWorkers    map[string]bool
	workers      map[string][]string // pool -> nodes
	workersErr   error
	attachTakes  time.Duration
	// mu guards the fake for spares, which are made concurrently.
	mu sync.Mutex
}

func (f *fakeDisks) NodeHasWorkers(_ context.Context, node string) (bool, error) {
	return !f.noWorkers[node], nil
}

func (f *fakeDisks) WorkerNodes(_ context.Context, pool string) ([]string, error) {
	return f.workers[pool], f.workersErr
}

func (f *fakeDisks) Attached(_ context.Context, disk, node string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attached[disk] == node, nil
}

func (f *fakeDisks) Free(_ context.Context, node string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	limit, ok := f.limits[node]
	if !ok {
		return -1, nil
	}
	for _, n := range f.attached {
		if n == node {
			limit--
		}
	}
	return max(limit, 0), nil
}

func newFakeDisks() *fakeDisks {
	return &fakeDisks{
		zones:   map[string]string{"node-a": "us-east-2a", "node-a2": "us-east-2a", "node-b": "us-east-2b"},
		expands: map[string]int64{}, disks: map[string]*fakeDisk{}, attached: map[string]string{}, failDel: map[string]int{},
		snapshots: map[string]int{}, stuck: map[string]bool{},
	}
}

func (f *fakeDisks) zone(node string) (string, error) {
	z, ok := f.zones[node]
	if !ok {
		return "", status.Errorf(codes.NotFound, "node %s doesn't exist", node)
	}
	return z, nil
}

func (f *fakeDisks) Create(_ context.Context, name string, spec DiskSpec) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.disks[name]; ok {
		return d.size, nil
	}
	z, err := f.zone(spec.Node)
	if err != nil {
		return 0, err
	}
	f.creates = append(f.creates, createCall{name, spec})
	f.disks[name] = &fakeDisk{DiskSpec: spec, zone: z, size: spec.CapacityBytes}
	return spec.CapacityBytes, nil
}

func (f *fakeDisks) Reachable(_ context.Context, disk, node string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.disks[disk]
	if !ok {
		return false, status.Errorf(codes.NotFound, "no disk %s", disk)
	}
	z, err := f.zone(node)
	return z == d.zone, err
}

func (f *fakeDisks) Attach(_ context.Context, disk, node string) (string, error) {
	time.Sleep(f.attachTakes)
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.disks[disk]; !ok {
		return "", status.Errorf(codes.NotFound, "no disk %s", disk)
	}
	if n, ok := f.attached[disk]; ok && n != node {
		return "", status.Errorf(codes.FailedPrecondition, "disk %s is attached to %s", disk, n)
	}
	f.attached[disk] = node
	return "pods/uid/volumes/kubernetes.io~csi/pv-" + disk + "/mount", nil
}

func (f *fakeDisks) Detach(_ context.Context, disk, node string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n, ok := f.attached[disk]; ok && (node == "" || n == node) {
		delete(f.attached, disk)
	}
	return nil
}

func (f *fakeDisks) Delete(_ context.Context, disk string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDel[disk] > 0 {
		f.failDel[disk]--
		return status.Error(codes.Unavailable, "disk is still attached")
	}
	f.deleted = append(f.deleted, disk)
	delete(f.disks, disk)
	delete(f.attached, disk)
	return nil
}

func (f *fakeDisks) Snapshot(_ context.Context, name, disk string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.disks[disk]; !ok {
		return false, status.Errorf(codes.NotFound, "no disk %s", disk)
	}
	if _, ok := f.attached[disk]; ok {
		f.snapAttached = append(f.snapAttached, disk)
	}
	left := f.snapshots[name]
	if left > 0 {
		f.snapshots[name] = left - 1
	}
	return left == 0 && !f.stuck[name], nil
}

func (f *fakeDisks) DeleteSnapshot(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapDel = append(f.snapDel, name)
	return nil
}

func (f *fakeDisks) Expand(_ context.Context, disk string, size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expands[disk] = size
	f.disks[disk].size = size
	return nil
}

var testProvider = &Provider{Name: "disk.example.com", SnapshotClass: "snaps"}

func newController(d *fakeDisks) *Controller {
	c := &Controller{Disks: d, Store: &MemoryStore{}, DefaultCapacity: 20 << 30, PollInterval: 1, Log: logr.Discard()}
	c.SetProvider(testProvider)
	return c
}

func mountCaps() []*csi.VolumeCapability { return []*csi.VolumeCapability{mountCapability()} }

func create(t *testing.T, c *Controller, name string, params map[string]string) (*csi.CreateVolumeResponse, error) {
	t.Helper()
	return c.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               name,
		CapacityRange:      &csi.CapacityRange{RequiredBytes: 10 << 30},
		VolumeCapabilities: mountCaps(),
		Parameters:         params,
	})
}

func publish(c *Controller, name, node string) (*csi.ControllerPublishVolumeResponse, error) {
	return c.ControllerPublishVolume(context.Background(), &csi.ControllerPublishVolumeRequest{
		VolumeId: name, NodeId: node, VolumeCapability: mountCapability(),
	})
}

func unpublish(t *testing.T, c *Controller, name, node string) {
	t.Helper()
	if _, err := c.ControllerUnpublishVolume(context.Background(), &csi.ControllerUnpublishVolumeRequest{VolumeId: name, NodeId: node}); err != nil {
		t.Fatal(err)
	}
}

func deleteVolume(t *testing.T, c *Controller, name string) {
	t.Helper()
	if _, err := c.DeleteVolume(context.Background(), &csi.DeleteVolumeRequest{VolumeId: name}); err != nil {
		t.Fatal(err)
	}
}

func TestDiskIsCreatedWhereTheFirstAttachCanReachIt(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)

	resp, err := create(t, c, "substrate-a1-home", map[string]string{ParamUID: "1000", ParamGID: "1000", "type": "gp3", "volumeInitializationRate": "300"})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.GetVolume().GetVolumeId(); got != "substrate-a1-home" {
		t.Fatalf("Substrate should see the volume name as its id, got %q", got)
	}
	if ctx := resp.GetVolume().GetVolumeContext(); ctx[ParamUID] != "1000" || ctx[contextCapacity] != fmt.Sprint(10<<30) {
		t.Fatalf("volume context %v should carry the owner and capacity", ctx)
	}
	if len(d.creates) != 0 {
		t.Fatal("no disk should exist before the first attach")
	}

	pub, err := publish(c, "substrate-a1-home", "node-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.creates) != 1 {
		t.Fatalf("the first attach should create one disk, got %d", len(d.creates))
	}
	disk := diskName("substrate-a1-home", 0)
	call := d.creates[0]
	if call.name != disk || call.spec.Node != "node-b" || call.spec.CapacityBytes != 10<<30 {
		t.Fatalf("disk should be created for the attaching node, got %+v", call)
	}
	if p := call.spec.Params; p["type"] != "gp3" || p["volumeInitializationRate"] != "300" || p[ParamUID] != "" || p[ParamGID] != "" {
		t.Fatalf("provider parameters %v should keep only the provider's", p)
	}
	if d.attached[disk] != "node-b" {
		t.Fatalf("disk should be attached to the node, got %v", d.attached)
	}
	if src := pub.GetPublishContext()[PublishContextSource]; src != "pods/uid/volumes/kubernetes.io~csi/pv-"+disk+"/mount" {
		t.Fatalf("publish context should say where the disk is mounted, got %v", pub.GetPublishContext())
	}
	if b := pub.GetPublishContext()[PublishContextBlank]; b != "true" {
		t.Fatalf("publish context should say the disk was created blank, got %q", b)
	}
	unpublish(t, c, "substrate-a1-home", "node-b")
	if _, ok := d.attached[disk]; ok {
		t.Fatal("unpublish should detach the disk")
	}

	if _, err := publish(c, "substrate-a1-home", "node-unknown"); status.Code(err) != codes.NotFound {
		t.Fatalf("a node that doesn't exist should be NotFound, got %v", err)
	}

	if _, err := create(t, c, "substrate-a1-home", map[string]string{"type": "io2"}); err != nil {
		t.Fatal(err)
	}
	deleteVolume(t, c, "substrate-a1-home")
	if len(d.deleted) != 1 || d.deleted[0] != disk {
		t.Fatalf("delete should remove the disk, got %v", d.deleted)
	}
	if rec, _ := c.Store.GetVolume(context.Background(), "substrate-a1-home"); rec != nil {
		t.Fatal("delete should remove the record")
	}
}

func TestNothingIsServedUntilTheProviderPasses(t *testing.T) {
	c := newController(newFakeDisks())
	c.SetProvider(nil)
	if _, err := create(t, c, "substrate-p-home", nil); status.Code(err) != codes.Unavailable {
		t.Fatalf("an unchecked provider should be Unavailable, got %v", err)
	}
	c.SetProvider(&Provider{Name: "disk.example.com", Problems: []string{"can't snapshot disks"}})
	if err := c.Ready(); err == nil {
		t.Fatal("a provider with problems isn't ready")
	}
	if _, err := create(t, c, "substrate-p-home", nil); status.Code(err) != codes.Unavailable {
		t.Fatalf("a failing provider should be Unavailable, got %v", err)
	}
}

func TestAttachInTheSameZoneReusesTheDisk(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	if _, err := create(t, c, "substrate-z-home", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-z-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	unpublish(t, c, "substrate-z-home", "node-a")
	if _, err := publish(c, "substrate-z-home", "node-a2"); err != nil {
		t.Fatal(err)
	}
	if len(d.creates) != 1 || d.attached[diskName("substrate-z-home", 0)] != "node-a2" {
		t.Fatalf("a node in the disk's zone attaches it without moving, got creates %v attached %v", d.creates, d.attached)
	}
}

func TestAttachToAnotherZoneMovesTheDiskThroughASnapshot(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	c.MoveWait = 20 * time.Millisecond
	ctx := context.Background()
	if _, err := create(t, c, "substrate-m-home", map[string]string{"type": "gp3"}); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-m-home", "node-b"); err != nil {
		t.Fatal(err)
	}
	old := diskName("substrate-m-home", 0)
	// node-b went away without a detach, so the old disk is still attached there.
	snapshot := upstreamName("devbox-move-substrate-m-home-1")
	d.stuck[snapshot] = true
	if _, err := publish(c, "substrate-m-home", "node-a"); status.Code(err) != codes.Unavailable {
		t.Fatalf("an attach waiting for the move's snapshot should be Unavailable, got %v", err)
	}
	if rec, _ := c.Store.GetVolume(ctx, "substrate-m-home"); rec.Move == nil || rec.DiskID != old {
		t.Fatalf("the move should be recorded and the disk kept until it's done, got %+v", rec)
	}

	d.stuck[snapshot] = false
	d.failDel[old] = 1
	pub, err := publish(c, "substrate-m-home", "node-a")
	if err != nil {
		t.Fatal(err)
	}
	moved := diskName("substrate-m-home", 1)
	last := d.creates[len(d.creates)-1]
	switch {
	case last.name != moved:
		t.Fatalf("the moved disk should be named for its generation, got %q", last.name)
	case last.spec.Snapshot != snapshot:
		t.Fatalf("the moved disk should start from the move's snapshot, got %q", last.spec.Snapshot)
	case last.spec.Node != "node-a":
		t.Fatal("the moved disk should be created for the new node")
	case last.spec.Params["type"] != "gp3":
		t.Fatal("the moved disk keeps the volume's parameters")
	case d.attached[moved] != "node-a" || pub.GetPublishContext()[PublishContextSource] == "":
		t.Fatalf("the moved disk should be attached, got %v", d.attached)
	case pub.GetPublishContext()[PublishContextBlank] != "false":
		t.Fatal("a moved disk starts from a snapshot, so isn't blank")
	}
	rec, _ := c.Store.GetVolume(ctx, "substrate-m-home")
	if rec.Move != nil || rec.Generation != 1 || len(rec.Garbage) != 1 || rec.Garbage[0].Disk != old {
		t.Fatalf("the old disk should be left as garbage until it can be deleted, got %+v", rec)
	}
	if len(d.snapDel) != 1 || d.snapDel[0] != snapshot {
		t.Fatalf("the move's snapshot should be deleted, got %v", d.snapDel)
	}

	if err := c.CollectGarbage(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Store.GetVolume(ctx, "substrate-m-home"); len(rec.Garbage) != 0 {
		t.Fatalf("the collector should delete the old disk, got %+v", rec.Garbage)
	}
	if _, ok := d.disks[old]; ok {
		t.Fatal("the old disk should be gone")
	}
}

func TestDeletingAMovingVolumeDeletesItsSnapshot(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	c.MoveWait = time.Millisecond
	if _, err := create(t, c, "substrate-d-home", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-d-home", "node-b"); err != nil {
		t.Fatal(err)
	}
	unpublish(t, c, "substrate-d-home", "node-b")
	d.stuck[upstreamName("devbox-move-substrate-d-home-1")] = true
	if _, err := publish(c, "substrate-d-home", "node-a"); status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v", err)
	}
	deleteVolume(t, c, "substrate-d-home")
	if len(d.snapDel) != 1 || len(d.disks) != 0 {
		t.Fatalf("deleting the volume should delete its disk and the move's snapshot, got disks %v snapshots %v", d.disks, d.snapDel)
	}
}

func TestDiskGrowsToItsGroupsSizeAtAttach(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	size := int64(30 << 30)
	c.GroupSize = func(_ context.Context, group string) (int64, error) {
		if group != "ns" {
			return 0, nil
		}
		return size, nil
	}
	if _, err := create(t, c, "substrate-s-home", map[string]string{ParamGroup: "ns", ParamSize: "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-s-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	disk := diskName("substrate-s-home", 0)
	if got := d.creates[0].spec.CapacityBytes; got != 30<<30 {
		t.Fatalf("a new disk should be created at its group's size, got %d", got)
	}
	if p := d.creates[0].spec.Params; p[ParamGroup] != "" || p[ParamSize] != "" {
		t.Fatalf("group and size aren't the provider's, got %v", p)
	}
	unpublish(t, c, "substrate-s-home", "node-a")

	size = 40 << 30
	if _, err := publish(c, "substrate-s-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if d.expands[disk] != 40<<30 {
		t.Fatalf("the disk should grow to the group's new size, got %v", d.expands)
	}
	unpublish(t, c, "substrate-s-home", "node-a")
	delete(d.expands, disk)
	if _, err := publish(c, "substrate-s-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if len(d.expands) != 0 {
		t.Fatal("a grown disk isn't grown again")
	}
	if rec, _ := c.Store.GetVolume(context.Background(), "substrate-s-home"); rec.CapacityBytes != 40<<30 {
		t.Fatalf("the grown size should be recorded, got %d", rec.CapacityBytes)
	}
}

func TestDeletingAVolumeNeverAttachedDeletesNoDisk(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	if _, err := create(t, c, "substrate-x-home", nil); err != nil {
		t.Fatal(err)
	}
	deleteVolume(t, c, "substrate-x-home")
	deleteVolume(t, c, "substrate-x-home")
	if len(d.deleted) != 0 {
		t.Fatalf("no disk to delete, got %v", d.deleted)
	}
}

func TestUnpublishFromANodeThatIsGoneUsesTheLastNode(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	if _, err := create(t, c, "substrate-g-home", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-g-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	unpublish(t, c, "substrate-g-home", "")
	if _, ok := d.attached[diskName("substrate-g-home", 0)]; ok {
		t.Fatal("disk should be detached from the node it was last attached to")
	}
}

func TestAttachElsewhereDetachesFromTheLostNodeFirst(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	if _, err := create(t, c, "substrate-l-home", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-l-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-l-home", "node-a2"); err != nil {
		t.Fatalf("an attach after the last node was lost should take the disk over: %v", err)
	}
	if d.attached[diskName("substrate-l-home", 0)] != "node-a2" {
		t.Fatalf("disk should be attached to the new node, got %v", d.attached)
	}
}

func TestAReleasedDiskStaysAttachedForTheSameNode(t *testing.T) {
	ctx := context.Background()
	d := newFakeDisks()
	c := newController(d)
	c.DetachDelay = 10 * time.Minute
	name, disk := "substrate-r-home", diskName("substrate-r-home", 0)
	if _, err := create(t, c, name, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, name, "node-a"); err != nil {
		t.Fatal(err)
	}

	unpublish(t, c, name, "node-a")
	if d.attached[disk] != "node-a" {
		t.Fatalf("a released disk should stay attached through the delay, got %v", d.attached)
	}
	rec, _ := c.Store.GetVolume(ctx, name)
	if rec.Node != "node-a" || rec.DetachAt.IsZero() {
		t.Fatalf("the release should be recorded against its node, got %+v", rec)
	}
	first := rec.DetachAt
	unpublish(t, c, name, "node-a")
	if rec, _ = c.Store.GetVolume(ctx, name); !rec.DetachAt.Equal(first) {
		t.Fatal("releasing again shouldn't push the detach back")
	}

	if err := c.DetachReleased(ctx, first.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if d.attached[disk] != "node-a" {
		t.Fatal("nothing detaches before the delay is up")
	}

	if _, err := publish(c, name, "node-a"); err != nil {
		t.Fatal(err)
	}
	if rec, _ = c.Store.GetVolume(ctx, name); rec.Node != "node-a" || !rec.DetachAt.IsZero() {
		t.Fatalf("attaching on the same node should take the disk back, got %+v", rec)
	}
	if err := c.DetachReleased(ctx, first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if d.attached[disk] != "node-a" {
		t.Fatal("a disk taken back isn't detached by the sweep")
	}

	unpublish(t, c, name, "node-a")
	rec, _ = c.Store.GetVolume(ctx, name)
	if err := c.DetachReleased(ctx, rec.DetachAt); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.attached[disk]; ok {
		t.Fatal("the sweep should detach a disk once its delay is up")
	}
	if rec, _ = c.Store.GetVolume(ctx, name); rec.Node != "" || !rec.DetachAt.IsZero() {
		t.Fatalf("the sweep should record the detach, got %+v", rec)
	}
}

func TestAReleasedDiskDetachesEarlyOnceItsNodeHasNoWorker(t *testing.T) {
	ctx := context.Background()
	d := newFakeDisks()
	c := newController(d)
	c.DetachDelay = 10 * time.Minute
	gone, kept, back := "substrate-g-home", "substrate-k-home", "substrate-t-home"
	for name, node := range map[string]string{gone: "node-a", kept: "node-a2", back: "node-a"} {
		if _, err := create(t, c, name, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := publish(c, name, node); err != nil {
			t.Fatal(err)
		}
	}
	unpublish(t, c, gone, "node-a")
	unpublish(t, c, kept, "node-a2")

	d.noWorkers = map[string]bool{"node-a": true}
	if err := c.DetachReleased(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.attached[diskName(gone, 0)]; ok {
		t.Fatal("a disk released on a node with no worker should detach before its delay")
	}
	if rec, _ := c.Store.GetVolume(ctx, gone); rec.Node != "" || !rec.DetachAt.IsZero() {
		t.Fatalf("the early detach should be recorded, got %+v", rec)
	}
	if d.attached[diskName(kept, 0)] != "node-a2" {
		t.Fatal("a disk released on a node that still runs a worker waits for its delay")
	}
	if d.attached[diskName(back, 0)] != "node-a" {
		t.Fatal("a disk in use is never detached by the sweep")
	}
}

func TestAFullNodeDetachesTheLongestReleasedDiskToMakeRoom(t *testing.T) {
	d := newFakeDisks()
	d.limits = map[string]int{"node-a": 2}
	c := newController(d)
	c.DetachDelay = 10 * time.Minute
	for _, n := range []string{"substrate-1-home", "substrate-2-home", "substrate-3-home"} {
		if _, err := create(t, c, n, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"substrate-1-home", "substrate-2-home"} {
		if _, err := publish(c, n, "node-a"); err != nil {
			t.Fatal(err)
		}
		unpublish(t, c, n, "node-a")
	}

	if _, err := publish(c, "substrate-3-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.attached[diskName("substrate-1-home", 0)]; ok {
		t.Fatalf("the longest released disk should be detached to make room, got %v", d.attached)
	}
	if d.attached[diskName("substrate-2-home", 0)] != "node-a" {
		t.Fatalf("only as many released disks as needed should be detached, got %v", d.attached)
	}
	if rec, _ := c.Store.GetVolume(context.Background(), "substrate-1-home"); rec.Node != "" || !rec.DetachAt.IsZero() {
		t.Fatalf("the detach should be recorded, got %+v", rec)
	}
}

func TestAReleasedDiskDetachesBeforeAttachingElsewhere(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	c.DetachDelay = 10 * time.Minute
	name, disk := "substrate-e-home", diskName("substrate-e-home", 0)
	if _, err := create(t, c, name, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, name, "node-a"); err != nil {
		t.Fatal(err)
	}
	unpublish(t, c, name, "node-a")

	if _, err := publish(c, name, "node-a2"); err != nil {
		t.Fatalf("a released disk should attach to another node in its zone: %v", err)
	}
	if d.attached[disk] != "node-a2" {
		t.Fatalf("disk should move to the new node, got %v", d.attached)
	}
	if rec, _ := c.Store.GetVolume(context.Background(), name); rec.Node != "node-a2" || !rec.DetachAt.IsZero() {
		t.Fatalf("the new attachment should be recorded, got %+v", rec)
	}
}

func TestAReleasedDiskIsDetachedBeforeItsMoveIsSnapshotted(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	c.DetachDelay = 10 * time.Minute
	name := "substrate-m-home"
	if _, err := create(t, c, name, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, name, "node-a"); err != nil {
		t.Fatal(err)
	}
	unpublish(t, c, name, "node-a")

	if _, err := publish(c, name, "node-b"); err != nil {
		t.Fatalf("a released disk should move to another zone: %v", err)
	}
	if len(d.snapAttached) != 0 {
		t.Fatalf("a move should snapshot the disk detached, got %v snapshotted attached", d.snapAttached)
	}
	if d.attached[diskName(name, 1)] != "node-b" {
		t.Fatalf("the moved disk should be attached to the new node, got %v", d.attached)
	}
}

func TestSeedIsCapturedFromTheGoldenVolumeAndSeedsLaterDisks(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	seed := map[string]string{ParamSeed: "ns.tmpl-1"}

	if _, err := create(t, c, "substrate-golden-home", seed); err != nil {
		t.Fatal(err)
	}
	if _, err := create(t, c, "substrate-early-home", seed); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("a volume before the seed is captured should fail with FailedPrecondition, got %v", err)
	}
	if _, err := publish(c, "substrate-golden-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if d.creates[0].spec.Snapshot != "" {
		t.Fatal("the golden disk starts empty")
	}
	unpublish(t, c, "substrate-golden-home", "node-a")

	d.snapshots[snapshotName("ns.tmpl-1")] = 2
	deleteVolume(t, c, "substrate-golden-home")
	s, _ := c.Store.GetSeed(context.Background(), "ns.tmpl-1")
	if !s.captured() || s.SnapshotID != snapshotName("ns.tmpl-1") {
		t.Fatalf("the seed should be captured once its snapshot is ready, got %+v", s)
	}
	if len(d.deleted) != 1 {
		t.Fatal("the golden disk should be deleted after its snapshot is taken")
	}

	if _, err := create(t, c, "substrate-b1-home", seed); err != nil {
		t.Fatal(err)
	}
	pub, err := publish(c, "substrate-b1-home", "node-b")
	if err != nil {
		t.Fatal(err)
	}
	if src := d.creates[1].spec.Snapshot; src != snapshotName("ns.tmpl-1") {
		t.Fatalf("a later disk should start from the seed's snapshot, got %q", src)
	}
	if b := pub.GetPublishContext()[PublishContextBlank]; b != "false" {
		t.Fatalf("a seeded disk isn't blank, got %q", b)
	}
}

func TestAReleasedGoldenDiskIsDetachedBeforeTheSeedIsCaptured(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	c.DetachDelay = 10 * time.Minute
	seed := map[string]string{ParamSeed: "ns.tmpl-3"}
	if _, err := create(t, c, "substrate-golden-home", seed); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-golden-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	unpublish(t, c, "substrate-golden-home", "node-a")

	deleteVolume(t, c, "substrate-golden-home")
	if s, _ := c.Store.GetSeed(context.Background(), "ns.tmpl-3"); !s.captured() {
		t.Fatalf("the seed should be captured, got %+v", s)
	}
	if len(d.snapAttached) != 0 {
		t.Fatalf("the seed should be snapshotted from the disk detached, got %v snapshotted attached", d.snapAttached)
	}
}

func TestGoldenVolumeNeverAttachedReleasesItsSeed(t *testing.T) {
	c := newController(newFakeDisks())
	seed := map[string]string{ParamSeed: "ns.tmpl-2"}
	if _, err := create(t, c, "substrate-golden-home", seed); err != nil {
		t.Fatal(err)
	}
	deleteVolume(t, c, "substrate-golden-home")
	if s, _ := c.Store.GetSeed(context.Background(), "ns.tmpl-2"); s != nil {
		t.Fatalf("the claim should be released, got %+v", s)
	}
	if _, err := create(t, c, "substrate-next-home", seed); err != nil {
		t.Fatalf("the next volume should claim the seed: %v", err)
	}
	rec, _ := c.Store.GetVolume(context.Background(), "substrate-next-home")
	if !rec.Golden {
		t.Fatal("the next volume should be the seed's golden volume")
	}
}

func TestCollectSeedsDeletesSeedsNoClassNames(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	ctx := context.Background()
	for _, s := range []*SeedRecord{
		{Name: "ns.live", Claim: "v1", SnapshotID: "snap-live"},
		{Name: "ns.dead", Claim: "v2", SnapshotID: "snap-dead"},
		{Name: "ns.pending", Claim: "v3", SnapshotID: "snap-pending"},
	} {
		if err := c.Store.PutSeed(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Store.PutVolume(ctx, &VolumeRecord{Name: "substrate-p-home", Seed: "ns.pending", SnapshotID: "snap-pending"}); err != nil {
		t.Fatal(err)
	}
	live := func(context.Context) (map[string]bool, error) { return map[string]bool{"ns.live": true}, nil }
	if err := c.CollectSeeds(ctx, live); err != nil {
		t.Fatal(err)
	}
	if len(d.snapDel) != 1 || d.snapDel[0] != "snap-dead" {
		t.Fatalf("only the dead seed's snapshot should be deleted, got %v", d.snapDel)
	}
	for name, want := range map[string]bool{"ns.live": true, "ns.dead": false, "ns.pending": true} {
		if s, _ := c.Store.GetSeed(ctx, name); (s != nil) != want {
			t.Fatalf("seed %s kept = %v, want %v", name, s != nil, want)
		}
	}
}

func TestBlockVolumesGetBlockModeDisks(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	ctx := context.Background()
	block := &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
	}
	for name, caps := range map[string][]*csi.VolumeCapability{
		"substrate-a1-home": {block},
		"substrate-a2-home": mountCaps(),
	} {
		if _, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{
			Name: name, CapacityRange: &csi.CapacityRange{RequiredBytes: 10 << 30}, VolumeCapabilities: caps,
			Parameters: map[string]string{ParamSeed: "ns.tmpl-" + name[10:12]},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{
		Name: "substrate-a3-home", CapacityRange: &csi.CapacityRange{RequiredBytes: 10 << 30}, VolumeCapabilities: mountCaps(),
		Parameters: map[string]string{ParamSeed: "ns.tmpl-a1"},
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("a filesystem volume of a block volume's seed = %v, want FailedPrecondition", err)
	}

	if _, err := publish(c, "substrate-a1-home", "node-b"); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("publishing a block volume as a filesystem = %v, want FailedPrecondition", err)
	}
	if _, err := c.ControllerPublishVolume(ctx, &csi.ControllerPublishVolumeRequest{
		VolumeId: "substrate-a1-home", NodeId: "node-b", VolumeCapability: block,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-a2-home", "node-b"); err != nil {
		t.Fatal(err)
	}
	for disk, raw := range map[string]bool{"substrate-a1-home": true, "substrate-a2-home": false} {
		if got := d.disks[disk].RawDevice; got != raw {
			t.Errorf("disk %s RawDevice = %v, want %v", disk, got, raw)
		}
	}
}

func preseed(t *testing.T, c *Controller, name, seed string) error {
	t.Helper()
	_, err := c.CreateVolume(context.Background(), &csi.CreateVolumeRequest{
		Name:               name,
		CapacityRange:      &csi.CapacityRange{RequiredBytes: 10 << 30},
		VolumeCapabilities: mountCaps(),
		VolumeContentSource: &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Snapshot{
			Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: seed},
		}},
	})
	return err
}

func claim(t *testing.T, c *Controller, name, seed string) error {
	t.Helper()
	_, err := c.CreateVolume(context.Background(), &csi.CreateVolumeRequest{Name: name, Parameters: map[string]string{ParamClaimSeed: seed}})
	return err
}

// A runner's class has no seed: the gateway claims the golden actor's home, created by Substrate, for the revision.
func TestTheGatewayClaimsTheGoldenVolumeOfASeedlessClass(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	class := map[string]string{"type": "gp3", ParamGroup: "ns"}
	if _, err := create(t, c, "substrate-golden-home", class); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(c, "substrate-golden-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if err := claim(t, c, "substrate-golden-home", "golden.uid-1"); err != nil {
		t.Fatalf("claiming the golden volume: %v", err)
	}
	if err := claim(t, c, "substrate-golden-home", "golden.uid-1"); err != nil {
		t.Fatalf("claiming again should be a no-op: %v", err)
	}
	if err := claim(t, c, "substrate-golden-home", "golden.uid-2"); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("claiming a volume of another seed = %v, want AlreadyExists", err)
	}
	if _, err := create(t, c, "substrate-other-home", class); err != nil {
		t.Fatal(err)
	}
	if err := claim(t, c, "substrate-other-home", "golden.uid-1"); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("a seed claimed by another volume = %v, want AlreadyExists", err)
	}
	if err := claim(t, c, "substrate-missing-home", "golden.uid-3"); status.Code(err) != codes.NotFound {
		t.Fatalf("claiming a volume that doesn't exist = %v, want NotFound", err)
	}

	unpublish(t, c, "substrate-golden-home", "node-a")
	deleteVolume(t, c, "substrate-golden-home")
	if s, _ := c.Store.GetSeed(context.Background(), "golden.uid-1"); !s.captured() || s.Group != "ns" {
		t.Fatalf("the claimed seed should be captured, keeping its group, when Substrate deletes the golden volume, got %+v", s)
	}
}

// A home the gateway seeds takes its seed's volume mode, and Substrate's call must ask for the same one.
func TestAPreseededHomeTakesItsSeedsVolumeMode(t *testing.T) {
	c := newController(newFakeDisks())
	ctx := context.Background()
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.uid-1", Claim: "substrate-golden-home", SnapshotID: "snap-1", Group: "ns", RawDevice: true}); err != nil {
		t.Fatal(err)
	}
	if err := preseed(t, c, "substrate-a-home", "golden.uid-1"); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Store.GetVolume(ctx, "substrate-a-home"); !rec.RawDevice {
		t.Fatalf("a home seeded from a block seed should be a block volume, got %+v", rec)
	}
	params := map[string]string{"type": "gp3", ParamGroup: "ns"}
	if _, err := create(t, c, "substrate-a-home", params); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Substrate adopting a block home as a filesystem = %v, want FailedPrecondition", err)
	}
	block := []*csi.VolumeCapability{{
		AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
	}}
	if _, err := c.CreateVolume(ctx, &csi.CreateVolumeRequest{
		Name: "substrate-a-home", CapacityRange: &csi.CapacityRange{RequiredBytes: 10 << 30}, VolumeCapabilities: block, Parameters: params,
	}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Store.GetVolume(ctx, "substrate-a-home"); rec.ClassPending || rec.Params["type"] != "gp3" || !rec.RawDevice {
		t.Fatalf("record = %+v", rec)
	}
}

// The gateway seeds a new home before Substrate creates it; Substrate's call then brings the class's parameters.
func TestAPreseededHomeStartsFromItsSeedWithItsClassParameters(t *testing.T) {
	d := newFakeDisks()
	c := newController(d)
	ctx := context.Background()
	if err := preseed(t, c, "substrate-a-home", "golden.uid-1"); status.Code(err) != codes.NotFound {
		t.Fatalf("seeding from a seed nobody claimed = %v, want NotFound", err)
	}
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.uid-1", Claim: "substrate-golden-home"}); err != nil {
		t.Fatal(err)
	}
	if err := preseed(t, c, "substrate-a-home", "golden.uid-1"); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("seeding from a seed not captured yet = %v, want FailedPrecondition", err)
	}
	if rec, _ := c.Store.GetVolume(ctx, "substrate-a-home"); rec != nil {
		t.Fatalf("a failed seeding records nothing, got %+v", rec)
	}
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.uid-1", Claim: "substrate-golden-home", SnapshotID: "snap-1"}); err != nil {
		t.Fatal(err)
	}
	if err := preseed(t, c, "substrate-a-home", "golden.uid-1"); err != nil {
		t.Fatal(err)
	}
	if err := preseed(t, c, "substrate-a-home", "golden.uid-1"); err != nil {
		t.Fatalf("seeding again should be a no-op: %v", err)
	}

	resp, err := create(t, c, "substrate-a-home", map[string]string{"type": "gp3", ParamGroup: "ns", ParamSize: "21474836480", ParamUID: "1000"})
	if err != nil {
		t.Fatal(err)
	}
	if uid := resp.GetVolume().GetVolumeContext()[ParamUID]; uid != "1000" {
		t.Fatalf("Substrate's call should get the class's owner, got uid %q", uid)
	}
	rec, _ := c.Store.GetVolume(ctx, "substrate-a-home")
	if rec.Group != "ns" || rec.Params["type"] != "gp3" || rec.Seed != "golden.uid-1" || rec.SnapshotID != "snap-1" || rec.Golden {
		t.Fatalf("record = %+v", rec)
	}
	if _, err := publish(c, "substrate-a-home", "node-a"); err != nil {
		t.Fatal(err)
	}
	if spec := d.creates[0].spec; spec.Snapshot != "snap-1" || spec.Params["type"] != "gp3" {
		t.Fatalf("the disk should start from the seed with the class's parameters, got %+v", spec)
	}
	if s, _ := c.Store.GetSeed(ctx, "golden.uid-1"); s.Claim != "substrate-golden-home" {
		t.Fatalf("seeding must never claim the seed, got %+v", s)
	}

	if err := preseed(t, c, "substrate-b-home", "Not_A_Seed"); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("an invalid seed id = %v, want InvalidArgument", err)
	}
}

// A claim whose volume record failed to update after the seed was claimed finishes when the gateway retries.
func TestAClaimRetriedAfterAPartialWriteFinishes(t *testing.T) {
	c := newController(newFakeDisks())
	ctx := context.Background()
	if _, err := create(t, c, "substrate-golden-home", map[string]string{ParamGroup: "ns"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.uid-1", Claim: "substrate-golden-home", Group: "ns"}); err != nil {
		t.Fatal(err)
	}
	if err := claim(t, c, "substrate-golden-home", "golden.uid-1"); err != nil {
		t.Fatalf("retrying a claim: %v", err)
	}
	if rec, _ := c.Store.GetVolume(ctx, "substrate-golden-home"); !rec.Golden || rec.Seed != "golden.uid-1" {
		t.Fatalf("record = %+v", rec)
	}

	if _, err := create(t, c, "substrate-groupless-home", nil); err != nil {
		t.Fatal(err)
	}
	if err := claim(t, c, "substrate-groupless-home", "golden.uid-2"); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("claiming a volume of no group = %v, want FailedPrecondition", err)
	}
}

// A seed's homes are its group's: a home of another runner can't start from it, and a seeded home takes its class
// only once.
func TestASeededHomeTakesItsClassOnceAndOnlyFromItsSeedsGroup(t *testing.T) {
	c := newController(newFakeDisks())
	ctx := context.Background()
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.uid-1", Claim: "substrate-golden-home", SnapshotID: "snap-1", Group: "ns"}); err != nil {
		t.Fatal(err)
	}
	if err := preseed(t, c, "substrate-a-home", "golden.uid-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := create(t, c, "substrate-a-home", map[string]string{"type": "gp3", ParamGroup: "other"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a home of another group starting from the seed = %v, want PermissionDenied", err)
	}
	if _, err := create(t, c, "substrate-a-home", map[string]string{"type": "gp3", ParamGroup: "ns"}); err != nil {
		t.Fatal(err)
	}
	if _, err := create(t, c, "substrate-a-home", map[string]string{"type": "io2", ParamGroup: "big"}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := c.Store.GetVolume(ctx, "substrate-a-home"); rec.Params["type"] != "gp3" || rec.Group != "ns" || rec.ClassPending {
		t.Fatalf("the home should keep the class it took first, got %+v", rec)
	}
}

func asCaller(id string) context.Context {
	u, _ := url.Parse(id)
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{u}}}},
	}})
}

// The devbox-gateway's identity may only claim seeds, seed new homes and delete the homes it seeded that Substrate
// never took.
func TestASeedClientOnlyClaimsAndSeeds(t *testing.T) {
	const gateway = "spiffe://cluster.local/ns/plrl-deploy-operator/sa/devbox-gateway"
	c := newController(newFakeDisks())
	c.SeedClients = ParseClients(gateway + ",")
	gw, api := asCaller(gateway), asCaller("spiffe://cluster.local/ns/ate-system/sa/ate-api-server")
	ctx := context.Background()
	if err := c.Store.PutSeed(ctx, &SeedRecord{Name: "golden.uid-1", Claim: "substrate-golden-home", SnapshotID: "snap-1", Group: "ns"}); err != nil {
		t.Fatal(err)
	}
	req := func(name string, params map[string]string, seed string) *csi.CreateVolumeRequest {
		r := &csi.CreateVolumeRequest{Name: name, CapacityRange: &csi.CapacityRange{RequiredBytes: 10 << 30}, VolumeCapabilities: mountCaps(), Parameters: params}
		if seed != "" {
			r.VolumeContentSource = &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Snapshot{Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: seed}}}
		}
		return r
	}

	if _, err := c.CreateVolume(gw, req("substrate-x-home", map[string]string{"type": "gp3"}, "")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("the gateway creating a plain volume = %v, want PermissionDenied", err)
	}
	if _, err := c.CreateVolume(gw, req("substrate-x-home", map[string]string{"type": "io2"}, "golden.uid-1")); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("the gateway seeding a home with provider parameters = %v, want PermissionDenied", err)
	}
	if _, err := c.CreateVolume(gw, req("substrate-a-home", nil, "golden.uid-1")); err != nil {
		t.Fatalf("the gateway seeding a home: %v", err)
	}
	if _, err := c.CreateVolume(api, req("substrate-b-home", map[string]string{ParamGroup: "ns"}, "")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteVolume(gw, &csi.DeleteVolumeRequest{VolumeId: "substrate-b-home"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("the gateway deleting a home it didn't seed = %v, want PermissionDenied", err)
	}
	if _, err := c.DeleteVolume(gw, &csi.DeleteVolumeRequest{VolumeId: "substrate-a-home"}); err != nil {
		t.Fatalf("the gateway deleting a home it seeded that Substrate never took: %v", err)
	}
	if _, err := c.DeleteVolume(api, &csi.DeleteVolumeRequest{VolumeId: "substrate-b-home"}); err != nil {
		t.Fatalf("ate-api-server deleting a home: %v", err)
	}

	called := false
	handler := func(context.Context, any) (any, error) { called = true; return nil, nil }
	publish := &grpc.UnaryServerInfo{FullMethod: "/csi.v1.Controller/ControllerPublishVolume"}
	if _, err := c.Restrict(gw, nil, publish, handler); status.Code(err) != codes.PermissionDenied || called {
		t.Fatalf("the gateway attaching a disk = %v (handler called %v), want PermissionDenied", err, called)
	}
	if _, err := c.Restrict(api, nil, publish, handler); err != nil || !called {
		t.Fatalf("ate-api-server attaching a disk = %v (handler called %v)", err, called)
	}
}
