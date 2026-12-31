package credentials

import (
	"context"
	"fmt"

	pollyhttp "github.com/pluralsh/plural/go/polly/http"

	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/pluralsh/plural/go/controller/internal/utils"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
)

const (
	CredentialsSecretTokenKey = "token"
	DefaultCredentialsKey     = ""
)

// FederatedTokens gives the token source for acting as a console user with the controller's own service account token
// (see the federation package), or nil when the controller isn't federated.
type FederatedTokens func(email string) pollyhttp.TokenSource

type NamespaceCredentialsCache interface {
	// CanFederate is whether a NamespaceCredentials can authenticate its namespaces by federation, which takes the
	// controller being federated itself.
	CanFederate() bool
	Init() error
	Wipe()
	Reset() error
	AddNamespaceCredentials(nc *v1alpha1.NamespaceCredentials) (string, error)
	RemoveNamespaceCredentials(nc *v1alpha1.NamespaceCredentials)
	GetNamespaceCredentials(namespace string) NamespaceCredentials
}

func NewNamespaceCredentialsCache(defaultConsoleTokens pollyhttp.TokenSource, federated FederatedTokens, scheme *runtime.Scheme) (NamespaceCredentialsCache, error) {
	c, err := client.New(config.GetConfigOrDie(), client.Options{Scheme: scheme})
	if err != nil {
		return nil, err
	}

	cache := &namespaceCredentialsCache{
		cache:                cmap.New[NamespaceCredentials](),
		ctx:                  context.Background(),
		client:               c,
		scheme:               scheme,
		defaultConsoleTokens: defaultConsoleTokens,
		federated:            federated,
	}

	if err = cache.Init(); err != nil {
		return nil, err
	}

	return cache, nil
}

type namespaceCredentialsCache struct {
	cache  cmap.ConcurrentMap[string, NamespaceCredentials]
	ctx    context.Context
	client client.Client
	scheme *runtime.Scheme
	// the controller's own credentials, which may be renewed, so they are read whenever they are used
	defaultConsoleTokens pollyhttp.TokenSource
	federated            FederatedTokens
}

func (in *namespaceCredentialsCache) CanFederate() bool { return in.federated != nil }

func (in *namespaceCredentialsCache) Init() error {
	list := new(v1alpha1.NamespaceCredentialsList)
	if err := in.client.List(in.ctx, list); err != nil {
		return fmt.Errorf("could not list NamespaceCredentials: %w", err)
	}

	for _, nc := range list.Items {
		// Ignore errors during init. These are used in the controller to add them to NamespaceCredentials conditions.
		_, _ = in.AddNamespaceCredentials(&nc)
	}

	return nil
}

func (in *namespaceCredentialsCache) Wipe() {
	in.cache.Clear()
}

func (in *namespaceCredentialsCache) Reset() error {
	in.Wipe()
	return in.Init()
}

// AddNamespaceCredentials registers custom namespace credentials.
// Even if errors occur while reading token, namespaces will be registered as ones using custom credentials.
func (in *namespaceCredentialsCache) AddNamespaceCredentials(namespaceCredentials *v1alpha1.NamespaceCredentials) (string, error) {
	token, source, err := in.credentialsFor(namespaceCredentials)
	for _, namespace := range namespaceCredentials.Spec.Namespaces {
		nc, ok := in.cache.Get(namespace)
		if ok && nc.NamespaceCredentials != namespaceCredentials.Name {
			klog.Warningf("found conflicting credentials for %s namespace: %s and %s",
				namespace, nc.NamespaceCredentials, namespaceCredentials.Name)
		}
		in.cache.Set(namespace, NamespaceCredentials{
			NamespaceCredentials: namespaceCredentials.Name,
			Token:                token,
			Source:               source,
			Err:                  err,
		})
	}
	return token, err
}

// credentialsFor is how a NamespaceCredentials authenticates, by exactly one of two ways.  A token in a secret is used as
// it is, it is never exchanged and federation has no part in it.  Federation is the controller's own service account
// token exchanged for the user's, with no token to keep.
func (in *namespaceCredentialsCache) credentialsFor(nc *v1alpha1.NamespaceCredentials) (string, pollyhttp.TokenSource, error) {
	switch {
	case nc.Spec.SecretRef != nil && nc.Spec.Federation != nil:
		return "", nil, fmt.Errorf("set secretRef or federation, not both")
	case nc.Spec.SecretRef != nil:
		token, err := in.getNamespaceCredentialsToken(nc)
		return token, nil, err
	case nc.Spec.Federation != nil:
		var source pollyhttp.TokenSource
		if in.federated != nil {
			source = in.federated(nc.Spec.Federation.User)
		}
		if source == nil {
			return "", nil, fmt.Errorf("federation needs the controller to be federated itself, give it a federation token file")
		}
		return "", source, nil
	default:
		return "", nil, fmt.Errorf("set secretRef or federation")
	}
}

func (in *namespaceCredentialsCache) getNamespaceCredentialsToken(nc *v1alpha1.NamespaceCredentials) (string, error) {
	secret := &corev1.Secret{}
	if err := in.client.Get(in.ctx, types.NamespacedName{Name: nc.Spec.SecretRef.Name, Namespace: nc.Spec.SecretRef.Namespace}, secret); err != nil {
		return "", fmt.Errorf("failed to get secret: %w", err)
	}

	// Remove existing owner references from configuration secrets.
	// It's for the backward compatibility.
	if err := controllerutil.RemoveOwnerReference(nc, secret, in.scheme); err != nil {
		log.FromContext(in.ctx).V(5).Info(err.Error())
	}
	if err := utils.AddOwnerRefAnnotation(in.ctx, in.client, nc, secret); err != nil {
		return "", err
	}

	token, ok := secret.Data[CredentialsSecretTokenKey]
	if !ok {
		return "", fmt.Errorf("did not found %s data in a secret", CredentialsSecretTokenKey)
	}

	return string(token), nil
}

func (in *namespaceCredentialsCache) RemoveNamespaceCredentials(namespaceCredentials *v1alpha1.NamespaceCredentials) {
	for _, namespace := range namespaceCredentials.Spec.Namespaces {
		in.cache.Remove(namespace)
	}
}

func (in *namespaceCredentialsCache) GetNamespaceCredentials(namespace string) NamespaceCredentials {
	if nc, ok := in.cache.Get(namespace); ok {
		return nc
	}

	token, err := in.defaultConsoleTokens(in.ctx)
	return NamespaceCredentials{Token: token, NamespaceCredentials: DefaultCredentialsKey, Err: err}
}

type NamespaceCredentials struct {
	// NamespaceCredentials resource name for this namespace.
	NamespaceCredentials string

	// Token that controllers should use when reconciling objects from this namespace, when Source is nil.
	Token string

	// Source gives the current token of credentials which are renewed, by federation. It takes precedence over Token.
	Source pollyhttp.TokenSource

	// Err stores error that may occur while reading credentials for this namespace.
	Err error
}
