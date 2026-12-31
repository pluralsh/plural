package controller

import (
	"context"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

func TestAgentHelmValuesAttributes(t *testing.T) {
	rawValues := &runtime.RawExtension{Raw: []byte(`{"foo":"bar"}`)}
	template := "annotations:\n  cluster: {{ cluster.handle }}\n"

	tests := []struct {
		name             string
		spec             v1alpha1.DeploymentSettingsSpec
		wantValues       *string
		wantTemplateable *bool
	}{
		{
			name: "no values",
		},
		{
			name:       "raw values keep the templateable flag as given",
			spec:       v1alpha1.DeploymentSettingsSpec{AgentHelmValues: rawValues},
			wantValues: lo.ToPtr("foo: bar\n"),
		},
		{
			name: "raw values with templateable",
			spec: v1alpha1.DeploymentSettingsSpec{
				AgentHelmValues:             rawValues,
				AgentHelmValuesTemplateable: lo.ToPtr(true),
			},
			wantValues:       lo.ToPtr("foo: bar\n"),
			wantTemplateable: lo.ToPtr(true),
		},
		{
			name:             "template is sent verbatim and forces templateable",
			spec:             v1alpha1.DeploymentSettingsSpec{AgentHelmValuesTemplate: lo.ToPtr(template)},
			wantValues:       lo.ToPtr(template),
			wantTemplateable: lo.ToPtr(true),
		},
		{
			name: "template overrides raw values and an explicit templateable false",
			spec: v1alpha1.DeploymentSettingsSpec{
				AgentHelmValues:             rawValues,
				AgentHelmValuesTemplateable: lo.ToPtr(false),
				AgentHelmValuesTemplate:     lo.ToPtr(template),
			},
			wantValues:       lo.ToPtr(template),
			wantTemplateable: lo.ToPtr(true),
		},
		{
			name: "empty template falls back to raw values",
			spec: v1alpha1.DeploymentSettingsSpec{
				AgentHelmValues:         rawValues,
				AgentHelmValuesTemplate: lo.ToPtr(""),
			},
			wantValues: lo.ToPtr("foo: bar\n"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values, templateable, err := agentHelmValuesAttributes(test.spec)
			require.NoError(t, err)
			require.Equal(t, test.wantValues, values)
			require.Equal(t, test.wantTemplateable, templateable)
		})
	}
}

func TestSyncSHAFollowsSiemTokenSecrets(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))

	secret := func(token string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "splunk-hec", Namespace: "plrl-deploy-operator"},
			Data:       map[string][]byte{"token": []byte(token)},
		}
	}
	settings := func(siem *v1alpha1.SiemSettings) *v1alpha1.DeploymentSettings {
		return &v1alpha1.DeploymentSettings{
			ObjectMeta: metav1.ObjectMeta{Name: "global", Namespace: "plrl-deploy-operator"},
			Spec:       v1alpha1.DeploymentSettingsSpec{Siem: siem},
		}
	}
	siem := &v1alpha1.SiemSettings{
		Enabled: lo.ToPtr(true),
		Sinks: []v1alpha1.SiemSink{{
			Name:     "splunk",
			Provider: console.SiemProviderSplunk,
			Splunk: &v1alpha1.SplunkSink{
				Endpoint:       "https://splunk.example.com:8088",
				TokenSecretRef: corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "splunk-hec"}, Key: "token"},
			},
		}},
	}

	t.Run("a spec without siem keeps the plain spec hash", func(t *testing.T) {
		r := &DeploymentSettingsReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}
		ds := settings(nil)

		got, err := r.syncSHA(context.Background(), ds)
		require.NoError(t, err)
		want, err := utils.HashObject(ds.Spec)
		require.NoError(t, err)
		require.Equal(t, want, got)
	})

	t.Run("rotating the token's secret changes the hash without any spec change", func(t *testing.T) {
		ds := settings(siem)
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret("old")).Build()
		r := &DeploymentSettingsReconciler{Client: c}

		before, err := r.syncSHA(context.Background(), ds)
		require.NoError(t, err)
		again, err := r.syncSHA(context.Background(), ds)
		require.NoError(t, err)
		require.Equal(t, before, again, "stable while nothing changes")

		require.NoError(t, c.Update(context.Background(), secret("new")))
		after, err := r.syncSHA(context.Background(), ds)
		require.NoError(t, err)
		require.NotEqual(t, before, after)
	})

	t.Run("a missing token secret is an error, not a silently ignored one", func(t *testing.T) {
		r := &DeploymentSettingsReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).Build()}
		_, err := r.syncSHA(context.Background(), settings(siem))
		require.Error(t, err)
	})
}
