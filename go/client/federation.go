package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	tokenExchangePath     = "/v1/token/exchange"
	tokenExchangeTimeout  = 30 * time.Second
	tokenExchangeMaxBytes = 1 << 20
	// used when the expiry of the console's token can't be read
	fallbackTokenLifetime = 10 * time.Minute
)

// SubjectTokenFunc yields the OIDC token of the external identity to exchange. It is called again for every exchange, so it
// should return a fresh token rather than one captured at startup.
type SubjectTokenFunc func(ctx context.Context) (string, error)

// SubjectTokenFile reads the OIDC token from a file each time it is needed, which suits kubernetes projected service account
// tokens and anything else rotated in place.
func SubjectTokenFile(path string) SubjectTokenFunc {
	return func(context.Context) (string, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("could not read the oidc token: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
}

// FederatedTokenSource exchanges an external OIDC token for a short lived console token through a FederatedCredential, and
// renews it at 80% of its lifetime. It is safe for concurrent use.
type FederatedTokenSource struct {
	base    *url.URL
	email   string
	subject SubjectTokenFunc
	client  *http.Client
	now     func() time.Time

	mu      sync.Mutex
	token   string
	renewAt time.Time
	expires time.Time
}

// FederationOption configures a FederatedTokenSource.
type FederationOption func(*FederatedTokenSource)

// WithFederationHTTPClient sets the http client used for exchanges, and whose transport and timeout HTTPClient builds on, eg
// to trust a private CA.
func WithFederationHTTPClient(client *http.Client) FederationOption {
	return func(s *FederatedTokenSource) { s.client = client }
}

// NewFederatedTokenSource creates a source of tokens for the console user with `email`, given any of the console's URLs (the
// bare host or its `/gql` endpoint). The user must have a FederatedCredential matching the tokens `subject` returns.
func NewFederatedTokenSource(consoleURL, email string, subject SubjectTokenFunc, opts ...FederationOption) (*FederatedTokenSource, error) {
	base, err := url.Parse(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(consoleURL, "/"), "/gql"), "/"))
	if err != nil {
		return nil, fmt.Errorf("invalid console url: %w", err)
	}
	if base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("invalid console url %q: it needs a scheme and host", consoleURL)
	}

	s := &FederatedTokenSource{
		base:    base,
		email:   email,
		subject: subject,
		client:  &http.Client{Timeout: tokenExchangeTimeout},
		now:     time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

// NewFederatedClient creates a ConsoleClient authenticated by a FederatedCredential, see NewFederatedTokenSource.
func NewFederatedClient(consoleURL, email string, subject SubjectTokenFunc, opts ...FederationOption) (ConsoleClient, error) {
	source, err := NewFederatedTokenSource(consoleURL, email, subject, opts...)
	if err != nil {
		return nil, err
	}
	return New(source.HTTPClient(), source.base.JoinPath("gql").String(), nil), nil
}

// Token returns the current console token, exchanging for a new one when it is due for renewal.
func (s *FederatedTokenSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.token != "" && s.now().Before(s.renewAt) {
		return s.token, nil
	}

	token, err := s.exchange(ctx)
	if err != nil {
		// a failed renewal isn't fatal while the current token is still valid
		if s.token != "" && s.now().Before(s.expires) {
			return s.token, nil
		}
		return "", err
	}

	now := s.now()
	lifetime := fallbackTokenLifetime
	if exp, ok := tokenExpiry(token); ok && exp.After(now) {
		lifetime = exp.Sub(now)
	}
	s.token, s.expires, s.renewAt = token, now.Add(lifetime), now.Add(lifetime*8/10)
	return token, nil
}

// HTTPClient returns an http client which authenticates its requests to the console, for the REST API or a ConsoleClient of
// your own. Requests to any other host, redirects included, are sent without the token.
func (s *FederatedTokenSource) HTTPClient() *http.Client {
	client := *s.client
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = &federatedTransport{source: s, next: next}
	return &client
}

type federatedTransport struct {
	source *FederatedTokenSource
	next   http.RoundTripper
}

func (t *federatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != t.source.base.Scheme || req.URL.Host != t.source.base.Host {
		return t.next.RoundTrip(req)
	}

	token, err := t.source.Token(req.Context())
	if err != nil {
		// a round tripper has to close the body, even on errors
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}

	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return t.next.RoundTrip(req)
}

func (s *FederatedTokenSource) exchange(ctx context.Context) (string, error) {
	subject, err := s.subject(ctx)
	if err != nil {
		return "", err
	}

	body, err := json.Marshal(map[string]string{"email": s.email, "jwt": subject})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base.JoinPath(tokenExchangePath).String(), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	// never follow a redirect, it would hand the identity's token to wherever it points
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not exchange the oidc token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, tokenExchangeMaxBytes))
	if err != nil {
		return "", fmt.Errorf("could not read the token exchange response: %w", err)
	}

	var res struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	decodeErr := json.Unmarshal(data, &res)
	if resp.StatusCode != http.StatusOK {
		if res.Error == "" {
			res.Error = sanitizedResponseMessage
		}
		return "", fmt.Errorf("console refused the oidc token (%d): %s", resp.StatusCode, res.Error)
	}
	if decodeErr != nil || res.AccessToken == "" {
		return "", fmt.Errorf("console returned no token")
	}
	return res.AccessToken, nil
}

// tokenExpiry reads a jwt's exp claim without verifying it, only to know when to renew a token the console just issued.
func tokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}

	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}
