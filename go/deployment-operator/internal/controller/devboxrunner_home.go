package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/pluralsh/console/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/block"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/juicefs"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate/ateapi"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/zerofs"
)

//+kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;create;patch;delete

// An external (Block, JuiceFS or ZeroFS) home names one StorageClass in every revision, so the home volume is the
// same across revisions and Substrate lets an instance move between them. A new instance's home still has to start
// from its own revision's golden home, since the golden memory snapshot expects it: the gateway claims the golden
// actor's home as the revision's seed while the golden boot runs, and seeds each new instance's home from it before
// the instance's first resume. Substrate doesn't clone tags of templates with external volumes, so the tag can't.
//
// JuiceFS and ZeroFS homes name the runner's StorageClass itself. A Block home names a copy of it per runner and home
// size (devboxBlockHomeStorageClassName), which carries the block driver's group and size parameters. Those can't
// change and the driver collects seeds no StorageClass names, so the operator names the runner's golden seeds on that
// class (block.AnnotationSeeds). With a block driver that can't claim seeds (its class lacks block.AnnotationSeedClaims),
// each Block revision gets a class of its own instead, whose seed parameter ties its volumes to the golden boot, and
// its instances can't move.

// devboxHomeSeed is the seed of a Block revision's homes on a class of its own.
func devboxHomeSeed(atespace, template string) string {
	return atespace + "." + template
}

// devboxHomeStorageClassName is a revision's own StorageClass: a Block revision's without seed claims, or a revision's
// from before the runner-wide class. Both parts are DNS labels, so it's a valid name.
func devboxHomeStorageClassName(atespace, template string) string {
	return "devbox-home." + devboxHomeSeed(atespace, template)
}

// devboxBlockHomeStorageClassName is the Block StorageClass of a runner's revisions whose homes are made with
// provisioner, params (with the home size), reclaim policy and volume mode, so revisions share it exactly when their
// homes are the same volume. StorageClass parameters can't change, so a change to any of them is another class. The
// volume mode isn't a class parameter, but Substrate won't move an actor between templates whose home's mode
// differs, nor can a seed of one mode start a home of the other; it's left out of a Filesystem home's hash, which
// keeps the names of classes from before Block mode homes.
func devboxBlockHomeStorageClassName(atespace, provisioner string, params map[string]string, reclaim *corev1.PersistentVolumeReclaimPolicy, rawDevice bool) string {
	data, _ := json.Marshal(struct {
		Provisioner string
		Params      map[string]string
		Reclaim     *corev1.PersistentVolumeReclaimPolicy
		RawDevice   bool `json:",omitempty"`
	}{provisioner, params, reclaim, rawDevice})
	sum := sha256.Sum256(data)
	return "devbox-home." + atespace + "." + hex.EncodeToString(sum[:])[:devboxHomeClassHashLength]
}

// devboxHomeClassHashLength is how many hex digits of the class's hash name a runner's Block class.
const devboxHomeClassHashLength = 12

// devboxGoldenHomeSeed is the seed a revision's golden home is captured into. Keyed on the template's UID, since
// a claim outlives a failed capture and a template recreated under the same name must be able to claim again; the
// "golden." prefix keeps it apart from the <atespace>.<template> seeds of older revisions and snapshot seeds.
func devboxGoldenHomeSeed(templateUID string) string {
	return "golden." + templateUID
}

// devboxHomeDriver is the CSI driver serving a kind of external home, and the agent-substrate chart value that
// installs it.
func devboxHomeDriver(storage v1alpha1.DevboxHomeStorage) (driver, seedParam, chartValue string) {
	switch storage {
	case v1alpha1.DevboxHomeZeroFS:
		return zerofs.DriverName, zerofs.ParamSeed, "zerofs"
	case v1alpha1.DevboxHomeBlock:
		return block.DriverName, block.ParamSeed, "block"
	}
	return juicefs.DriverName, juicefs.ParamSeed, "juicefs"
}

// checkHomeStorageClass checks that an external home's StorageClass exists and is the driver's, and returns the class
// the revision's home names: the runner's for JuiceFS and ZeroFS, the runner's Block class for its home size, or ""
// for a Block revision on a class of its own. It points a Block template's home at its class, creating that first.
// Substrate reads the class when it creates each actor's volumes, so it must exist before the template's golden boot.
func (r *DevboxRunnerReconciler) checkHomeStorageClass(ctx context.Context, runner *v1alpha1.DevboxRunner, template *ateapi.ActorTemplate) (string, error) {
	storage := runner.Spec.HomeStorage()
	if !storage.External() {
		return "", nil
	}
	driver, seedParam, chartValue := devboxHomeDriver(storage)
	sc := &storagev1.StorageClass{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: runner.Spec.HomeStorageClass()}, sc); err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf("StorageClass %s for %s homes doesn't exist; enable %s in the agent-substrate chart", runner.Spec.HomeStorageClass(), storage, chartValue)
		}
		return "", fmt.Errorf("reading StorageClass %s: %w", runner.Spec.HomeStorageClass(), err)
	}
	if sc.Provisioner != driver {
		return "", fmt.Errorf("StorageClass %s is provisioned by %s, not %s", sc.Name, sc.Provisioner, driver)
	}
	if sc.Parameters[seedParam] != "" {
		return "", fmt.Errorf("StorageClass %s sets the %s parameter, which would seed every revision's homes from one golden boot", sc.Name, seedParam)
	}
	// Every home driver claims seeds with this parameter (pinned by the homedriver tests); in a class it would turn
	// every new home into a claim.
	if _, ok := sc.Parameters[block.ParamClaimSeed]; ok {
		return "", fmt.Errorf("StorageClass %s sets the %s parameter, which only the devbox-gateway passes", sc.Name, block.ParamClaimSeed)
	}
	if storage != v1alpha1.DevboxHomeBlock {
		return sc.Name, nil
	}
	if err := blockPreflight(sc); err != nil {
		return "", err
	}
	atespace, name := template.GetMetadata().GetAtespace(), template.GetMetadata().GetName()
	size := runner.Spec.HomeSize()
	params := maps.Clone(sc.Parameters)
	if params == nil {
		params = map[string]string{}
	}
	// Substrate never resizes a volume, so the driver grows a home's disk at attach to the largest size any class of
	// the runner asks for.
	params[block.ParamGroup] = atespace
	params[block.ParamSize] = strconv.FormatInt(size.Value(), 10)
	own, claims := devboxBlockHomeStorageClassName(atespace, sc.Provisioner, params, sc.ReclaimPolicy, runner.Spec.HomeBlockDevice()), sc.Annotations[block.AnnotationSeedClaims] == block.SeedClaimsV1
	if !claims {
		params[block.ParamSeed] = devboxHomeSeed(atespace, name)
		own = devboxHomeStorageClassName(atespace, name)
	}
	if err := r.ensureHomeStorageClass(ctx, runner, sc, own, params); err != nil {
		return "", err
	}
	for _, vol := range template.Volumes {
		if vol.Name == devboxHomeVolume && vol.GetExternal().GetTemplate() != nil {
			vol.External.Template.StorageClassName = own
		}
	}
	if !claims {
		return "", nil
	}
	return own, nil
}

// ensureHomeStorageClass creates a copy of the runner's class named name with params, owned by the runner. A class of
// that name that the runner doesn't own, or made otherwise, is refused: its homes wouldn't be what the runner asks.
func (r *DevboxRunnerReconciler) ensureHomeStorageClass(ctx context.Context, runner *v1alpha1.DevboxRunner, base *storagev1.StorageClass, name string, params map[string]string) error {
	sc := &storagev1.StorageClass{
		ObjectMeta:    metav1.ObjectMeta{Name: name, Labels: map[string]string{v1alpha1.DevboxRunnerNameLabel: runner.Name}},
		Provisioner:   base.Provisioner,
		Parameters:    params,
		ReclaimPolicy: base.ReclaimPolicy,
	}
	if err := controllerutil.SetOwnerReference(runner, sc, r.Scheme); err != nil {
		return err
	}
	err := r.Create(ctx, sc)
	if !apierrors.IsAlreadyExists(err) {
		if err != nil {
			return fmt.Errorf("creating StorageClass %s: %w", sc.Name, err)
		}
		return nil
	}
	existing := &storagev1.StorageClass{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: name}, existing); err != nil {
		return fmt.Errorf("reading StorageClass %s: %w", name, err)
	}
	owned := lo.ContainsBy(existing.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == runner.UID })
	if !owned || existing.Provisioner != sc.Provisioner || !maps.Equal(existing.Parameters, params) {
		return fmt.Errorf("StorageClass %s exists but isn't this runner's home class; delete it so the operator can create it", name)
	}
	return nil
}

// keepBlockHomeSeeds sets the seeds annotation of the runner's Block classes to the golden seeds of the revisions
// that name them, and deletes the classes no revision names. Before a revision's seed is published in its status,
// its class must name it, or the block driver may collect the seed the gateway claimed.
func (r *DevboxRunnerReconciler) keepBlockHomeSeeds(ctx context.Context, runner *v1alpha1.DevboxRunner) error {
	var list storagev1.StorageClassList
	if err := r.APIReader.List(ctx, &list, client.MatchingLabels{v1alpha1.DevboxRunnerNameLabel: runner.Name}); err != nil {
		return fmt.Errorf("listing the StorageClasses of %s: %w", runner.Name, err)
	}
	for i := range list.Items {
		sc := &list.Items[i]
		owned := lo.ContainsBy(sc.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == runner.UID })
		if sc.Provisioner != block.DriverName || sc.Parameters[block.ParamSeed] != "" || !owned {
			continue
		}
		named, seeds := false, []string{}
		for _, rev := range runner.Status.Revisions {
			if lo.FromPtr(rev.HomeStorageClass) != sc.Name {
				continue
			}
			named = true
			if rev.HomeSeed != nil {
				seeds = append(seeds, *rev.HomeSeed)
			}
		}
		if !named {
			if err := r.Delete(ctx, sc); client.IgnoreNotFound(err) != nil {
				return fmt.Errorf("deleting StorageClass %s: %w", sc.Name, err)
			}
			continue
		}
		want := block.FormatSeeds(seeds)
		if sc.Annotations[block.AnnotationSeeds] == want {
			continue
		}
		patch := client.MergeFrom(sc.DeepCopy())
		metav1.SetMetaDataAnnotation(&sc.ObjectMeta, block.AnnotationSeeds, want)
		if err := r.Patch(ctx, sc, patch); err != nil {
			return fmt.Errorf("naming the seeds of StorageClass %s: %w", sc.Name, err)
		}
	}
	return nil
}

// planSpareHomes tells the block driver, on the runner's Block classes, which seed the next new instance's home starts
// from and which worker pools it may run on, so the driver can keep disks ready there (block.AnnotationSpares). Only
// the class of the revision new instances start from names one.
func (r *DevboxRunnerReconciler) planSpareHomes(ctx context.Context, runner *v1alpha1.DevboxRunner) error {
	var class, plan string
	if n := runner.Status.TemplateRevision; n != nil {
		if rev := runner.RevisionByNumber(*n); rev != nil && lo.FromPtr(rev.HomeStorage) == v1alpha1.DevboxHomeBlock && rev.HomeStorageClass != nil && rev.HomeSeed != nil {
			data, err := json.Marshal(block.SpareHomes{Seed: *rev.HomeSeed, WorkerPools: newInstancePools(runner)})
			if err != nil {
				return err
			}
			class, plan = *rev.HomeStorageClass, string(data)
		}
	}
	var list storagev1.StorageClassList
	if err := r.APIReader.List(ctx, &list, client.MatchingLabels{v1alpha1.DevboxRunnerNameLabel: runner.Name}); err != nil {
		return fmt.Errorf("listing the StorageClasses of %s: %w", runner.Name, err)
	}
	for i := range list.Items {
		sc := &list.Items[i]
		owned := lo.ContainsBy(sc.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == runner.UID })
		want := ""
		if sc.Name == class {
			want = plan
		}
		if sc.Provisioner != block.DriverName || !owned || sc.Annotations[block.AnnotationSpares] == want {
			continue
		}
		patch := client.MergeFrom(sc.DeepCopy())
		if want == "" {
			delete(sc.Annotations, block.AnnotationSpares)
		} else {
			metav1.SetMetaDataAnnotation(&sc.ObjectMeta, block.AnnotationSpares, want)
		}
		if err := r.Patch(ctx, sc, patch); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("planning the spare homes of StorageClass %s: %w", sc.Name, err)
		}
	}
	return nil
}

// newInstancePools are the namespace/name of the WorkerPools new instances may run on, sorted: a dropped zone's pool
// only runs the instances that still have homes there.
func newInstancePools(runner *v1alpha1.DevboxRunner) []string {
	pools := slices.Clone(runner.Status.AdditionalWorkerPools)
	if runner.Status.WorkerPool != nil {
		pools = append(pools, *runner.Status.WorkerPool)
	}
	for _, z := range runner.Status.WorkerPoolZones {
		if slices.Contains(runner.Status.Zones, z.Zone) {
			pools = append(pools, z.WorkerPool)
		}
	}
	slices.Sort(pools)
	return slices.Compact(pools)
}

// blockPreflight reads the block driver's check of its provider off its StorageClass.
func blockPreflight(sc *storagev1.StorageClass) error {
	provider, preflight := sc.Annotations[block.AnnotationProvider], sc.Annotations[block.AnnotationPreflight]
	switch preflight {
	case block.PreflightOK:
		return nil
	case "":
		return fmt.Errorf("the block driver hasn't checked its provider yet (no %s annotation on StorageClass %s); check the devbox-block-controller pods", block.AnnotationPreflight, sc.Name)
	}
	return fmt.Errorf("block storage provider %s can't serve homes: %s", provider, preflight)
}

// deleteHomeStorageClass removes the StorageClass of its own that a collected revision had: a Block revision's, or
// a JuiceFS or ZeroFS revision's from before the runner-wide class.
// TODO: delete collected revisions' seeds too (<atespace>.<template> and golden.<template uid>); they stay in JuiceFS,
// the ZeroFS bucket or as block snapshots until then, and a ZeroFS seed is a full copy of the golden home.
func (r *DevboxRunnerReconciler) deleteHomeStorageClass(ctx context.Context, atespace, template string) error {
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: devboxHomeStorageClassName(atespace, template)}}
	if err := r.Delete(ctx, sc); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("deleting StorageClass %s: %w", sc.Name, err)
	}
	return nil
}
