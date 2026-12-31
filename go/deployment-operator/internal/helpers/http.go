package helpers

import (
	"net/http"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
)

type AuthorizationTokenTransport struct {
	token     string
	transport http.RoundTripper
}

func (in *AuthorizationTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Token "+in.token)
	return in.transport.RoundTrip(req)
}

func NewAuthorizationTokenTransport(token string) http.RoundTripper {
	return &AuthorizationTokenTransport{token: token, transport: http.DefaultTransport}
}

// TokenSourceTransport authenticates every request with the current token of a source, so credentials which expire
// and are renewed (see the federation package) are always fresh.
type TokenSourceTransport struct {
	source    federation.TokenSource
	transport http.RoundTripper
}

func (in *TokenSourceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := in.source.Token(req.Context())
	if err != nil {
		return nil, err
	}

	// a round tripper must not modify the request it is given
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Token "+token)
	return in.transport.RoundTrip(req)
}

func NewTokenSourceTransport(source federation.TokenSource) http.RoundTripper {
	return &TokenSourceTransport{source: source, transport: http.DefaultTransport}
}

type AuthorizationBearerTransport struct {
	token     string
	transport http.RoundTripper
}

func (in *AuthorizationBearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+in.token)
	return in.transport.RoundTrip(req)
}

func NewAuthorizationBearerTransport(token string) http.RoundTripper {
	return &AuthorizationBearerTransport{token: token, transport: http.DefaultTransport}
}
