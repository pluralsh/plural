package controller

import (
	"context"
	"fmt"

	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/plural"
	"github.com/samber/lo"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/utils"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
)

const ObserverFinalizer = "deployments.plural.sh/observer-protection"

// ObserverReconciler reconciles a Observer object
type ObserverReconciler struct {
	client.Client
	Scheme             *runtime.Scheme
	ConsoleClient      consoleclient.ConsoleClient
	CredentialsCache   credentials.NamespaceCredentialsCache
	HelmRepositoryAuth *HelmRepositoryAuth
}

//+kubebuilder:rbac:groups=deployments.plural.sh,resources=observers,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=observers/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=observers/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *ObserverReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	observer := &v1alpha1.Observer{}
	if err := r.Get(ctx, req.NamespacedName, observer); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, observer)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(observer.SetCondition, v1alpha1.ReadyConditionType, metav1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(observer, observer.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(observer.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	// Mark resource as not ready. This will be overridden in the end.
	utils.MarkCondition(observer.SetCondition, v1alpha1.ReadyConditionType, metav1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Handle proper resource deletion via finalizer
	result, err := r.addOrRemoveFinalizer(ctx, observer)
	if result != nil {
		return *result, err
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	// Get ObservabilityProvider SHA that can be saved back in the status to check for changes
	changed, sha, err := observer.Diff(utils.HashObject)
	if err != nil {
		logger.Error(err, "unable to calculate observer SHA")
		utils.MarkCondition(observer.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	// Sync ObservabilityProvider CRD with the Console API
	apiProvider, res, err := r.sync(ctx, observer, changed)
	if res != nil || err != nil {
		return common.HandleRequeue(res, err, observer.SetCondition)
	}

	observer.Status.ID = &apiProvider.ID
	observer.Status.SHA = &sha

	utils.MarkCondition(observer.SetCondition, v1alpha1.ReadyConditionType, metav1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
	utils.MarkCondition(observer.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")

	return observer.Spec.Reconciliation.Requeue(), reterr
}

func (r *ObserverReconciler) sync(
	ctx context.Context,
	observer *v1alpha1.Observer,
	changed bool,
) (*console.ObserverFragment, *ctrl.Result, error) {
	exists, err := r.ConsoleClient.IsObserverExists(ctx, observer.ObserverName())
	if err != nil {
		return nil, nil, err
	}

	// Read the Observer from Console API if it already exists and has not changed
	if exists && !changed {
		apiObserver, err := r.ConsoleClient.GetObserver(ctx, nil, lo.ToPtr(observer.ObserverName()))
		if err != nil {
			return nil, nil, err
		}

		return apiObserver, nil, nil
	}

	project, result, err := common.Project(ctx, r.Client, r.Scheme, observer)
	if result != nil || err != nil {
		return nil, result, err
	}

	target, actions, result, err := r.getAttributes(ctx, observer)
	if result != nil || err != nil {
		return nil, result, err
	}

	apiObserver, err := r.ConsoleClient.UpsertObserver(ctx, observer.Attributes(target, actions, project.Status.ID))
	return apiObserver, nil, err
}

func (r *ObserverReconciler) getAttributes(ctx context.Context, observer *v1alpha1.Observer) (target console.ObserverTargetAttributes, actions []*console.ObserverActionAttributes, result *ctrl.Result, err error) {
	target = console.ObserverTargetAttributes{
		Type:   lo.ToPtr(observer.Spec.Target.Type),
		Format: observer.Spec.Target.Format,
		Order:  observer.Spec.Target.Order,
	}
	if helm := observer.Spec.Target.Helm; helm != nil {
		var helmAuthAttr *console.HelmAuthAttributes
		helmAuthAttr, err = r.HelmRepositoryAuth.HelmAuthAttributes(ctx, observer.Namespace, helm.Provider, helm.Auth)
		if err != nil {
			if errors.IsNotFound(err) {
				return target, actions, lo.ToPtr(common.Wait()), err
			}

			return target, actions, nil, err
		}
		target.Helm = &console.ObserverHelmAttributes{
			URL:      helm.URL,
			Chart:    helm.Chart,
			Provider: helm.Provider,
			Auth:     helmAuthAttr,
		}
	}
	if git := observer.Spec.Target.Git; git != nil {
		gitRepo := &v1alpha1.GitRepository{}
		if err = r.Get(ctx, client.ObjectKey{Name: git.GitRepositoryRef.Name, Namespace: git.GitRepositoryRef.Namespace}, gitRepo); err != nil {
			if errors.IsNotFound(err) {
				return target, actions, lo.ToPtr(common.Wait()), err
			}

			return target, actions, nil, err
		}
		if !gitRepo.Status.HasID() {
			return target, actions, lo.ToPtr(common.Wait()), fmt.Errorf("repository is not ready")
		}
		repositoryID := gitRepo.Status.GetID()

		var filter *console.ObserverGitFilterAttributes
		if git.Filter != nil {
			filter = &console.ObserverGitFilterAttributes{Regex: git.Filter.Regex}
		}
		target.Git = &console.ObserverGitAttributes{
			RepositoryID: repositoryID,
			Type:         git.Type,
			Filter:       filter,
		}
	}

	if oci := observer.Spec.Target.OCI; oci != nil {
		var helmAuthAttr *console.HelmAuthAttributes
		helmAuthAttr, err = r.HelmRepositoryAuth.HelmAuthAttributes(ctx, observer.Namespace, oci.Provider, oci.Auth)
		if err != nil {
			if errors.IsNotFound(err) {
				return target, actions, lo.ToPtr(common.Wait()), err
			}

			return target, actions, nil, err
		}
		target.Oci = &console.ObserverOciAttributes{
			URL:      oci.URL,
			Provider: oci.Provider,
			Auth:     helmAuthAttr,
		}
	}

	if addon := observer.Spec.Target.AddOn; addon != nil {
		target.Addon = &console.ObserverAddonAttributes{
			Name:               addon.Name,
			KubernetesVersion:  addon.KubernetesVersion,
			KubernetesVersions: addon.KubernetesVersions,
		}
	}

	if addon := observer.Spec.Target.EksAddOn; addon != nil {
		target.EksAddon = &console.ObserverAddonAttributes{
			Name:               addon.Name,
			KubernetesVersion:  addon.KubernetesVersion,
			KubernetesVersions: addon.KubernetesVersions,
		}
	}

	if renovate := observer.Spec.Target.Renovate; renovate != nil {
		target.Renovate = &console.ObserverRenovateAttributes{
			IgnoreUnstable: renovate.IgnoreUnstable,
		}
	}

	if len(observer.Spec.Actions) > 0 {
		actions = make([]*console.ObserverActionAttributes, len(observer.Spec.Actions))
		for i, action := range observer.Spec.Actions {
			a := &console.ObserverActionAttributes{
				Type:          action.Type,
				Configuration: console.ObserverActionConfigurationAttributes{},
			}
			if pr := action.Configuration.Pr; pr != nil {
				prAction, result, err := r.prActionAttributes(ctx, pr)
				if result != nil || err != nil {
					return target, actions, result, err
				}
				a.Configuration.Pr = prAction
			}
			if p := action.Configuration.Pipeline; p != nil {
				pipeline := &v1alpha1.Pipeline{}
				if err = r.Get(ctx, client.ObjectKey{Name: p.PipelineRef.Name, Namespace: p.PipelineRef.Namespace}, pipeline); err != nil {
					if errors.IsNotFound(err) {
						return target, actions, lo.ToPtr(common.Wait()), err
					}

					return target, actions, nil, err
				}
				if !pipeline.Status.HasID() {
					return target, actions, lo.ToPtr(common.Wait()), fmt.Errorf("pipeline is not ready")
				}
				a.Configuration.Pipeline = &console.ObserverPipelineActionAttributes{
					PipelineID: pipeline.Status.GetID(),
				}
				a.Configuration.Pipeline.Context = "{}"
				if p.Context.Raw != nil {
					a.Configuration.Pipeline.Context = string(p.Context.Raw)
				}
			}

			if agent := action.Configuration.Agent; agent != nil {
				a.Configuration.Agent = &console.ObserverAgentActionAttributes{
					Runtime:    agent.Runtime,
					Prompt:     agent.Prompt,
					Repository: agent.Repository,
				}

				if agent.Cluster != nil {
					id, err := plural.Cache().GetClusterID(*agent.Cluster)
					if err != nil {
						return target, actions, lo.ToPtr(common.Wait()), err
					}
					a.Configuration.Agent.ClusterID = id
				}
			}

			actions[i] = a
		}
	}
	return target, actions, nil, err
}

func (r *ObserverReconciler) prActionAttributes(ctx context.Context, pr *v1alpha1.ObserverPrAction) (*console.ObserverPrActionAttributes, *ctrl.Result, error) {
	prAutomation := &v1alpha1.PrAutomation{}
	var prAutomationID *string
	if pr.PrAutomationRef != nil {
		isAi := pr.Ai != nil

		if err := r.Get(ctx, client.ObjectKey{Name: pr.PrAutomationRef.Name, Namespace: pr.PrAutomationRef.Namespace}, prAutomation); err != nil {
			if errors.IsNotFound(err) && isAi {
				return nil, lo.ToPtr(common.Wait()), err
			} else if !isAi {
				return nil, nil, err
			}
		}

		if !prAutomation.Status.HasID() && isAi {
			return nil, lo.ToPtr(common.Wait()), fmt.Errorf("pr automation is not ready")
		}
	}

	if prAutomation.Status.HasID() {
		prAutomationID = lo.ToPtr(prAutomation.Status.GetID())
	}

	result := &console.ObserverPrActionAttributes{
		AutomationID:   prAutomationID,
		Repository:     pr.Repository,
		Actor:          pr.Actor,
		BranchTemplate: pr.BranchTemplate,
	}

	if pr.Ai != nil {
		result.Ai = &console.ObserverPrAiActionAttributes{
			Enabled: pr.Ai.Enabled,
			Prompt:  pr.Ai.Prompt,
		}
	}

	result.Context = "{}"
	if pr.Context.Raw != nil {
		result.Context = string(pr.Context.Raw)
	}

	return result, nil, nil
}

func (r *ObserverReconciler) addOrRemoveFinalizer(ctx context.Context, observer *v1alpha1.Observer) (*ctrl.Result, error) {
	// If object is not being deleted and if it does not have our finalizer,
	// then lets add the finalizer. This is equivalent to registering our finalizer.
	if observer.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(observer, ObserverFinalizer) {
		controllerutil.AddFinalizer(observer, ObserverFinalizer)
		return nil, nil
	}

	// If object is being deleted cleanup and remove the finalizer.
	if !observer.DeletionTimestamp.IsZero() {
		// Remove from Console API if it exists
		exists, err := r.ConsoleClient.IsObserverExists(ctx, observer.ObserverName())
		if err != nil {
			return &ctrl.Result{}, err
		}

		if exists {
			if err := r.ConsoleClient.DeleteObserver(ctx, observer.Status.GetID()); err != nil {
				// if it fails to delete the external dependency here, return with error
				// so that it can be retried.
				utils.MarkCondition(observer.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return &ctrl.Result{}, err
			}

			// If deletion process started requeue so that we can make sure observability observer
			// has been deleted from Console API before removing the finalizer.
			return lo.ToPtr(common.WaitForResources()), nil
		}

		// Stop reconciliation as the item is being deleted
		controllerutil.RemoveFinalizer(observer, ObserverFinalizer)
		return &ctrl.Result{}, nil
	}

	return nil, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ObserverReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		For(&v1alpha1.Observer{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}
