package credentials

import (
	"context"
	"testing"

	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	pollyhttp "github.com/pluralsh/plural/go/polly/http"
)

func newCache(t *testing.T, federated FederatedTokens, secrets ...*corev1.Secret) *namespaceCredentialsCache {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	builder := fake.NewClientBuilder().WithScheme(scheme)
	for _, s := range secrets {
		builder = builder.WithObjects(s)
	}
	return &namespaceCredentialsCache{
		cache:                cmap.New[NamespaceCredentials](),
		ctx:                  context.Background(),
		client:               builder.Build(),
		scheme:               scheme,
		defaultConsoleTokens: func(context.Context) (string, error) { return "default", nil },
		federated:            federated,
	}
}

func tokenSecret(token string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "team-a", Namespace: "creds"},
		Data:       map[string][]byte{CredentialsSecretTokenKey: []byte(token)},
	}
}

func credentialsFor(secret bool, email string) *v1alpha1.NamespaceCredentials {
	nc := &v1alpha1.NamespaceCredentials{
		ObjectMeta: metav1.ObjectMeta{Name: "team-a"},
		Spec:       v1alpha1.NamespaceCredentialsSpec{Namespaces: []string{"team-a"}},
	}
	if secret {
		nc.Spec.SecretRef = &corev1.SecretReference{Name: "team-a", Namespace: "creds"}
	}
	if email != "" {
		nc.Spec.Federation = &v1alpha1.NamespaceCredentialsFederation{User: email}
	}
	return nc
}

func federatedAs(token string, err error) FederatedTokens {
	return func(string) pollyhttp.TokenSource {
		return func(context.Context) (string, error) { return token, err }
	}
}

func TestNamespaceCredentialsAuthenticate(t *testing.T) {
	ctx := context.Background()

	t.Run("a token secret is used as it is, whether or not the controller can federate", func(t *testing.T) {
		for _, federated := range []FederatedTokens{nil, federatedAs("federated", nil)} {
			c := newCache(t, federated, tokenSecret("static"))
			_, err := c.AddNamespaceCredentials(credentialsFor(true, ""))
			require.NoError(t, err)

			got := c.GetNamespaceCredentials("team-a")
			require.NoError(t, got.Err)
			require.Equal(t, "static", got.Token)
			require.Nil(t, got.Source, "a token is never exchanged")
		}
	})

	t.Run("a token which can't be read is an error, not a fall back to federation", func(t *testing.T) {
		c := newCache(t, federatedAs("federated", nil))
		_, err := c.AddNamespaceCredentials(credentialsFor(true, ""))
		require.Error(t, err)
		got := c.GetNamespaceCredentials("team-a")
		require.Error(t, got.Err)
		require.Nil(t, got.Source)
	})

	t.Run("federation exchanges the controller's token, and holds none", func(t *testing.T) {
		c := newCache(t, federatedAs("federated", nil))
		_, err := c.AddNamespaceCredentials(credentialsFor(false, "team-a@example.com"))
		require.NoError(t, err)

		got := c.GetNamespaceCredentials("team-a")
		require.NoError(t, got.Err)
		require.Empty(t, got.Token)
		token, err := got.Source(ctx)
		require.NoError(t, err)
		require.Equal(t, "federated", token)
	})

	t.Run("federation without a federated controller is an error, never a token", func(t *testing.T) {
		c := newCache(t, nil, tokenSecret("static"))
		_, err := c.AddNamespaceCredentials(credentialsFor(false, "team-a@example.com"))
		require.Error(t, err)
		got := c.GetNamespaceCredentials("team-a")
		require.Error(t, got.Err)
		require.Empty(t, got.Token)
	})

	t.Run("exactly one of them", func(t *testing.T) {
		c := newCache(t, federatedAs("federated", nil), tokenSecret("static"))
		_, err := c.AddNamespaceCredentials(credentialsFor(true, "team-a@example.com"))
		require.Error(t, err)
		_, err = c.AddNamespaceCredentials(credentialsFor(false, ""))
		require.Error(t, err)
	})
}
