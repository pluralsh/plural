package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	typedstoragev1 "k8s.io/client-go/kubernetes/typed/storage/v1"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/dm"
)

const raidDevice = "/dev/md/ate"

const readyLabelValue = "true"

// blkidNotFound is blkid's exit code when no device or signature matches.
const blkidNotFound = 2

type config struct {
	nodeName     string
	hostRoot     string
	mountPath    string
	label        string
	diskModel    string
	startupTaint string
	readyLabel   string
	readyFile    string
	interval     time.Duration
	// blockSlots is how many block volume slots to create, 0 for none or blockSlotsAuto.
	blockSlots int
	// blockSlotsWait is how long blockSlotsAuto waits for the node's CSI drivers to report their attach limits.
	blockSlotsWait time.Duration
}

// slotsResource is the extended resource Substrate's atelet grants the slots with, which every microVM worker
// requests.
const slotsResource corev1.ResourceName = "ate.dev/kvm"

const (
	// blockSlotsAuto creates as many slots as the node can attach disks. A slot only holds an attached disk, so the
	// node runs out of attachments, which the scheduler and autoscalers already account for, before it runs out of
	// slots.
	blockSlotsAuto = -1
	// maxAutoBlockSlots bounds blockSlotsAuto against drivers that report no real limit.
	maxAutoBlockSlots = 128
	// fallbackBlockSlots is blockSlotsAuto's count when no CSI driver reports an attach limit in time.
	fallbackBlockSlots = 16
	csiNodePoll        = 5 * time.Second
)

type executor interface {
	// Output runs a command and returns its stdout. A non-zero exit is returned as an error with an ExitCode method.
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

type osExec struct{}

func (osExec) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && stderr.Len() > 0 {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, err
}

type prep struct {
	config
	exec      executor
	nodes     typedcorev1.NodeInterface
	pods      typedcorev1.PodsGetter
	csiNodes  typedstoragev1.CSINodeInterface
	mountinfo string
	// birthTime is when a path's file was created; for a mount's root, when its filesystem was made.
	birthTime func(path string) (time.Time, error)
	// openMapper opens device-mapper on the host.
	openMapper func() (dm.Mapper, func() error, error)
}

func (p *prep) loop(ctx context.Context) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		if err := p.reconcile(ctx); err != nil {
			klog.ErrorS(err, "preparing devbox disk", "node", p.nodeName)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// reconcile is idempotent and re-run on an interval: node pool taints can be re-applied by the cloud (e.g. a GKE
// or AKS node pool update), and a reboot needs the array reassembled and remounted.
func (p *prep) reconcile(ctx context.Context) error {
	if err := p.ensureMounted(ctx); err != nil {
		return err
	}
	if err := p.ensureSlots(ctx); err != nil {
		// Boxes with filesystem homes still run, and workers that need slots stay pending without them.
		klog.ErrorS(err, "creating block volume slots", "node", p.nodeName)
	}
	if err := p.restartStalePods(ctx); err != nil {
		return err
	}
	if err := p.ensureUntainted(ctx); err != nil {
		return err
	}
	return os.WriteFile(p.readyFile, nil, 0o644)
}

func (p *prep) target() string {
	return filepath.Join(p.hostRoot, p.mountPath)
}

// marker records that disks were claimed on this boot disk, so CSI volumes attached later are never formatted.
func (p *prep) marker() string {
	return filepath.Join(p.hostRoot, "var/lib/plural-devbox-disk-prep")
}

// mountedMarker is touched on the boot disk after each mount, so its mtime is when the data disk was last mounted.
func (p *prep) mountedMarker() string {
	return filepath.Join(p.hostRoot, "var/lib/plural-devbox-disk-prep-mounted")
}

// slotsMarker is written under the host's /run, which a reboot clears along with the slots, whenever slots are
// created. Its mtime is when this boot's slots appeared and it holds their count.
func (p *prep) slotsMarker() string {
	return filepath.Join(p.hostRoot, "run/plural-devbox-block-slots")
}

// ensureSlots creates the block volume slots that are missing. atelet advertises them to workers once they exist, and
// the block driver's node plugin maps homes onto them.
func (p *prep) ensureSlots(ctx context.Context) error {
	if p.blockSlots == 0 {
		return nil
	}
	m, closeMapper, err := p.openMapper()
	if err != nil {
		return err
	}
	defer func() { _ = closeMapper() }()
	count, err := p.slotCount(ctx)
	if err != nil {
		return err
	}
	created, err := dm.EnsureSlots(m, count)
	if created > 0 {
		klog.InfoS("created block volume slots", "created", created, "slots", count)
		if err := os.MkdirAll(filepath.Dir(p.slotsMarker()), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p.slotsMarker(), []byte(strconv.Itoa(count)), 0o644); err != nil {
			return err
		}
	}
	return err
}

// slotCount is how many slots this boot has. An auto count is decided once per boot: workers are only granted the
// slots that exist when they start.
func (p *prep) slotCount(ctx context.Context) (int, error) {
	if p.blockSlots != blockSlotsAuto {
		return p.blockSlots, nil
	}
	data, err := os.ReadFile(p.slotsMarker())
	if errors.Is(err, os.ErrNotExist) {
		return p.attachLimit(ctx), nil
	}
	if err != nil {
		return 0, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		// Written by a version that didn't record the count: keep the slots it made.
		return 0, nil
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("reading this boot's slot count from %s: %w", p.slotsMarker(), err)
	}
	return count, nil
}

// attachLimit is the most volumes one of the node's CSI drivers can attach, waiting up to blockSlotsWait for the
// drivers to register, or fallbackBlockSlots.
func (p *prep) attachLimit(ctx context.Context) int {
	deadline := time.Now().Add(p.blockSlotsWait)
	for {
		limit, err := p.reportedAttachLimit(ctx)
		if limit > 0 {
			return min(limit, maxAutoBlockSlots)
		}
		if apierrors.IsForbidden(err) || !time.Now().Before(deadline) {
			klog.ErrorS(err, "no CSI driver reported an attach limit, so boxes may run out of slots before attachments",
				"node", p.nodeName, "slots", fallbackBlockSlots)
			return fallbackBlockSlots
		}
		select {
		case <-ctx.Done():
			return fallbackBlockSlots
		case <-time.After(csiNodePoll):
		}
	}
}

func (p *prep) reportedAttachLimit(ctx context.Context) (int, error) {
	node, err := p.csiNodes.Get(ctx, p.nodeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var limit int32
	for _, d := range node.Spec.Drivers {
		if d.Allocatable != nil && d.Allocatable.Count != nil {
			limit = max(limit, *d.Allocatable.Count)
		}
	}
	return int(limit), nil
}

func (p *prep) ensureMounted(ctx context.Context) error {
	target := p.target()
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	mounted, err := isMountPoint(p.mountinfo, target)
	if err != nil {
		return err
	}
	if mounted {
		return p.backfillMountedMarker(target)
	}

	// Reassembles the RAID0 after a reboot; nothing to assemble is not an error.
	_, _ = p.exec.Output(ctx, "mdadm", "--assemble", "--scan")

	dev, err := p.labelled(ctx)
	if err != nil {
		return err
	}
	if dev == "" {
		if _, err := os.Stat(p.marker()); err == nil {
			return nil
		}
		if dev, err = p.format(ctx); err != nil {
			return err
		}
		if err := os.WriteFile(p.marker(), nil, 0o644); err != nil {
			return err
		}
		if dev == "" {
			klog.InfoS("no data disks match, staying on the boot disk", "model", p.diskModel, "path", p.mountPath)
			return nil
		}
	}

	if _, err := p.exec.Output(ctx, "mount", "-o", "noatime,prjquota", dev, target); err != nil {
		return err
	}
	klog.InfoS("mounted data disk", "device", dev, "path", p.mountPath)
	return os.WriteFile(p.mountedMarker(), nil, 0o644)
}

// backfillMountedMarker dates the mounted marker of a disk mounted by a version that didn't write one to when its
// filesystem was made, just before that first mount, so the pods it hid from atelet are restarted too. Without a
// birth time it writes none: dating it now would restart every healthy pod on the node.
func (p *prep) backfillMountedMarker(target string) error {
	if _, err := os.Stat(p.mountedMarker()); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	madeAt, err := p.birthTime(target)
	if err != nil {
		klog.ErrorS(err, "dating the data disk mount, pods started before it are left alone", "path", p.mountPath)
		return nil
	}
	if err := os.WriteFile(p.mountedMarker(), nil, 0o644); err != nil {
		return err
	}
	klog.InfoS("dated the data disk mount from its filesystem", "path", p.mountPath, "mountedAt", madeAt)
	return os.Chtimes(p.mountedMarker(), madeAt, madeAt)
}

// restartStalePods deletes this node's pods that mount the data disk's path from the host but started before it was
// mounted, so their controllers recreate them on the data disk. They would otherwise keep writing to the boot disk
// directory the mount hides, e.g. a Substrate worker whose socket atelet can then never reach. Workers tolerate the
// startup taint so the cluster autoscaler can size the pool from its template, and atelet can race a remount after a
// reboot, so both can start first.
//
// It also restarts the microVM workers that started before this boot's block volume slots were created: they were
// granted none, or, since the kubelet keeps a container's device grants across a reboot, slots whose device numbers
// may have changed. Turning slots on for a node that already runs workers therefore drains them.
func (p *prep) restartStalePods(ctx context.Context) error {
	mountedAt, err := modTime(p.mountedMarker())
	if err != nil {
		return err
	}
	slotsAt, err := modTime(p.slotsMarker())
	if err != nil {
		return err
	}
	if mountedAt.IsZero() && slotsAt.IsZero() {
		return nil
	}

	pods, err := p.pods.Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + p.nodeName})
	if err != nil {
		return fmt.Errorf("listing pods on %s: %w", p.nodeName, err)
	}
	for _, pod := range pods.Items {
		if pod.Spec.NodeName != p.nodeName || pod.DeletionTimestamp != nil || pod.Status.StartTime == nil {
			continue
		}
		started := pod.Status.StartTime.Time
		var reason string
		switch {
		case started.Before(mountedAt) && p.mountsDataPath(pod):
			reason = "started before the data disk was mounted"
		case started.Before(slotsAt) && requestsSlots(pod):
			reason = "was granted block volume slots before they were created"
		default:
			continue
		}
		if err := p.pods.Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("restarting pod %s/%s: %w", pod.Namespace, pod.Name, err)
		}
		klog.InfoS("restarted pod that "+reason, "pod", klog.KObj(&pod), "path", p.mountPath)
	}
	return nil
}

// modTime is the file's mtime, or zero when it doesn't exist.
func modTime(path string) (time.Time, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

func requestsSlots(pod corev1.Pod) bool {
	for _, c := range pod.Spec.Containers {
		if _, ok := c.Resources.Limits[slotsResource]; ok {
			return true
		}
	}
	return false
}

// mountsDataPath reports whether the pod mounts the data disk's path, or a directory under it, from the host.
func (p *prep) mountsDataPath(pod corev1.Pod) bool {
	root := filepath.Clean(p.mountPath)
	for _, v := range pod.Spec.Volumes {
		if v.HostPath == nil {
			continue
		}
		path := filepath.Clean(v.HostPath.Path)
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}

// format claims every candidate disk and returns the formatted device, or "" when there is none.
func (p *prep) format(ctx context.Context) (string, error) {
	disks, err := p.candidates(ctx)
	if err != nil || len(disks) == 0 {
		return "", err
	}

	dev := disks[0]
	if len(disks) > 1 {
		args := append([]string{"--create", raidDevice, "--name=ate", "--level=0", fmt.Sprintf("--raid-devices=%d", len(disks)), "--run"}, disks...)
		if _, err := p.exec.Output(ctx, "mdadm", args...); err != nil {
			return "", err
		}
		dev = raidDevice
	}

	klog.InfoS("formatting data disk", "device", dev, "disks", disks)
	if _, err := p.exec.Output(ctx, "mkfs.xfs", "-K", "-L", p.label, dev); err != nil {
		return "", err
	}
	return dev, nil
}

func (p *prep) labelled(ctx context.Context) (string, error) {
	out, err := p.exec.Output(ctx, "blkid", "-c", "/dev/null", "-o", "device", "-t", "LABEL="+p.label)
	if exitCode(err) == blkidNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return firstLine(out), nil
}

type blockDevice struct {
	Path     string        `json:"path"`
	Type     string        `json:"type"`
	RO       flexBool      `json:"ro"`
	Model    string        `json:"model"`
	Children []blockDevice `json:"children"`
}

// candidates are whole, writable, unpartitioned disks without any filesystem or RAID signature whose model
// matches diskModel.
func (p *prep) candidates(ctx context.Context) ([]string, error) {
	if p.diskModel == "" {
		return nil, nil
	}
	model, err := regexp.Compile(p.diskModel)
	if err != nil {
		return nil, fmt.Errorf("invalid disk model regex: %w", err)
	}

	out, err := p.exec.Output(ctx, "lsblk", "--json", "--output", "PATH,TYPE,RO,MODEL")
	if err != nil {
		return nil, err
	}
	var listing struct {
		BlockDevices []blockDevice `json:"blockdevices"`
	}
	if err := json.Unmarshal(out, &listing); err != nil {
		return nil, fmt.Errorf("parsing lsblk output: %w", err)
	}

	var disks []string
	for _, d := range listing.BlockDevices {
		if d.Type != "disk" || bool(d.RO) || len(d.Children) > 0 || !model.MatchString(strings.TrimSpace(d.Model)) {
			continue
		}
		_, err := p.exec.Output(ctx, "blkid", "-p", d.Path)
		switch exitCode(err) {
		case blkidNotFound:
			disks = append(disks, d.Path)
		case 0:
		default:
			return nil, err
		}
	}
	return disks, nil
}

func (p *prep) ensureUntainted(ctx context.Context) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := p.nodes.Get(ctx, p.nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !untaint(node, p.startupTaint, p.readyLabel) {
			return nil
		}
		if _, err := p.nodes.Update(ctx, node, metav1.UpdateOptions{}); err != nil {
			return err
		}
		klog.InfoS("marked node disk ready", "node", p.nodeName, "taint", p.startupTaint)
		return nil
	})
}

// untaint drops the startup taint and sets the ready label, reporting whether the node changed.
func untaint(node *corev1.Node, taint, label string) bool {
	changed := false
	taints := node.Spec.Taints[:0]
	for _, t := range node.Spec.Taints {
		if t.Key == taint {
			changed = true
			continue
		}
		taints = append(taints, t)
	}
	node.Spec.Taints = taints

	if node.Labels[label] != readyLabelValue {
		if node.Labels == nil {
			node.Labels = map[string]string{}
		}
		node.Labels[label] = readyLabelValue
		changed = true
	}
	return changed
}

func isMountPoint(mountinfo, path string) (bool, error) {
	f, err := os.Open(mountinfo)
	if err != nil {
		return false, err
	}
	defer f.Close()

	path = filepath.Clean(path)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		// mountinfo(5): the fifth field is the mount point, with spaces escaped as \040.
		fields := strings.Fields(scanner.Text())
		if len(fields) > 4 && strings.ReplaceAll(fields[4], `\040`, " ") == path {
			return true, nil
		}
	}
	return false, scanner.Err()
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	return -1
}

func firstLine(out []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(line)
}

// flexBool accepts lsblk's booleans, which are "0"/"1" strings before util-linux 2.37.
type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	switch strings.Trim(string(data), `"`) {
	case "true", "1":
		*b = true
	case "false", "0", "null", "":
		*b = false
	default:
		return fmt.Errorf("invalid boolean %s", data)
	}
	return nil
}
