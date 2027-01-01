package controller

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/samber/lo"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

const (
	TemporaryCredentialFinalizer = "deployments.plural.sh/temporary-credential-protection"
)

// TemporaryCredentialReconciler reconciles a TemporaryCredential resource.
type TemporaryCredentialReconciler struct {
	client.Client
	Scheme           *runtime.Scheme
	ConsoleClient    consoleclient.ConsoleClient
	CredentialsCache credentials.NamespaceCredentialsCache
}

//+kubebuilder:rbac:groups=deployments.plural.sh,resources=temporarycredentials,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=temporarycredentials/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=temporarycredentials/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *TemporaryCredentialReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	credential := &v1alpha1.TemporaryCredential{}
	if err := r.Get(ctx, req.NamespacedName, credential); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, credential)
	if err != nil {
		utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}
	// Always patch object when exiting this function, so we can persist any object changes.
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(credential.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(credential, credential.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	if !credential.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, r.handleDelete(ctx, credential)
	}

	changed, sha, err := credential.Diff(utils.HashObject)
	if err != nil {
		logger.Error(err, "unable to calculate temporary credential SHA")
		utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	exists, err := r.exists(ctx, credential)
	if err != nil {
		utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	// Only upsert on changes, as every update cancels the credential's open requests.
	if changed || !exists {
		attrs, res, err := r.attributes(ctx, credential)
		if res != nil || err != nil {
			return common.HandleRequeue(res, err, credential.SetCondition)
		}

		controllerutil.AddFinalizer(credential, TemporaryCredentialFinalizer)

		logger.Info("upserting temporary credential", "name", attrs.Name)
		apiCredential, err := r.ConsoleClient.UpsertTemporaryCredential(ctx, *attrs)
		if err != nil {
			logger.Error(err, "unable to create or update temporary credential")
			utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}

		credential.Status.ID = &apiCredential.ID
		credential.Status.SHA = &sha
	}

	utils.MarkCondition(credential.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
	utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")

	return credential.Spec.Reconciliation.Requeue(), nil
}

// attributes builds the Console API attributes, resolving the project and cluster references and bindings.
// It returns a requeue result if the referenced project or any referenced cluster is not ready yet.
func (r *TemporaryCredentialReconciler) attributes(ctx context.Context, credential *v1alpha1.TemporaryCredential) (*console.TemporaryCredentialAttributes, *ctrl.Result, error) {
	// nil if spec.projectRef is not set, which clears a previously set project
	var projectID *string
	if credential.Spec.ProjectRef != nil {
		project, res, err := common.Project(ctx, r.Client, r.Scheme, credential)
		if res != nil || err != nil {
			return nil, res, err
		}
		projectID = project.Status.ID
	}

	// nil if spec.tags is not set, which the client sends as {} to clear previously set tags
	var tags *string
	if len(credential.Spec.Tags) > 0 {
		encoded, err := json.Marshal(credential.Spec.Tags)
		if err != nil {
			return nil, nil, err
		}
		tags = lo.ToPtr(string(encoded))
	}

	clusters, res, err := r.clusterAttributes(ctx, credential)
	if res != nil || err != nil {
		return nil, res, err
	}

	requestBindings, err := common.BindingsAttributes(credential.Spec.RequestBindings)
	if err != nil {
		return nil, nil, err
	}

	approveBindings, err := common.BindingsAttributes(credential.Spec.ApproveBindings)
	if err != nil {
		return nil, nil, err
	}

	return &console.TemporaryCredentialAttributes{
		Name: credential.ConsoleName(),
		// An empty description clears the stored one.
		Description: lo.ToPtr(lo.FromPtr(credential.Spec.Description)),
		GroupName:   credential.Spec.GroupName,
		Duration:    credential.Spec.Duration,
		// Send the Console defaults explicitly, so that removing a field from the spec resets it.
		ApprovalsRequired:      lo.ToPtr(lo.FromPtrOr(credential.Spec.ApprovalsRequired, 1)),
		AllowAdminSelfApproval: lo.ToPtr(lo.FromPtr(credential.Spec.AllowAdminSelfApproval)),
		SudoRequired:           lo.ToPtr(lo.FromPtrOr(credential.Spec.SudoRequired, true)),
		ProjectID:              projectID,
		Tags:                   tags,
		Clusters:               clusters,
		RequestBindings:        requestBindings,
		ApproveBindings:        approveBindings,
	}, nil, nil
}

// clusterAttributes resolves spec.clusterRefs to Console cluster IDs read from the referenced Cluster resources.
func (r *TemporaryCredentialReconciler) clusterAttributes(ctx context.Context, credential *v1alpha1.TemporaryCredential) ([]*console.TemporaryCredentialClusterAttributes, *ctrl.Result, error) {
	clusters := make([]*console.TemporaryCredentialClusterAttributes, 0, len(credential.Spec.ClusterRefs))
	for _, ref := range credential.Spec.ClusterRefs {
		key := client.ObjectKey{Name: ref.Name, Namespace: lo.CoalesceOrEmpty(ref.Namespace, credential.Namespace)}

		cluster := &v1alpha1.Cluster{}
		if err := r.Get(ctx, key, cluster); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, lo.ToPtr(common.Wait()), fmt.Errorf("cluster %s not found", key)
			}
			return nil, nil, fmt.Errorf("failed to get cluster %s: %w", key, err)
		}

		if !cluster.Status.HasID() {
			return nil, lo.ToPtr(common.Wait()), fmt.Errorf("cluster %s is not ready", key)
		}

		clusters = append(clusters, &console.TemporaryCredentialClusterAttributes{ClusterID: cluster.Status.GetID()})
	}

	return clusters, nil, nil
}

// exists checks whether the credential this resource last synced is still in the Console API.
func (r *TemporaryCredentialReconciler) exists(ctx context.Context, credential *v1alpha1.TemporaryCredential) (bool, error) {
	if !credential.Status.HasID() {
		return false, nil
	}

	_, err := r.ConsoleClient.GetTemporaryCredential(ctx, credential.Status.ID, nil)
	if apierrors.IsNotFound(err) {
		return false, nil
	}

	return err == nil, err
}

func (r *TemporaryCredentialReconciler) handleDelete(ctx context.Context, credential *v1alpha1.TemporaryCredential) error {
	if !controllerutil.ContainsFinalizer(credential, TemporaryCredentialFinalizer) {
		return nil
	}

	if credential.Status.HasID() {
		_, err := r.ConsoleClient.GetTemporaryCredential(ctx, credential.Status.ID, nil)
		if err != nil && !apierrors.IsNotFound(err) {
			utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return err
		}
		if err == nil {
			if err := r.ConsoleClient.DeleteTemporaryCredential(ctx, credential.Status.GetID()); err != nil {
				utils.MarkCondition(credential.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return err
			}
		}
	}

	controllerutil.RemoveFinalizer(credential, TemporaryCredentialFinalizer)
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *TemporaryCredentialReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).                                                                 // Requirement for credentials implementation.
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(r.Client, new(v1alpha1.TemporaryCredentialList))). // Reconcile objects on credentials change.
		For(&v1alpha1.TemporaryCredential{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}
