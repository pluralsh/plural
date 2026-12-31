package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
)

// the controller's own token is renewed, so a client which ForNamespace hands out for it has to keep asking for the
// current one rather than hold the one it was given
func TestForNamespaceKeepsRenewingTheControllersToken(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(server.Close)

	current := "first"
	var tokenMu sync.Mutex
	tokens := func(context.Context) (string, error) {
		tokenMu.Lock()
		defer tokenMu.Unlock()
		return current, nil
	}

	c := NewWithSource(server.URL, tokens, false, false).(*client)
	cache := credentials.FakeNamespaceCredentialsCache(nil)

	scoped, name, err := c.ForNamespace("some-namespace", cache)
	require.NoError(t, err)
	require.Equal(t, credentials.DefaultCredentialsKey, name)

	_, _ = scoped.GetServices()
	tokenMu.Lock()
	current = "second"
	tokenMu.Unlock()
	_, _ = scoped.GetServices()

	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, len(seen), 2)
	require.Contains(t, seen[0], "first")
	require.Contains(t, seen[len(seen)-1], "second")
}

// a namespace with credentials of its own presents the token in its secret, as it always has
func TestForNamespacePresentsANamespaceCredentialsToken(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(server.Close)

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	nc := &v1alpha1.NamespaceCredentials{
		ObjectMeta: metav1.ObjectMeta{Name: "gke-fleet"},
		Spec: v1alpha1.NamespaceCredentialsSpec{
			Namespaces: []string{"gke-fleet"},
			SecretRef:  &corev1.SecretReference{Name: "gke-fleet-sa-token", Namespace: "gke-fleet"},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "gke-fleet-sa-token", Namespace: "gke-fleet"},
		Data:       map[string][]byte{credentials.CredentialsSecretTokenKey: []byte("console-secret-token")},
	}
	cache := credentials.FakeNamespaceCredentialsCache(fake.NewClientBuilder().WithScheme(scheme).WithObjects(nc, secret).Build())
	_, err := cache.AddNamespaceCredentials(nc)
	require.NoError(t, err)

	c := NewWithSource(server.URL, func(context.Context) (string, error) { return "federated", nil }, false, false).(*client)

	scoped, name, err := c.ForNamespace("gke-fleet", cache)
	require.NoError(t, err)
	require.Equal(t, "gke-fleet", name)
	_, _ = scoped.GetServices()

	// and a namespace without any gets the controller's own
	scoped, name, err = c.ForNamespace("somewhere-else", cache)
	require.NoError(t, err)
	require.Equal(t, credentials.DefaultCredentialsKey, name)
	_, _ = scoped.GetServices()

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, seen, 2)
	require.Equal(t, "Token console-secret-token", seen[0])
	require.Equal(t, "Token federated", seen[1])
}

// the workers of a reconciler share its client, and each reconcile picks the credentials of its namespace, so what a
// reconcile sends must be what it picked and never what another reconcile picked meanwhile
func TestEachNamespacesClientKeepsItsOwnToken(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(server.Close)

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	builder := fake.NewClientBuilder().WithScheme(scheme)
	var ncs []*v1alpha1.NamespaceCredentials
	for _, name := range []string{"team-a", "team-b"} {
		nc := &v1alpha1.NamespaceCredentials{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: v1alpha1.NamespaceCredentialsSpec{
				Namespaces: []string{name},
				SecretRef:  &corev1.SecretReference{Name: name + "-token", Namespace: "creds"},
			},
		}
		ncs = append(ncs, nc)
		builder = builder.WithObjects(nc, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-token", Namespace: "creds"},
			Data:       map[string][]byte{credentials.CredentialsSecretTokenKey: []byte("console-" + name)},
		})
	}
	cache := credentials.FakeNamespaceCredentialsCache(builder.Build())
	for _, nc := range ncs {
		_, err := cache.AddNamespaceCredentials(nc)
		require.NoError(t, err)
	}

	// one client for all of them, as a reconciler has
	shared := NewWithSource(server.URL, func(context.Context) (string, error) { return "federated", nil }, false, false).(*client)

	// two reconciles which overlap: each picks, and then each calls
	a, _, err := shared.ForNamespace("team-a", cache)
	require.NoError(t, err)
	b, _, err := shared.ForNamespace("team-b", cache)
	require.NoError(t, err)
	other, _, err := shared.ForNamespace("somewhere-else", cache)
	require.NoError(t, err)

	_, _ = a.GetServices()
	_, _ = b.GetServices()
	_, _ = other.GetServices()
	_, _ = a.GetServices()

	mu.Lock()
	require.Equal(t, []string{"Token console-team-a", "Token console-team-b", "Token federated", "Token console-team-a"}, seen)
	mu.Unlock()

	// and the same with all of them at once, which the race detector checks
	var wg sync.WaitGroup
	for _, ns := range []string{"team-a", "team-b", "somewhere-else"} {
		for i := 0; i < 30; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				scoped, _, err := shared.ForNamespace(ns, cache)
				require.NoError(t, err)
				_, _ = scoped.GetServices()
			}()
		}
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	for _, token := range seen {
		require.Contains(t, []string{"Token console-team-a", "Token console-team-b", "Token federated"}, token)
	}
}
