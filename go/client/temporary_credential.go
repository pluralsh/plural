package client

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gqlgo/gqlgenc/clientv2"
)

const (
	// DefaultTemporaryCredentialPollInterval is how often a request is checked for approval unless WithPollInterval is set.
	DefaultTemporaryCredentialPollInterval = 2 * time.Minute

	// an approval lapses an hour after it's given, so polling any slower risks missing it
	maxTemporaryCredentialPollInterval = 30 * time.Minute
	// how many checks in a row may fail, on a console being restarted say, before giving up on a request
	maxTemporaryCredentialPollFailures = 5
	temporaryCredentialCancelTimeout   = 10 * time.Second
)

var (
	// ErrTemporaryCredentialNeedsSudo means the credential can only be activated by a person who has just logged in again. Set
	// sudoRequired to false on the TemporaryCredential to use it from a client.
	ErrTemporaryCredentialNeedsSudo = errors.New("the temporary credential requires sudo mode, so only a person can activate it in the console")
	// ErrTemporaryCredentialDenied means an approver denied the request.
	ErrTemporaryCredentialDenied = errors.New("the temporary credential request was denied")
	// ErrTemporaryCredentialCancelled means the request was cancelled, by a person or by a change to the credential.
	ErrTemporaryCredentialCancelled = errors.New("the temporary credential request was cancelled")
	// ErrTemporaryCredentialExpired means the request wasn't approved in time, or its approval lapsed before it was used.
	ErrTemporaryCredentialExpired = errors.New("the temporary credential request expired")
)

// ActivatedTemporaryCredential is the result of RequestTemporaryCredential.
type ActivatedTemporaryCredential struct {
	// Token is accepted only by KAS, and only for the cluster it was requested on.
	Token string
	// ExpiresAt is when Token stops working. It can't be renewed, only requested again.
	ExpiresAt time.Time
	ClusterID string
	RequestID string
}

type temporaryCredentialConfig struct {
	interval  time.Duration
	reason    string
	onRequest func(*TemporaryCredentialRequestFragment)
}

// TemporaryCredentialOption configures RequestTemporaryCredential.
type TemporaryCredentialOption func(*temporaryCredentialConfig)

// WithPollInterval sets how often to check whether the request was approved, up to 30m. It defaults to
// DefaultTemporaryCredentialPollInterval.
func WithPollInterval(interval time.Duration) TemporaryCredentialOption {
	return func(c *temporaryCredentialConfig) { c.interval = interval }
}

// WithReason sets the reason approvers see on the request.
func WithReason(reason string) TemporaryCredentialOption {
	return func(c *temporaryCredentialConfig) { c.reason = reason }
}

// WithOnRequest sets a function called once with the new request, before waiting on it. Use it to tell approvers about it, see
// TemporaryCredentialApprovalURL.
func WithOnRequest(fn func(*TemporaryCredentialRequestFragment)) TemporaryCredentialOption {
	return func(c *temporaryCredentialConfig) { c.onRequest = fn }
}

// TemporaryCredentialApprovalURL is the page where approvers respond to a request, given any of the console's URLs (the bare
// host or its `/gql` endpoint).
func TemporaryCredentialApprovalURL(consoleURL string, request *TemporaryCredentialRequestFragment) string {
	base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(consoleURL, "/"), "/gql"), "/")
	return base + "/temporary-credentials/" + url.PathEscape(request.ExternalID)
}

// RequestTemporaryCredential requests the temporary credential called `name` on the cluster with handle `cluster`, waits for it
// to be approved, then activates it and returns its token.
//
// It blocks until the request is approved, denied, cancelled or expires (after a day), or ctx ends, so give ctx a deadline to
// wait for less. If it stops waiting on a request that's still open it cancels it, so nobody approves one that isn't used.
//
// `console` must be authenticated as a user who can request the credential and read the cluster, and the credential must not
// require sudo mode. If its token has scopes, they must include temporary_credential.write and cluster.read. The wait can outlast a short lived token, so use a client that renews its own, like NewFederatedClient's.
func RequestTemporaryCredential(ctx context.Context, console ConsoleClient, name, cluster string, opts ...TemporaryCredentialOption) (*ActivatedTemporaryCredential, error) {
	cfg := temporaryCredentialConfig{interval: DefaultTemporaryCredentialPollInterval}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.interval <= 0 || cfg.interval > maxTemporaryCredentialPollInterval {
		return nil, fmt.Errorf("invalid poll interval %s: it must be positive and at most %s", cfg.interval, maxTemporaryCredentialPollInterval)
	}

	request, err := createTemporaryCredentialRequest(ctx, console, name, cluster, cfg.reason)
	if err != nil {
		return nil, err
	}
	if cfg.onRequest != nil {
		cfg.onRequest(request)
	}

	if err := waitForTemporaryCredential(ctx, console, request.ID, cfg.interval); err != nil {
		if !isTemporaryCredentialClosed(err) {
			cancelTemporaryCredentialRequest(ctx, console, request.ID)
		}
		return nil, fmt.Errorf("temporary credential %q: %w", name, err)
	}

	// never retried: a request is only activated once, even if its response is lost
	resp, err := console.FetchTemporaryCredential(ctx, request.ID)
	if err != nil {
		// don't leave an approval nobody is waiting on open to be activated
		cancelTemporaryCredentialRequest(ctx, console, request.ID)
		return nil, fmt.Errorf("could not activate temporary credential %q: %w", name, err)
	}
	return toActivatedTemporaryCredential(name, resp.GetFetchTemporaryCredential())
}

func createTemporaryCredentialRequest(ctx context.Context, console ConsoleClient, name, cluster, reason string) (*TemporaryCredentialRequestFragment, error) {
	found, err := console.GetTemporaryCredentialTinyByName(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("could not find temporary credential %q: %w", name, err)
	}
	credential := found.GetTemporaryCredential()
	if credential == nil {
		return nil, fmt.Errorf("could not find temporary credential %q", name)
	}
	if credential.SudoRequired {
		// it could be approved, but never activated, so don't bother anyone with it
		return nil, fmt.Errorf("temporary credential %q: %w", name, ErrTemporaryCredentialNeedsSudo)
	}

	target, err := console.GetClusterIDForTemporaryCredential(ctx, cluster)
	if err != nil {
		return nil, fmt.Errorf("could not find cluster %q: %w", cluster, err)
	}
	if target.GetCluster() == nil {
		return nil, fmt.Errorf("could not find cluster %q", cluster)
	}

	attributes := TemporaryCredentialRequestAttributes{CredentialID: credential.ID, ClusterID: &target.GetCluster().ID}
	if reason != "" {
		attributes.Reason = &reason
	}
	created, err := console.CreateTemporaryCredentialRequest(ctx, attributes)
	if err != nil {
		return nil, fmt.Errorf("could not request temporary credential %q: %w", name, err)
	}
	if created.GetCreateTemporaryCredentialRequest() == nil {
		return nil, fmt.Errorf("could not request temporary credential %q: console returned no request", name)
	}
	return created.GetCreateTemporaryCredentialRequest(), nil
}

// waitForTemporaryCredential returns nil once the request is approved.
func waitForTemporaryCredential(ctx context.Context, console ConsoleClient, id string, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	failures := 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}

		resp, err := console.GetTemporaryCredentialRequest(ctx, id)
		if err != nil {
			failures++
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isGraphQLError(err) || failures >= maxTemporaryCredentialPollFailures {
				return fmt.Errorf("could not check the request: %w", err)
			}
			continue
		}
		failures = 0

		approved, err := temporaryCredentialApproved(resp.GetTemporaryCredentialRequest())
		if approved || err != nil {
			return err
		}
	}
}

func temporaryCredentialApproved(request *TemporaryCredentialRequestFragment) (bool, error) {
	if request == nil {
		return false, errors.New("console returned no request")
	}

	switch request.Status {
	case TemporaryCredentialRequestStatusDenied:
		return false, ErrTemporaryCredentialDenied
	case TemporaryCredentialRequestStatusCancelled:
		return false, ErrTemporaryCredentialCancelled
	case TemporaryCredentialRequestStatusPending, TemporaryCredentialRequestStatusApproved:
		if request.Expired {
			return false, ErrTemporaryCredentialExpired
		}
		return request.Status == TemporaryCredentialRequestStatusApproved, nil
	default:
		return false, fmt.Errorf("the request is unexpectedly %s", strings.ToLower(string(request.Status)))
	}
}

func isTemporaryCredentialClosed(err error) bool {
	return errors.Is(err, ErrTemporaryCredentialDenied) || errors.Is(err, ErrTemporaryCredentialCancelled) || errors.Is(err, ErrTemporaryCredentialExpired)
}

// cancelTemporaryCredentialRequest is best effort: a request that can't be cancelled lapses by itself.
func cancelTemporaryCredentialRequest(ctx context.Context, console ConsoleClient, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), temporaryCredentialCancelTimeout)
	defer cancel()
	_, _ = console.CancelTemporaryCredentialRequest(ctx, id)
}

func toActivatedTemporaryCredential(name string, fetched *FetchTemporaryCredential_FetchTemporaryCredential) (*ActivatedTemporaryCredential, error) {
	if fetched == nil || fetched.Token == nil || *fetched.Token == "" {
		return nil, fmt.Errorf("console returned no token for temporary credential %q", name)
	}
	expiresAt, err := time.Parse(time.RFC3339, fetched.ExpiresAt)
	if err != nil {
		return nil, fmt.Errorf("console returned an invalid expiry for temporary credential %q: %w", name, err)
	}

	token := &ActivatedTemporaryCredential{Token: *fetched.Token, ExpiresAt: expiresAt, RequestID: fetched.Request.ID}
	if fetched.Request.ClusterID != nil {
		token.ClusterID = *fetched.Request.ClusterID
	}
	return token, nil
}

// isGraphQLError reports whether the console answered with an error, which asking again won't change, rather than failing to.
func isGraphQLError(err error) bool {
	var response *clientv2.ErrorResponse
	return errors.As(err, &response) && response.NetworkError == nil && response.GqlErrors != nil
}
