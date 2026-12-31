package main

import (
	"context"
	"testing"
	"time"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestLoadAgentConfigurationUsesDefaultsWhenMissing(t *testing.T) {
	t.Cleanup(resetAgentConfiguration)
	resetAgentConfiguration()

	defaults := agentConfigurationDefaults()
	reader := fake.NewClientBuilder().WithScheme(agentConfigurationScheme(t)).Build()

	require.NoError(t, loadAgentConfiguration(context.Background(), reader, defaults))

	assertDuration(t, 2*time.Minute, common.GetConfigurationManager().GetServicePollInterval())
	assertDuration(t, 0, common.GetConfigurationManager().GetManagedNamespacePollInterval())
	assertDuration(t, 2*time.Minute, common.GetConfigurationManager().GetClusterPingInterval())
	assertDuration(t, 3*time.Minute, common.GetConfigurationManager().GetRuntimeServicesPingInterval())
	assertDuration(t, 2*time.Minute, common.GetConfigurationManager().GetStackPollInterval())
	assertDuration(t, 3*time.Minute, common.GetConfigurationManager().GetSentinelPollInterval())
	assertDuration(t, 0, common.GetConfigurationManager().GetPipelineGateInterval())
	assertDuration(t, 6*time.Hour, common.GetConfigurationManager().GetComponentShaCacheTTL())
	assert.False(t, common.GetConfigurationManager().IsWebsocketDisabled())
}

func TestLoadAgentConfigurationOverlaysDefaultResource(t *testing.T) {
	t.Cleanup(resetAgentConfiguration)
	resetAgentConfiguration()

	disableWebsocket := true
	reader := fake.NewClientBuilder().
		WithScheme(agentConfigurationScheme(t)).
		WithObjects(&v1alpha1.AgentConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: "default"},
			Spec: v1alpha1.AgentConfigurationSpec{
				ClusterPingInterval:          ptr("15m"),
				CompatibilityUploadInterval:  ptr("30m"),
				DisableWebsocket:             &disableWebsocket,
				PipelineGateInterval:         ptr("0s"),
				ComponentShaCacheTTL:         ptr("12h"),
				ServicePollInterval:          ptr("10m"),
				ManagedNamespacePollInterval: ptr("15m"),
				SentinelPollInterval:         ptr("5m"),
				StackPollInterval:            ptr("0s"),
			},
		}).
		Build()

	require.NoError(t, loadAgentConfiguration(context.Background(), reader, agentConfigurationDefaults()))

	assertDuration(t, 10*time.Minute, common.GetConfigurationManager().GetServicePollInterval())
	assertDuration(t, 15*time.Minute, common.GetConfigurationManager().GetManagedNamespacePollInterval())
	assertDuration(t, 15*time.Minute, common.GetConfigurationManager().GetClusterPingInterval())
	assertDuration(t, 30*time.Minute, common.GetConfigurationManager().GetRuntimeServicesPingInterval())
	assertDuration(t, 0, common.GetConfigurationManager().GetStackPollInterval())
	assertDuration(t, 5*time.Minute, common.GetConfigurationManager().GetSentinelPollInterval())
	assertDuration(t, 0, common.GetConfigurationManager().GetPipelineGateInterval())
	assertDuration(t, 12*time.Hour, common.GetConfigurationManager().GetComponentShaCacheTTL())
	assert.True(t, common.GetConfigurationManager().IsWebsocketDisabled())

	require.NoError(t, common.GetConfigurationManager().SetValue(v1alpha1.AgentConfigurationSpec{}))
	assertDuration(t, 2*time.Minute, common.GetConfigurationManager().GetServicePollInterval())
	assertDuration(t, 0, common.GetConfigurationManager().GetManagedNamespacePollInterval())
	assertDuration(t, 2*time.Minute, common.GetConfigurationManager().GetClusterPingInterval())
	assertDuration(t, 3*time.Minute, common.GetConfigurationManager().GetRuntimeServicesPingInterval())
	assertDuration(t, 2*time.Minute, common.GetConfigurationManager().GetStackPollInterval())
	assertDuration(t, 3*time.Minute, common.GetConfigurationManager().GetSentinelPollInterval())
	assertDuration(t, 0, common.GetConfigurationManager().GetPipelineGateInterval())
	assertDuration(t, 6*time.Hour, common.GetConfigurationManager().GetComponentShaCacheTTL())
	assert.False(t, common.GetConfigurationManager().IsWebsocketDisabled())
}

func TestLoadAgentConfigurationReturnsInvalidDurationError(t *testing.T) {
	t.Cleanup(resetAgentConfiguration)
	resetAgentConfiguration()

	reader := fake.NewClientBuilder().
		WithScheme(agentConfigurationScheme(t)).
		WithObjects(&v1alpha1.AgentConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: "default"},
			Spec: v1alpha1.AgentConfigurationSpec{
				ClusterPingInterval: ptr("not-a-duration"),
			},
		}).
		Build()

	require.Error(t, loadAgentConfiguration(context.Background(), reader, agentConfigurationDefaults()))
}

func TestDeferPollOnInstall(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name            string
		deploymentAge   time.Duration
		enabled         bool
		pollImmediately bool
	}{
		{
			name:            "defers for an operator older than one hour",
			deploymentAge:   time.Hour + time.Second,
			enabled:         true,
			pollImmediately: false,
		},
		{
			name:            "does not defer for a recently installed operator",
			deploymentAge:   time.Hour - time.Second,
			enabled:         true,
			pollImmediately: true,
		},
		{
			name:            "can be disabled",
			deploymentAge:   time.Hour + time.Second,
			enabled:         false,
			pollImmediately: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(resetAgentConfiguration)
			resetAgentConfiguration()
			t.Setenv("OPERATOR_NAMESPACE", "operator-system")

			deployment := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "deployment-operator",
					Namespace:         "operator-system",
					CreationTimestamp: metav1.NewTime(now.Add(-tt.deploymentAge)),
				},
			}
			reader := fake.NewClientBuilder().
				WithScheme(agentConfigurationScheme(t)).
				WithObjects(deployment).
				Build()

			require.NoError(t, deferPollOnInstall(context.Background(), reader, tt.enabled, now))
			assert.Equal(t, tt.pollImmediately, common.GetConfigurationManager().IsPollImmediately())
		})
	}
}

func agentConfigurationDefaults() v1alpha1.AgentConfigurationSpec {
	disableWebsocket := false

	return v1alpha1.AgentConfigurationSpec{
		ServicePollInterval:          ptr("2m"),
		ManagedNamespacePollInterval: ptr("0s"),
		ClusterPingInterval:          ptr("2m"),
		CompatibilityUploadInterval:  ptr("3m"),
		StackPollInterval:            ptr("2m"),
		SentinelPollInterval:         ptr("3m"),
		PipelineGateInterval:         ptr("0s"),
		ComponentShaCacheTTL:         ptr("6h"),
		DisableWebsocket:             &disableWebsocket,
	}
}

func agentConfigurationScheme(t *testing.T) *runtime.Scheme {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	return scheme
}

func assertDuration(t *testing.T, expected time.Duration, actual *time.Duration) {
	t.Helper()

	require.NotNil(t, actual)
	assert.Equal(t, expected, *actual)
}

func resetAgentConfiguration() {
	_ = common.GetConfigurationManager().SetDefaults(v1alpha1.AgentConfigurationSpec{})
}

func ptr[T any](v T) *T {
	return &v
}
