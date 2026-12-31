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
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/samber/lo"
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
	NotificationSinkFinalizer = "deployments.plural.sh/notification-sink-protection"
)

// NotificationSinkReconciler reconciles a NotificationSink object
type NotificationSinkReconciler struct {
	client.Client
	ConsoleClient    consoleclient.ConsoleClient
	Scheme           *runtime.Scheme
	CredentialsCache credentials.NamespaceCredentialsCache
}

//+kubebuilder:rbac:groups=deployments.plural.sh,resources=notificationsinks,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=notificationsinks/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=notificationsinks/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *NotificationSinkReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	sink := &v1alpha1.NotificationSink{}
	if err := r.Get(ctx, req.NamespacedName, sink); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, sink)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(sink.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(sink, sink.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(sink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	if !sink.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, r.handleDelete(ctx, sink)
	}

	ro, err := r.isReadOnly(ctx, sink)
	if err != nil {
		utils.MarkCondition(sink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, fmt.Errorf("could not check if cluster is existing resource, got error: %+w", err)
	}
	if ro && !sink.Spec.Reconciliation.DriftDetect() {
		logger.V(9).Info("Notification Sink already exists in the API, running in read-only mode")
		utils.MarkReadOnly(sink)
		return r.handleExisting(ctx, sink)
	}

	// Mark resource as managed by this operator.
	utils.MarkCondition(sink.SetCondition, v1alpha1.ReadonlyConditionType, v1.ConditionFalse, v1alpha1.ReadonlyConditionReason, "")

	sha, err := utils.HashObject(sink.Spec)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Check if resource already exists in the API and only sync the ID
	exists, err := r.isAlreadyExists(ctx, sink)
	if err != nil {
		utils.MarkCondition(sink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}
	if !exists || !sink.Status.IsSHAEqual(sha) {
		attrs, err := genNotificationSinkAttr(sink)
		if err != nil {
			return common.HandleRequeue(nil, err, sink.SetCondition)
		}

		logger.Info("upsert notification sink", "name", sink.NotificationName())
		ns, err := r.ConsoleClient.UpsertNotificationSink(ctx, *attrs)
		if err != nil {
			utils.MarkCondition(sink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
		sink.Status.ID = lo.ToPtr(ns.ID)
		sink.Status.SHA = lo.ToPtr(sha)
		controllerutil.AddFinalizer(sink, NotificationSinkFinalizer)
	}

	utils.MarkCondition(sink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")
	utils.MarkCondition(sink.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")

	return sink.Spec.Reconciliation.Requeue(), nil
}

func (r *NotificationSinkReconciler) handleExisting(ctx context.Context, notificationSink *v1alpha1.NotificationSink) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("handle existing notification sink", "name", *notificationSink.Spec.Name)
	existing, err := r.ConsoleClient.GetNotificationSinkByName(ctx, *notificationSink.Spec.Name)
	if err != nil {
		if errors.IsNotFound(err) {
			notificationSink.Status.ID = nil
		}
		return common.HandleRequeue(nil, err, notificationSink.SetCondition)
	}

	notificationSink.Spec.Type = existing.Type
	notificationSink.Spec.Configuration = v1alpha1.SinkConfiguration{}
	if existing.Configuration.Slack != nil {
		notificationSink.Spec.Configuration.Slack = &v1alpha1.SinkURL{
			URL: existing.Configuration.Slack.URL,
		}
	}
	if existing.Configuration.Teams != nil {
		notificationSink.Spec.Configuration.Teams = &v1alpha1.SinkURL{
			URL: existing.Configuration.Teams.URL,
		}
	}
	notificationSink.Status.ID = &existing.ID
	if existing.NotificationBindings != nil {
		notificationSink.Spec.Bindings = make([]v1alpha1.Binding, 0)
	}
	for _, b := range existing.NotificationBindings {
		binding := v1alpha1.Binding{}
		if user := b.User; user != nil {
			binding.UserEmail = lo.ToPtr(user.Email)
		}
		if group := b.Group; group != nil {
			binding.GroupName = lo.ToPtr(group.Name)
		}
		notificationSink.Spec.Bindings = append(notificationSink.Spec.Bindings, binding)
	}
	utils.MarkCondition(notificationSink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")
	utils.MarkCondition(notificationSink.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")

	return notificationSink.Spec.Reconciliation.Requeue(), nil
}

func (r *NotificationSinkReconciler) isReadOnly(ctx context.Context, notificationSink *v1alpha1.NotificationSink) (bool, error) {
	if notificationSink.Status.HasReadonlyCondition() {
		return notificationSink.Status.IsReadonly(), nil
	}

	if controllerutil.ContainsFinalizer(notificationSink, NotificationSinkFinalizer) {
		return false, nil
	}

	if !notificationSink.Spec.HasName() {
		return false, nil
	}

	_, err := r.ConsoleClient.GetNotificationSinkByName(ctx, *notificationSink.Spec.Name)
	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}

	return true, nil
}

func (r *NotificationSinkReconciler) isAlreadyExists(ctx context.Context, notificationSink *v1alpha1.NotificationSink) (bool, error) {
	if !notificationSink.Status.HasID() {
		return false, nil
	}

	_, err := r.ConsoleClient.GetNotificationSink(ctx, notificationSink.Status.GetID())
	if err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}

	return true, nil
}

func (r *NotificationSinkReconciler) handleDelete(ctx context.Context, notificationSink *v1alpha1.NotificationSink) error {
	if controllerutil.ContainsFinalizer(notificationSink, NotificationSinkFinalizer) {
		if notificationSink.Status.GetID() != "" {
			existingNotificationSink, err := r.ConsoleClient.GetNotificationSink(ctx, notificationSink.Status.GetID())
			if err != nil && !errors.IsNotFound(err) {
				utils.MarkCondition(notificationSink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
				return err
			}
			if existingNotificationSink != nil {
				if err := r.ConsoleClient.DeleteNotificationSink(ctx, *notificationSink.Status.ID); err != nil {
					utils.MarkCondition(notificationSink.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
					return err
				}
			}
		}
		controllerutil.RemoveFinalizer(notificationSink, NotificationSinkFinalizer)
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *NotificationSinkReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).                                                              // Requirement for credentials implementation.
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(r.Client, new(v1alpha1.NotificationSinkList))). // Reconcile objects on credentials change.
		For(&v1alpha1.NotificationSink{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func genNotificationSinkAttr(notificationSink *v1alpha1.NotificationSink) (*console.NotificationSinkAttributes, error) {
	attr := console.NotificationSinkAttributes{
		Name:          notificationSink.NotificationName(),
		Type:          notificationSink.Spec.Type,
		Configuration: console.SinkConfigurationAttributes{},
	}

	if notificationSink.Spec.Configuration.Slack != nil {
		attr.Configuration.Slack = &console.URLSinkAttributes{
			URL: notificationSink.Spec.Configuration.Slack.URL,
		}
	}

	if notificationSink.Spec.Configuration.Teams != nil {
		attr.Configuration.Teams = &console.URLSinkAttributes{
			URL: notificationSink.Spec.Configuration.Teams.URL,
		}
	}

	if plrl := notificationSink.Spec.Configuration.Plural; plrl != nil {
		attr.Configuration.Plural = &console.PluralSinkAttributes{
			Priority: plrl.Priority,
			Urgent:   plrl.Urgent,
		}
	}

	if notificationSink.Spec.Type == console.SinkTypePlural {
		var err error

		attr.NotificationBindings, err = common.BindingsAttributes(notificationSink.Spec.Bindings)
		if err != nil {
			return nil, err
		}
	}
	return &attr, nil
}
