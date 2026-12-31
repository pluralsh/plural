package controller

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/controller"

	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/credentials"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	console "github.com/pluralsh/plural/go/client"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

// WorkbenchToolReconciler reconciles a v1alpha1.WorkbenchTool object.
// Implements reconcile.Reconciler and types.Controller.
type WorkbenchToolReconciler struct {
	client.Client
	ConsoleClient    consoleclient.ConsoleClient
	Scheme           *runtime.Scheme
	CredentialsCache credentials.NamespaceCredentialsCache
}

const (
	// WorkbenchToolProtectionFinalizerName defines the name for the main finalizer that synchronizes
	// resource deletion from the Console API prior to removing the CRD.
	WorkbenchToolProtectionFinalizerName = "workbenchtools.deployments.plural.sh/workbench-tool-protection"
)

// +kubebuilder:rbac:groups=deployments.plural.sh,resources=workbenchtools,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=workbenchtools/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=workbenchtools/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the v1alpha1.WorkbenchTool closer to the desired state
// and syncs it with the Console API state.
func (in *WorkbenchToolReconciler) Reconcile(ctx context.Context, req reconcile.Request) (_ reconcile.Result, reterr error) {
	logger := log.FromContext(ctx)

	workbenchTool := new(v1alpha1.WorkbenchTool)
	if err := in.Get(ctx, req.NamespacedName, workbenchTool); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, in.Client, workbenchTool)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := in.ConsoleClient.ForNamespace(req.Namespace, in.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *in
		scopedReconciler.ConsoleClient = scopedClient
		in = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(workbenchTool, workbenchTool.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	// Mark the resource as not ready. This will be overridden in the end.
	utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Check if the resource already exists in the API and only sync the ID.
	exists, err := in.isAlreadyExists(ctx, workbenchTool)
	if err != nil {
		utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}
	if exists && !workbenchTool.Spec.Reconciliation.DriftDetect() {
		utils.MarkReadOnly(workbenchTool)
		return in.handleExistingWorkbenchTool(ctx, workbenchTool)
	}

	// Handle proper resource deletion via finalizer
	result := in.addOrRemoveFinalizer(ctx, workbenchTool)
	if result != nil {
		return *result, nil
	}

	// Mark resource as managed by this operator.
	utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.ReadonlyConditionType, v1.ConditionFalse, v1alpha1.ReadonlyConditionReason, "")

	// Get the project for the workbench tool.
	project, res, err := common.Project(ctx, in.Client, in.Scheme, workbenchTool)
	if res != nil || err != nil {
		return common.HandleRequeue(res, err, workbenchTool.SetCondition)
	}

	// Resolve MCPServerRef to get the MCP server ID.
	mcpServerID, res, err := in.resolveMCPServerRef(ctx, workbenchTool)
	if res != nil || err != nil {
		return common.HandleRequeue(res, err, workbenchTool.SetCondition)
	}

	// Resolve CloudConnectionRef to get the cloud connection ID.
	cloudConnectionID, res, err := in.resolveCloudConnectionRef(ctx, workbenchTool)
	if res != nil || err != nil {
		return common.HandleRequeue(res, err, workbenchTool.SetCondition)
	}

	// Resolve ScmConnectionRef to get the SCM connection ID.
	scmConnectionID, res, err := in.resolveScmConnectionRef(ctx, workbenchTool)
	if res != nil || err != nil {
		return common.HandleRequeue(res, err, workbenchTool.SetCondition)
	}

	// Resolve policy bindings.
	readBindings, writeBindings, err := in.resolveBindings(workbenchTool)
	if err != nil {
		return common.HandleRequeue(nil, err, workbenchTool.SetCondition)
	}

	// Add controller refs to Docker auth secrets so credential rotation triggers reconcile.
	if err := in.tryAddDockerOwnerRef(ctx, workbenchTool); err != nil {
		utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	attrs, err := in.attributes(ctx, workbenchTool, project.Status.ID, mcpServerID, cloudConnectionID, scmConnectionID, readBindings, writeBindings)
	if err != nil {
		return common.HandleRequeue(nil, err, workbenchTool.SetCondition)
	}

	// Hash resolved attributes (includes secret values) so credential rotation is detected.
	changed, sha, err := workbenchTool.Diff(attrs, utils.HashObject)
	if err != nil {
		logger.Error(err, "unable to calculate workbench tool SHA")
		utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	// Sync WorkbenchTool CRD with the Console API
	apiWorkbenchTool, err := in.sync(ctx, workbenchTool, attrs, changed)
	if err != nil {
		return common.HandleRequeue(nil, err, workbenchTool.SetCondition)
	}

	workbenchTool.Status.ID = &apiWorkbenchTool.ID
	workbenchTool.Status.SHA = &sha

	utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
	utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")

	return workbenchTool.Spec.Reconciliation.Requeue(), nil
}

func (in *WorkbenchToolReconciler) addOrRemoveFinalizer(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool) *ctrl.Result {
	if workbenchTool.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(workbenchTool, WorkbenchToolProtectionFinalizerName) {
		controllerutil.AddFinalizer(workbenchTool, WorkbenchToolProtectionFinalizerName)
	}

	// If the workbench tool is being deleted, cleanup and remove the finalizer.
	if !workbenchTool.DeletionTimestamp.IsZero() {
		// If the workbench tool does not have an ID, the finalizer can be removed.
		if !workbenchTool.Status.HasID() {
			controllerutil.RemoveFinalizer(workbenchTool, WorkbenchToolProtectionFinalizerName)
			return &ctrl.Result{}
		}

		exists, err := in.ConsoleClient.IsWorkbenchToolExists(ctx, workbenchTool.Status.ID, nil)
		if err != nil {
			return new(workbenchTool.Spec.Reconciliation.Requeue())
		}

		// Remove the workbench tool from Console API if it exists.
		if exists {
			if err = in.ConsoleClient.DeleteWorkbenchTool(ctx, workbenchTool.Status.GetID()); err != nil {
				// If it fails to delete the external dependency here, return with the error
				// so that it can be retried.
				utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return new(workbenchTool.Spec.Reconciliation.Requeue())
			}
		}

		// If our finalizer is present, remove it.
		controllerutil.RemoveFinalizer(workbenchTool, WorkbenchToolProtectionFinalizerName)

		// Stop reconciliation as the item does no longer exist.
		return &ctrl.Result{}
	}

	return nil
}

func (in *WorkbenchToolReconciler) isAlreadyExists(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool) (bool, error) {
	if workbenchTool.Status.HasReadonlyCondition() {
		return workbenchTool.Status.IsReadonly(), nil
	}

	_, err := in.ConsoleClient.GetWorkbenchToolTiny(ctx, nil, new(workbenchTool.ConsoleName()))
	if errors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if !workbenchTool.Status.HasID() {
		log.FromContext(ctx).Info("Workbench tool already exists in the API, running in read-only mode")
		return true, nil
	}

	return false, nil
}

func (in *WorkbenchToolReconciler) handleExistingWorkbenchTool(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool) (ctrl.Result, error) {
	exists, err := in.ConsoleClient.IsWorkbenchToolExists(ctx, nil, new(workbenchTool.ConsoleName()))
	if err != nil {
		return common.HandleRequeue(nil, err, workbenchTool.SetCondition)
	}

	if !exists {
		workbenchTool.Status.ID = nil
		utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonNotFound, v1alpha1.SynchronizedNotFoundConditionMessage.String())
		return common.Wait(), nil
	}

	apiWorkbenchTool, err := in.ConsoleClient.GetWorkbenchTool(ctx, nil, new(workbenchTool.ConsoleName()))
	if err != nil {
		return common.HandleRequeue(nil, err, workbenchTool.SetCondition)
	}

	workbenchTool.Status.ID = &apiWorkbenchTool.ID

	utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")
	utils.MarkCondition(workbenchTool.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")

	return workbenchTool.Spec.Reconciliation.Requeue(), nil
}

func (in *WorkbenchToolReconciler) resolveMCPServerRef(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool) (*string, *ctrl.Result, error) {
	ref := workbenchTool.Spec.MCPServerRef
	if ref == nil {
		return nil, nil, nil
	}

	mcpServer := &v1alpha1.MCPServer{}
	ns := lo.Ternary(ref.Namespace == "", workbenchTool.Namespace, ref.Namespace)
	if err := in.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ns}, mcpServer); err != nil {
		if errors.IsNotFound(err) {
			return nil, new(common.Wait()), fmt.Errorf("MCPServer not found: %s", err.Error())
		}
		return nil, nil, fmt.Errorf("failed to get MCPServer: %s", err.Error())
	}

	if !mcpServer.Status.HasID() {
		return nil, new(common.Wait()), fmt.Errorf("MCPServer is not ready")
	}

	return mcpServer.Status.ID, nil, nil
}

func (in *WorkbenchToolReconciler) resolveCloudConnectionRef(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool) (*string, *ctrl.Result, error) {
	ref := workbenchTool.Spec.CloudConnectionRef
	if ref == nil {
		return nil, nil, nil
	}

	cloudConnection := &v1alpha1.CloudConnection{}
	ns := lo.Ternary(ref.Namespace == "", workbenchTool.Namespace, ref.Namespace)
	if err := in.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ns}, cloudConnection); err != nil {
		if errors.IsNotFound(err) {
			return nil, new(common.Wait()), fmt.Errorf("CloudConnection not found: %s", err.Error())
		}
		return nil, nil, fmt.Errorf("failed to get CloudConnection: %s", err.Error())
	}

	if !cloudConnection.Status.HasID() {
		return nil, new(common.Wait()), fmt.Errorf("CloudConnection is not ready")
	}

	return cloudConnection.Status.ID, nil, nil
}

func (in *WorkbenchToolReconciler) resolveScmConnectionRef(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool) (*string, *ctrl.Result, error) {
	ref := workbenchTool.Spec.ScmConnectionRef
	if ref == nil {
		return nil, nil, nil
	}

	scmConnection := &v1alpha1.ScmConnection{}
	if err := in.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ref.Namespace}, scmConnection); err != nil {
		if errors.IsNotFound(err) {
			return nil, new(common.Wait()), fmt.Errorf("ScmConnection not found: %s", err.Error())
		}
		return nil, nil, fmt.Errorf("failed to get ScmConnection: %s", err.Error())
	}

	if !scmConnection.Status.HasID() {
		return nil, new(common.Wait()), fmt.Errorf("ScmConnection is not ready")
	}

	return scmConnection.Status.ID, nil, nil
}

func (in *WorkbenchToolReconciler) resolveBindings(workbenchTool *v1alpha1.WorkbenchTool) (readBindings, writeBindings []*console.PolicyBindingAttributes, err error) {
	if workbenchTool.Spec.Bindings == nil {
		return nil, nil, nil
	}

	readBindings, err = common.BindingsAttributes(workbenchTool.Spec.Bindings.Read)
	if err != nil {
		return nil, nil, err
	}

	writeBindings, err = common.BindingsAttributes(workbenchTool.Spec.Bindings.Write)
	if err != nil {
		return nil, nil, err
	}

	return readBindings, writeBindings, nil
}

func (in *WorkbenchToolReconciler) sync(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool, attrs console.WorkbenchToolAttributes, changed bool) (*console.WorkbenchToolFragment, error) {
	logger := log.FromContext(ctx)

	existingWorkbenchTool, err := in.ConsoleClient.GetWorkbenchTool(ctx, nil, new(workbenchTool.ConsoleName()))
	if err != nil {
		if !errors.IsNotFound(err) {
			return nil, err
		}

		logger.Info(fmt.Sprintf("%s workbench tool does not exist, creating it", workbenchTool.ConsoleName()))
		return in.ConsoleClient.CreateWorkbenchTool(ctx, attrs)
	}

	if changed {
		logger.Info(fmt.Sprintf("updating workbench tool %s", workbenchTool.ConsoleName()))
		return in.ConsoleClient.UpdateWorkbenchTool(ctx, existingWorkbenchTool.ID, attrs)
	}

	return existingWorkbenchTool, nil
}

func (in *WorkbenchToolReconciler) attributes(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool, projectID, mcpServerID, cloudConnectionID, scmConnectionID *string, readBindings, writeBindings []*console.PolicyBindingAttributes) (console.WorkbenchToolAttributes, error) {
	attrs, err := workbenchTool.Attributes(ctx, in.Client, projectID, mcpServerID, cloudConnectionID, scmConnectionID, readBindings, writeBindings)
	if err != nil {
		return console.WorkbenchToolAttributes{}, err
	}

	if err := in.attachDockerAuth(ctx, workbenchTool, &attrs); err != nil {
		return console.WorkbenchToolAttributes{}, err
	}

	return attrs, nil
}

func (in *WorkbenchToolReconciler) attachDockerAuth(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool, attrs *console.WorkbenchToolAttributes) error {
	if workbenchTool.Spec.Configuration == nil || workbenchTool.Spec.Configuration.Docker == nil {
		return nil
	}

	docker := workbenchTool.Spec.Configuration.Docker
	authHelper := &HelmRepositoryAuth{Client: in.Client, Scheme: in.Scheme}
	authAttrs, err := authHelper.HelmAuthAttributes(ctx, workbenchTool.Namespace, docker.Provider, docker.Auth)
	if err != nil {
		return err
	}
	if authAttrs == nil {
		return nil
	}

	if attrs.Configuration == nil {
		attrs.Configuration = &console.WorkbenchToolConfigurationAttributes{}
	}
	if attrs.Configuration.Docker == nil {
		attrs.Configuration.Docker = &console.WorkbenchToolDockerConnectionAttributes{
			URL:      docker.URL,
			Provider: docker.Provider,
		}
	}
	attrs.Configuration.Docker.Auth = authAttrs
	return nil
}

func (in *WorkbenchToolReconciler) tryAddDockerOwnerRef(ctx context.Context, workbenchTool *v1alpha1.WorkbenchTool) error {
	if workbenchTool.Spec.Configuration == nil || workbenchTool.Spec.Configuration.Docker == nil {
		return nil
	}

	authHelper := &HelmRepositoryAuth{Client: in.Client, Scheme: in.Scheme}
	secretRef := authHelper.getAuthSecretRef(&v1alpha1.HelmRepository{
		ObjectMeta: v1.ObjectMeta{Namespace: workbenchTool.Namespace},
		Spec: v1alpha1.HelmRepositorySpec{
			Provider: workbenchTool.Spec.Configuration.Docker.Provider,
			Auth:     workbenchTool.Spec.Configuration.Docker.Auth,
		},
	})
	if secretRef == nil {
		return nil
	}

	secret, err := utils.GetSecret(ctx, in.Client, secretRef)
	if err != nil {
		return err
	}

	return utils.TryAddControllerRef(ctx, in.Client, workbenchTool, secret, in.Scheme)
}

// SetupWithManager is responsible for initializing a new reconciler within the provided ctrl.Manager.
func (in *WorkbenchToolReconciler) SetupWithManager(mgr ctrl.Manager) error {
	mgr.GetLogger().Info("Starting reconciler", "reconciler", "workbench_tool_reconciler")
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(in.Client, new(v1alpha1.WorkbenchToolList))).
		For(&v1alpha1.WorkbenchTool{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&corev1.Secret{}, builder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Complete(in)
}
