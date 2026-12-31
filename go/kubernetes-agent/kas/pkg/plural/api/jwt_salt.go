package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/plural/consolepb"
)

const (
	// SaltClaim and SaltTimestampClaim are claims every user jwt console mints carries, see Console.JWT.Salt in console.
	SaltClaim          = "plrl.salt"
	SaltTimestampClaim = "plrl.ts"

	// SaltMaxAge is the longest lifetime of a user jwt console mints. A salt claim is only accepted for a timestamp
	// at most this old, on a jwt expiring at most this long after it, matching Console.JWT.Salt.
	SaltMaxAge = 24 * time.Hour
	// saltClockSkew is the clock drift tolerated between console and kas.
	saltClockSkew = 5 * time.Minute

	defaultSaltRefreshInterval = 5 * time.Minute
	// minSaltRefetchInterval bounds how often a salt mismatch can force a refetch, so jwts with a bad claim
	// can't be used to flood console with salt requests.
	minSaltRefetchInterval = 30 * time.Second
	saltFetchTimeout       = 5 * time.Second
	// saltFailureBackoff is how long a failed fetch is remembered while there's no salt yet. Until it passes,
	// requests fail fast instead of each waiting on console again.
	saltFailureBackoff = 5 * time.Second
)

var ErrInvalidSalt = errors.New("jwt is missing a valid " + SaltClaim + " claim")

// SaltSource provides the salt console mixes into user jwts. An empty salt means console has none configured.
type SaltSource interface {
	// Salt returns the current salt. If force is set, a cached salt older than minSaltRefetchInterval is refetched.
	Salt(ctx context.Context, force bool) (string, error)
}

// SaltClaimValue is the expected `plrl.salt` claim of a jwt for userID minted at unix time ts:
// lowercase hex sha256("{userID}:{ts}:{salt}").
func SaltClaimValue(userID string, ts int64, salt string) string {
	sum := sha256.Sum256([]byte(userID + ":" + strconv.FormatInt(ts, 10) + ":" + salt))
	return hex.EncodeToString(sum[:])
}

// SaltClaims are the claims of a jwt VerifySaltClaim checks.
type SaltClaims struct {
	UserID string
	// Timestamp is the `plrl.ts` claim, the unix time the jwt was minted at.
	Timestamp int64
	// ExpiresAt is the jwt's `exp`, if it has one.
	ExpiresAt *time.Time
	// Salt is the `plrl.salt` claim.
	Salt string
}

// VerifySaltClaim checks the salt claim against the salt from source, refetching the salt once on a mismatch in case
// the cached one is stale. The timestamp must be recent and the jwt can't outlive it by more than SaltMaxAge, so
// claims lifted from a leaked jwt can't be used to forge longer lived ones.
func VerifySaltClaim(ctx context.Context, source SaltSource, claims SaltClaims, now time.Time) error {
	if source == nil {
		return nil
	}
	for _, force := range []bool{false, true} {
		salt, err := source.Salt(ctx, force)
		if err != nil {
			return err
		}
		if salt == "" {
			return nil
		}
		if !saltTimestampFresh(claims, now) {
			return ErrInvalidSalt
		}
		expected := SaltClaimValue(claims.UserID, claims.Timestamp, salt)
		if subtle.ConstantTimeCompare([]byte(expected), []byte(claims.Salt)) == 1 {
			return nil
		}
	}
	return ErrInvalidSalt
}

func saltTimestampFresh(claims SaltClaims, now time.Time) bool {
	if claims.Timestamp <= 0 {
		return false
	}
	ts := time.Unix(claims.Timestamp, 0)
	switch {
	case ts.After(now.Add(saltClockSkew)):
		return false
	case now.Sub(ts) > SaltMaxAge+saltClockSkew:
		return false
	case claims.ExpiresAt != nil && claims.ExpiresAt.After(ts.Add(SaltMaxAge+saltClockSkew)):
		return false
	}
	return true
}

// GrpcSaltSource fetches the salt from console's gRPC server (plrl.PluralServer/GetJwtSalt) and caches it.
type GrpcSaltSource struct {
	client  consolepb.PluralServerClient
	refresh time.Duration
	now     func() time.Time

	mu          sync.Mutex
	salt        string
	fetchedAt   time.Time
	lastAttempt time.Time
	lastErr     error
}

func NewGrpcSaltSource(conn grpc.ClientConnInterface, refresh time.Duration) *GrpcSaltSource {
	if refresh <= 0 {
		refresh = defaultSaltRefreshInterval
	}
	return &GrpcSaltSource{
		client:  consolepb.NewPluralServerClient(conn),
		refresh: refresh,
		now:     time.Now,
	}
}

func (s *GrpcSaltSource) Salt(ctx context.Context, force bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	fetched := !s.fetchedAt.IsZero()
	age := now.Sub(s.fetchedAt)
	if fetched && age < s.refresh && (!force || age < minSaltRefetchInterval) {
		return s.salt, nil
	}

	// Attempts, failed ones included, are rate limited, so a stalled console delays at most one request per interval
	// instead of every request queueing behind a fresh call. Until then the last known salt keeps being served, or
	// without one, the last error is returned straight away.
	sinceAttempt := now.Sub(s.lastAttempt)
	switch {
	case s.lastAttempt.IsZero():
	case fetched && sinceAttempt < minSaltRefetchInterval:
		return s.salt, nil
	case !fetched && sinceAttempt < saltFailureBackoff:
		return "", s.lastErr
	}
	s.lastAttempt = now

	ctx, cancel := context.WithTimeout(ctx, saltFetchTimeout)
	defer cancel()
	resp, err := s.client.GetJwtSalt(ctx, &consolepb.JwtSaltRequest{})
	if err != nil {
		s.lastErr = err
		// keep serving the last known salt if console is briefly unavailable
		if fetched {
			return s.salt, nil
		}
		return "", err
	}
	s.salt = resp.GetSalt()
	s.fetchedAt = s.now()
	s.lastErr = nil
	return s.salt, nil
}
