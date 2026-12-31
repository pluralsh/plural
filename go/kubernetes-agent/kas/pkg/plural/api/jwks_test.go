package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/plural/consolepb"
)

type fakeJwksClient struct {
	consolepb.PluralServerClient
	doc   string
	err   error
	calls int
}

func (f *fakeJwksClient) GetJwks(_ context.Context, _ *consolepb.JwksRequest, _ ...grpc.CallOption) (*consolepb.JwksResponse, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &consolepb.JwksResponse{Jwks: f.doc}, nil
}

func rsaKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	return key
}

func jwksDoc(t *testing.T, keys map[string]*rsa.PrivateKey) string {
	t.Helper()
	var set []map[string]string
	for kid, key := range keys {
		set = append(set, map[string]string{
			"kty": "RSA", "kid": kid, "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		})
	}
	doc, err := json.Marshal(map[string]any{"keys": set})
	require.NoError(t, err)
	return string(doc)
}

func signRS256(t *testing.T, key *rsa.PrivateKey, kid string, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	if kid != "" {
		token.Header["kid"] = kid
	}
	signed, err := token.SignedString(key)
	require.NoError(t, err)
	return signed
}

func newJwksSource(client *fakeJwksClient) (*GrpcJwksSource, *fakeClock) {
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	source := &GrpcJwksSource{client: client, refresh: defaultJwksRefreshInterval, now: clock.now}
	return source, clock
}

func TestParseJwksKeepsOnlyConsolesSigningKeys(t *testing.T) {
	key := rsaKey(t)
	doc := jwksDoc(t, map[string]*rsa.PrivateKey{"k1": key})

	keys, err := ParseJwks([]byte(doc))
	require.NoError(t, err)
	require.Contains(t, keys, "k1")
	assert.Zero(t, keys["k1"].N.Cmp(key.N))
	assert.Equal(t, key.E, keys["k1"].E)

	// other kinds, uses and algorithms are never trusted, and a weak key is refused outright
	keys, err = ParseJwks([]byte(`{"keys":[{"kty":"oct","kid":"a","k":"AA"},{"kty":"RSA","kid":"b","use":"enc","n":"AQAB","e":"AQAB"},{"kty":"RSA","kid":"c","alg":"RS512","n":"AQAB","e":"AQAB"},{"kty":"RSA","n":"AQAB","e":"AQAB"}]}`))
	require.NoError(t, err)
	assert.Empty(t, keys)

	_, err = ParseJwks([]byte(`{"keys":[{"kty":"RSA","kid":"small","n":"AQAB","e":"AQAB"}]}`))
	require.Error(t, err)
	_, err = ParseJwks([]byte(`not json`))
	require.Error(t, err)
}

func TestGrpcJwksSourceCachesAndRefetchesForUnknownKeys(t *testing.T) {
	ctx := context.Background()
	k1, k2 := rsaKey(t), rsaKey(t)
	client := &fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": k1})}
	source, clock := newJwksSource(client)

	key, err := source.Key(ctx, "k1")
	require.NoError(t, err)
	assert.Zero(t, key.N.Cmp(k1.N))
	_, _ = source.Key(ctx, "k1")
	assert.Equal(t, 1, client.calls, "a known key is served from what was fetched")

	// a rotation: the next key was published, kas hasn't seen it, one refetch once the rate limit allows it
	client.doc = jwksDoc(t, map[string]*rsa.PrivateKey{"k1": k1, "k2": k2})
	_, err = source.Key(ctx, "k2")
	require.ErrorIs(t, err, ErrUnknownKey, "but not before it does, so made up kids can't flood console")
	clock.advance(minJwksRefetchInterval)
	key, err = source.Key(ctx, "k2")
	require.NoError(t, err)
	assert.Zero(t, key.N.Cmp(k2.N))
	assert.Equal(t, 2, client.calls)

	// a kid which never existed costs a refetch at most that often
	for range 5 {
		_, err = source.Key(ctx, "made-up")
		require.ErrorIs(t, err, ErrUnknownKey)
	}
	assert.Equal(t, 2, client.calls)
}

func TestGrpcJwksSourceDropsKeysConsoleStopsPublishing(t *testing.T) {
	ctx := context.Background()
	k1, k2 := rsaKey(t), rsaKey(t)
	client := &fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": k1, "k2": k2})}
	source, clock := newJwksSource(client)
	_, err := source.Key(ctx, "k1")
	require.NoError(t, err)

	// an emergency rotation revoked k1, which kas stops trusting at its next refresh
	client.doc = jwksDoc(t, map[string]*rsa.PrivateKey{"k2": k2})
	clock.advance(defaultJwksRefreshInterval + time.Second)
	_, err = source.Key(ctx, "k1")
	require.ErrorIs(t, err, ErrUnknownKey)
	_, err = source.Key(ctx, "k2")
	require.NoError(t, err)
}

func TestGrpcJwksSourceKeepsKeysWhileConsoleIsDown(t *testing.T) {
	ctx := context.Background()
	k1 := rsaKey(t)
	client := &fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": k1})}
	source, clock := newJwksSource(client)
	_, err := source.Key(ctx, "k1")
	require.NoError(t, err)

	client.err = errors.New("unavailable")
	clock.advance(defaultJwksRefreshInterval + time.Second)
	key, err := source.Key(ctx, "k1")
	require.NoError(t, err, "the keys known keep working")
	assert.Zero(t, key.N.Cmp(k1.N))

	// and with none known yet, it fails fast, not once per request
	fresh := &fakeJwksClient{err: errors.New("unavailable")}
	empty, _ := newJwksSource(fresh)
	for range 4 {
		_, err = empty.Key(ctx, "k1")
		require.Error(t, err)
	}
	assert.Equal(t, 1, fresh.calls)
}

func TestJWTProxyAuthorizerWithKeys(t *testing.T) {
	ctx := context.Background()
	key := rsaKey(t)
	source, _ := newJwksSource(&fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": key})})
	authorizer := NewJWTProxyAuthorizer(zap.NewNop(), nil, nil, source)
	require.NotNil(t, authorizer)

	t.Run("accepts a jwt console signed with its key", func(t *testing.T) {
		resp, err := authorizer.Authorize(ctx, signRS256(t, key, "k1", userClaims("user-1")), testClusterID)
		require.NoError(t, err)
		assert.Equal(t, "user-1", resp.GetUser().GetId())
		assert.Equal(t, []string{"devs"}, resp.GetAccessAs().GetUser().GetGroups())
	})

	t.Run("rejects a jwt signed with another key under console's kid", func(t *testing.T) {
		_, err := authorizer.Authorize(ctx, signRS256(t, rsaKey(t), "k1", userClaims("user-1")), testClusterID)
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrUnsupportedProxyJWTToken)
	})

	t.Run("rejects an unknown kid, and none", func(t *testing.T) {
		_, err := authorizer.Authorize(ctx, signRS256(t, key, "other", userClaims("user-1")), testClusterID)
		require.Error(t, err)
		_, err = authorizer.Authorize(ctx, signRS256(t, key, "", userClaims("user-1")), testClusterID)
		require.Error(t, err)
	})

	t.Run("rejects expired ones", func(t *testing.T) {
		claims := userClaims("user-1")
		claims["exp"] = time.Now().Add(-time.Hour).Unix()
		_, err := authorizer.Authorize(ctx, signRS256(t, key, "k1", claims), testClusterID)
		require.Error(t, err)
	})

	t.Run("accepts no hmac signed jwt without a secret, whatever it was signed with", func(t *testing.T) {
		pub := key.PublicKey
		for _, secret := range [][]byte{testSecret, pub.N.Bytes(), []byte(jwksDoc(t, map[string]*rsa.PrivateKey{"k1": key}))} {
			for _, method := range []jwt.SigningMethod{jwt.SigningMethodHS256, jwt.SigningMethodHS512} {
				token := jwt.NewWithClaims(method, userClaims("user-1"))
				token.Header["kid"] = "k1"
				signed, err := token.SignedString(secret)
				require.NoError(t, err)

				_, err = authorizer.Authorize(ctx, signed, testClusterID)
				require.Error(t, err)
			}
		}
	})

	t.Run("rejects the other rsa algorithms and none", func(t *testing.T) {
		for _, method := range []jwt.SigningMethod{jwt.SigningMethodRS384, jwt.SigningMethodRS512, jwt.SigningMethodPS256} {
			token := jwt.NewWithClaims(method, userClaims("user-1"))
			token.Header["kid"] = "k1"
			signed, err := token.SignedString(key)
			require.NoError(t, err)
			_, err = authorizer.Authorize(ctx, signed, testClusterID)
			require.Error(t, err, method.Alg())
		}

		unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, userClaims("user-1")).SignedString(jwt.UnsafeAllowNoneSignatureType)
		require.NoError(t, err)
		_, err = authorizer.Authorize(ctx, unsigned, testClusterID)
		require.Error(t, err)
	})
}

func TestJWTProxyAuthorizerAcceptsBothWhileTheSecretIsSet(t *testing.T) {
	ctx := context.Background()
	key := rsaKey(t)
	source, _ := newJwksSource(&fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": key})})
	authorizer := NewJWTProxyAuthorizer(zap.NewNop(), testSecret, nil, source)

	_, err := authorizer.Authorize(ctx, signRS256(t, key, "k1", userClaims("user-1")), testClusterID)
	require.NoError(t, err)
	_, err = authorizer.Authorize(ctx, signToken(t, userClaims("user-1")), testClusterID)
	require.NoError(t, err, "what console signed with the secret before it had keys")

	// and has no say with neither
	assert.Nil(t, NewJWTProxyAuthorizer(zap.NewNop(), nil, nil, nil))
}

func TestJWTProxyAuthorizerWithKeysChecksTheSalt(t *testing.T) {
	ctx := context.Background()
	key := rsaKey(t)
	jwks, _ := newJwksSource(&fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": key})})
	salt, _ := newTestSource(&fakeSaltClient{salt: "build-salt"})
	authorizer := NewJWTProxyAuthorizer(zap.NewNop(), nil, salt, jwks)

	_, err := authorizer.Authorize(ctx, signRS256(t, key, "k1", salted(userClaims("user-1"), "user-1", "build-salt")), testClusterID)
	require.NoError(t, err)
	_, err = authorizer.Authorize(ctx, signRS256(t, key, "k1", userClaims("user-1")), testClusterID)
	require.ErrorIs(t, err, ErrInvalidSalt)
}

func TestJWTProxyAuthorizerOnlyLetsTheConsolesUserInWhenTheConsoleMintedIt(t *testing.T) {
	ctx := context.Background()
	key := rsaKey(t)
	source, _ := newJwksSource(&fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": key})})
	authorizer := NewJWTProxyAuthorizer(zap.NewNop(), nil, nil, source)

	bot := func(internal any) jwt.MapClaims {
		claims := userClaims("bot")
		claims["user.email"] = ConsoleUserEmail
		if internal != nil {
			claims[InternalClaim] = internal
		}
		return claims
	}

	resp, err := authorizer.Authorize(ctx, signRS256(t, key, "k1", bot(true)), testClusterID)
	require.NoError(t, err, "what the console mints to reach a cluster itself")
	assert.Equal(t, ConsoleUserEmail, resp.GetUser().GetEmail())

	// the same user, by any other path: an exchanged federated credential, a login, or a claim which isn't the real one
	for _, internal := range []any{nil, false} {
		_, err = authorizer.Authorize(ctx, signRS256(t, key, "k1", bot(internal)), testClusterID)
		require.ErrorIs(t, err, ErrNotInternal, "%v", internal)
		assert.NotErrorIs(t, err, ErrUnsupportedProxyJWTToken, "so kas asks console, which refuses it as well")
	}
	// a claim which isn't a boolean isn't one the console minted, and the jwt doesn't even parse
	for _, internal := range []any{"true", 1} {
		_, err = authorizer.Authorize(ctx, signRS256(t, key, "k1", bot(internal)), testClusterID)
		require.Error(t, err, "%v", internal)
	}

	upper := bot(nil)
	upper["user.email"] = "Console@Plural.sh"
	_, err = authorizer.Authorize(ctx, signRS256(t, key, "k1", upper), testClusterID)
	require.ErrorIs(t, err, ErrNotInternal)

	// nobody else needs it
	_, err = authorizer.Authorize(ctx, signRS256(t, key, "k1", userClaims("someone")), testClusterID)
	require.NoError(t, err)
}
