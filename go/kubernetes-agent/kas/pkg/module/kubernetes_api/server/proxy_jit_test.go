package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/mock/gomock"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	pluralapi "github.com/pluralsh/plural/go/kubernetes-agent/pkg/plural/api"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/cache"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/tool/testing/mock_modserver"
)

const (
	jitTestClusterID      = "5b3f8b0c-8c1e-4b8e-9a43-2f0a8d1f6c11"
	jitTestOtherClusterID = "0f6e1f0a-2d9b-4c55-8f7e-6a1c2b3d4e5f"
)

var jitTestSecret = []byte("jit-test-secret")

func jitTestToken(t *testing.T, secret []byte, typ, cluster string) string {
	t.Helper()
	claims := jwt.MapClaims{
		"sub":        "user:user-1",
		"user.email": "someone@example.com",
		"groups":     []string{"devs", pluralapi.JITGroupPrefix + "admins"},
		"exp":        time.Now().Add(time.Hour).Unix(),
	}
	if typ != "" {
		claims[pluralapi.TokenTypeClaim] = typ
	}
	if cluster != "" {
		claims[pluralapi.ClusterClaim] = cluster
		claims[pluralapi.JITClaim] = "req-1"
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims).SignedString(secret)
	require.NoError(t, err)
	return token
}

// setupJITProxy is a proxy validating jwts locally, whose console counts every TokenExchange it is asked for and refuses it.
func setupJITProxy(t *testing.T) (*kubernetesApiProxy, *atomic.Int32) {
	var exchanges atomic.Int32
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(console.Close)

	mockApi := mock_modserver.NewMockApi(gomock.NewController(t))
	mockApi.EXPECT().HandleProcessingError(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	return &kubernetesApiProxy{
		log:                zaptest.NewLogger(t),
		api:                mockApi,
		pluralUrl:          console.URL,
		jwtTokenAuthorizer: pluralapi.NewJWTProxyAuthorizer(zap.NewNop(), jitTestSecret, nil, nil),
		authorizeProxyUserCache: cache.NewWithError[proxyUserCacheKey, *pluralapi.AuthorizeProxyUserResponse](0, 0, nil,
			noop.NewTracerProvider().Tracer("test"), nil),
	}, &exchanges
}

func TestProxy_AuthorizeProxyUserRejectedJWTDoesNotFallBack(t *testing.T) {
	tests := []struct {
		name  string
		token func(t *testing.T) string
	}{
		{name: "sudo", token: func(t *testing.T) string { return jitTestToken(t, jitTestSecret, "sudo", "") }},
		{name: "jit for another cluster", token: func(t *testing.T) string {
			return jitTestToken(t, jitTestSecret, pluralapi.TokenTypeJIT, jitTestOtherClusterID)
		}},
		{name: "jit naming no cluster", token: func(t *testing.T) string {
			return jitTestToken(t, jitTestSecret, pluralapi.TokenTypeJIT, "")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, exchanges := setupJITProxy(t)
			auth, eResp := p.authorizeProxyUser(context.Background(), zaptest.NewLogger(t), 1, tc.token(t), jitTestClusterID)
			assert.Nil(t, auth)
			require.NotNil(t, eResp)
			assert.EqualValues(t, http.StatusUnauthorized, eResp.StatusCode)
			assert.Equal(t, "Unauthorized", eResp.Msg)
			assert.Zero(t, exchanges.Load(), "console is not asked again")
		})
	}
}

func TestProxy_AuthorizeProxyUserJWTs(t *testing.T) {
	t.Run("a jit jwt for this cluster keeps its jit group", func(t *testing.T) {
		p, exchanges := setupJITProxy(t)
		auth, eResp := p.authorizeProxyUser(context.Background(), zaptest.NewLogger(t), 1,
			jitTestToken(t, jitTestSecret, pluralapi.TokenTypeJIT, jitTestClusterID), jitTestClusterID)
		require.Nil(t, eResp)
		assert.Equal(t, []string{"devs", pluralapi.JITGroupPrefix + "admins"}, auth.GetAccessAs().GetUser().GetGroups())
		assert.Zero(t, exchanges.Load())
	})

	t.Run("an access jwt loses it", func(t *testing.T) {
		p, exchanges := setupJITProxy(t)
		auth, eResp := p.authorizeProxyUser(context.Background(), zaptest.NewLogger(t), 1,
			jitTestToken(t, jitTestSecret, pluralapi.TokenTypeAccess, ""), jitTestClusterID)
		require.Nil(t, eResp)
		assert.Equal(t, []string{"devs"}, auth.GetAccessAs().GetUser().GetGroups())
		assert.Zero(t, exchanges.Load())
	})

	t.Run("a jwt which doesn't validate locally is still left to console", func(t *testing.T) {
		p, exchanges := setupJITProxy(t)
		_, eResp := p.authorizeProxyUser(context.Background(), zaptest.NewLogger(t), 1,
			jitTestToken(t, []byte("another-secret"), "sudo", ""), jitTestClusterID)
		require.NotNil(t, eResp)
		assert.Positive(t, exchanges.Load(), "console is asked")
	})
}
