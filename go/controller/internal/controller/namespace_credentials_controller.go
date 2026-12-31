package controller

import (
	"context"

	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/federation"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

const (
	NamespaceCredentialsFinalizer = "deployments.plural.sh/namespace-credentials-protection"
)

// NamespaceCredentialsReconciler reconciles a v1alpha1.NamespaceCredentials object.
// Implements reconcile.Reconciler and types.Controller
type NamespaceCredentialsReconciler struct {
	client.Client
	ConsoleClient    consoleclient.ConsoleClient
	Scheme           *runtime.Scheme
	CredentialsCache credentials.NamespaceCredentialsCache
}

// +kubebuilder:rbac:groups=deployments.plural.sh,resources=namespacecredentialss,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=namespacecredentialss/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=namespacecredentialss/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=federatedcredentials,verbs=get;list;watch;create;update;patch;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to sync v1alpha1.NamespaceCredentials
// with a global credentials map that will be later used by other reconcilers.
func (r *NamespaceCredentialsReconciler) Reconcile(ctx context.Context, req reconcile.Request) (_ reconcile.Result, reterr error) {
	logger := log.FromContext(ctx)

	nc := new(v1alpha1.NamespaceCredentials)
	if err := r.Get(ctx, req.NamespacedName, nc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, nc)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(nc.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// If the object is not being deleted and if it does not have our finalizer, then lets add the finalizer.
	// This is equivalent to registering our finalizer.
	if nc.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(nc, NamespaceCredentialsFinalizer) {
		controllerutil.AddFinalizer(nc, NamespaceCredentialsFinalizer)
	}

	// If the object is being deleted, cleanup, remove the finalizer and stop reconciliation.
	if !nc.DeletionTimestamp.IsZero() {
		r.CredentialsCache.RemoveNamespaceCredentials(nc)
		controllerutil.RemoveFinalizer(nc, NamespaceCredentialsFinalizer)
		return ctrl.Result{}, nil
	}

	// Federation is a credential saying the controller's service account may act as the user, made here and owned by this
	// resource so it goes with it.  A token in a secret is used as it is, and needs none.
	if nc.Spec.Federation != nil && r.CredentialsCache.CanFederate() {
		if err := r.materializeFederatedCredential(ctx, nc); err != nil {
			return common.HandleRequeue(nil, err, nc.SetCondition)
		}
	}

	// Try to add namespace credentials to cache.
	token, err := r.CredentialsCache.AddNamespaceCredentials(nc)
	if err != nil {
		return common.HandleRequeue(nil, err, nc.SetCondition)
	}
	if token != "" {
		nc.Status.TokenSHA = lo.ToPtr(utils.HashString(token))
	} else {
		nc.Status.TokenSHA = nil
	}

	utils.MarkTrue(nc.SetCondition, v1alpha1.SynchronizedConditionType, v1alpha1.SynchronizedConditionReason, "")
	utils.MarkCondition(nc.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
	return nc.Spec.Reconciliation.Requeue(), nil
}

// FederatedCredentialName is the name of the FederatedCredential a NamespaceCredentials makes of its federation.
func FederatedCredentialName(nc *v1alpha1.NamespaceCredentials) string {
	return "namespacecredentials-" + nc.Name
}

// materializeFederatedCredential makes the FederatedCredential a NamespaceCredentials' federation is, owned by it.  The
// FederatedCredential's own reconciler takes it from there, to the console.
func (r *NamespaceCredentialsReconciler) materializeFederatedCredential(ctx context.Context, nc *v1alpha1.NamespaceCredentials) error {
	credential := &v1alpha1.FederatedCredential{ObjectMeta: v1.ObjectMeta{Name: FederatedCredentialName(nc)}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, credential, func() error {
		credential.Spec.User = nc.Spec.Federation.User
		credential.Spec.Aud = federation.Audience
		credential.Spec.Scopes = nc.Spec.Federation.Scopes
		kubernetes := nc.Spec.Federation.Kubernetes
		credential.Spec.Kubernetes = &kubernetes
		credential.Spec.Reconciliation = nc.Spec.Reconciliation
		return controllerutil.SetControllerReference(nc, credential, r.Scheme)
	})
	return err
}

// SetupWithManager is responsible for initializing new reconciler within provided ctrl.Manager.
func (r *NamespaceCredentialsReconciler) SetupWithManager(mgr ctrl.Manager) error {
	mgr.GetLogger().Info("Starting reconciler", "reconciler", "namespacecredentials_reconciler")
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Watches(&corev1.Secret{}, utils.OwnerRefAnnotationEventHandler(r.Client, new(v1alpha1.NamespaceCredentials))).
		Owns(&v1alpha1.FederatedCredential{}).
		For(&v1alpha1.NamespaceCredentials{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}
