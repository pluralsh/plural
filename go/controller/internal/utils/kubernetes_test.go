package utils_test

import (
	"context"
	"testing"

	"github.com/pluralsh/plural/go/controller/internal/utils"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestAddOwnerRefAnnotation(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	owner := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "owner-pod",
			Namespace: "default",
		},
	}

	object := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "owned-cm",
			Namespace: "default",
		},
	}

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(object).Build()

	err := utils.AddOwnerRefAnnotation(context.Background(), client, owner, object)
	assert.NoError(t, err)

	// Fetch updated object
	err = client.Get(context.Background(), types.NamespacedName{Name: object.Name, Namespace: object.Namespace}, object)
	assert.NoError(t, err)

	// Verify annotation
	assert.Equal(t, "/Pod/default/owner-pod", object.Annotations[utils.OwnerRefAnnotation])

	// Add another owner
	owner2 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "owner-pod-2",
			Namespace: "default",
		},
	}

	err = utils.AddOwnerRefAnnotation(context.Background(), client, owner2, object)
	assert.NoError(t, err)

	// Fetch updated object
	err = client.Get(context.Background(), types.NamespacedName{Name: object.Name, Namespace: object.Namespace}, object)
	assert.NoError(t, err)

	// Verify annotation contains both
	assert.Contains(t, object.Annotations[utils.OwnerRefAnnotation], "/Pod/default/owner-pod")
	assert.Contains(t, object.Annotations[utils.OwnerRefAnnotation], "/Pod/default/owner-pod-2")
}

func TestGetOwnerRefsAnnotationRequests(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	owner := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "owner-pod",
			Namespace: "default",
		},
	}

	object := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "owned-cm",
			Namespace: "default",
			Annotations: map[string]string{
				utils.OwnerRefAnnotation: "/Pod/default/owner-pod",
			},
		},
	}

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner, object).Build()

	requests := utils.GetOwnerRefsAnnotationRequests(context.Background(), client, object, &corev1.Pod{})

	assert.Len(t, requests, 1)
	assert.Equal(t, "owner-pod", requests[0].Name)
	assert.Equal(t, "default", requests[0].Namespace)
}

func TestGetOwnerRefsAnnotationRequests_MissingOwner(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	object := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "owned-cm",
			Namespace: "default",
			Annotations: map[string]string{
				utils.OwnerRefAnnotation: "/Pod/default/missing-pod",
			},
		},
	}

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(object).Build()

	requests := utils.GetOwnerRefsAnnotationRequests(context.Background(), client, object, &corev1.Pod{})

	assert.Len(t, requests, 0)
}

func TestResolveSecretNamespace(t *testing.T) {
	ref := func(ns string) *corev1.SecretReference { return &corev1.SecretReference{Name: "creds", Namespace: ns} }
	t.Cleanup(func() { utils.AllowCrossNamespaceSecrets(false) })

	t.Run("restricted by default", func(t *testing.T) {
		utils.AllowCrossNamespaceSecrets(false)

		ns, err := utils.ResolveSecretNamespace(ref("tenant-a"), "tenant-a", "spec.ref")
		assert.NoError(t, err)
		assert.Equal(t, "tenant-a", ns)

		ns, err = utils.ResolveSecretNamespace(ref(""), "tenant-a", "spec.ref")
		assert.NoError(t, err)
		assert.Equal(t, "tenant-a", ns, "an empty namespace means the owner's")

		_, err = utils.ResolveSecretNamespace(ref("tenant-b"), "tenant-a", "spec.helm.valuesFrom")
		var cross *utils.CrossNamespaceSecretError
		assert.ErrorAs(t, err, &cross)
		assert.Equal(t, "spec.helm.valuesFrom", cross.Field)
		assert.Contains(t, err.Error(), "tenant-b/creds")
		assert.Contains(t, err.Error(), "--allow-cross-namespace-secrets")
	})

	t.Run("allowed, the reference is returned as given", func(t *testing.T) {
		utils.AllowCrossNamespaceSecrets(true)

		ns, err := utils.ResolveSecretNamespace(ref("tenant-b"), "tenant-a", "spec.ref")
		assert.NoError(t, err)
		assert.Equal(t, "tenant-b", ns)

		ns, err = utils.ResolveSecretNamespace(ref(""), "tenant-a", "spec.ref")
		assert.NoError(t, err)
		assert.Equal(t, "", ns, "defaulting is left to the caller, as before")
	})

	t.Run("a cluster-scoped owner has no namespace to be confined to", func(t *testing.T) {
		utils.AllowCrossNamespaceSecrets(false)

		// eg a GitRepository or ScmConnection, whose references always have to name a namespace
		ns, err := utils.ResolveSecretNamespace(ref("default"), "", "spec.tokenSecretRef")
		assert.NoError(t, err)
		assert.Equal(t, "default", ns)

		ns, err = utils.ResolveSecretNamespace(ref(""), "", "spec.tokenSecretRef")
		assert.NoError(t, err)
		assert.Equal(t, "", ns)
	})

	t.Run("nil references are an error either way", func(t *testing.T) {
		for _, allow := range []bool{false, true} {
			utils.AllowCrossNamespaceSecrets(allow)
			_, err := utils.ResolveSecretNamespace(nil, "tenant-a", "spec.ref")
			assert.Error(t, err)
		}
	})
}

func TestGetSecretFrom(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	secret := func(ns string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: ns},
			Data:       map[string][]byte{"ns": []byte(ns)},
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret("tenant-a"), secret("tenant-b"), secret("default")).Build()
	t.Cleanup(func() { utils.AllowCrossNamespaceSecrets(false) })

	utils.AllowCrossNamespaceSecrets(false)
	got, err := utils.GetSecretFrom(context.Background(), c, &corev1.SecretReference{Name: "creds"}, "tenant-a", "spec.ref")
	assert.NoError(t, err)
	assert.Equal(t, "tenant-a", string(got.Data["ns"]), "an empty namespace reads the owner's, not `default`")

	_, err = utils.GetSecretFrom(context.Background(), c, &corev1.SecretReference{Name: "creds", Namespace: "tenant-b"}, "tenant-a", "spec.ref")
	assert.Error(t, err)

	utils.AllowCrossNamespaceSecrets(true)
	got, err = utils.GetSecretFrom(context.Background(), c, &corev1.SecretReference{Name: "creds", Namespace: "tenant-b"}, "tenant-a", "spec.ref")
	assert.NoError(t, err)
	assert.Equal(t, "tenant-b", string(got.Data["ns"]))

	got, err = utils.GetSecretFrom(context.Background(), c, &corev1.SecretReference{Name: "creds"}, "tenant-a", "spec.ref")
	assert.NoError(t, err)
	assert.Equal(t, "default", string(got.Data["ns"]), "the legacy fallback is kept while it's allowed")
}
