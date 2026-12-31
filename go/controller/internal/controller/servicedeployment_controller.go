package controller

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/plural"
	"github.com/pluralsh/plural/go/polly/algorithms"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/errors"
	internaltypes "github.com/pluralsh/plural/go/controller/internal/types"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

const (
	ServiceFinalizer    = "deployments.plural.sh/service-protection"
	InventoryAnnotation = "config.k8s.io/owning-inventory"
)

// ServiceDeploymentReconciler reconciles a Service object
type ServiceDeploymentReconciler struct {
	client.Client
	ConsoleClient    consoleclient.ConsoleClient
	Scheme           *runtime.Scheme
	CredentialsCache credentials.NamespaceCredentialsCache
	ServiceQueue     workqueue.TypedRateLimitingInterface[ctrl.Request]
}

// Queue implements the types.Processor interface.
func (r *ServiceDeploymentReconciler) Queue() workqueue.TypedRateLimitingInterface[ctrl.Request] {
	return r.ServiceQueue
}

func (r *ServiceDeploymentReconciler) Name() internaltypes.Reconciler {
	return internaltypes.ServiceDeploymentReconciler
}

// +kubebuilder:rbac:groups=deployments.plural.sh,resources=servicedeployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=servicedeployments/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=servicedeployments/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch;patch

// Reconcile is part of the main kubernetes reconciliation loop.
func (r *ServiceDeploymentReconciler) Reconcile(_ context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.ServiceQueue.Add(req)
	return ctrl.Result{}, nil
}

// Process implements the types.Processor interface.
func (r *ServiceDeploymentReconciler) Process(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	service := &v1alpha1.ServiceDeployment{}
	if err := r.Get(ctx, req.NamespacedName, service); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, service)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(service.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(service, service.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	// Handle resource deletion both in Kubernetes cluster and in Console API.
	if result := r.addOrRemoveFinalizer(service); result != nil {
		return *result, nil
	}

	clusterID, err := r.getClusterID(ctx, service)
	if err != nil {
		return common.HandleRequeue(nil, err, service.SetCondition)
	}

	var repositoryID *string
	if service.Spec.RepositoryRef != nil {
		repository := &v1alpha1.GitRepository{}
		if err := r.Get(ctx, client.ObjectKey{Name: service.Spec.RepositoryRef.Name, Namespace: service.Spec.RepositoryRef.Namespace}, repository); err != nil {
			return common.HandleRequeue(nil, err, service.SetCondition)
		}
		if !repository.DeletionTimestamp.IsZero() {
			logger.Info("deleting service after repository deletion")
			if err := r.Delete(ctx, service); err != nil {
				utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return ctrl.Result{}, err
			}
			return common.Wait(), nil
		}

		if !repository.Status.HasID() {
			utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReason, "repository is not ready")
			return common.Wait(), nil
		}
		if repository.Status.Health == v1alpha1.GitHealthFailed {
			utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReason, "repository is not healthy")
			return common.Wait(), nil
		}
		repositoryID = repository.Status.ID
	}
	if service.Spec.Git.HasUrl() {
		repoID, err := plural.Cache().GetGitRepoID(lo.FromPtr(service.Spec.Git.Url))
		if err != nil {
			return common.HandleRequeue(nil, err, service.SetCondition)
		}
		repositoryID = repoID
	}

	attr, result, err := r.genServiceAttributes(ctx, service, repositoryID)
	if result != nil || err != nil {
		return common.HandleRequeue(result, err, service.SetCondition)
	}

	existingService, err := r.ConsoleClient.GetService(clusterID, service.ConsoleName())
	if err != nil && !errors.IsNotFound(err) {
		utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}
	if existingService == nil {
		_, err = r.ConsoleClient.CreateService(&clusterID, *attr)
		if err != nil {
			utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
		existingService, err = r.ConsoleClient.GetService(clusterID, service.ConsoleName())
		if err != nil {
			utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
	}
	err = r.addOwnerReferences(ctx, service)
	if err != nil {
		utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}
	sort.Slice(attr.Configuration, func(i, j int) bool {
		return attr.Configuration[i].Name < attr.Configuration[j].Name
	})
	updater := console.ServiceUpdateAttributes{
		Version:         attr.Version,
		Protect:         attr.Protect,
		Git:             attr.Git,
		Helm:            attr.Helm,
		Configuration:   attr.Configuration,
		Kustomize:       attr.Kustomize,
		ReadBindings:    attr.ReadBindings,
		WriteBindings:   attr.WriteBindings,
		ContextBindings: attr.ContextBindings,
		Templated:       attr.Templated,
		SyncConfig:      attr.SyncConfig,
		Dependencies:    attr.Dependencies,
		ParentID:        attr.ParentID,
		Imports:         attr.Imports,
		FlowID:          attr.FlowID,
		Sources:         attr.Sources,
		Renderers:       attr.Renderers,
		AgentID:         attr.AgentID,
	}

	sha, err := utils.HashObject(updater)
	if err != nil {
		utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	if service.Status.HasSHA() && !service.Status.IsSHAEqual(sha) {
		if err := r.ConsoleClient.UpdateService(existingService.ID, updater); err != nil {
			utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReason, err.Error())
			return ctrl.Result{}, err
		}
	}

	utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")
	updateStatus(service, existingService, sha)

	if !isServiceReady(service.Status.Components) {
		return common.Wait(), nil
	}
	utils.MarkCondition(service.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")

	return service.Spec.Reconciliation.Requeue(), nil
}

func (r *ServiceDeploymentReconciler) getClusterID(ctx context.Context, service *v1alpha1.ServiceDeployment) (string, error) {
	if service.Spec.Cluster != nil {
		id, err := plural.Cache().GetClusterID(lo.FromPtr(service.Spec.Cluster))
		if err != nil {
			return "", err
		}
		return lo.FromPtr(id), nil
	}
	cluster := &v1alpha1.Cluster{}
	if err := r.Get(ctx, client.ObjectKey{Name: service.Spec.ClusterRef.Name, Namespace: service.Spec.ClusterRef.Namespace}, cluster); err != nil {
		return "", err
	}

	if !cluster.Status.HasID() {
		return "", fmt.Errorf("cluster is not ready")
	}
	return cluster.Status.GetID(), nil
}

func updateStatus(r *v1alpha1.ServiceDeployment, existingService *console.ServiceDeploymentStatusFragment, sha string) {
	r.Status.ID = &existingService.ID
	r.Status.SHA = &sha
	if existingService.Errors != nil {
		r.Status.Errors = algorithms.Map(existingService.Errors,
			func(b *console.ErrorFragment) v1alpha1.ServiceError {
				return v1alpha1.ServiceError{
					Source:  b.Source,
					Message: b.Message,
				}
			})
	}
	r.Status.Components = make([]v1alpha1.ServiceComponent, 0)
	for _, c := range existingService.Components {
		sc := v1alpha1.ServiceComponent{
			ID:        c.ID,
			Name:      c.Name,
			Group:     c.Group,
			Kind:      c.Kind,
			Namespace: c.Namespace,
			Synced:    c.Synced,
			Version:   c.Version,
		}
		if c.State != nil {
			state := v1alpha1.ComponentState(*c.State)
			sc.State = &state
		}
		r.Status.Components = append(r.Status.Components, sc)
	}
}

func (r *ServiceDeploymentReconciler) genServiceAttributes(ctx context.Context, service *v1alpha1.ServiceDeployment, repositoryId *string) (*console.ServiceDeploymentAttributes, *ctrl.Result, error) {
	syncConfigAttributes, err := service.Spec.SyncConfig.Attributes()
	if err != nil {
		return nil, nil, err
	}

	attr := &console.ServiceDeploymentAttributes{
		Name:            service.ConsoleName(),
		Namespace:       service.ConsoleNamespace(),
		Version:         service.Spec.Version,
		DocsPath:        service.Spec.DocsPath,
		Protect:         &service.Spec.Protect,
		RepositoryID:    repositoryId,
		Git:             service.Spec.Git.Attributes(),
		ContextBindings: make([]*console.ContextBindingAttributes, 0),
		Templated:       service.Spec.TemplatedAttribute(),
		Kustomize:       service.Spec.Kustomize.Attributes(),
		Dependencies:    service.Spec.DependenciesAttribute(),
		SyncConfig:      syncConfigAttributes,
		AgentID:         service.Spec.AgentId,
	}

	if id, ok := service.GetAnnotations()[InventoryAnnotation]; ok && id != "" {
		attr.ParentID = lo.ToPtr(id)
	}

	if len(service.Spec.Imports) > 0 {
		attr.Imports = make([]*console.ServiceImportAttributes, 0)
		for _, imp := range service.Spec.Imports {
			stackID, err := r.getStackID(ctx, imp.StackRef)
			if err != nil {
				return nil, lo.ToPtr(common.WaitForResources()), fmt.Errorf("error while getting stack ID: %s", imp.StackRef.Name)
			}
			attr.Imports = append(attr.Imports, &console.ServiceImportAttributes{StackID: *stackID})
		}
	}

	if service.Spec.FlowRef != nil {
		flow := &v1alpha1.Flow{}
		ns := service.Spec.FlowRef.Namespace
		if ns == "" {
			ns = service.Namespace
		}
		nsn := types.NamespacedName{Name: service.Spec.FlowRef.Name, Namespace: ns}
		if err = r.Get(ctx, nsn, flow); err != nil {
			return nil, lo.ToPtr(common.WaitForResources()), fmt.Errorf("error while getting flow: %s", err.Error())
		}
		if !flow.Status.HasID() {
			return nil, lo.ToPtr(common.Wait()), fmt.Errorf("flow is not ready")
		}
		attr.FlowID = flow.Status.ID
	}

	configuration, hasConfig, err := r.svcConfiguration(ctx, service)
	if err != nil {
		return nil, lo.ToPtr(common.WaitForResources()), err
	}

	// we only want to explicitly set the configuration field in attr if the user specified it via
	// the CR spec.
	if hasConfig {
		attr.Configuration = configuration
	}

	for _, contextName := range service.Spec.Contexts {
		sc, err := r.ConsoleClient.GetServiceContext(contextName)
		if err != nil {
			return nil, nil, err
		}
		attr.ContextBindings = append(attr.ContextBindings, &console.ContextBindingAttributes{ContextID: sc.ID})
	}

	if service.Spec.Bindings != nil {
		attr.ReadBindings, err = common.BindingsAttributes(service.Spec.Bindings.Read)
		if err != nil {
			return nil, nil, err
		}

		attr.WriteBindings, err = common.BindingsAttributes(service.Spec.Bindings.Write)
		if err != nil {
			return nil, nil, err
		}
	}

	if service.Spec.Helm != nil {
		helm, result, err := r.getHelmAttr(ctx, service)
		if err != nil || result != nil {
			return nil, result, err
		}
		attr.Helm = helm
	}

	if err := r.setSources(ctx, service, attr); err != nil {
		return nil, nil, err
	}
	setRenderers(service, attr)

	return attr, nil, nil
}

func (r *ServiceDeploymentReconciler) getHelmAttr(ctx context.Context, service *v1alpha1.ServiceDeployment) (*console.HelmConfigAttributes, *ctrl.Result, error) {
	attr := &console.HelmConfigAttributes{
		Release:             service.Spec.Helm.Release,
		ValuesFiles:         service.Spec.Helm.ValuesFiles,
		Version:             service.Spec.Helm.Version,
		Chart:               service.Spec.Helm.Chart,
		URL:                 service.Spec.Helm.URL,
		IgnoreHooks:         service.Spec.Helm.IgnoreHooks,
		IgnoreCrds:          service.Spec.Helm.IgnoreCrds,
		LuaScript:           service.Spec.Helm.LuaScript,
		LuaFile:             service.Spec.Helm.LuaFile,
		LuaFolder:           service.Spec.Helm.LuaFolder,
		PythonScript:        service.Spec.Helm.PythonScript,
		PythonFile:          service.Spec.Helm.PythonFile,
		PythonFolder:        service.Spec.Helm.PythonFolder,
		KustomizePostrender: service.Spec.Helm.KustomizePostrender,
		Git:                 service.Spec.Helm.Git.Attributes(),
	}

	if service.Spec.Helm.Repository != nil {
		attr.Repository = &console.NamespacedName{
			Name:      service.Spec.Helm.Repository.Name,
			Namespace: service.Spec.Helm.Repository.Namespace,
		}
	}

	if service.Spec.Helm.RepositoryRef != nil {
		ref := service.Spec.Helm.RepositoryRef
		var repo v1alpha1.GitRepository
		if err := r.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ref.Namespace}, &repo); err != nil {
			return nil, lo.ToPtr(common.WaitForResources()), fmt.Errorf("error while getting repository: %s", err.Error())
		}

		if !repo.Status.HasID() {
			return nil, lo.ToPtr(common.Wait()), fmt.Errorf("repository is not ready")
		}

		attr.RepositoryID = repo.Status.ID
	}
	if service.Spec.Helm.Git.HasUrl() {
		id, err := plural.Cache().GetGitRepoID(lo.FromPtr(service.Spec.Helm.Git.Url))
		if err != nil {
			return nil, lo.ToPtr(common.WaitForResources()), fmt.Errorf("error while getting repository ID: %s", err.Error())
		}
		attr.RepositoryID = id
	}

	if service.Spec.Helm.ValuesConfigMapRef != nil {
		val, err := utils.GetConfigMapData(ctx, r.Client, service.GetNamespace(), service.Spec.Helm.ValuesConfigMapRef)
		if err != nil {
			return nil, lo.ToPtr(common.WaitForResources()), fmt.Errorf("error while getting values config map: %s", err.Error())
		}
		attr.Values = &val
	}

	if service.Spec.Helm.ValuesFrom != nil || service.Spec.Helm.Values != nil {
		values, err := r.MergeHelmValues(ctx, service.Namespace, service.Spec.Helm.ValuesFrom, service.Spec.Helm.Values)
		if err != nil {
			return nil, nil, err
		}
		attr.Values = values
	}
	return attr, nil, nil
}

func (r *ServiceDeploymentReconciler) setSources(ctx context.Context, service *v1alpha1.ServiceDeployment, attr *console.ServiceDeploymentAttributes) error {
	if len(service.Spec.Sources) > 0 {
		attr.Sources = make([]*console.ServiceSourceAttributes, 0)
		for _, source := range service.Spec.Sources {
			newSource := &console.ServiceSourceAttributes{
				Path: source.Path,
			}
			if source.Git != nil {
				newSource.Git = &console.GitRefAttributes{
					Ref:    source.Git.Ref,
					Folder: source.Git.Folder,
					Files:  source.Git.Files,
				}
			}

			repositoryID, err := r.getRepository(ctx, source.RepositoryRef, lo.Ternary(source.Git.HasUrl(), source.Git.Url, nil))
			if err != nil {
				return err
			}
			newSource.RepositoryID = repositoryID
			attr.Sources = append(attr.Sources, newSource)
		}
	}
	return nil
}

func setRenderers(service *v1alpha1.ServiceDeployment, attr *console.ServiceDeploymentAttributes) {
	if len(service.Spec.Renderers) > 0 {
		attr.Renderers = make([]*console.RendererAttributes, 0)
		for _, renderer := range service.Spec.Renderers {
			newRenderer := &console.RendererAttributes{
				Path: renderer.Path,
				Type: renderer.Type,
			}
			if renderer.Helm != nil {
				newRenderer.Helm = &console.HelmMinimalAttributes{
					Values:      renderer.Helm.Values,
					ValuesFiles: lo.ToSlicePtr(renderer.Helm.ValuesFiles),
					Release:     renderer.Helm.Release,
					IgnoreHooks: renderer.Helm.IgnoreHooks,
				}
			}
			attr.Renderers = append(attr.Renderers, newRenderer)
		}
	}
}

func (r *ServiceDeploymentReconciler) getRepository(ctx context.Context, ref *corev1.ObjectReference, url *string) (*string, error) {
	var repositoryID *string

	if url != nil {
		id, err := plural.Cache().GetGitRepoID(lo.FromPtr(url))
		if err != nil {
			return nil, err
		}
		repositoryID = id
	}

	if ref != nil {
		repository := &v1alpha1.GitRepository{}
		if err := r.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ref.Namespace}, repository); err != nil {
			return nil, err
		}
		if !repository.Status.HasID() {
			return nil, fmt.Errorf("repository %s is not ready", repository.Name)
		}
		if repository.Status.Health == v1alpha1.GitHealthFailed {
			return nil, fmt.Errorf("repository %s is not healthy", repository.Name)
		}
		repositoryID = repository.Status.ID
	}
	return repositoryID, nil
}

func (r *ServiceDeploymentReconciler) svcConfiguration(ctx context.Context, service *v1alpha1.ServiceDeployment) ([]*console.ConfigAttributes, bool, error) {
	configuration := make([]*console.ConfigAttributes, 0)
	hasConfig := false
	if service.Spec.ConfigurationRef != nil {
		namespace, err := utils.ResolveSecretNamespace(service.Spec.ConfigurationRef, service.Namespace, "spec.configurationRef")
		if err != nil {
			return nil, false, err
		}

		secret := &corev1.Secret{}
		if err := r.Get(ctx, types.NamespacedName{Name: service.Spec.ConfigurationRef.Name, Namespace: namespace}, secret); err != nil {
			return nil, false, fmt.Errorf("error while getting configuration secret: %s", err.Error())
		}

		hasConfig = true
		for k, v := range secret.Data {
			configuration = append(configuration, &console.ConfigAttributes{Name: k, Value: lo.ToPtr(string(v))})
		}
	}

	if len(service.Spec.Configuration) > 0 {
		hasConfig = true
		for k, v := range service.Spec.Configuration {
			configuration = append(configuration, &console.ConfigAttributes{Name: k, Value: lo.ToPtr(v)})
		}
	}
	slices.SortFunc(configuration, func(a, b *console.ConfigAttributes) int {
		return strings.Compare(a.Name, b.Name)
	})
	return configuration, hasConfig, nil
}

func (r *ServiceDeploymentReconciler) getStackID(ctx context.Context, obj corev1.ObjectReference) (*string, error) {
	stack := &v1alpha1.InfrastructureStack{}
	if err := r.Get(ctx, client.ObjectKey{Name: obj.Name, Namespace: obj.Namespace}, stack); err != nil {
		return nil, err
	}
	if !stack.Status.HasID() {
		return nil, fmt.Errorf("stack is not ready")
	}
	return stack.Status.ID, nil
}

func (r *ServiceDeploymentReconciler) MergeHelmValues(ctx context.Context, namespace string, secretRef *corev1.SecretReference, values *runtime.RawExtension) (*string, error) {
	valuesFromMap := map[string]interface{}{}
	valuesMap := map[string]interface{}{}

	if secretRef != nil {
		valuesFromSecret, err := utils.GetSecretFrom(ctx, r.Client, secretRef, namespace, "spec.helm.valuesFrom")
		if err != nil {
			return nil, err
		}

		for _, vals := range valuesFromSecret.Data {
			current := map[string]interface{}{}
			if err := yaml.Unmarshal(vals, &current); err != nil {
				continue
			}
			valuesFromMap = algorithms.Merge(valuesFromMap, current)
		}
	}

	if values != nil {
		if err := yaml.Unmarshal(values.Raw, &valuesMap); err != nil {
			return nil, err
		}
	}

	result := algorithms.Merge(valuesMap, valuesFromMap)
	out, err := yaml.Marshal(result)
	if err != nil {
		return nil, err
	}
	return lo.ToPtr(string(out)), nil
}

func (r *ServiceDeploymentReconciler) addOwnerReferences(ctx context.Context, service *v1alpha1.ServiceDeployment) error {
	if err := r.addConfigurationSecretRefs(ctx, service); err != nil {
		return err
	}

	if service.Spec.Helm != nil && service.Spec.Helm.ValuesFrom != nil {
		valuesSecret, err := utils.GetSecretFrom(ctx, r.Client, service.Spec.Helm.ValuesFrom, service.Namespace, "spec.helm.valuesFrom")
		if err != nil {
			return err
		}
		if err := utils.TryAddOwnerRef(ctx, r.Client, service, valuesSecret, r.Scheme); err != nil {
			return err
		}
	}

	if service.Spec.Helm != nil && service.Spec.Helm.ValuesConfigMapRef != nil {
		configMap := &corev1.ConfigMap{}
		name := types.NamespacedName{Name: service.Spec.Helm.ValuesConfigMapRef.Name, Namespace: service.GetNamespace()}
		err := r.Get(ctx, name, configMap)
		if err != nil {
			return err
		}
		err = utils.TryAddOwnerRef(ctx, r.Client, service, configMap, r.Scheme)
		if err != nil {
			return err
		}
	}

	return nil
}

func (r *ServiceDeploymentReconciler) addConfigurationSecretRefs(ctx context.Context, service *v1alpha1.ServiceDeployment) error {
	if service.Spec.ConfigurationRef == nil {
		return nil
	}

	configurationSecret, err := utils.GetSecretFrom(ctx, r.Client, service.Spec.ConfigurationRef, service.Namespace, "spec.configurationRef")
	if err != nil {
		return err
	}

	// Remove existing owner references from configuration secrets.
	// It's for the backward compatibility.
	if err = controllerutil.RemoveOwnerReference(service, configurationSecret, r.Scheme); err != nil {
		log.FromContext(ctx).V(5).Info(err.Error())
	}

	// Ensure that the owner ref annotation is set on the configuration secret.
	return utils.AddOwnerRefAnnotation(ctx, r.Client, service, configurationSecret)
}

func (r *ServiceDeploymentReconciler) addOrRemoveFinalizer(service *v1alpha1.ServiceDeployment) *ctrl.Result {
	// If the service is not being deleted and if it does not have the finalizer, then let's add it.
	if service.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(service, ServiceFinalizer) {
		controllerutil.AddFinalizer(service, ServiceFinalizer)
	}

	// If the service is being deleted, cleanup and remove the finalizer.
	if !service.DeletionTimestamp.IsZero() {
		// If the service does not have an ID, the finalizer can be removed.
		if !service.Status.HasID() {
			controllerutil.RemoveFinalizer(service, ServiceFinalizer)
			return &ctrl.Result{}
		}

		// If the service is already being deleted from Console API, requeue.
		if r.ConsoleClient.IsServiceDeleting(service.Status.GetID()) {
			return lo.ToPtr(common.Wait())
		}

		exists, err := r.ConsoleClient.IsServiceExisting(service.Status.GetID())
		if err != nil {
			return lo.ToPtr(common.WaitForResources())
		}

		// Remove service from Console API if it exists and is not read-only.
		if exists && !service.Status.IsReadonly() {
			if err := r.deleteService(service.Status.GetID(), service.Spec.Detach); err != nil {
				// If it fails to delete the external dependency here, return with the error
				// so that it can be retried.
				utils.MarkCondition(service.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return &ctrl.Result{}
			}

			// If the deletion process started requeue so that we can make sure the service
			// has been deleted from Console API before removing the finalizer.
			return lo.ToPtr(common.WaitForResources())
		}

		// If our finalizer is present, remove it.
		controllerutil.RemoveFinalizer(service, ServiceFinalizer)

		// Stop reconciliation as the item does no longer exist.
		return &ctrl.Result{}
	}

	return nil
}

func (r *ServiceDeploymentReconciler) deleteService(id string, detach bool) error {
	if detach {
		return r.ConsoleClient.DetachService(id)
	}
	return r.ConsoleClient.DeleteService(id)
}

func isServiceReady(components []v1alpha1.ServiceComponent) bool {
	if len(components) == 0 {
		return false
	}

	for _, c := range components {
		if !c.Synced {
			return false
		}
		if c.State != nil && *c.State != v1alpha1.ComponentStateRunning {
			return false
		}
	}

	return true
}

// SetupWithManager sets up the controller with the Manager.
func (r *ServiceDeploymentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.ServiceDeployment{}, ServiceImportsIndex, importedStacks); err != nil {
		return err
	}

	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).                                                               // Requirement for credentials implementation.
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(r.Client, new(v1alpha1.ServiceDeploymentList))). // Reconcile objects on credentials change.
		Watches(&v1alpha1.InfrastructureStack{}, OnInfrastructureStackChange(r.Client), builder.WithPredicates(stackIDChanged)).
		Watches(&corev1.Secret{}, utils.OwnerRefAnnotationEventHandler(r.Client, new(v1alpha1.ServiceDeployment))).
		For(&v1alpha1.ServiceDeployment{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&corev1.Secret{}, builder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Owns(&corev1.ConfigMap{}, builder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Complete(r)
}

// ServiceImportsIndex indexes services by the stacks they import, as namespace/name keys.
const ServiceImportsIndex = "spec.imports.stackRef"

func importedStacks(obj client.Object) []string {
	service, ok := obj.(*v1alpha1.ServiceDeployment)
	if !ok {
		return nil
	}
	return lo.Uniq(lo.Map(service.Spec.Imports, func(imp v1alpha1.ServiceImport, _ int) string {
		return stackKey(imp.StackRef.Namespace, imp.StackRef.Name)
	}))
}

func stackKey(namespace, name string) string {
	return namespace + "/" + name
}

// stackIDChanged passes the only stack changes a service reads: the stack appearing, going away, or getting its
// console ID. Everything else a stack does (runs, status churn) is irrelevant to the services importing it.
var stackIDChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		old, okOld := e.ObjectOld.(*v1alpha1.InfrastructureStack)
		cur, okNew := e.ObjectNew.(*v1alpha1.InfrastructureStack)
		return !okOld || !okNew || lo.FromPtr(old.Status.ID) != lo.FromPtr(cur.Status.ID)
	},
}

// OnInfrastructureStackChange enqueues every service importing the stack. Any number of services may import one stack.
func OnInfrastructureStackChange(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(servicesImporting(c))
}

func servicesImporting(c client.Client) handler.MapFunc {
	return func(ctx context.Context, stack client.Object) []reconcile.Request {
		services := &v1alpha1.ServiceDeploymentList{}
		if err := c.List(ctx, services, client.MatchingFields{ServiceImportsIndex: stackKey(stack.GetNamespace(), stack.GetName())}); err != nil {
			log.FromContext(ctx).Error(err, "listing services importing stack", "stack", client.ObjectKeyFromObject(stack))
			return nil
		}
		return lo.Map(services.Items, func(s v1alpha1.ServiceDeployment, _ int) reconcile.Request {
			return reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&s)}
		})
	}
}
