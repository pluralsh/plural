package block

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/dm"
)

// RawDevices serves block volumes. A microVM worker can only open the devices the kubelet granted it at start, so a
// home's disk reaches it through one of the node's block volume slots (see package dm), which atelet grants every
// worker: staging points a free slot at the disk the kubelet linked for the anchor pod, and publishing bind-mounts
// the slot's device node onto the target. The guest mounts the disk's ext4 itself, so the node never has it mounted
// while the box runs.
type RawDevices interface {
	// Device reports the device number and size in bytes of the block device at path.
	Device(path string) (major, minor uint32, size int64, err error)
	// Map points a slot at the device and returns the slot.
	Map(major, minor uint32, size int64) (dm.Device, error)
	// Unmap flushes the slot and frees it.
	Unmap(slot dm.Device) error
	// Prepare formats the home at node as ext4 when formatHome says so, grows its filesystem to the device, and
	// hands a fresh home to its owner, mounting it only for that. A home that needs none of it (homeReady) is left
	// untouched.
	Prepare(node string, home Home) error
}

// rawStageFile records the slot a staged block volume is mapped onto, in its staging directory.
const rawStageFile = "devbox-block-slot.json"

type rawStage struct {
	Slot  string `json:"slot"`
	Major uint32 `json:"major"`
	Minor uint32 `json:"minor"`
}

func (s *rawStage) device() dm.Device { return dm.Device{Name: s.Slot, Major: s.Major, Minor: s.Minor} }

func readRawStage(staging string) (*rawStage, error) {
	b, err := os.ReadFile(filepath.Join(staging, rawStageFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := &rawStage{}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", rawStageFile, err)
	}
	return s, nil
}

// stageRaw maps a slot onto the disk and readies the home on it. A volume whose slot still maps its disk isn't
// touched again: the guest may have its filesystem mounted.
//
// A stage record alone doesn't prove that: it lives under /var/lib/ate and survives a node restart, while slots are
// recreated with error tables, and its slot may since map another volume's disk. So the slot that maps the disk now
// (dm.Map takes it, or a free one) has to be the one recorded; otherwise the volume is staged afresh onto it, which
// nothing can have open, and publishing binds the slot that maps it rather than a failing or foreign one.
func (n *Node) stageRaw(ctx context.Context, id, staging, rel string, origin DiskOrigin, owner Owner) (*csi.NodeStageVolumeResponse, error) {
	if n.Raw == nil {
		return nil, status.Error(codes.FailedPrecondition, "this node plugin doesn't serve block volumes")
	}
	staged, err := readRawStage(staging)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "reading the stage of volume %s: %v", id, err)
	}
	source, err := n.deviceSource(rel)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "volume %s: %v", id, err)
	}
	major, minor, size, err := n.waitDevice(ctx, id, source)
	if err != nil {
		return nil, err
	}

	n.rawMu.Lock()
	defer n.rawMu.Unlock()
	slot, err := n.Raw.Map(major, minor, size)
	if errors.Is(err, dm.ErrNoFreeSlot) {
		return nil, status.Errorf(codes.ResourceExhausted, "volume %s: %v", id, err)
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "mapping volume %s onto a slot: %v", id, err)
	}
	if staged != nil {
		if recorded := staged.device(); recorded.Name == slot.Name && recorded.Major == slot.Major && recorded.Minor == slot.Minor {
			return &csi.NodeStageVolumeResponse{}, nil
		}
		n.Log.Info("the stage of a block volume outlived its slot mapping (node restarted?); staging it again",
			"volume", id, "recordedSlot", staged.Slot, "slot", slot.Name)
	}
	if slot.OpenCount > 0 {
		return nil, status.Errorf(codes.FailedPrecondition, "volume %s is already in use through slot %s", id, slot.Name)
	}
	if err := n.Raw.Prepare(n.slotNode(slot), Home{Volume: id, Origin: origin, Owner: owner}); err != nil {
		return nil, status.Errorf(codes.Internal, "preparing the home of volume %s: %v", id, errors.Join(err, n.Raw.Unmap(slot)))
	}
	if err := os.MkdirAll(staging, 0o750); err != nil {
		return nil, status.Errorf(codes.Internal, "creating staging path %s: %v", staging, err)
	}
	b, err := json.Marshal(rawStage{Slot: slot.Name, Major: slot.Major, Minor: slot.Minor})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "recording the stage of volume %s: %v", id, err)
	}
	if err := os.WriteFile(filepath.Join(staging, rawStageFile), b, 0o640); err != nil {
		return nil, status.Errorf(codes.Internal, "recording the stage of volume %s: %v", id, err)
	}
	n.Log.Info("staged block volume", "volume", id, "source", source, "slot", slot.Name, "device", n.slotNode(slot), "size", size)
	return &csi.NodeStageVolumeResponse{}, nil
}

// publishRaw bind-mounts the slot's device node onto the target, a file.
func (n *Node) publishRaw(id, staging, target string) (*csi.NodePublishVolumeResponse, error) {
	staged, err := readRawStage(staging)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "reading the stage of volume %s: %v", id, err)
	}
	if staged == nil {
		return nil, status.Errorf(codes.FailedPrecondition, "volume %s isn't staged at %s", id, staging)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return nil, status.Errorf(codes.Internal, "creating the directory of target %s: %v", target, err)
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "creating target %s: %v", target, err)
	}
	_ = f.Close()
	if err := n.Mounter.Bind(n.slotNode(staged.device()), target, false); err != nil {
		return nil, status.Errorf(codes.Internal, "publishing volume %s at %s: %v", id, target, err)
	}
	return &csi.NodePublishVolumeResponse{}, nil
}

// unstageRaw frees the volume's slot once its hypervisor has closed it.
func (n *Node) unstageRaw(id, staging string, staged *rawStage) (*csi.NodeUnstageVolumeResponse, error) {
	if n.Raw == nil {
		return nil, status.Error(codes.FailedPrecondition, "this node plugin doesn't serve block volumes")
	}
	n.rawMu.Lock()
	defer n.rawMu.Unlock()
	if err := n.Raw.Unmap(staged.device()); errors.Is(err, dm.ErrSlotBusy) {
		return nil, status.Errorf(codes.Unavailable, "volume %s: %v", id, err)
	} else if err != nil && !errors.Is(err, dm.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "freeing the slot of volume %s: %v", id, err)
	}
	if err := os.Remove(filepath.Join(staging, rawStageFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, status.Errorf(codes.Internal, "removing the stage of volume %s: %v", id, err)
	}
	n.Log.Info("unstaged block volume", "volume", id, "slot", staged.Slot)
	return &csi.NodeUnstageVolumeResponse{}, nil
}

func (n *Node) slotNode(slot dm.Device) string {
	return filepath.Join(n.DevRoot, strings.TrimPrefix(slot.Node(), "/dev/"))
}

// deviceSource is where on the node the kubelet links the anchor pod's block volume: rel, a CSI block volume's
// device in a pod's directory, under the kubelet's root.
func (n *Node) deviceSource(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("no disk device in the publish context")
	}
	clean := filepath.Clean(rel)
	parts := strings.Split(clean, string(filepath.Separator))
	if filepath.IsAbs(clean) || len(parts) != 5 || parts[0] != "pods" || parts[2] != "volumeDevices" || parts[3] != "kubernetes.io~csi" {
		return "", fmt.Errorf("%q isn't a pod's CSI block device", rel)
	}
	return filepath.Join(n.KubeletRoot, clean), nil
}

// waitDevice waits for the kubelet to link the disk's device at source, which it does right after the attach.
func (n *Node) waitDevice(ctx context.Context, id, source string) (major, minor uint32, size int64, err error) {
	wait := n.MountWait
	if wait <= 0 {
		wait = defaultDiskWait
	}
	interval := n.PollInterval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		major, minor, size, err = n.Raw.Device(source)
		if err == nil {
			return major, minor, size, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return 0, 0, 0, status.Errorf(codes.Internal, "reading the disk's device %s: %v", source, err)
		}
		select {
		case <-ctx.Done():
			return 0, 0, 0, status.Errorf(codes.Unavailable, "the disk of volume %s isn't linked at %s yet", id, source)
		case <-ticker.C:
		}
	}
}

// DiskOrigin is how the controller created a home's disk, from PublishContextBlank.
type DiskOrigin int

const (
	// OriginUnknown is a controller that predates PublishContextBlank.
	OriginUnknown DiskOrigin = iota
	OriginBlank
	OriginSnapshot
)

func parseOrigin(blank string) DiskOrigin {
	switch blank {
	case "true":
		return OriginBlank
	case "false":
		return OriginSnapshot
	}
	return OriginUnknown
}

// Home is a block home to prepare.
type Home struct {
	Volume string
	Origin DiskOrigin
	Owner  Owner
}

// UUID is the filesystem UUID a home formatted for the volume carries, which tells it from whatever a recycled
// disk held before.
func (h Home) UUID() uuid.UUID {
	return uuid.NewSHA1(homeUUIDSpace, []byte(h.Volume))
}

var homeUUIDSpace = uuid.MustParse("5d0c3a5e-8f0b-4d4e-9a57-1c6f2b7d9e10")

// homeProbeSize covers an ext superblock: it starts 1024 bytes in, with s_magic (0xEF53, little endian) 56 bytes
// into it and s_uuid 104 bytes into it.
const homeProbeSize = 4 << 10

type extSuperblock struct {
	ext  bool
	uuid uuid.UUID
	// blockSize and size, the filesystem's, are in bytes.
	blockSize, size int64
}

func readSuperblock(head []byte) extSuperblock {
	if len(head) < 1144 || head[1080] != 0x53 || head[1081] != 0xef {
		return extSuperblock{}
	}
	sb := extSuperblock{ext: true}
	copy(sb.uuid[:], head[1128:1144])
	// s_blocks_count_lo is 4 bytes in, s_log_block_size 24, s_feature_incompat 96 and s_blocks_count_hi 336, which
	// only counts with the 64bit feature (0x80).
	field := func(off int) uint32 { return binary.LittleEndian.Uint32(head[1024+off:]) }
	if len(head) < 1024+340 || field(24) > 6 {
		return sb
	}
	blocks := uint64(field(4))
	if field(96)&0x80 != 0 {
		blocks |= uint64(field(336)) << 32
	}
	sb.blockSize = 1024 << field(24)
	if blocks <= uint64(math.MaxInt64/sb.blockSize) {
		sb.size = int64(blocks) * sb.blockSize
	}
	return sb
}

// homeReady is whether a home needs no preparing: its disk came from a snapshot of a home prepared before, and its
// filesystem already fills the disk. Mounting it on the node anyway costs seconds of every boot, since the snapshot
// was taken with the guest's filesystem mounted: the mount replays the journal, reading it from a disk whose blocks
// are still being fetched from the snapshot. It would also do so behind the back of a guest restored from memory,
// which still has the filesystem mounted. A guest that boots cold replays the journal itself.
//
// A filesystem this volume formatted may never have been handed to its owner, so it's prepared again.
func homeReady(home Home, sb extSuperblock, disk int64) bool {
	return home.Origin == OriginSnapshot && sb.ext && sb.uuid != home.UUID() &&
		sb.size > 0 && sb.size <= disk && disk-sb.size < sb.blockSize
}

// formatHome is whether a home's disk is formatted before use. An empty disk isn't zeros everywhere nothing was
// written (EBS hands back noise), and a recycled one (local or LVM provisioners, some Ceph pools) can hold another
// tenant's filesystem, so one created blank is formatted unless it holds this volume's home. A snapshot's disk must
// already hold an ext home. Without the controller's word, signed reports whether blkid finds anything on the
// disk, and only a disk it finds nothing on is formatted.
func formatHome(home Home, sb extSuperblock, signed func() (bool, error)) (bool, error) {
	switch {
	case home.Origin == OriginBlank:
		return !sb.ext || sb.uuid != home.UUID(), nil
	case sb.ext:
		return false, nil
	case home.Origin == OriginSnapshot:
		return false, errors.New("the disk was created from a snapshot but holds no ext home")
	}
	found, err := signed()
	if err != nil {
		return false, err
	}
	if found {
		return false, errors.New("the disk holds something other than ext4, which isn't formatted over")
	}
	return true, nil
}
