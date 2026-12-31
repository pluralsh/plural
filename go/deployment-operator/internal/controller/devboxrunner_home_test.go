package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/block"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/guest"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

func TestDevboxHomeVolumeSource(t *testing.T) {
	t.Run("the home is a Block disk by default", func(t *testing.T) {
		g := NewWithT(t)
		vol := devboxHomeVolumeSource(&v1alpha1.DevboxRunner{})
		g.Expect(vol.Name).To(Equal(devboxHomeVolume))
		g.Expect(vol.DurableDir).To(BeNil())
		g.Expect(vol.External.GetTemplate().GetStorageClassName()).To(Equal(v1alpha1.DevboxDefaultBlockStorageClass))
		g.Expect(devboxTemplateNeedsPreview(&ateapi.ActorTemplate{Volumes: []*ateapi.Volume{vol}})).To(BeTrue())
	})

	t.Run("a Snapshot home is a durable dir", func(t *testing.T) {
		g := NewWithT(t)
		vol := devboxHomeVolumeSource(snapshotHomeRunner())
		g.Expect(vol.DurableDir).NotTo(BeNil())
		g.Expect(vol.External).To(BeNil())
	})

	t.Run("a JuiceFS home is an external volume sized by spec.home.size", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{Home: &v1alpha1.DevboxHome{
			Storage: lo.ToPtr(v1alpha1.DevboxHomeJuiceFS),
			Size:    lo.ToPtr(resource.MustParse("100Gi")),
		}}}
		vol := devboxHomeVolumeSource(runner)
		g.Expect(vol.DurableDir).To(BeNil())
		g.Expect(vol.External.GetTemplate().GetCapacityBytes()).To(Equal(100 * gib))
		g.Expect(vol.External.GetTemplate().GetStorageClassName()).To(Equal(v1alpha1.DevboxDefaultJuiceFSStorageClass))
		g.Expect(devboxTemplateNeedsPreview(&ateapi.ActorTemplate{Volumes: []*ateapi.Volume{vol}})).To(BeTrue())
	})

	t.Run("its size defaults to spec.resources.disk", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
			Home:      &v1alpha1.DevboxHome{Storage: lo.ToPtr(v1alpha1.DevboxHomeJuiceFS), StorageClassName: lo.ToPtr("fast-homes")},
			Resources: &v1alpha1.DevboxResources{Disk: lo.ToPtr(resource.MustParse("50Gi"))},
		}}
		vol := devboxHomeVolumeSource(runner)
		g.Expect(vol.External.GetTemplate().GetCapacityBytes()).To(Equal(50 * gib))
		g.Expect(vol.External.GetTemplate().GetStorageClassName()).To(Equal("fast-homes"))
	})

	t.Run("a ZeroFS home is an external volume on the devbox-zerofs class", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{Home: &v1alpha1.DevboxHome{
			Storage: lo.ToPtr(v1alpha1.DevboxHomeZeroFS),
			Size:    lo.ToPtr(resource.MustParse("20Gi")),
		}}}
		vol := devboxHomeVolumeSource(runner)
		g.Expect(vol.DurableDir).To(BeNil())
		g.Expect(vol.External.GetTemplate().GetCapacityBytes()).To(Equal(20 * gib))
		g.Expect(vol.External.GetTemplate().GetStorageClassName()).To(Equal(v1alpha1.DevboxDefaultZeroFSStorageClass))
		g.Expect(devboxTemplateNeedsPreview(&ateapi.ActorTemplate{Volumes: []*ateapi.Volume{vol}})).To(BeTrue())
	})

	t.Run("a Block home attaches as a block device by default, on the default microvm pool", func(t *testing.T) {
		g := NewWithT(t)
		vol := devboxHomeVolumeSource(&v1alpha1.DevboxRunner{})
		g.Expect(vol.External.GetTemplate().GetVolumeMode()).To(Equal(ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_BLOCK))
	})

	t.Run("volumeMode Filesystem keeps a microvm Block home on the node's filesystem", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
			Home: &v1alpha1.DevboxHome{VolumeMode: lo.ToPtr(v1alpha1.DevboxHomeVolumeFilesystem)},
		}}
		vol := devboxHomeVolumeSource(runner)
		g.Expect(vol.External.GetTemplate().GetVolumeMode()).To(Equal(ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_UNSPECIFIED))
	})

	t.Run("a gvisor pool's Block home is always a filesystem", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
			WorkerPool: &v1alpha1.DevboxWorkerPool{SandboxClass: lo.ToPtr(v1alpha1.DevboxSandboxGVisor)},
		}}
		vol := devboxHomeVolumeSource(runner)
		g.Expect(vol.External.GetTemplate().GetVolumeMode()).To(Equal(ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_UNSPECIFIED))
	})

	t.Run("volumeMode Block attaches a Block home as a block device", func(t *testing.T) {
		g := NewWithT(t)
		vol := devboxHomeVolumeSource(blockDeviceHomeRunner())
		g.Expect(vol.External.GetTemplate().GetVolumeMode()).To(Equal(ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_BLOCK))
		g.Expect(vol.External.GetTemplate().GetStorageClassName()).To(Equal(v1alpha1.DevboxDefaultBlockStorageClass))
	})

	t.Run("volumeMode Block is ignored on other storage", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{Home: &v1alpha1.DevboxHome{
			Storage:    lo.ToPtr(v1alpha1.DevboxHomeZeroFS),
			VolumeMode: lo.ToPtr(v1alpha1.DevboxHomeVolumeBlock),
		}}}
		vol := devboxHomeVolumeSource(runner)
		g.Expect(vol.External.GetTemplate().GetVolumeMode()).To(Equal(ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_UNSPECIFIED))
	})

	t.Run("a durable dir home needs no preview", func(t *testing.T) {
		g := NewWithT(t)
		g.Expect(devboxTemplateNeedsPreview(&ateapi.ActorTemplate{Volumes: []*ateapi.Volume{devboxHomeVolumeSource(snapshotHomeRunner())}})).To(BeFalse())
	})
}

func blockDeviceHomeRunner() *v1alpha1.DevboxRunner {
	return &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
		Home:       &v1alpha1.DevboxHome{VolumeMode: lo.ToPtr(v1alpha1.DevboxHomeVolumeBlock)},
		WorkerPool: &v1alpha1.DevboxWorkerPool{SandboxClass: lo.ToPtr(v1alpha1.DevboxSandboxMicroVM)},
	}}
}

// Substrate grants microVM workers the block volume slots with /dev/kvm, so switching a runner's homes between
// filesystem and block mode never rolls its workers.
func TestDevboxWorkerPoolTemplateIgnoresHomeVolumeMode(t *testing.T) {
	g := NewWithT(t)
	resources := &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}}
	filesystem := blockDeviceHomeRunner()
	filesystem.Spec.Home.VolumeMode = lo.ToPtr(v1alpha1.DevboxHomeVolumeFilesystem)
	filesystem.Spec.WorkerPool.Resources = resources
	block := blockDeviceHomeRunner()
	block.Spec.WorkerPool.Resources = resources

	want, err := devboxWorkerPoolTemplate(filesystem, "")
	g.Expect(err).NotTo(HaveOccurred())
	got, err := devboxWorkerPoolTemplate(block, "")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(got).To(Equal(want))
}

func TestDevboxSystemEnv(t *testing.T) {
	dockerDisk := &ateapi.EnvVar{Name: devboxDockerDiskEnv, Value: devboxHomeDockerDisk}
	for storage, onHome := range map[v1alpha1.DevboxHomeStorage]bool{
		v1alpha1.DevboxHomeSnapshot: false,
		v1alpha1.DevboxHomeJuiceFS:  false,
		v1alpha1.DevboxHomeZeroFS:   false,
		v1alpha1.DevboxHomeBlock:    true,
	} {
		t.Run(string(storage), func(t *testing.T) {
			g := NewWithT(t)
			runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
				Home:       &v1alpha1.DevboxHome{Storage: lo.ToPtr(storage)},
				WorkerPool: &v1alpha1.DevboxWorkerPool{SandboxClass: lo.ToPtr(v1alpha1.DevboxSandboxMicroVM)},
			}}
			env := devboxSystemEnv(runner, "{}", substrateFeatures{})
			g.Expect(env[0].GetName()).To(Equal(guest.EnvVar))
			if onHome {
				g.Expect(env).To(ContainElement(dockerDisk), "a Block home keeps Docker data out of snapshots")
				g.Expect(env).NotTo(ContainElement(HaveField("Name", devboxDockerDiskGBEnv)), "the home's size bounds it")
			} else {
				g.Expect(env).NotTo(ContainElement(HaveField("Name", devboxDockerDiskEnv)), "Docker data stays on the root filesystem")
				g.Expect(env).To(ContainElement(&ateapi.EnvVar{Name: devboxDockerDiskGBEnv, Value: "20"}), "capped at the default disk")
			}
		})
	}

	t.Run("spec.env overrides it", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
			Home: &v1alpha1.DevboxHome{Storage: lo.ToPtr(v1alpha1.DevboxHomeBlock)},
			Env: []v1alpha1.DevboxEnvVar{
				{Name: devboxDockerDiskEnv, Value: lo.ToPtr("/var/lib/devbox/docker.ext4")},
				{Name: devboxSandboxClassEnv, Value: lo.ToPtr("microvm")},
			},
		}}
		g.Expect(devboxSystemEnv(runner, "{}", substrateFeatures{})).To(HaveLen(1))
	})

	t.Run("caps a root-filesystem Docker image at the runner's disk, rounded up to whole GiB", func(t *testing.T) {
		g := NewWithT(t)
		for disk, gb := range map[string]string{"30Gi": "30", "1500Mi": "2", "10G": "10", "1Mi": "1", "9223372036854775807": "8589934592"} {
			runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
				Home:       &v1alpha1.DevboxHome{Storage: lo.ToPtr(v1alpha1.DevboxHomeSnapshot)},
				WorkerPool: &v1alpha1.DevboxWorkerPool{SandboxClass: lo.ToPtr(v1alpha1.DevboxSandboxMicroVM)},
				Resources:  &v1alpha1.DevboxResources{Disk: lo.ToPtr(resource.MustParse(disk))},
			}}
			g.Expect(devboxSystemEnv(runner, "{}", substrateFeatures{})).To(ContainElement(&ateapi.EnvVar{Name: devboxDockerDiskGBEnv, Value: gb}), disk)
		}
	})

	t.Run("leaves Docker's image alone on gVisor boxes and where spec.env places it", func(t *testing.T) {
		g := NewWithT(t)
		snapshot := &v1alpha1.DevboxHome{Storage: lo.ToPtr(v1alpha1.DevboxHomeSnapshot)}
		gvisor := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
			Home:       snapshot,
			WorkerPool: &v1alpha1.DevboxWorkerPool{SandboxClass: lo.ToPtr(v1alpha1.DevboxSandboxGVisor)},
		}}
		g.Expect(devboxSystemEnv(gvisor, "{}", substrateFeatures{})).NotTo(ContainElement(HaveField("Name", devboxDockerDiskGBEnv)))
		placed := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
			Home:       snapshot,
			WorkerPool: &v1alpha1.DevboxWorkerPool{SandboxClass: lo.ToPtr(v1alpha1.DevboxSandboxMicroVM)},
			Env:        []v1alpha1.DevboxEnvVar{{Name: devboxDockerDiskEnv, Value: lo.ToPtr("/home/dev/docker.ext4")}},
		}}
		g.Expect(devboxSystemEnv(placed, "{}", substrateFeatures{})).NotTo(ContainElement(HaveField("Name", devboxDockerDiskGBEnv)))
	})

	t.Run("names the sandbox class for the docker wrapper", func(t *testing.T) {
		g := NewWithT(t)
		classEnv := func(runner *v1alpha1.DevboxRunner) *ateapi.EnvVar {
			env, _ := lo.Find(devboxSystemEnv(runner, "{}", substrateFeatures{}), func(e *ateapi.EnvVar) bool { return e.GetName() == devboxSandboxClassEnv })
			return env
		}
		// microvm when the runner doesn't say
		g.Expect(classEnv(&v1alpha1.DevboxRunner{}).GetValue()).To(Equal("microvm"))
		gvisor := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{WorkerPool: &v1alpha1.DevboxWorkerPool{
			SandboxClass: lo.ToPtr(v1alpha1.DevboxSandboxGVisor),
		}}}
		g.Expect(classEnv(gvisor).GetValue()).To(Equal("gvisor"))
	})

	t.Run("tells the docker wrapper the box is privileged", func(t *testing.T) {
		g := NewWithT(t)
		runner := &v1alpha1.DevboxRunner{}
		g.Expect(devboxSystemEnv(runner, "{}", substrateFeatures{})).NotTo(ContainElement(HaveField("Name", devboxPrivilegedEnv)))
		g.Expect(devboxSystemEnv(runner, "{}", substrateFeatures{Privileged: true})).To(ContainElement(
			And(HaveField("Name", devboxPrivilegedEnv), HaveField("Value", "true"))))
	})
}

func TestDevboxInstanceCapacityWithJuiceFSHomes(t *testing.T) {
	g := NewWithT(t)
	runner := capacityRunner("16", "64Gi", lo.ToPtr("200Gi"))
	runner.Spec.Home = &v1alpha1.DevboxHome{Storage: lo.ToPtr(v1alpha1.DevboxHomeJuiceFS)}
	c, err := devboxInstanceCapacity(runner, v1alpha1.DevboxSandboxGVisor)
	g.Expect(err).NotTo(HaveOccurred())
	// The disk only holds snapshots, 160Gi over 8Gi, so CPU binds first instead of disk at 5.
	g.Expect(c.PerWorker).To(Equal(int64(8)))
	g.Expect(c.LimitedBy).To(Equal(devboxLimitedByCPU))
}

func TestDevboxInstanceCapacityWithZeroFSHomes(t *testing.T) {
	g := NewWithT(t)
	durable := capacityRunner("16", "64Gi", lo.ToPtr("200Gi"))
	want, err := devboxInstanceCapacity(durable, v1alpha1.DevboxSandboxGVisor)
	g.Expect(err).NotTo(HaveOccurred())

	runner := capacityRunner("16", "64Gi", lo.ToPtr("200Gi"))
	runner.Spec.Home = &v1alpha1.DevboxHome{Storage: lo.ToPtr(v1alpha1.DevboxHomeZeroFS)}
	c, err := devboxInstanceCapacity(runner, v1alpha1.DevboxSandboxGVisor)
	g.Expect(err).NotTo(HaveOccurred())
	// The ZeroFS writer caches each home on node disk, so homes still count against it.
	g.Expect(c).To(Equal(want))
}

func TestBlockPreflight(t *testing.T) {
	g := NewWithT(t)
	sc := func(annotations map[string]string) *storagev1.StorageClass {
		return &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "devbox-block", Annotations: annotations}}
	}
	g.Expect(blockPreflight(sc(map[string]string{block.AnnotationProvider: "ebs.csi.aws.com", block.AnnotationPreflight: block.PreflightOK}))).To(Succeed())
	g.Expect(blockPreflight(sc(nil))).To(MatchError(ContainSubstring("hasn't checked its provider yet")))
	g.Expect(blockPreflight(sc(map[string]string{block.AnnotationProvider: "nfs.csi.k8s.io", block.AnnotationPreflight: "CSIDriver nfs.csi.k8s.io doesn't attach its volumes to nodes"}))).
		To(MatchError("block storage provider nfs.csi.k8s.io can't serve homes: CSIDriver nfs.csi.k8s.io doesn't attach its volumes to nodes"))
}

// snapshotHomeRunner keeps its home on the node, in its snapshots.
func snapshotHomeRunner() *v1alpha1.DevboxRunner {
	return &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{Home: &v1alpha1.DevboxHome{Storage: lo.ToPtr(v1alpha1.DevboxHomeSnapshot)}}}
}

// A Block home's volume mode is part of its runner class: Substrate doesn't move an actor between templates whose
// home's mode differs, so a mode change must be another class. A Filesystem home keeps its class's name.
func TestBlockHomeClassNameCoversTheVolumeMode(t *testing.T) {
	params := map[string]string{"type": "gp3", "group": "ates"}
	fs := devboxBlockHomeStorageClassName("ates", "block.devbox.plural.sh", params, nil, false)
	raw := devboxBlockHomeStorageClassName("ates", "block.devbox.plural.sh", params, nil, true)
	if fs == raw {
		t.Fatalf("Filesystem and Block mode homes share class %s", fs)
	}
	// the name a Filesystem home's class had before the mode was part of it
	data, _ := json.Marshal(struct {
		Provisioner string
		Params      map[string]string
		Reclaim     *corev1.PersistentVolumeReclaimPolicy
	}{"block.devbox.plural.sh", params, nil})
	sum := sha256.Sum256(data)
	if want := "devbox-home.ates." + hex.EncodeToString(sum[:])[:devboxHomeClassHashLength]; fs != want {
		t.Fatalf("Filesystem home class = %s, want the earlier name %s", fs, want)
	}
}

// The forced-update delay console shows is always sent, 0 when unset, so removing it clears console's copy.
func TestDevboxForceAfterSecondsIsAlwaysSent(t *testing.T) {
	runner := &v1alpha1.DevboxRunner{}
	if got := devboxForceAfterSeconds(runner); got == nil || *got != 0 {
		t.Fatalf("unset forceAfter = %v, want 0", got)
	}
	runner.Spec.InstanceUpdatePolicy = &v1alpha1.DevboxInstanceUpdatePolicy{ForceAfter: &metav1.Duration{Duration: 90 * time.Minute}}
	if got := devboxForceAfterSeconds(runner); got == nil || *got != 5400 {
		t.Fatalf("forceAfter 90m = %v, want 5400", got)
	}
}

// A golden boot that finished before its seed was published left a home nobody claimed: the revision is rebuilt
// at once instead of probed. One whose seed was published while it built is probed as usual.
func TestAGoldenBootFinishedBeforeItsSeedIsRebuilt(t *testing.T) {
	ctx := context.Background()
	sub := newFakeSubstrate()
	tmpl, err := sub.CreateActorTemplate(ctx, &ateapi.ActorTemplate{Metadata: &ateapi.ResourceMetadata{Atespace: "ates", Name: "r1"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	sub.finishGoldenBoot("ates", "r1")
	storage := v1alpha1.DevboxHomeJuiceFS
	rev := &v1alpha1.DevboxRevision{Revision: 1, Name: "r1", Phase: v1alpha1.DevboxRevisionBuilding,
		HomeStorage: &storage, HomeStorageClass: lo.ToPtr("devbox-juicefs")}
	r := &DevboxRunnerReconciler{}
	if err := r.advanceBuilding(ctx, sub, &v1alpha1.DevboxRunner{}, "ates", rev); err != nil {
		t.Fatal(err)
	}
	if rev.Phase != v1alpha1.DevboxRevisionRetired || !strings.HasPrefix(lo.FromPtr(rev.Message), devboxHomeSeedRebuild) {
		t.Fatalf("revision = %+v, want it retired for a rebuild", rev)
	}
	if rev.GoldenTag == nil {
		t.Fatal("the retired revision's golden tag isn't recorded, so garbage collection would take it for a snapshot's")
	}
	if want := devboxGoldenHomeSeed(tmpl.GetMetadata().GetUid()); lo.FromPtr(rev.HomeSeed) != want {
		t.Fatalf("seed = %v, want %s", rev.HomeSeed, want)
	}
}
