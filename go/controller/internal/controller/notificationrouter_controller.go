/*
Copyright 2023.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"

	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/plural"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/pluralsh/plural/go/polly/containers"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

const (
	NotificationRouterFinalizer = "deployments.plural.sh/notification-router-protection"
	deploymentsPluralAPIGroup   = "deployments.plural.sh"
)

// NotificationRouterReconciler reconciles a NotificationRouter object
type NotificationRouterReconciler struct {
	client.Client
	ConsoleClient    consoleclient.ConsoleClient
	Scheme           *runtime.Scheme
	CredentialsCache credentials.NamespaceCredentialsCache
}

//+kubebuilder:rbac:groups=deployments.plural.sh,resources=notificationrouters,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=notificationrouters/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=notificationrouters/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *NotificationRouterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	router := &v1alpha1.NotificationRouter{}
	if err := r.Get(ctx, req.NamespacedName, router); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, router)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(router.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(router, router.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(router.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	if !router.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, r.handleDelete(ctx, router)
	}

	// Mark resource as managed by this operator.
	utils.MarkCondition(router.SetCondition, v1alpha1.ReadonlyConditionType, v1.ConditionFalse, v1alpha1.ReadonlyConditionReason, "")
	attr, res, err := r.genNotificationRouterAttr(ctx, router)
	if res != nil || err != nil {
		return common.HandleRequeue(res, err, router.SetCondition)
	}

	sha, err := utils.HashObject(attr)
	if err != nil {
		return ctrl.Result{}, err
	}

	if !router.Status.IsSHAEqual(sha) {
		ns, err := r.ConsoleClient.UpsertNotificationRouter(ctx, *attr)
		if err != nil {
			utils.MarkCondition(router.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
		router.Status.ID = lo.ToPtr(ns.ID)
		router.Status.SHA = lo.ToPtr(sha)
		controllerutil.AddFinalizer(router, NotificationRouterFinalizer)
	}

	utils.MarkCondition(router.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")
	utils.MarkCondition(router.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")

	return router.Spec.Reconciliation.Requeue(), nil
}

func (r *NotificationRouterReconciler) genNotificationRouterAttr(ctx context.Context, router *v1alpha1.NotificationRouter) (*console.NotificationRouterAttributes, *ctrl.Result, error) {
	attr := &console.NotificationRouterAttributes{
		Name: router.NotificationName(),
	}
	events := containers.NewSet[string]()
	for _, event := range router.Spec.Events {
		events.Add(event)
	}
	attr.Events = events.List()

	if len(router.Spec.Filters) > 0 {
		attr.Filters = []*console.RouterFilterAttributes{}
	}
	if len(router.Spec.Sinks) > 0 {
		attr.RouterSinks = []*console.RouterSinkAttributes{}
	}
	for _, filter := range router.Spec.Filters {
		clusterID, err := r.getClusterID(ctx, filter.ClusterRef, filter.Cluster)
		if err != nil {
			return nil, nil, err
		}
		serviceID, err := r.getServiceID(ctx, filter.ServiceRef)
		if err != nil {
			return nil, nil, err
		}
		pipelineID, err := r.getPipelineID(ctx, filter.PipelineRef)
		if err != nil {
			return nil, nil, err
		}
		attr.Filters = append(attr.Filters, &console.RouterFilterAttributes{
			Regex:      filter.Regex,
			ServiceID:  serviceID,
			ClusterID:  clusterID,
			PipelineID: pipelineID,
		})
	}
	for _, sink := range router.Spec.Sinks {
		notifSink, err := utils.GetNotificationSink(ctx, r.Client, &sink)
		if err != nil {
			return nil, nil, err
		}

		if !notifSink.Status.HasID() {
			return nil, lo.ToPtr(common.Wait()), nil
		}

		attr.RouterSinks = append(attr.RouterSinks, &console.RouterSinkAttributes{SinkID: *notifSink.Status.ID})
	}

	return attr, nil, nil
}

func (r *NotificationRouterReconciler) getClusterID(ctx context.Context, obj *corev1.ObjectReference, handle *string) (*string, error) {
	if obj == nil {
		return nil, nil
	}

	if handle != nil {
		id, err := plural.Cache().GetClusterID(lo.FromPtr(handle))
		if err != nil {
			return nil, err
		}
		return id, nil
	}

	cluster := &v1alpha1.Cluster{}
	if err := r.Get(ctx, client.ObjectKey{Name: obj.Name, Namespace: obj.Namespace}, cluster); err != nil {
		return nil, err
	}
	if !cluster.Status.HasID() {
		return nil, errors.NewNotFound(schema.GroupResource{Resource: "Cluster", Group: deploymentsPluralAPIGroup}, obj.Name)
	}
	return cluster.Status.ID, nil
}

func (r *NotificationRouterReconciler) getServiceID(ctx context.Context, objRef *corev1.ObjectReference) (*string, error) {
	if objRef == nil {
		return nil, nil
	}
	resource := &v1alpha1.ServiceDeployment{}
	if err := r.Get(ctx, client.ObjectKey{Name: objRef.Name, Namespace: objRef.Namespace}, resource); err != nil {
		return nil, err
	}
	if !resource.Status.HasID() {
		return nil, errors.NewNotFound(schema.GroupResource{Resource: "ServiceDeployment", Group: "deployments.plural.sh"}, objRef.Name)
	}
	return resource.Status.ID, nil
}

func (r *NotificationRouterReconciler) getPipelineID(ctx context.Context, objRef *corev1.ObjectReference) (*string, error) {
	if objRef == nil {
		return nil, nil
	}
	resource := &v1alpha1.Pipeline{}
	if err := r.Get(ctx, client.ObjectKey{Name: objRef.Name, Namespace: objRef.Namespace}, resource); err != nil {
		return nil, err
	}
	if !resource.Status.HasID() {
		return nil, errors.NewNotFound(schema.GroupResource{Resource: "Pipeline", Group: deploymentsPluralAPIGroup}, objRef.Name)
	}
	return resource.Status.ID, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *NotificationRouterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).                                                                // Requirement for credentials implementation.
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(r.Client, new(v1alpha1.NotificationRouterList))). // Reconcile objects on credentials change.
		For(&v1alpha1.NotificationRouter{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func (r *NotificationRouterReconciler) handleDelete(ctx context.Context, router *v1alpha1.NotificationRouter) error {
	logger := log.FromContext(ctx)
	if controllerutil.ContainsFinalizer(router, NotificationRouterFinalizer) {
		logger.Info("try to delete notification router")
		if router.Status.GetID() != "" {
			existingNotificationSink, err := r.ConsoleClient.GetNotificationRouter(ctx, router.Status.GetID())
			if err != nil && !errors.IsNotFound(err) {
				utils.MarkCondition(router.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return err
			}
			if existingNotificationSink != nil {
				if err := r.ConsoleClient.DeleteNotificationRouter(ctx, *router.Status.ID); err != nil {
					utils.MarkCondition(router.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
					return err
				}
			}
		}
		controllerutil.RemoveFinalizer(router, NotificationRouterFinalizer)
	}
	return nil
}
