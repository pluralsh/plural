package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/pluralsh/console/go/kubernetes-agent/pkg/module/usage_metrics"
	pluralapi "github.com/pluralsh/console/go/kubernetes-agent/pkg/plural/api"
)

type staticDistro string

func (d staticDistro) Distro(context.Context, string) (string, error) { return string(d), nil }

func TestProxy_ImpersonationDropsDistroGroups(t *testing.T) {
	tests := []struct {
		distro string
		want   []string
	}{
		{distro: "openshift", want: []string{"devs"}},
		{distro: "eks", want: []string{"devs", "cluster-admins", "dedicated-admins"}},
	}
	for _, tc := range tests {
		t.Run(tc.distro, func(t *testing.T) {
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS512, jwt.MapClaims{
				"sub":        "user:user-1",
				"user.email": "someone@example.com",
				"groups":     []string{"devs", "cluster-admins", "dedicated-admins"},
				"exp":        time.Now().Add(time.Hour).Unix(),
			}).SignedString(jitTestSecret)
			require.NoError(t, err)

			p, _ := setupJITProxy(t)
			tracker := usage_metrics.NewUsageTracker()
			p.distroSource = staticDistro(tc.distro)
			p.auditLogger = pluralapi.NewAuditLogBatcher(p.log, p.pluralUrl, false, time.Hour, time.Second, 1)
			p.patAccessRequestCounter = tracker.RegisterCounter("requests")
			p.patAccessAgentsCounter = tracker.RegisterUniqueCounter("agents")

			req := httptest.NewRequest(http.MethodGet, "/api/v1/pods", nil)
			req.Header.Set("Authorization", "Bearer plrl:"+jitTestClusterID+":"+token)
			_, _, impConfig, eResp := p.authenticateAndImpersonateRequest(context.Background(), zaptest.NewLogger(t), req)
			require.Nil(t, eResp)
			assert.Equal(t, tc.want, impConfig.GetGroups())
		})
	}
}
