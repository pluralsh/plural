package api

import (
	"context"
	"crypto/rsa"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const (
	testClusterID  = "5b3f8b0c-8c1e-4b8e-9a43-2f0a8d1f6c11"
	otherClusterID = "0f6e1f0a-2d9b-4c55-8f7e-6a1c2b3d4e5f"
)

func TestJWTProxyAuthorizerTokenTypesAndJITGroups(t *testing.T) {
	ctx := context.Background()
	key := rsaKey(t)
	source, _ := newJwksSource(&fakeJwksClient{doc: jwksDoc(t, map[string]*rsa.PrivateKey{"k1": key})})
	authorizer := NewJWTProxyAuthorizer(zap.NewNop(), nil, nil, source)

	claims := func(typ string, extra jwt.MapClaims) jwt.MapClaims {
		c := userClaims("user-1")
		c["groups"] = []string{"devs", JITGroupPrefix + "admins", "ops"}
		if typ != "" {
			c[TokenTypeClaim] = typ
		}
		for k, v := range extra {
			c[k] = v
		}
		return c
	}

	tests := []struct {
		name      string
		claims    jwt.MapClaims
		clusterId string
		groups    []string
		rejected  bool
	}{
		{
			name:      "a jwt without a type is a user jwt and loses the jit groups",
			claims:    claims("", nil),
			clusterId: testClusterID,
			groups:    []string{"devs", "ops"},
		},
		{
			name:      "an access jwt loses the jit groups",
			claims:    claims(TokenTypeAccess, nil),
			clusterId: testClusterID,
			groups:    []string{"devs", "ops"},
		},
		{
			name:      "an access jwt naming a cluster still loses the jit groups",
			claims:    claims(TokenTypeAccess, jwt.MapClaims{ClusterClaim: testClusterID, JITClaim: "req-1"}),
			clusterId: testClusterID,
			groups:    []string{"devs", "ops"},
		},
		{
			name:      "a jit jwt for this cluster keeps its jit group",
			claims:    claims(TokenTypeJIT, jwt.MapClaims{ClusterClaim: testClusterID, JITClaim: "req-1"}),
			clusterId: testClusterID,
			groups:    []string{"devs", JITGroupPrefix + "admins", "ops"},
		},
		{
			name:      "the cluster is compared case-insensitively",
			claims:    claims(TokenTypeJIT, jwt.MapClaims{ClusterClaim: strings.ToUpper(testClusterID), JITClaim: "req-1"}),
			clusterId: testClusterID,
			groups:    []string{"devs", JITGroupPrefix + "admins", "ops"},
		},
		{
			name:      "a jit jwt for another cluster",
			claims:    claims(TokenTypeJIT, jwt.MapClaims{ClusterClaim: otherClusterID, JITClaim: "req-1"}),
			clusterId: testClusterID,
			rejected:  true,
		},
		{
			name:      "a jit jwt naming no cluster",
			claims:    claims(TokenTypeJIT, jwt.MapClaims{JITClaim: "req-1"}),
			clusterId: testClusterID,
			rejected:  true,
		},
		{
			name:      "a jit jwt with an empty cluster",
			claims:    claims(TokenTypeJIT, jwt.MapClaims{ClusterClaim: "", JITClaim: "req-1"}),
			clusterId: testClusterID,
			rejected:  true,
		},
		{
			name:      "a jit jwt when the request names no cluster",
			claims:    claims(TokenTypeJIT, jwt.MapClaims{ClusterClaim: testClusterID, JITClaim: "req-1"}),
			clusterId: "",
			rejected:  true,
		},
		{
			name:      "a sudo jwt",
			claims:    claims("sudo", nil),
			clusterId: testClusterID,
			rejected:  true,
		},
		{
			name:      "a sudo jwt for this cluster",
			claims:    claims("sudo", jwt.MapClaims{ClusterClaim: testClusterID}),
			clusterId: testClusterID,
			rejected:  true,
		},
		{
			name:      "a refresh jwt",
			claims:    claims("refresh", nil),
			clusterId: testClusterID,
			rejected:  true,
		},
		{
			name:      "a jwt whose scopes don't cover writing to clusters",
			claims:    claims(TokenTypeAccess, jwt.MapClaims{"scopes": []string{"cluster.read", "service.write"}}),
			clusterId: testClusterID,
			rejected:  true,
		},
		{
			name:      "a jwt whose scopes cover writing to clusters",
			claims:    claims(TokenTypeAccess, jwt.MapClaims{"scopes": []string{ClusterWriteScope}, "groups": []string{"devs"}}),
			clusterId: testClusterID,
			groups:    []string{"devs"},
		},
		{
			name:      "a jwt with empty scopes isn't restricted",
			claims:    claims(TokenTypeAccess, jwt.MapClaims{"scopes": []string{}, "groups": []string{"devs"}}),
			clusterId: testClusterID,
			groups:    []string{"devs"},
		},
		{
			name:      "the type is matched exactly",
			claims:    claims("JIT", jwt.MapClaims{ClusterClaim: testClusterID}),
			clusterId: testClusterID,
			rejected:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := authorizer.Authorize(ctx, signRS256(t, key, "k1", tc.claims), tc.clusterId)
			if tc.rejected {
				require.ErrorIs(t, err, ErrTokenRejected)
				assert.NotErrorIs(t, err, ErrUnsupportedProxyJWTToken)
				assert.Nil(t, resp)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "user-1", resp.GetUser().GetId())
			assert.Equal(t, tc.groups, resp.GetAccessAs().GetUser().GetGroups())
		})
	}

	t.Run("only a validly signed jwt is rejected for good, the rest is left to console", func(t *testing.T) {
		_, err := authorizer.Authorize(ctx, signRS256(t, rsaKey(t), "k1", claims("sudo", nil)), testClusterID)
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrTokenRejected)
	})
}

func TestWithoutJITGroups(t *testing.T) {
	assert.Empty(t, WithoutJITGroups(nil))
	assert.Empty(t, WithoutJITGroups([]string{JITGroupPrefix + "a"}))
	assert.Equal(t, []string{"a", "plrl:jitx", "plrl:ji"}, WithoutJITGroups([]string{"a", JITGroupPrefix + "a", "plrl:jitx", "PLRL:JIT:b", "plrl:ji"}))
}
