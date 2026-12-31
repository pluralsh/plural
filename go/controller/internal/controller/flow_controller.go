package controller

import (
	"context"
	"fmt"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/types"
	"github.com/pluralsh/plural/go/controller/internal/utils"
	"github.com/samber/lo"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	FlowFinalizer = "deployments.plural.sh/flow-protection"
)

// FlowReconciler reconciles a Flow object
type FlowReconciler struct {
	client.Client
	Scheme           *runtime.Scheme
	ConsoleClient    consoleclient.ConsoleClient
	CredentialsCache credentials.NamespaceCredentialsCache
	FlowQueue        workqueue.TypedRateLimitingInterface[ctrl.Request]
}

// Queue implements the types.Processor interface.
func (r *FlowReconciler) Queue() workqueue.TypedRateLimitingInterface[ctrl.Request] {
	return r.FlowQueue
}

func (r *FlowReconciler) Name() types.Reconciler {
	return types.FlowReconciler
}

// +kubebuilder:rbac:groups=deployments.plural.sh,resources=flows,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=flows/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=flows/finalizers,verbs=update
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=workbenches,verbs=get;list;watch

// Reconcile is part of the main kubernetes reconciliation loop.
func (r *FlowReconciler) Reconcile(_ context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.FlowQueue.Add(req)
	return ctrl.Result{}, nil
}

// Process implements the types.Processor interface.
func (r *FlowReconciler) Process(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	flow := &v1alpha1.Flow{}
	if err := r.Get(ctx, req.NamespacedName, flow); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, flow)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(flow.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(flow, flow.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(flow.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	if !flow.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, r.handleDelete(ctx, flow)
	}

	changed, sha, err := flow.Diff(utils.HashObject)
	if err != nil {
		logger.Error(err, "unable to calculate flow SHA")
		utils.MarkCondition(flow.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}
	if !changed {
		exists, err := r.flowExists(ctx, flow)
		if err != nil {
			logger.Error(err, "unable to get flow from Console API")
			utils.MarkCondition(flow.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
		if !exists {
			logger.Info("flow not found in Console API, recreating", "flow", flow.FlowName())
			changed = true
		}
	}
	if changed {
		project, res, err := common.Project(ctx, r.Client, r.Scheme, flow)
		if res != nil || err != nil {
			return common.HandleRequeue(res, err, flow.SetCondition)
		}

		serverAssociationAttributes, res, err := r.getServerAssociationAttributes(ctx, flow)
		if res != nil || err != nil {
			return common.HandleRequeue(res, err, flow.SetCondition)
		}

		workbenchAssociationAttributes, res, err := r.getWorkbenchAssociationAttributes(ctx, flow)
		if res != nil || err != nil {
			return common.HandleRequeue(res, err, flow.SetCondition)
		}

		agentRuntimeID, err := common.ResolveAgentRuntimeID(ctx, r.ConsoleClient, flow.Spec.AgentRuntime)
		if err != nil {
			return common.HandleRequeue(lo.ToPtr(common.Wait()), err, flow.SetCondition)
		}

		attrs, err := r.Attributes(flow, project.Status.ID, serverAssociationAttributes, workbenchAssociationAttributes, agentRuntimeID)
		if err != nil {
			return common.HandleRequeue(nil, err, flow.SetCondition)
		}

		apiFlow, err := r.ConsoleClient.UpsertFlow(ctx, *attrs)
		if err != nil {
			logger.Error(err, "unable to create or update flow")
			utils.MarkCondition(flow.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
		if !controllerutil.ContainsFinalizer(flow, FlowFinalizer) {
			controllerutil.AddFinalizer(flow, FlowFinalizer)
		}
		flow.Status.ID = &apiFlow.ID
		flow.Status.SHA = &sha
	}
	utils.MarkCondition(flow.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
	utils.MarkCondition(flow.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")

	return flow.Spec.Reconciliation.Requeue(), nil
}

func (r *FlowReconciler) flowExists(ctx context.Context, flow *v1alpha1.Flow) (bool, error) {
	if !flow.Status.HasID() {
		return false, nil
	}

	existingFlow, err := r.ConsoleClient.GetFlow(ctx, flow.Status.GetID())
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	return existingFlow != nil, nil
}

func (r *FlowReconciler) Attributes(
	flow *v1alpha1.Flow,
	projectID *string,
	serverAssociations []*console.McpServerAssociationAttributes,
	workbenchAssociations []*console.FlowWorkbenchAttributes,
	agentRuntimeID *string,
) (*console.FlowAttributes, error) {
	attrs := console.FlowAttributes{
		Name:               flow.FlowName(),
		Description:        flow.Spec.Description,
		Icon:               flow.Spec.Icon,
		ProjectID:          projectID,
		ServerAssociations: serverAssociations,
		FlowWorkbenches:    workbenchAssociations,
		Repositories:       lo.ToSlicePtr(flow.Spec.Repositories),
		AgentRuntimeID:     agentRuntimeID,
		MaxPreviews:        flow.Spec.MaxPreviews,
	}

	if flow.Spec.Metadata != nil && len(flow.Spec.Metadata.Raw) > 0 {
		attrs.Metadata = lo.ToPtr(string(flow.Spec.Metadata.Raw))
	}

	if flow.Spec.Bindings != nil {
		var err error

		attrs.ReadBindings, err = common.BindingsAttributes(flow.Spec.Bindings.Read)
		if err != nil {
			return nil, err
		}

		attrs.WriteBindings, err = common.BindingsAttributes(flow.Spec.Bindings.Write)
		if err != nil {
			return nil, err
		}
	}

	return &attrs, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *FlowReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(r.Client, new(v1alpha1.FlowList))).
		For(&v1alpha1.Flow{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func (r *FlowReconciler) handleDelete(ctx context.Context, flow *v1alpha1.Flow) error {
	if controllerutil.ContainsFinalizer(flow, FlowFinalizer) {
		if flow.Status.GetID() != "" {
			existingFlow, err := r.ConsoleClient.GetFlow(ctx, flow.Status.GetID())
			if err != nil && !apierrors.IsNotFound(err) {
				utils.MarkCondition(flow.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return err
			}
			if existingFlow != nil {
				if err := r.ConsoleClient.DeleteFlow(ctx, flow.Status.GetID()); err != nil {
					utils.MarkCondition(flow.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
					return err
				}
			}
		}
		controllerutil.RemoveFinalizer(flow, FlowFinalizer)
	}
	return nil
}

func (r *FlowReconciler) getServerAssociationAttributes(ctx context.Context, flow *v1alpha1.Flow) ([]*console.McpServerAssociationAttributes, *ctrl.Result, error) {
	if flow.Spec.ServerAssociations == nil {
		return nil, nil, nil
	}

	serverAssociationAttrs := make([]*console.McpServerAssociationAttributes, 0)
	for _, serverAssociation := range flow.Spec.ServerAssociations {
		ref := serverAssociation.MCPServerRef
		mcpServer := new(v1alpha1.MCPServer)
		if err := r.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ref.Namespace}, mcpServer); err != nil {
			return nil, nil, err
		}

		if !mcpServer.Status.HasID() {
			return nil, lo.ToPtr(common.Wait()), fmt.Errorf("MCP server %s is not ready", ref.Name)
		}

		serverAssociationAttrs = append(serverAssociationAttrs, &console.McpServerAssociationAttributes{
			ServerID: mcpServer.Status.ID,
		})
	}

	return serverAssociationAttrs, nil, nil
}

func (r *FlowReconciler) getWorkbenchAssociationAttributes(ctx context.Context, flow *v1alpha1.Flow) ([]*console.FlowWorkbenchAttributes, *ctrl.Result, error) {
	if flow.Spec.WorkbenchAssociations == nil {
		return nil, nil, nil
	}

	workbenchAssociationAttrs := make([]*console.FlowWorkbenchAttributes, 0)
	for _, workbenchAssociation := range flow.Spec.WorkbenchAssociations {
		ref := workbenchAssociation.WorkbenchRef
		workbench := new(v1alpha1.Workbench)
		if err := r.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: ref.Namespace}, workbench); err != nil {
			return nil, nil, err
		}

		if !workbench.Status.HasID() {
			return nil, lo.ToPtr(common.Wait()), fmt.Errorf("workbench %s is not ready", ref.Name)
		}

		workbenchAssociationAttrs = append(workbenchAssociationAttrs, &console.FlowWorkbenchAttributes{
			WorkbenchID: workbench.Status.ID,
		})
	}

	return workbenchAssociationAttrs, nil, nil
}
