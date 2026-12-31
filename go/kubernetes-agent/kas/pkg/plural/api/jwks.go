package api

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/plural/consolepb"
)

const (
	defaultJwksRefreshInterval = 5 * time.Minute
	// minJwksRefetchInterval bounds how often a jwt naming a key kas hasn't seen can force a refetch, so jwts with a made up
	// kid can't be used to flood console with requests.  A rotation publishes the next key a day before it signs, so
	// a key kas has never seen is a jwt which isn't console's far more often than a rotation.
	minJwksRefetchInterval = 30 * time.Second
	jwksFetchTimeout       = 5 * time.Second
	// jwksFailureBackoff is how long a failed fetch is remembered while there are no keys yet.
	jwksFailureBackoff = 5 * time.Second
)

var ErrUnknownKey = errors.New("no key published for the jwt's kid")

// JwksSource provides the public keys console signs its jwts with.
type JwksSource interface {
	// Key returns the key a kid names, refetching the keys once if it isn't one kas has.
	Key(ctx context.Context, kid string) (*rsa.PublicKey, error)
}

// GrpcJwksSource fetches console's JWKS over gRPC (plrl.PluralServer/GetJwks) and caches it.
type GrpcJwksSource struct {
	client  consolepb.PluralServerClient
	refresh time.Duration
	now     func() time.Time

	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	fetchedAt   time.Time
	lastAttempt time.Time
	lastErr     error
}

func NewGrpcJwksSource(conn grpc.ClientConnInterface, refresh time.Duration) *GrpcJwksSource {
	if refresh <= 0 {
		refresh = defaultJwksRefreshInterval
	}
	return &GrpcJwksSource{
		client:  consolepb.NewPluralServerClient(conn),
		refresh: refresh,
		now:     time.Now,
	}
}

func (s *GrpcJwksSource) Key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	fetched := !s.fetchedAt.IsZero()
	age := now.Sub(s.fetchedAt)

	// a known key is served from what was fetched, which is refreshed every so often so retired and revoked keys go
	if key, ok := s.keys[kid]; ok && age < s.refresh {
		return key, nil
	}

	// Attempts, failed ones included, are rate limited, so a stalled console delays at most one request per interval
	// instead of every request queueing behind a fresh call.
	sinceAttempt := now.Sub(s.lastAttempt)
	switch {
	case s.lastAttempt.IsZero():
	case fetched && sinceAttempt < minJwksRefetchInterval:
		return s.lookup(kid)
	case !fetched && sinceAttempt < jwksFailureBackoff:
		return nil, s.lastErr
	}
	s.lastAttempt = now

	ctx, cancel := context.WithTimeout(ctx, jwksFetchTimeout)
	defer cancel()
	resp, err := s.client.GetJwks(ctx, &consolepb.JwksRequest{})
	if err != nil {
		s.lastErr = err
		// keep serving the keys known if console is briefly unavailable
		if fetched {
			return s.lookup(kid)
		}
		return nil, err
	}

	keys, err := ParseJwks([]byte(resp.GetJwks()))
	if err != nil {
		s.lastErr = err
		return nil, err
	}
	s.keys = keys
	s.fetchedAt = s.now()
	s.lastErr = nil
	return s.lookup(kid)
}

func (s *GrpcJwksSource) lookup(kid string) (*rsa.PublicKey, error) {
	if key, ok := s.keys[kid]; ok {
		return key, nil
	}
	return nil, ErrUnknownKey
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// ParseJwks reads the RSA signing keys of a JWKS document by kid.  Keys of any other kind, and ones for another use or
// algorithm, are left out, so only what console could have signed with is trusted.
func ParseJwks(doc []byte) (map[string]*rsa.PublicKey, error) {
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(doc, &set); err != nil {
		return nil, fmt.Errorf("invalid jwks: %w", err)
	}

	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Kid == "" || (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != "RS256") {
			continue
		}

		n, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, fmt.Errorf("invalid modulus of key %s: %w", k.Kid, err)
		}
		e, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, fmt.Errorf("invalid exponent of key %s: %w", k.Kid, err)
		}

		exponent := new(big.Int).SetBytes(e)
		if !exponent.IsInt64() || exponent.Int64() < 3 {
			return nil, fmt.Errorf("invalid exponent of key %s", k.Kid)
		}
		modulus := new(big.Int).SetBytes(n)
		if modulus.BitLen() < 2048 {
			return nil, fmt.Errorf("key %s is too small", k.Kid)
		}
		keys[k.Kid] = &rsa.PublicKey{N: modulus, E: int(exponent.Int64())}
	}
	return keys, nil
}
