package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/plural/consolepb"
)

var testSecret = []byte("test-jwt-secret")

type fakeSaltClient struct {
	consolepb.PluralServerClient
	salt  string
	err   error
	calls int
}

func (f *fakeSaltClient) GetJwtSalt(_ context.Context, _ *consolepb.JwtSaltRequest, _ ...grpc.CallOption) (*consolepb.JwtSaltResponse, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &consolepb.JwtSaltResponse{Salt: f.salt}, nil
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestSource(client *fakeSaltClient) (*GrpcSaltSource, *fakeClock) {
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	return &GrpcSaltSource{client: client, refresh: 5 * time.Minute, now: clock.now}, clock
}

func signToken(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims).SignedString(testSecret)
	require.NoError(t, err)
	return token
}

// salted sets the salt claims for a jwt minted now
func salted(claims jwt.MapClaims, userID, salt string) jwt.MapClaims {
	ts := time.Now().Unix()
	claims[SaltTimestampClaim] = ts
	claims[SaltClaim] = SaltClaimValue(userID, ts, salt)
	return claims
}

func userClaims(userID string) jwt.MapClaims {
	return jwt.MapClaims{
		"sub":        "user:" + userID,
		"user.email": "someone@example.com",
		"groups":     []string{"devs"},
		"exp":        time.Now().Add(time.Hour).Unix(),
	}
}

func TestSaltClaimValue(t *testing.T) {
	// matches Console.JWT.Salt.compute/1: hex(sha256("{user_id}:{salt}"))
	// the same vector is asserted in console's Console.JWT.SaltTest
	assert.Equal(t, "f7bf3f7b098c2dfa9ec18ab8b1955ae83274419b5ab8a0cf080dfd211ff17882", SaltClaimValue("some-id", 1_700_000_000, "salt"))
	assert.NotEqual(t, SaltClaimValue("some-id", 1, "salt"), SaltClaimValue("other-id", 1, "salt"))
	assert.NotEqual(t, SaltClaimValue("some-id", 1, "salt"), SaltClaimValue("some-id", 2, "salt"))
	assert.NotEqual(t, SaltClaimValue("some-id", 1, "salt"), SaltClaimValue("some-id", 1, "other"))
}

func TestGrpcSaltSourceCachesSalt(t *testing.T) {
	client := &fakeSaltClient{salt: "s1"}
	source, clock := newTestSource(client)
	ctx := context.Background()

	salt, err := source.Salt(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, "s1", salt)

	client.salt = "s2"
	salt, _ = source.Salt(ctx, false)
	assert.Equal(t, "s1", salt, "the cached salt is reused within the refresh interval")
	assert.Equal(t, 1, client.calls)

	clock.advance(6 * time.Minute)
	salt, _ = source.Salt(ctx, false)
	assert.Equal(t, "s2", salt, "the salt is refetched after the refresh interval")
	assert.Equal(t, 2, client.calls)
}

func TestGrpcSaltSourceForcedRefetchIsRateLimited(t *testing.T) {
	client := &fakeSaltClient{salt: "s1"}
	source, clock := newTestSource(client)
	ctx := context.Background()

	_, _ = source.Salt(ctx, false)
	client.salt = "s2"

	salt, _ := source.Salt(ctx, true)
	assert.Equal(t, "s1", salt, "a forced refetch right after a fetch is ignored")
	assert.Equal(t, 1, client.calls)

	clock.advance(time.Minute)
	salt, _ = source.Salt(ctx, true)
	assert.Equal(t, "s2", salt)
	assert.Equal(t, 2, client.calls)
}

func TestGrpcSaltSourceErrors(t *testing.T) {
	client := &fakeSaltClient{err: errors.New("unavailable")}
	source, clock := newTestSource(client)
	ctx := context.Background()

	_, err := source.Salt(ctx, false)
	require.Error(t, err, "without a known salt fetch errors are returned")

	client.err = nil
	client.salt = "s1"
	clock.advance(time.Minute)
	salt, err := source.Salt(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, "s1", salt)

	client.err = errors.New("unavailable")
	clock.advance(10 * time.Minute)
	salt, err = source.Salt(ctx, false)
	require.NoError(t, err, "the last known salt is kept when console is unavailable")
	assert.Equal(t, "s1", salt)
}

func TestGrpcSaltSourceBacksOffAfterFailures(t *testing.T) {
	client := &fakeSaltClient{err: errors.New("unavailable")}
	source, clock := newTestSource(client)
	ctx := context.Background()

	_, err := source.Salt(ctx, false)
	require.Error(t, err)
	_, err = source.Salt(ctx, false)
	require.Error(t, err)
	assert.Equal(t, 1, client.calls, "without a salt, a failure is remembered rather than retried by every request")

	clock.advance(saltFailureBackoff)
	client.err = nil
	client.salt = "s1"
	salt, err := source.Salt(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, "s1", salt)
	assert.Equal(t, 2, client.calls)

	// console stalls once the cached salt expires: one request retries, the rest keep using the last known salt
	client.err = errors.New("unavailable")
	clock.advance(10 * time.Minute)
	for range 5 {
		salt, err = source.Salt(ctx, false)
		require.NoError(t, err)
		assert.Equal(t, "s1", salt)
	}
	assert.Equal(t, 3, client.calls)

	// forced refetches after a mismatch are bounded the same way
	for range 5 {
		_, _ = source.Salt(ctx, true)
	}
	assert.Equal(t, 3, client.calls)

	clock.advance(minSaltRefetchInterval)
	client.err = nil
	client.salt = "s2"
	salt, _ = source.Salt(ctx, false)
	assert.Equal(t, "s2", salt, "once the backoff passes the salt is refreshed")
	assert.Equal(t, 4, client.calls)
}

func TestJWTProxyAuthorizerWithSalt(t *testing.T) {
	ctx := context.Background()
	client := &fakeSaltClient{salt: "build-salt"}
	source, _ := newTestSource(client)
	authorizer := NewJWTProxyAuthorizer(zap.NewNop(), testSecret, source, nil)

	t.Run("accepts a jwt with a valid salt claim", func(t *testing.T) {
		claims := userClaims("user-1")
		claims = salted(claims, "user-1", "build-salt")

		resp, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
		require.NoError(t, err)
		assert.Equal(t, "user-1", resp.GetUser().GetId())
	})

	t.Run("rejects a jwt signed with the secret but missing the salt claim", func(t *testing.T) {
		_, err := authorizer.Authorize(ctx, signToken(t, userClaims("user-1")), testClusterID)
		require.ErrorIs(t, err, ErrInvalidSalt)
		assert.NotErrorIs(t, err, ErrUnsupportedProxyJWTToken, "so the proxy falls back to console, which rejects it too")
	})

	t.Run("rejects a salt claim for another user", func(t *testing.T) {
		claims := userClaims("user-1")
		claims = salted(claims, "user-2", "build-salt")

		_, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
		require.ErrorIs(t, err, ErrInvalidSalt)
	})

	t.Run("rejects a salt claim from the wrong salt", func(t *testing.T) {
		claims := userClaims("user-1")
		claims = salted(claims, "user-1", "guess")

		_, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
		require.ErrorIs(t, err, ErrInvalidSalt)
	})

	t.Run("rejects a salt claim without its timestamp", func(t *testing.T) {
		claims := salted(userClaims("user-1"), "user-1", "build-salt")
		delete(claims, SaltTimestampClaim)

		_, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
		require.ErrorIs(t, err, ErrInvalidSalt)
	})

	t.Run("rejects claims lifted from a leaked jwt and rebound to another timestamp", func(t *testing.T) {
		claims := salted(userClaims("user-1"), "user-1", "build-salt")
		claims[SaltTimestampClaim] = claims[SaltTimestampClaim].(int64) - 60

		_, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
		require.ErrorIs(t, err, ErrInvalidSalt)
	})

	t.Run("rejects claims lifted from a leaked jwt and extended past its possible lifetime", func(t *testing.T) {
		claims := salted(userClaims("user-1"), "user-1", "build-salt")
		claims["exp"] = time.Now().Add(SaltMaxAge + time.Hour).Unix()

		_, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
		require.ErrorIs(t, err, ErrInvalidSalt)
	})

	t.Run("rejects stale and future timestamps, even with a matching salt claim", func(t *testing.T) {
		for _, ts := range []int64{time.Now().Add(-SaltMaxAge - time.Hour).Unix(), time.Now().Add(time.Hour).Unix()} {
			claims := userClaims("user-1")
			claims[SaltTimestampClaim] = ts
			claims[SaltClaim] = SaltClaimValue("user-1", ts, "build-salt")

			_, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
			require.ErrorIs(t, err, ErrInvalidSalt)
		}
	})
}

func TestJWTProxyAuthorizerRefetchesSaltAfterConsoleUpgrade(t *testing.T) {
	ctx := context.Background()
	client := &fakeSaltClient{salt: "old-salt"}
	source, clock := newTestSource(client)
	authorizer := NewJWTProxyAuthorizer(zap.NewNop(), testSecret, source, nil)

	claims := userClaims("user-1")
	claims = salted(claims, "user-1", "old-salt")
	_, err := authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
	require.NoError(t, err)

	// a new console build has a new salt
	client.salt = "new-salt"
	clock.advance(time.Minute)
	claims = salted(claims, "user-1", "new-salt")
	_, err = authorizer.Authorize(ctx, signToken(t, claims), testClusterID)
	require.NoError(t, err)
}

func TestJWTProxyAuthorizerWithoutSalt(t *testing.T) {
	ctx := context.Background()

	t.Run("no salt source skips the check", func(t *testing.T) {
		authorizer := NewJWTProxyAuthorizer(zap.NewNop(), testSecret, nil, nil)
		_, err := authorizer.Authorize(ctx, signToken(t, userClaims("user-1")), testClusterID)
		require.NoError(t, err)
	})

	t.Run("console without a salt skips the check", func(t *testing.T) {
		source, _ := newTestSource(&fakeSaltClient{salt: ""})
		authorizer := NewJWTProxyAuthorizer(zap.NewNop(), testSecret, source, nil)
		_, err := authorizer.Authorize(ctx, signToken(t, userClaims("user-1")), testClusterID)
		require.NoError(t, err)
	})

	t.Run("fails closed when the salt can't be fetched", func(t *testing.T) {
		source, _ := newTestSource(&fakeSaltClient{err: errors.New("unavailable")})
		authorizer := NewJWTProxyAuthorizer(zap.NewNop(), testSecret, source, nil)
		_, err := authorizer.Authorize(ctx, signToken(t, userClaims("user-1")), testClusterID)
		require.Error(t, err)
	})
}
