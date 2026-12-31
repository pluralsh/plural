package client

import (
	"fmt"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/polly/http"
)

// ForNamespace is the client for a namespace's credentials, which is a client of its own.  The workers of a reconciler
// share the client it was built with, so picking credentials by replacing it meant what one reconcile picked for its
// namespace could be replaced by what another picked meanwhile, and its requests carried that one's token.
func (c *client) ForNamespace(namespace string, credentialsCache credentials.NamespaceCredentialsCache) (ConsoleClient, string, error) {
	nc := credentialsCache.GetNamespaceCredentials(namespace)
	if nc.Err != nil {
		return nil, nc.NamespaceCredentials, fmt.Errorf("cannot use %s namespace credentials, got error: %s", nc.NamespaceCredentials, nc.Err.Error())
	}

	scoped := &client{
		ctx:                   c.ctx,
		url:                   c.url,
		insecureSkipTLSVerify: c.insecureSkipTLSVerify,
		defaultClient:         c.defaultClient,
	}

	switch {
	// The controller's own credentials are renewed (see the federation package), so a namespace which uses them gets the
	// client which asks for the current token on every request.  A client built from the token read here would hold that
	// one token after it expires, and every call through it would be unauthenticated.
	case nc.NamespaceCredentials == credentials.DefaultCredentialsKey && c.defaultClient != nil:
		scoped.consoleClient = c.defaultClient
	// credentials which are renewed ask for the current token on every request
	case nc.Source != nil:
		scoped.consoleClient = console.New(http.NewHttpClientWithSource(nc.Source, c.insecureSkipTLSVerify), c.url, nil)
	default:
		scoped.consoleClient = console.New(http.NewHttpClient(nc.Token, c.insecureSkipTLSVerify), c.url, nil)
	}

	return scoped, nc.NamespaceCredentials, nil
}
