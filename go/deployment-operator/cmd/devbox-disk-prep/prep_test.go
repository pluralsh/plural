package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/dm"
)

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitError) ExitCode() int { return int(e) }

type result struct {
	out string
	err error
}

type fakeExec struct {
	results map[string]result
	calls   []string
	onMount func(args []string)
}

func (f *fakeExec) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, call)
	if name == "mount" && f.onMount != nil {
		f.onMount(args)
	}
	r, ok := f.results[call]
	if !ok {
		return nil, nil
	}
	return []byte(r.out), r.err
}

func (f *fakeExec) ran(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

const labelLookup = "blkid -c /dev/null -o device -t LABEL=ate-data"

const lsblk = `{"blockdevices": [
  {"path": "/dev/nvme0n1", "type": "disk", "ro": false, "model": "Amazon Elastic Block Store", "children": [
    {"path": "/dev/nvme0n1p1", "type": "part", "ro": false, "model": null}
  ]},
  {"path": "/dev/nvme1n1", "type": "disk", "ro": false, "model": "Amazon EC2 NVMe Instance Storage        "},
  {"path": "/dev/nvme2n1", "type": "disk", "ro": false, "model": "Amazon EC2 NVMe Instance Storage"},
  {"path": "/dev/nvme3n1", "type": "disk", "ro": false, "model": "Amazon EC2 NVMe Instance Storage"},
  {"path": "/dev/nvme4n1", "type": "disk", "ro": false, "model": "Amazon Elastic Block Store"},
  {"path": "/dev/sr0", "type": "rom", "ro": true, "model": "Amazon EC2 NVMe Instance Storage"}
]}`

func newPrep(t *testing.T, ex *fakeExec, node *corev1.Node, objects ...runtime.Object) (*prep, *fake.Clientset) {
	t.Helper()
	host := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(host, "var/lib"), 0o755))
	mountinfo := filepath.Join(t.TempDir(), "mountinfo")
	require.NoError(t, os.WriteFile(mountinfo, []byte("22 1 259:1 / / rw,relatime - xfs /dev/nvme0n1p1 rw\n"), 0o644))
	ex.onMount = func(args []string) {
		f, err := os.OpenFile(mountinfo, os.O_APPEND|os.O_WRONLY, 0)
		require.NoError(t, err)
		defer f.Close()
		_, err = fmt.Fprintf(f, "90 22 9:127 / %s rw,noatime - xfs %s rw\n", args[len(args)-1], args[len(args)-2])
		require.NoError(t, err)
	}

	clientset := fake.NewSimpleClientset(append([]runtime.Object{node}, objects...)...)
	return &prep{
		config: config{
			nodeName:     node.Name,
			hostRoot:     host,
			mountPath:    "/var/lib/ate",
			label:        "ate-data",
			diskModel:    "Instance Storage",
			startupTaint: "plural.sh/devbox-disk",
			readyLabel:   "plural.sh/devbox-disk-ready",
			readyFile:    filepath.Join(t.TempDir(), "ready"),
		},
		exec:      ex,
		nodes:     clientset.CoreV1().Nodes(),
		pods:      clientset.CoreV1(),
		csiNodes:  clientset.StorageV1().CSINodes(),
		mountinfo: mountinfo,
		birthTime: func(string) (time.Time, error) { return time.Time{}, errors.ErrUnsupported },
	}, clientset
}

func devboxNode() *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1", Labels: map[string]string{"plural.sh/devbox-pool": "devbox"}},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{
			{Key: "ate.dev/sandboxClass", Value: "gvisor", Effect: corev1.TaintEffectNoSchedule},
			{Key: "plural.sh/devbox-disk", Value: "pending", Effect: corev1.TaintEffectNoSchedule},
		}},
	}
}

func TestReconcileFormatsMountsAndUntaints(t *testing.T) {
	ex := &fakeExec{results: map[string]result{
		labelLookup: {err: exitError(blkidNotFound)},
		"lsblk --json --output PATH,TYPE,RO,MODEL": {out: lsblk},
		"blkid -p /dev/nvme1n1":                    {err: exitError(blkidNotFound)},
		"blkid -p /dev/nvme2n1":                    {err: exitError(blkidNotFound)},
		"blkid -p /dev/nvme3n1":                    {out: "/dev/nvme3n1: TYPE=\"ext4\""},
	}}
	p, clientset := newPrep(t, ex, devboxNode())
	ctx := context.Background()

	require.NoError(t, p.reconcile(ctx))
	require.Contains(t, ex.calls, "mdadm --create /dev/md/ate --name=ate --level=0 --raid-devices=2 --run /dev/nvme1n1 /dev/nvme2n1")
	require.Contains(t, ex.calls, "mkfs.xfs -K -L ate-data /dev/md/ate")
	require.Contains(t, ex.calls, "mount -o noatime,prjquota /dev/md/ate "+p.target())
	require.FileExists(t, p.marker())
	require.FileExists(t, p.readyFile)

	node, err := clientset.CoreV1().Nodes().Get(ctx, "node-1", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []corev1.Taint{{Key: "ate.dev/sandboxClass", Value: "gvisor", Effect: corev1.TaintEffectNoSchedule}}, node.Spec.Taints)
	require.Equal(t, "true", node.Labels["plural.sh/devbox-disk-ready"])

	ex.calls = nil
	require.NoError(t, p.reconcile(ctx))
	require.Empty(t, ex.calls, "a mounted disk is left alone")
}

func TestReconcileSingleDiskIsNotRaided(t *testing.T) {
	ex := &fakeExec{results: map[string]result{
		labelLookup: {err: exitError(blkidNotFound)},
		"lsblk --json --output PATH,TYPE,RO,MODEL": {out: `{"blockdevices": [
			{"path": "/dev/nvme1n1", "type": "disk", "ro": "0", "model": "nvme_card"},
			{"path": "/dev/nvme2n1", "type": "disk", "ro": "0", "model": "nvme_card-pd"}
		]}`},
		"blkid -p /dev/nvme1n1": {err: exitError(blkidNotFound)},
		"blkid -p /dev/nvme2n1": {err: exitError(blkidNotFound)},
	}}
	p, _ := newPrep(t, ex, devboxNode())
	p.diskModel = "^nvme_card$"

	require.NoError(t, p.reconcile(context.Background()))
	require.False(t, ex.ran("mdadm --create"))
	require.Contains(t, ex.calls, "mkfs.xfs -K -L ate-data /dev/nvme1n1")
}

func TestReconcileRemountsAfterReboot(t *testing.T) {
	ex := &fakeExec{results: map[string]result{
		labelLookup: {out: "/dev/md127\n"},
	}}
	p, _ := newPrep(t, ex, devboxNode())
	require.NoError(t, os.WriteFile(p.marker(), nil, 0o644))

	require.NoError(t, p.reconcile(context.Background()))
	require.Contains(t, ex.calls, "mdadm --assemble --scan")
	require.Contains(t, ex.calls, "mount -o noatime,prjquota /dev/md127 "+p.target())
	require.False(t, ex.ran("mkfs.xfs"))
	require.False(t, ex.ran("lsblk"))
}

func TestReconcileNeverClaimsDisksAfterFirstBoot(t *testing.T) {
	ex := &fakeExec{results: map[string]result{
		labelLookup: {err: exitError(blkidNotFound)},
		"lsblk --json --output PATH,TYPE,RO,MODEL": {out: lsblk},
	}}
	p, _ := newPrep(t, ex, devboxNode())
	require.NoError(t, os.WriteFile(p.marker(), nil, 0o644))

	require.NoError(t, p.reconcile(context.Background()))
	require.False(t, ex.ran("lsblk"), "volumes attached after the first boot are never formatted")
	require.False(t, ex.ran("mount"))
	require.FileExists(t, p.readyFile)
}

func TestReconcileWithoutDiskModelStaysOnBootDisk(t *testing.T) {
	ex := &fakeExec{results: map[string]result{
		labelLookup: {err: exitError(blkidNotFound)},
	}}
	p, clientset := newPrep(t, ex, devboxNode())
	p.diskModel = ""

	require.NoError(t, p.reconcile(context.Background()))
	require.False(t, ex.ran("lsblk"))
	require.False(t, ex.ran("mount"))
	node, err := clientset.CoreV1().Nodes().Get(context.Background(), "node-1", metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, node.Spec.Taints, 1)
}

func TestReconcileRestartsPodsStartedBeforeTheMount(t *testing.T) {
	early := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	pod := func(name, node, hostPath string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Spec: corev1.PodSpec{NodeName: node, Volumes: []corev1.Volume{{
				Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: hostPath}},
			}}},
			Status: corev1.PodStatus{StartTime: &early},
		}
	}
	ex := &fakeExec{results: map[string]result{labelLookup: {out: "/dev/md127"}}}
	p, clientset := newPrep(t, ex, devboxNode(),
		pod("worker", "node-1", "/var/lib/ate"),
		pod("nested", "node-1", "/var/lib/ate/workers/"),
		pod("sibling", "node-1", "/var/lib/ate-other"),
		pod("disk-prep", "node-1", "/"),
		pod("elsewhere", "node-2", "/var/lib/ate"),
	)
	require.NoError(t, os.WriteFile(p.marker(), nil, 0o644))
	ctx := context.Background()

	require.NoError(t, p.reconcile(ctx))
	pods, err := clientset.CoreV1().Pods("ns").List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	names := make([]string, 0, len(pods.Items))
	for _, p := range pods.Items {
		names = append(names, p.Name)
	}
	require.ElementsMatch(t, []string{"sibling", "disk-prep", "elsewhere"}, names)

	late := metav1.NewTime(time.Now().Add(time.Hour))
	replacement := pod("worker", "node-1", "/var/lib/ate")
	replacement.Status.StartTime = &late
	_, err = clientset.CoreV1().Pods("ns").Create(ctx, replacement, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, p.reconcile(ctx))
	_, err = clientset.CoreV1().Pods("ns").Get(ctx, "worker", metav1.GetOptions{})
	require.NoError(t, err, "a pod started after the mount is kept")
}

func TestReconcileDatesALegacyMountFromItsFilesystem(t *testing.T) {
	at := func(ago time.Duration) *metav1.Time {
		return lo.ToPtr(metav1.NewTime(time.Now().Add(-ago).Truncate(time.Second)))
	}
	pod := func(name string, started *metav1.Time) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Spec: corev1.PodSpec{NodeName: "node-1", Volumes: []corev1.Volume{{
				Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/var/lib/ate"}},
			}}},
			Status: corev1.PodStatus{StartTime: started},
		}
	}
	legacy := func(t *testing.T, birthTime func(string) (time.Time, error)) (*prep, *fake.Clientset) {
		p, clientset := newPrep(t, &fakeExec{}, devboxNode(), pod("hidden", at(time.Hour)), pod("healthy", at(10*time.Minute)))
		p.birthTime = birthTime
		require.NoError(t, os.WriteFile(p.marker(), nil, 0o644))
		require.NoError(t, os.MkdirAll(p.target(), 0o755))
		f, err := os.OpenFile(p.mountinfo, os.O_APPEND|os.O_WRONLY, 0)
		require.NoError(t, err)
		_, err = fmt.Fprintf(f, "90 22 9:127 / %s rw,noatime - xfs /dev/nvme1n1 rw\n", p.target())
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return p, clientset
	}
	podNames := func(t *testing.T, clientset *fake.Clientset) []string {
		pods, err := clientset.CoreV1().Pods("ns").List(context.Background(), metav1.ListOptions{})
		require.NoError(t, err)
		return lo.Map(pods.Items, func(p corev1.Pod, _ int) string { return p.Name })
	}

	t.Run("restarts the pods its mount hid", func(t *testing.T) {
		madeAt := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
		p, clientset := legacy(t, func(string) (time.Time, error) { return madeAt, nil })

		require.NoError(t, p.reconcile(context.Background()))
		info, err := os.Stat(p.mountedMarker())
		require.NoError(t, err)
		require.True(t, info.ModTime().Equal(madeAt))
		require.ElementsMatch(t, []string{"healthy"}, podNames(t, clientset))
	})

	t.Run("leaves every pod alone without a birth time", func(t *testing.T) {
		p, clientset := legacy(t, func(string) (time.Time, error) { return time.Time{}, errors.ErrUnsupported })

		require.NoError(t, p.reconcile(context.Background()))
		require.NoFileExists(t, p.mountedMarker())
		require.ElementsMatch(t, []string{"hidden", "healthy"}, podNames(t, clientset))
	})
}

func TestReconcileKeepsTaintWhenMountFails(t *testing.T) {
	ex := &fakeExec{results: map[string]result{
		labelLookup: {out: "/dev/md127"},
	}}
	p, clientset := newPrep(t, ex, devboxNode())
	ex.onMount = nil
	ex.results["mount -o noatime,prjquota /dev/md127 "+p.target()] = result{err: exitError(32)}

	require.Error(t, p.reconcile(context.Background()))
	node, err := clientset.CoreV1().Nodes().Get(context.Background(), "node-1", metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, node.Spec.Taints, 2)
	require.NoFileExists(t, p.readyFile)
}

type fakeMapper map[string]dm.Target

func (f fakeMapper) Status(name string) (dm.Device, error) {
	if _, ok := f[name]; !ok {
		return dm.Device{}, dm.ErrNotFound
	}
	return dm.Device{Name: name}, nil
}

func (f fakeMapper) Create(name string, t dm.Target) (dm.Device, error) {
	f[name] = t
	return dm.Device{Name: name}, nil
}

func (f fakeMapper) Reload(name string, t dm.Target) error { f[name] = t; return nil }

func (f fakeMapper) Table(name string) (dm.Target, error) { return f[name], nil }

func TestReconcileCreatesBlockSlotsAndRestartsStaleGrants(t *testing.T) {
	early := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	worker := func(name string, limits corev1.ResourceList) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{
				Name: "worker", Resources: corev1.ResourceRequirements{Limits: limits},
			}}},
			Status: corev1.PodStatus{StartTime: &early},
		}
	}
	ex := &fakeExec{results: map[string]result{labelLookup: {err: exitError(blkidNotFound)}}}
	p, clientset := newPrep(t, ex, devboxNode(),
		worker("granted", corev1.ResourceList{slotsResource: resource.MustParse("1")}),
		worker("other", corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}),
	)
	p.diskModel = ""
	p.blockSlots = 2
	slots := fakeMapper{}
	p.openMapper = func() (dm.Mapper, func() error, error) { return slots, func() error { return nil }, nil }
	ctx := context.Background()

	require.NoError(t, p.reconcile(ctx))
	require.Equal(t, fakeMapper{"ate-blk-0": dm.ErrorTarget(), "ate-blk-1": dm.ErrorTarget()}, slots)
	require.FileExists(t, p.slotsMarker())
	pods, err := clientset.CoreV1().Pods("ns").List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, pods.Items, 1)
	require.Equal(t, "other", pods.Items[0].Name)

	marked, err := os.Stat(p.slotsMarker())
	require.NoError(t, err)
	require.NoError(t, p.reconcile(ctx))
	again, err := os.Stat(p.slotsMarker())
	require.NoError(t, err)
	require.Equal(t, marked.ModTime(), again.ModTime(), "slots that exist aren't created again")
}

func csiNode(counts map[string]*int32) *storagev1.CSINode {
	node := &storagev1.CSINode{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}}
	for driver, count := range counts {
		d := storagev1.CSINodeDriver{Name: driver, NodeID: "node-1"}
		if count != nil {
			d.Allocatable = &storagev1.VolumeNodeResources{Count: count}
		}
		node.Spec.Drivers = append(node.Spec.Drivers, d)
	}
	return node
}

func TestAutoBlockSlots(t *testing.T) {
	autoPrep := func(t *testing.T, objects ...runtime.Object) (*prep, fakeMapper) {
		ex := &fakeExec{results: map[string]result{labelLookup: {err: exitError(blkidNotFound)}}}
		p, _ := newPrep(t, ex, devboxNode(), objects...)
		p.diskModel = ""
		p.blockSlots = blockSlotsAuto
		slots := fakeMapper{}
		p.openMapper = func() (dm.Mapper, func() error, error) { return slots, func() error { return nil }, nil }
		return p, slots
	}

	t.Run("as many slots as the node's largest attach limit", func(t *testing.T) {
		p, slots := autoPrep(t, csiNode(map[string]*int32{
			"ebs.csi.aws.com":       lo.ToPtr[int32](3),
			"devbox-block":          nil,
			"secrets-store.csi.k8s": nil,
		}))
		require.NoError(t, p.reconcile(context.Background()))
		require.Len(t, slots, 3)
		count, err := os.ReadFile(p.slotsMarker())
		require.NoError(t, err)
		require.Equal(t, "3", string(count))
	})

	t.Run("capped for drivers without a real limit", func(t *testing.T) {
		p, slots := autoPrep(t, csiNode(map[string]*int32{"unbounded": lo.ToPtr[int32](100000)}))
		require.NoError(t, p.reconcile(context.Background()))
		require.Len(t, slots, maxAutoBlockSlots)
	})

	t.Run("the default when no driver reports a limit in time", func(t *testing.T) {
		p, slots := autoPrep(t)
		require.NoError(t, p.reconcile(context.Background()))
		require.Len(t, slots, fallbackBlockSlots)
	})

	t.Run("fixed for the rest of the boot", func(t *testing.T) {
		p, slots := autoPrep(t, csiNode(map[string]*int32{"ebs.csi.aws.com": lo.ToPtr[int32](2)}))
		require.NoError(t, os.MkdirAll(filepath.Dir(p.slotsMarker()), 0o755))
		require.NoError(t, os.WriteFile(p.slotsMarker(), []byte("1"), 0o644))
		require.NoError(t, p.reconcile(context.Background()))
		require.Len(t, slots, 1)
	})
}

func TestSlotsFlag(t *testing.T) {
	var n int
	f := (*slotsFlag)(&n)
	require.NoError(t, f.Set("auto"))
	require.Equal(t, blockSlotsAuto, n)
	require.Equal(t, "auto", f.String())
	require.NoError(t, f.Set("8"))
	require.Equal(t, 8, n)
	require.Error(t, f.Set("-1"))
	require.Error(t, f.Set("lots"))
}

func TestReconcileUntaintsWithoutDeviceMapper(t *testing.T) {
	ex := &fakeExec{results: map[string]result{labelLookup: {err: exitError(blkidNotFound)}}}
	p, clientset := newPrep(t, ex, devboxNode())
	p.diskModel = ""
	p.blockSlots = 2
	p.openMapper = func() (dm.Mapper, func() error, error) { return nil, nil, errors.New("no device-mapper") }

	require.NoError(t, p.reconcile(context.Background()))
	node, err := clientset.CoreV1().Nodes().Get(context.Background(), "node-1", metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, node.Spec.Taints, 1)
	require.NoFileExists(t, p.slotsMarker())
}
