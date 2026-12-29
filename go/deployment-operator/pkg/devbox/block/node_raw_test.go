package block

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/dm"
)

// fakeRaw maps devices onto slots by their minor number, and links a device once its path is in devices.
type fakeRaw struct {
	mu       sync.Mutex
	devices  map[string]uint32
	mapped   map[uint32]string
	open     map[string]int
	prepared []string
	homes    []Home
	unmapped []string
}

func (f *fakeRaw) Device(path string) (uint32, uint32, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	minor, ok := f.devices[path]
	if !ok {
		return 0, 0, 0, os.ErrNotExist
	}
	return 259, minor, 10 << 30, nil
}

func (f *fakeRaw) Map(_, minor uint32, _ int64) (dm.Device, error) {
	name, ok := f.mapped[minor]
	if !ok {
		name = dm.SlotName(len(f.mapped))
		f.mapped[minor] = name
	}
	return dm.Device{Name: name, Major: 253, Minor: 10 + minor, OpenCount: f.open[name]}, nil
}

func (f *fakeRaw) Unmap(slot dm.Device) error {
	if f.open[slot.Name] > 0 {
		return dm.ErrSlotBusy
	}
	f.unmapped = append(f.unmapped, slot.Name)
	return nil
}

func (f *fakeRaw) Prepare(node string, home Home) error {
	f.prepared = append(f.prepared, node)
	f.homes = append(f.homes, home)
	return nil
}

func blockCapability() *csi.VolumeCapability {
	return &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
	}
}

func TestNodeMapsBlockVolumesOntoSlots(t *testing.T) {
	ctx := context.Background()
	n, m, root := newTestNode(t)
	n.DevRoot = "/host/dev"
	n.MountWait = time.Minute
	raw := &fakeRaw{devices: map[string]uint32{}, mapped: map[uint32]string{}, open: map[string]int{}}
	n.Raw = raw
	source := "pods/0b9f/volumeDevices/kubernetes.io~csi/pvc-1"
	staging := filepath.Join(root, "ate/volumes/a1/staging")
	target := filepath.Join(root, "ate/actors/a1/volumes/home")
	go func() {
		time.Sleep(10 * time.Millisecond)
		raw.mu.Lock()
		raw.devices[filepath.Join(n.KubeletRoot, source)] = 3
		raw.mu.Unlock()
	}()

	stage := &csi.NodeStageVolumeRequest{
		VolumeId: "substrate-a1-home", StagingTargetPath: staging, VolumeCapability: blockCapability(),
		PublishContext: map[string]string{PublishContextSource: source, PublishContextBlank: "true"},
	}
	if _, err := n.NodeStageVolume(ctx, stage); err != nil {
		t.Fatalf("staging should wait for the kubelet to link the disk: %v", err)
	}
	if len(raw.prepared) != 1 || raw.prepared[0] != "/host/dev/dm-13" {
		t.Fatalf("the home should be prepared on the slot, got %v", raw.prepared)
	}
	if h := raw.homes[0]; h.Volume != "substrate-a1-home" || h.Origin != OriginBlank {
		t.Fatalf("the home should be prepared as the volume's, on a disk created blank, got %+v", h)
	}
	if ok, _ := m.IsMounted(staging); ok {
		t.Fatal("a block volume's staging path isn't mounted")
	}
	if _, err := n.NodeStageVolume(ctx, stage); err != nil || len(raw.prepared) != 1 {
		t.Fatalf("staging again should leave the home alone: %v, prepared %v", err, raw.prepared)
	}
	raw.open[dm.SlotName(0)] = 1
	if _, err := n.NodeStageVolume(ctx, stage); err != nil || len(raw.prepared) != 1 {
		t.Fatalf("staging again while the guest holds the slot should leave the home alone: %v, prepared %v", err, raw.prepared)
	}
	raw.open[dm.SlotName(0)] = 0

	publish := &csi.NodePublishVolumeRequest{
		VolumeId: "substrate-a1-home", StagingTargetPath: staging, TargetPath: target, VolumeCapability: blockCapability(),
	}
	if _, err := n.NodePublishVolume(ctx, publish); err != nil {
		t.Fatal(err)
	}
	if got := m.mounts[target].source; got != "/host/dev/dm-13" {
		t.Fatalf("publish should bind-mount the slot's node, got %q", got)
	}
	if fi, err := os.Stat(target); err != nil || fi.IsDir() {
		t.Fatalf("the target should be a file: %v", err)
	}
	if _, err := n.NodeUnpublishVolume(ctx, &csi.NodeUnpublishVolumeRequest{VolumeId: "substrate-a1-home", TargetPath: target}); err != nil {
		t.Fatal(err)
	}

	unstage := &csi.NodeUnstageVolumeRequest{VolumeId: "substrate-a1-home", StagingTargetPath: staging}
	raw.open[dm.SlotName(0)] = 1
	if _, err := n.NodeUnstageVolume(ctx, unstage); status.Code(err) != codes.Unavailable {
		t.Fatalf("unstaging while the hypervisor holds the slot = %v, want Unavailable", err)
	}
	raw.open[dm.SlotName(0)] = 0
	if _, err := n.NodeUnstageVolume(ctx, unstage); err != nil {
		t.Fatal(err)
	}
	if len(raw.unmapped) != 1 || raw.unmapped[0] != dm.SlotName(0) {
		t.Fatalf("unstaging should free the slot, got %v", raw.unmapped)
	}
	if _, err := n.NodeUnstageVolume(ctx, unstage); err != nil || len(raw.unmapped) != 1 {
		t.Fatalf("unstaging again = %v, unmapped %v", err, raw.unmapped)
	}
}

func TestNodeRefusesBlockVolumesWithoutSlots(t *testing.T) {
	n, _, root := newTestNode(t)
	_, err := n.NodeStageVolume(context.Background(), &csi.NodeStageVolumeRequest{
		VolumeId: "substrate-a1-home", StagingTargetPath: filepath.Join(root, "ate/volumes/a1/staging"), VolumeCapability: blockCapability(),
		PublishContext: map[string]string{PublishContextSource: "pods/0b9f/volumeDevices/kubernetes.io~csi/pvc-1"},
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("staging a block volume without slots = %v, want FailedPrecondition", err)
	}
}

func extHead(id uuid.UUID) []byte {
	head := make([]byte, homeProbeSize)
	head[1080], head[1081] = 0x53, 0xef
	copy(head[1128:], id[:])
	return head
}

func TestReadSuperblock(t *testing.T) {
	id := uuid.New()
	if sb := readSuperblock(extHead(id)); !sb.ext || sb.uuid != id {
		t.Fatalf("readSuperblock(ext4) = %+v, want ext with %s", sb, id)
	}
	// What a fresh EBS volume returned on devbox-dev: zeros for the first 4 KiB, noise after.
	for name, head := range map[string][]byte{"zeros": make([]byte, homeProbeSize), "short": extHead(id)[:1100]} {
		if sb := readSuperblock(head); sb.ext {
			t.Errorf("readSuperblock(%s) = %+v, want no ext", name, sb)
		}
	}
}

func TestFormatHome(t *testing.T) {
	home := Home{Volume: "substrate-a1-home"}
	ours := readSuperblock(extHead(home.UUID()))
	theirs := readSuperblock(extHead(Home{Volume: "substrate-b2-home"}.UUID()))
	blank := extSuperblock{}
	found := func(found bool) func() (bool, error) { return func() (bool, error) { return found, nil } }
	unasked := func() (bool, error) { t.Fatal("blkid shouldn't be asked"); return false, nil }
	for _, tc := range []struct {
		name   string
		origin DiskOrigin
		sb     extSuperblock
		signed func() (bool, error)
		format bool
		err    bool
	}{
		{"created blank, noise", OriginBlank, blank, unasked, true, false},
		{"created blank, another tenant's ext4", OriginBlank, theirs, unasked, true, false},
		{"created blank, its own home", OriginBlank, ours, unasked, false, false},
		{"from a snapshot, a seed's home", OriginSnapshot, theirs, unasked, false, false},
		{"from a snapshot, no ext", OriginSnapshot, blank, unasked, false, true},
		{"unknown origin, ext4", OriginUnknown, theirs, unasked, false, false},
		{"unknown origin, nothing blkid knows", OriginUnknown, blank, found(false), true, false},
		{"unknown origin, a signature", OriginUnknown, blank, found(true), false, true},
	} {
		home.Origin = tc.origin
		format, err := formatHome(home, tc.sb, tc.signed)
		if format != tc.format || (err != nil) != tc.err {
			t.Errorf("%s: formatHome() = %v, %v; want %v, error %v", tc.name, format, err, tc.format, tc.err)
		}
	}
}

// A stage record survives a node restart, but the slot mappings don't: slots come back with error tables and are
// handed out again, so the recorded slot may fail every read or map another volume's disk. Staging checks the live
// mapping instead of trusting the record, and publishing binds the slot that maps the disk now.
func TestNodeRestagesABlockVolumeWhoseSlotMappingIsGone(t *testing.T) {
	ctx := context.Background()
	n, m, root := newTestNode(t)
	n.DevRoot = "/host/dev"
	n.MountWait = time.Minute
	source := "pods/0b9f/volumeDevices/kubernetes.io~csi/pvc-1"
	raw := &fakeRaw{devices: map[string]uint32{filepath.Join(n.KubeletRoot, source): 3}, mapped: map[uint32]string{}, open: map[string]int{}}
	n.Raw = raw
	staging := filepath.Join(root, "ate/volumes/a1/staging")
	stage := &csi.NodeStageVolumeRequest{
		VolumeId: "substrate-a1-home", StagingTargetPath: staging, VolumeCapability: blockCapability(),
		PublishContext: map[string]string{PublishContextSource: source},
	}
	if _, err := n.NodeStageVolume(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if recorded, _ := readRawStage(staging); recorded == nil || recorded.Slot != dm.SlotName(0) {
		t.Fatalf("the stage should record slot 0, got %+v", recorded)
	}

	// the node restarts: its slots come back free, and another volume is staged onto slot 0 first
	raw.mapped = map[uint32]string{9: dm.SlotName(0)}

	if _, err := n.NodeStageVolume(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if len(raw.prepared) != 2 {
		t.Fatalf("a volume whose slot mapping is gone should be staged again, prepared %v", raw.prepared)
	}
	recorded, err := readRawStage(staging)
	if err != nil || recorded == nil || recorded.Slot != dm.SlotName(1) {
		t.Fatalf("the stage should now record the slot that maps the disk, got %+v (%v)", recorded, err)
	}

	target := filepath.Join(root, "ate/actors/a1/volumes/home")
	publish := &csi.NodePublishVolumeRequest{
		VolumeId: "substrate-a1-home", StagingTargetPath: staging, TargetPath: target, VolumeCapability: blockCapability(),
	}
	if _, err := n.NodePublishVolume(ctx, publish); err != nil {
		t.Fatal(err)
	}
	if got, want := m.mounts[target].source, n.slotNode(recorded.device()); got != want {
		t.Fatalf("publish should bind the slot that maps the disk now: got %q, want %q", got, want)
	}
}

func TestHomeReadyOnlyForASeededHomeThatFillsItsDisk(t *testing.T) {
	const disk = 50 << 30
	home := Home{Volume: "substrate-a1-home", Origin: OriginSnapshot}
	superblock := func(blocks uint64, id uuid.UUID) extSuperblock {
		head := make([]byte, homeProbeSize)
		head[1080], head[1081] = 0x53, 0xef
		binary.LittleEndian.PutUint32(head[1024+4:], uint32(blocks))
		binary.LittleEndian.PutUint32(head[1024+24:], 2) // 4 KiB blocks
		binary.LittleEndian.PutUint32(head[1024+96:], 0x80)
		binary.LittleEndian.PutUint32(head[1024+336:], uint32(blocks>>32))
		copy(head[1128:], id[:])
		return readSuperblock(head)
	}
	golden := Home{Volume: "substrate-golden-home"}.UUID()
	full := superblock(disk>>12, golden)
	if full.size != disk || full.blockSize != 4096 {
		t.Fatalf("read a filesystem of %d bytes in blocks of %d", full.size, full.blockSize)
	}
	if big := superblock(5<<32, golden); big.size != 5<<44 {
		t.Fatalf("the high half of the block count was lost: %d", big.size)
	}
	for name, tc := range map[string]struct {
		home Home
		sb   extSuperblock
		disk int64
		want bool
	}{
		"seeded":                      {home, full, disk, true},
		"disk with a partial block":   {home, full, disk + 512, true},
		"disk grew":                   {home, full, disk + 1<<30, false},
		"filesystem larger than disk": {home, full, disk - 1<<30, false},
		"formatted by this volume":    {home, superblock(disk>>12, home.UUID()), disk, false},
		"created blank":               {Home{Volume: home.Volume, Origin: OriginBlank}, full, disk, false},
		"origin unknown":              {Home{Volume: home.Volume}, full, disk, false},
		"no filesystem":               {home, extSuperblock{}, disk, false},
		"superblock without a size":   {home, superblock(0, golden), disk, false},
	} {
		if got := homeReady(tc.home, tc.sb, tc.disk); got != tc.want {
			t.Errorf("%s: ready = %v, want %v", name, got, tc.want)
		}
	}
}

func TestReadSuperblockOfARealFilesystem(t *testing.T) {
	mkfs, err := exec.LookPath("mkfs.ext4")
	if err != nil {
		t.Skip("mkfs.ext4 isn't installed")
	}
	const size = 5 << 30
	img := filepath.Join(t.TempDir(), "home.img")
	if err := os.WriteFile(img, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(img, size); err != nil {
		t.Fatal(err)
	}
	golden := Home{Volume: "substrate-golden-home"}.UUID()
	if out, err := exec.Command(mkfs, "-q", "-F", "-m", "0", "-E", "nodiscard", "-U", golden.String(), img).CombinedOutput(); err != nil {
		t.Fatalf("mkfs.ext4: %v: %s", err, out)
	}
	f, err := os.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	head := make([]byte, homeProbeSize)
	if _, err := io.ReadFull(f, head); err != nil {
		t.Fatal(err)
	}
	sb := readSuperblock(head)
	if !sb.ext || sb.uuid != golden || sb.size != size {
		t.Fatalf("superblock = %+v, want filesystem %s of %d bytes", sb, golden, size)
	}
	if !homeReady(Home{Volume: "substrate-a1-home", Origin: OriginSnapshot}, sb, size) {
		t.Fatal("a seeded home that fills its disk should be ready")
	}
}
