package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/federation"
)

func federatedNamespaceCredentials() *v1alpha1.NamespaceCredentials {
	return &v1alpha1.NamespaceCredentials{
		ObjectMeta: metav1.ObjectMeta{Name: "team-a", UID: "nc-uid"},
		Spec: v1alpha1.NamespaceCredentialsSpec{
			Namespaces: []string{"team-a"},
			Federation: &v1alpha1.NamespaceCredentialsFederation{
				User:   "team-a@example.com",
				Scopes: []string{"cluster.read"},
				Kubernetes: v1alpha1.FederatedCredentialKubernetes{
					Cluster:        "mgmt",
					Namespace:      "plrl-console",
					ServiceAccount: "controller",
				},
			},
		},
	}
}

func TestNamespaceCredentialsMaterializeAFederatedCredential(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &NamespaceCredentialsReconciler{Client: c, Scheme: scheme}
	nc := federatedNamespaceCredentials()

	require.NoError(t, r.materializeFederatedCredential(ctx, nc))

	got := &v1alpha1.FederatedCredential{}
	require.NoError(t, c.Get(ctx, client.ObjectKey{Name: FederatedCredentialName(nc)}, got))
	require.Equal(t, "namespacecredentials-team-a", got.Name)
	require.Equal(t, "team-a@example.com", got.Spec.User)
	require.Equal(t, federation.Audience, got.Spec.Aud)
	require.Equal(t, []string{"cluster.read"}, got.Spec.Scopes)
	require.Empty(t, got.Spec.Issuer)
	require.Equal(t, "plrl-console", got.Spec.Kubernetes.Namespace)
	require.Equal(t, "controller", got.Spec.Kubernetes.ServiceAccount)
	require.Equal(t, "mgmt", got.Spec.Kubernetes.Cluster)

	// owned, so it goes with the NamespaceCredentials
	require.Len(t, got.OwnerReferences, 1)
	require.Equal(t, "NamespaceCredentials", got.OwnerReferences[0].Kind)
	require.Equal(t, nc.Name, got.OwnerReferences[0].Name)

	// and follows it
	nc.Spec.Federation.User = "team-b@example.com"
	nc.Spec.Federation.Scopes = nil
	require.NoError(t, r.materializeFederatedCredential(ctx, nc))
	require.NoError(t, c.Get(ctx, client.ObjectKey{Name: FederatedCredentialName(nc)}, got))
	require.Equal(t, "team-b@example.com", got.Spec.User)
	require.Empty(t, got.Spec.Scopes)

	list := &v1alpha1.FederatedCredentialList{}
	require.NoError(t, c.List(ctx, list))
	require.Len(t, list.Items, 1)
}
