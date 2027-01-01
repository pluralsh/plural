package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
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
	// how long to wait after a failed renewal before trying again, while the current token still works
	renewalRetryDelay = 15 * time.Second
	// a token this close to expiring is renewed before it's handed out, as it might not outlive the request it's for
	minTokenLifetime = 30 * time.Second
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
// renews it at 80% of its lifetime. It is safe for concurrent use: callers share a single exchange, and only wait for it when
// there's no working token to use meanwhile.
type FederatedTokenSource struct {
	base     *url.URL
	insecure bool

	email   string
	subject SubjectTokenFunc
	client  *http.Client
	now     func() time.Time

	mu      sync.Mutex
	token   string
	renewAt time.Time
	expires time.Time
	pending *pendingExchange
}

// pendingExchange is an exchange in progress. Its result may only be read once done is closed.
type pendingExchange struct {
	done  chan struct{}
	token string
	err   error
}

// FederationOption configures a FederatedTokenSource.
type FederationOption func(*FederatedTokenSource)

// WithFederationHTTPClient sets the http client used for exchanges, and whose transport and timeout HTTPClient builds on, eg
// to trust a private CA.
func WithFederationHTTPClient(client *http.Client) FederationOption {
	return func(s *FederatedTokenSource) { s.client = client }
}

// WithInsecureHTTP allows a plain http console URL, which sends tokens unencrypted. Only use it on a network you trust, eg for
// the console's service within its own cluster. Loopback addresses don't need it.
func WithInsecureHTTP() FederationOption {
	return func(s *FederatedTokenSource) { s.insecure = true }
}

// NewFederatedTokenSource creates a source of tokens for the console user with `email`, given any of the console's URLs (the
// bare host or its `/gql` endpoint). It has to be https, unless it's a loopback address or WithInsecureHTTP is set. The user must have a FederatedCredential matching the tokens `subject` returns.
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

	switch {
	case base.Scheme == "https":
	case base.Scheme == "http" && (s.insecure || isLoopback(base.Hostname())):
	default:
		return nil, fmt.Errorf("invalid console url %q: it must use https, or WithInsecureHTTP to send tokens unencrypted", consoleURL)
	}
	return s, nil
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// NewFederatedClient creates a ConsoleClient authenticated by a FederatedCredential, see NewFederatedTokenSource.
func NewFederatedClient(consoleURL, email string, subject SubjectTokenFunc, opts ...FederationOption) (ConsoleClient, error) {
	source, err := NewFederatedTokenSource(consoleURL, email, subject, opts...)
	if err != nil {
		return nil, err
	}
	return New(source.HTTPClient(), source.base.JoinPath("gql").String(), nil), nil
}

// Token returns the current console token. One due for renewal is renewed in the background while it still works, so this only
// waits for an exchange, until ctx ends, when there's no token to use.
func (s *FederatedTokenSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	now := s.now()
	if s.token != "" && now.Before(s.renewAt) {
		defer s.mu.Unlock()
		return s.token, nil
	}

	if s.pending == nil {
		s.pending = &pendingExchange{done: make(chan struct{})}
		// detached from the caller, whose cancellation shouldn't fail everyone else waiting on it
		go s.renew(context.WithoutCancel(ctx), s.pending)
	}
	if s.token != "" && now.Before(s.expires.Add(-minTokenLifetime)) {
		defer s.mu.Unlock()
		return s.token, nil
	}
	pending := s.pending
	s.mu.Unlock()

	select {
	case <-pending.done:
		return pending.token, pending.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *FederatedTokenSource) renew(ctx context.Context, pending *pendingExchange) {
	ctx, cancel := context.WithTimeout(ctx, tokenExchangeTimeout)
	defer cancel()
	token, err := s.exchange(ctx)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	switch {
	case err == nil:
		lifetime := fallbackTokenLifetime
		if exp, ok := tokenExpiry(token); ok && exp.After(now) {
			lifetime = exp.Sub(now)
		}
		s.token, s.expires, s.renewAt = token, now.Add(lifetime), now.Add(lifetime*8/10)
	case s.token != "" && now.Before(s.expires):
		// a failed renewal isn't fatal while the current token still works, but don't retry it on every call, nor past its expiry
		token, err = s.token, nil
		s.renewAt = now.Add(renewalRetryDelay)
		if s.renewAt.After(s.expires) {
			s.renewAt = s.expires
		}
	}

	pending.token, pending.err = token, err
	s.pending = nil
	close(pending.done)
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
