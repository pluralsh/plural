package utils

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/pluralsh/plural/go/polly/containers"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/log"
)

const OwnerRefAnnotation = "deployments.plural.sh/owner-ref"

func AddOwnerRefAnnotation(ctx context.Context, client ctrlruntimeclient.Client, owner, object ctrlruntimeclient.Object) error {
	objectAnnotations := object.GetAnnotations()
	if objectAnnotations == nil {
		objectAnnotations = map[string]string{}
	}

	objectOwnersAnnotation := objectAnnotations[OwnerRefAnnotation]
	objectOwners := containers.NewSet[string]()
	for _, s := range strings.Split(strings.ReplaceAll(objectOwnersAnnotation, " ", ""), ",") {
		if strings.Contains(s, "/") {
			objectOwners.Add(s)
		}
	}

	gvk, err := apiutil.GVKForObject(owner, client.Scheme())
	if err != nil {
		return fmt.Errorf("failed to get GVK for owner %s: %w", owner.GetName(), err)
	}

	ownerRef := fmt.Sprintf("%s/%s/%s/%s", gvk.Group, gvk.Kind, owner.GetNamespace(), owner.GetName())
	if !objectOwners.Has(ownerRef) {
		objectOwners.Add(ownerRef)
		objectAnnotations[OwnerRefAnnotation] = strings.Join(objectOwners.List(), ",")
		object.SetAnnotations(objectAnnotations)

		if err := TryToUpdate(ctx, client, object); err != nil {
			return err
		}
	}

	return nil
}

func GetOwnerRefsAnnotationRequests(ctx context.Context, c ctrlruntimeclient.Client, object, owner ctrlruntimeclient.Object) []reconcile.Request {
	requests := make([]reconcile.Request, 0)

	ownerGVK, err := apiutil.GVKForObject(owner, c.Scheme())
	if err != nil {
		return requests
	}

	objectAnnotations := object.GetAnnotations()
	if objectAnnotations == nil {
		return requests
	}

	resources, ok := object.GetAnnotations()[OwnerRefAnnotation]
	if !ok {
		return requests
	}

	for _, resource := range strings.Split(resources, ",") {
		parts := strings.Split(resource, "/")
		if len(parts) != 4 {
			continue // Skip if not in the expected format.
		}

		group, kind, namespace, name := parts[0], parts[1], parts[2], parts[3]

		if group != ownerGVK.Group || kind != ownerGVK.Kind {
			continue // Skip if group or kind don't match.
		}

		if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name, Namespace: namespace}, owner); err == nil {
			requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: namespace}})
		}
	}

	return requests
}

func OwnerRefAnnotationEventHandler[T ctrlruntimeclient.Object](c ctrlruntimeclient.Client, owner T) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object ctrlruntimeclient.Object) []reconcile.Request {
		ownerCopy, ok := owner.DeepCopyObject().(ctrlruntimeclient.Object)
		if !ok {
			return nil
		}

		return GetOwnerRefsAnnotationRequests(ctx, c, object, ownerCopy)
	})
}

func TryAddOwnerRef(ctx context.Context, client ctrlruntimeclient.Client, owner ctrlruntimeclient.Object, object ctrlruntimeclient.Object, scheme *runtime.Scheme) error {
	key := ctrlruntimeclient.ObjectKeyFromObject(object)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := client.Get(ctx, key, object); err != nil {
			return err
		}

		if owner.GetDeletionTimestamp() != nil || object.GetDeletionTimestamp() != nil {
			return nil
		}

		original := object.DeepCopyObject().(ctrlruntimeclient.Object)

		err := controllerutil.SetOwnerReference(owner, object, scheme)
		if err != nil {
			return err
		}

		if reflect.DeepEqual(original.GetOwnerReferences(), object.GetOwnerReferences()) {
			return nil
		}

		return client.Patch(ctx, object, ctrlruntimeclient.MergeFromWithOptions(original, ctrlruntimeclient.MergeFromWithOptimisticLock{}))
	})
}

func TryAddControllerRef(ctx context.Context, client ctrlruntimeclient.Client, owner ctrlruntimeclient.Object, controlled ctrlruntimeclient.Object, scheme *runtime.Scheme) error {
	key := ctrlruntimeclient.ObjectKeyFromObject(controlled)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := client.Get(ctx, key, controlled); err != nil {
			return err
		}

		if owner.GetDeletionTimestamp() != nil || controlled.GetDeletionTimestamp() != nil {
			return nil
		}

		original := controlled.DeepCopyObject().(ctrlruntimeclient.Object)

		err := controllerutil.SetControllerReference(owner, controlled, scheme)
		if err != nil {
			return err
		}

		if reflect.DeepEqual(original.GetOwnerReferences(), controlled.GetOwnerReferences()) {
			return nil
		}

		return client.Patch(ctx, controlled, ctrlruntimeclient.MergeFromWithOptions(original, ctrlruntimeclient.MergeFromWithOptimisticLock{}))
	})
}

// Patcher TODO ...
type Patcher[PatchObject ctrlruntimeclient.Object] func(object PatchObject, original PatchObject) (compare any, compareTo any)

// RemoveFinalizer removes the given finalizers from the object.
func RemoveFinalizer(obj metav1.Object, toRemove ...string) {
	set := sets.NewString(obj.GetFinalizers()...)
	set.Delete(toRemove...)
	obj.SetFinalizers(set.List())
}

func TryRemoveFinalizer(ctx context.Context, client ctrlruntimeclient.Client, obj ctrlruntimeclient.Object, finalizers ...string) error {
	key := ctrlruntimeclient.ObjectKeyFromObject(obj)

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		// fetch the current state of the object
		if err := client.Get(ctx, key, obj); err != nil {
			// finalizer removal normally happens during object cleanup, so if the object is gone already, that is absolutely fine
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}

		original := obj.DeepCopyObject().(ctrlruntimeclient.Object)

		// modify it
		previous := sets.NewString(obj.GetFinalizers()...)
		RemoveFinalizer(obj, finalizers...)
		current := sets.NewString(obj.GetFinalizers()...)

		// save some work
		if previous.Equal(current) {
			return nil
		}

		// update the object
		return client.Patch(ctx, obj, ctrlruntimeclient.MergeFromWithOptions(original, ctrlruntimeclient.MergeFromWithOptimisticLock{}))
	})

	if err != nil {
		kind := obj.GetObjectKind().GroupVersionKind().Kind
		return fmt.Errorf("failed to remove finalizers %v from %s %s: %w", finalizers, kind, key, err)
	}

	return nil
}

// AddFinalizer will add the given finalizer to the object. It uses a StringSet to avoid duplicates.
func AddFinalizer(obj metav1.Object, finalizers ...string) {
	set := sets.NewString(obj.GetFinalizers()...)
	set.Insert(finalizers...)
	obj.SetFinalizers(set.List())
}

var allowCrossNamespaceSecrets atomic.Bool

// AllowCrossNamespaceSecrets sets whether a resource may reference a Secret outside its own namespace.  It's off by
// default, so a controller shared between namespaces can't be used to read another namespace's secrets with the
// controller's own privileges.
func AllowCrossNamespaceSecrets(allow bool) { allowCrossNamespaceSecrets.Store(allow) }

// CrossNamespaceSecretError is returned when a reference names a Secret in a namespace its owner isn't allowed to read.
type CrossNamespaceSecretError struct {
	Field     string
	Name      string
	Namespace string
	Owner     string
}

func (e *CrossNamespaceSecretError) Error() string {
	return fmt.Sprintf(
		"%s references secret %s/%s outside of its own namespace %q, cross-namespace secret references are restricted (set --allow-cross-namespace-secrets to allow them)",
		e.Field, e.Namespace, e.Name, e.Owner)
}

// ResolveSecretNamespace returns the namespace a Secret reference on a resource in ownerNamespace is read from.
//
// While cross-namespace references are restricted that's always the owner's namespace: an empty namespace means "the
// same namespace as the owner", and naming any other one is a *CrossNamespaceSecretError.  When they're allowed the
// reference's namespace is returned as given, leaving defaulting to the caller as it always has.
//
// An owner without a namespace is cluster-scoped, so there's no namespace for it to be confined to and its references
// always have to name one.  Those resources can only be created by someone with cluster wide access, so they're not
// what this protects against, and they're returned as given too.
func ResolveSecretNamespace(ref *corev1.SecretReference, ownerNamespace, field string) (string, error) {
	if ref == nil {
		return "", fmt.Errorf("%s: secret reference is nil", field)
	}
	if allowCrossNamespaceSecrets.Load() || ownerNamespace == "" {
		return ref.Namespace, nil
	}

	switch ref.Namespace {
	case "", ownerNamespace:
		return ownerNamespace, nil
	default:
		return "", &CrossNamespaceSecretError{Field: field, Name: ref.Name, Namespace: ref.Namespace, Owner: ownerNamespace}
	}
}

// GetSecretFrom reads the Secret a resource in ownerNamespace references, enforcing the cross-namespace restriction.
func GetSecretFrom(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.SecretReference, ownerNamespace, field string) (*corev1.Secret, error) {
	namespace, err := ResolveSecretNamespace(ref, ownerNamespace, field)
	if err != nil {
		return nil, err
	}

	return GetSecret(ctx, client, &corev1.SecretReference{Name: ref.Name, Namespace: namespace})
}

func GetSecret(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.SecretReference) (*corev1.Secret, error) {
	namespace := "default"
	if ref == nil {
		return nil, fmt.Errorf("secret reference is nil")
	}
	if ref.Namespace != "" {
		namespace = ref.Namespace
	}

	secret := &corev1.Secret{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: namespace}, secret); err != nil {
		return nil, err
	}

	return secret, nil
}

func GetCluster(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.ObjectReference) (*v1alpha1.Cluster, error) {
	cluster := &v1alpha1.Cluster{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ref.Namespace}, cluster); err != nil {
		return nil, err
	}

	return cluster, nil
}

func GetSentinel(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.ObjectReference) (*v1alpha1.Sentinel, error) {
	sentinel := &v1alpha1.Sentinel{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ref.Namespace}, sentinel); err != nil {
		return nil, err
	}

	return sentinel, nil
}

func GetServiceDeployment(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.ObjectReference) (*v1alpha1.ServiceDeployment, error) {
	service := &v1alpha1.ServiceDeployment{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ref.Namespace}, service); err != nil {
		return nil, err
	}

	return service, nil
}

func GetPrAutomation(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.ObjectReference) (*v1alpha1.PrAutomation, error) {
	prAutomation := &v1alpha1.PrAutomation{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ref.Namespace}, prAutomation); err != nil {
		return nil, err
	}

	return prAutomation, nil
}

func GetScmConnection(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.ObjectReference) (*v1alpha1.ScmConnection, error) {
	connection := &v1alpha1.ScmConnection{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ref.Namespace}, connection); err != nil {
		return nil, err
	}

	return connection, nil
}

func GetNotificationSink(ctx context.Context, client ctrlruntimeclient.Client, ref *corev1.ObjectReference) (*v1alpha1.NotificationSink, error) {
	sink := &v1alpha1.NotificationSink{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ref.Namespace}, sink); err != nil {
		return nil, err
	}

	return sink, nil
}

func GetConfigMapData(ctx context.Context, client ctrlruntimeclient.Client, namespace string, ref *corev1.ConfigMapKeySelector) (string, error) {
	configMap := &corev1.ConfigMap{}
	if err := client.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: namespace}, configMap); err != nil {
		return "", err
	}

	if configMap.Data != nil {
		return configMap.Data[ref.Key], nil
	}

	return "", nil
}

func MarkCondition(set func(condition metav1.Condition), conditionType v1alpha1.ConditionType, conditionStatus metav1.ConditionStatus, conditionReason v1alpha1.ConditionReason, message string) {
	set(metav1.Condition{
		Type:    conditionType.String(),
		Status:  conditionStatus,
		Reason:  conditionReason.String(),
		Message: message,
	})
}

func MarkTrue(set func(metav1.Condition), conditionType v1alpha1.ConditionType, conditionReason v1alpha1.ConditionReason, message string) {
	MarkCondition(set, conditionType, metav1.ConditionTrue, conditionReason, message)
}

func MarkFalse(set func(metav1.Condition), conditionType v1alpha1.ConditionType, conditionReason v1alpha1.ConditionReason, message string) {
	MarkCondition(set, conditionType, metav1.ConditionFalse, conditionReason, message)
}

func SyncCondition(set func(condition metav1.Condition), conditionType, status, reason, message *string) {
	condition := metav1.Condition{}

	if status != nil {
		switch strings.ToLower(*status) {
		case "true":
			condition.Status = metav1.ConditionTrue
		case "false":
			condition.Status = metav1.ConditionFalse
		default:
			condition.Status = metav1.ConditionUnknown
		}
	}

	if reason != nil {
		condition.Reason = *reason
	} else if conditionType != nil {
		condition.Reason = *conditionType
	}

	if conditionType != nil {
		condition.Type = *conditionType
	}

	if message != nil {
		condition.Message = *message
	}

	set(condition)
}

func TryToUpdate(ctx context.Context, client ctrlruntimeclient.Client, object ctrlruntimeclient.Object) error {
	key := ctrlruntimeclient.ObjectKeyFromObject(object)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		original := object.DeepCopyObject().(ctrlruntimeclient.Object)
		if err := client.Get(ctx, key, object); err != nil {
			return fmt.Errorf("could not fetch current %s/%s state, got error: %w", object.GetName(), object.GetNamespace(), err)
		}

		if reflect.DeepEqual(object, original) {
			return nil
		}

		return client.Patch(ctx, original, ctrlruntimeclient.MergeFrom(object))
	})
}

func TryRemoveOwnerRef(ctx context.Context, client ctrlruntimeclient.Client, owner ctrlruntimeclient.Object, controlled ctrlruntimeclient.Object, scheme *runtime.Scheme) error {
	if has, err := controllerutil.HasOwnerReference(controlled.GetOwnerReferences(), owner, scheme); !has || err != nil {
		klog.V(log.LogLevelDebug).InfoS("owner reference not found, skipping removal", "owner", owner.GetName(), "controlled", controlled.GetName(), "has", has, "err", err)
		return err
	}

	key := ctrlruntimeclient.ObjectKeyFromObject(controlled)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := client.Get(ctx, key, controlled); err != nil {
			return err
		}

		if owner.GetDeletionTimestamp() != nil || controlled.GetDeletionTimestamp() != nil {
			return nil
		}

		original := controlled.DeepCopyObject().(ctrlruntimeclient.Object)

		if err := controllerutil.RemoveOwnerReference(owner, controlled, scheme); err != nil {
			return fmt.Errorf("failed to remove owner reference: %w", err)
		}

		if reflect.DeepEqual(original.GetOwnerReferences(), controlled.GetOwnerReferences()) {
			return nil
		}

		klog.V(log.LogLevelDebug).InfoS("removing owner reference", "owner", owner.GetName(), "controlled", controlled.GetName())
		return client.Patch(ctx, controlled, ctrlruntimeclient.MergeFromWithOptions(original, ctrlruntimeclient.MergeFromWithOptimisticLock{}))
	})
}

// RemoveOwnerRefsByGVK removes all owner references matching the specified API version and Kind from the object.
// This modifies the object in-place without patching. The caller is responsible for persisting the changes.
// This is useful for cleanup when migrating away from owner references for a specific resource type.
func RemoveOwnerRefsByGVK(obj ctrlruntimeclient.Object, apiVersion, kind string) bool {
	if obj.GetDeletionTimestamp() != nil {
		return false
	}

	ownerRefs := obj.GetOwnerReferences()
	if len(ownerRefs) == 0 {
		return false
	}

	newOwnerRefs := make([]metav1.OwnerReference, 0, len(ownerRefs))

	// Filter out owner references matching the specified API version and Kind
	for _, ref := range ownerRefs {
		if ref.APIVersion == apiVersion && ref.Kind == kind {
			klog.V(log.LogLevelDebug).InfoS("removing owner reference by GVK", "object", obj.GetName(), "kind", ref.Kind, "name", ref.Name)
			continue
		}
		newOwnerRefs = append(newOwnerRefs, ref)
	}

	// If no changes, return false
	if len(newOwnerRefs) == len(ownerRefs) {
		return false
	}

	obj.SetOwnerReferences(newOwnerRefs)
	klog.V(log.LogLevelDebug).InfoS("removed owner references by GVK", "object", obj.GetName(), "removed", len(ownerRefs)-len(newOwnerRefs))
	return true
}
