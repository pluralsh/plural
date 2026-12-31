package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

// The same secret name exists in the owner's namespace and another tenant's, with different contents, so a test can
// tell exactly which one was read.
func tenantSecrets(data func(ns string) map[string][]byte) []client.Object {
	var out []client.Object
	for _, ns := range []string{"tenant-a", "tenant-b"} {
		out = append(out, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: ns}, Data: data(ns)})
	}
	return out
}

func tenantClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	t.Cleanup(func() { utils.AllowCrossNamespaceSecrets(false) })
	utils.AllowCrossNamespaceSecrets(false)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func requireCrossNamespaceError(t *testing.T, err error, field string) {
	t.Helper()
	var cross *utils.CrossNamespaceSecretError
	require.ErrorAs(t, err, &cross)
	require.Equal(t, field, cross.Field)
}

func TestServiceDeploymentValuesFromIsRestrictedToItsNamespace(t *testing.T) {
	c := tenantClient(t, tenantSecrets(func(ns string) map[string][]byte { return map[string][]byte{"values.yaml": []byte("from: " + ns)} })...)
	r := &ServiceDeploymentReconciler{Client: c}
	ctx := context.Background()

	out, err := r.MergeHelmValues(ctx, "tenant-a", &corev1.SecretReference{Name: "shared", Namespace: "tenant-a"}, nil)
	require.NoError(t, err)
	require.Contains(t, *out, "from: tenant-a")

	out, err = r.MergeHelmValues(ctx, "tenant-a", &corev1.SecretReference{Name: "shared"}, nil)
	require.NoError(t, err)
	require.Contains(t, *out, "from: tenant-a", "an empty namespace is the service's own")

	_, err = r.MergeHelmValues(ctx, "tenant-a", &corev1.SecretReference{Name: "shared", Namespace: "tenant-b"}, nil)
	requireCrossNamespaceError(t, err, "spec.helm.valuesFrom")

	utils.AllowCrossNamespaceSecrets(true)
	out, err = r.MergeHelmValues(ctx, "tenant-a", &corev1.SecretReference{Name: "shared", Namespace: "tenant-b"}, nil)
	require.NoError(t, err)
	require.Contains(t, *out, "from: tenant-b")
}

func TestServiceDeploymentConfigurationRefIsRestrictedToItsNamespace(t *testing.T) {
	c := tenantClient(t, tenantSecrets(func(ns string) map[string][]byte { return map[string][]byte{"key": []byte(ns)} })...)
	r := &ServiceDeploymentReconciler{Client: c}
	svc := func(ref *corev1.SecretReference) *v1alpha1.ServiceDeployment {
		return &v1alpha1.ServiceDeployment{
			ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: "tenant-a"},
			Spec:       v1alpha1.ServiceSpec{ConfigurationRef: ref},
		}
	}

	conf, _, err := r.svcConfiguration(context.Background(), svc(&corev1.SecretReference{Name: "shared", Namespace: "tenant-a"}))
	require.NoError(t, err)
	require.Equal(t, "tenant-a", *conf[0].Value)

	_, _, err = r.svcConfiguration(context.Background(), svc(&corev1.SecretReference{Name: "shared", Namespace: "tenant-b"}))
	requireCrossNamespaceError(t, err, "spec.configurationRef")

	utils.AllowCrossNamespaceSecrets(true)
	conf, _, err = r.svcConfiguration(context.Background(), svc(&corev1.SecretReference{Name: "shared", Namespace: "tenant-b"}))
	require.NoError(t, err)
	require.Equal(t, "tenant-b", *conf[0].Value)
}

func TestObservabilityProviderCredentialsAreRestrictedToItsNamespace(t *testing.T) {
	c := tenantClient(t, tenantSecrets(func(ns string) map[string][]byte {
		return map[string][]byte{"apiKey": []byte("api-" + ns), "appKey": []byte("app-" + ns)}
	})...)
	r := &ObservabilityProviderReconciler{Client: c}
	other := &corev1.SecretReference{Name: "shared", Namespace: "tenant-b"}

	got, err := r.datadogCredentials(context.Background(), "tenant-a", &corev1.SecretReference{Name: "shared", Namespace: "tenant-a"})
	require.NoError(t, err)
	require.Equal(t, "api-tenant-a", got.APIKey)

	_, err = r.datadogCredentials(context.Background(), "tenant-a", other)
	requireCrossNamespaceError(t, err, "spec.credentials.datadog")

	_, err = r.newrelicCredentials(context.Background(), "tenant-a", other)
	requireCrossNamespaceError(t, err, "spec.credentials.newrelic")
}

// InfrastructureStack's secret refs have no namespace field, so they can only ever be read from the stack's own namespace.
// This pins that: a same named secret in another namespace is never read.
func TestInfrastructureStackSecretsAreAlwaysFromItsOwnNamespace(t *testing.T) {
	c := tenantClient(t, tenantSecrets(func(ns string) map[string][]byte { return map[string][]byte{"main.tf": []byte("from-" + ns)} })...)
	r := &InfrastructureStackReconciler{Client: c}
	stack := &v1alpha1.InfrastructureStack{
		ObjectMeta: metav1.ObjectMeta{Name: "stack", Namespace: "tenant-a"},
		Spec: v1alpha1.InfrastructureStackSpec{
			Files: []v1alpha1.StackFile{{MountPath: "/files", SecretRef: corev1.LocalObjectReference{Name: "shared"}}},
		},
	}

	attr, err := r.getStackAttributes(context.Background(), stack, &dynamicAttributes{})
	require.NoError(t, err)
	require.Len(t, attr.Files, 1)
	require.Equal(t, "from-tenant-a", attr.Files[0].Content)
}

func TestGlobalServiceConfigurationRefIsRestrictedToItsNamespace(t *testing.T) {
	c := tenantClient(t, tenantSecrets(func(string) map[string][]byte { return map[string][]byte{"key": []byte("v")} })...)
	r := &GlobalServiceReconciler{Client: c}
	gs := func(ns string) *v1alpha1.GlobalService {
		return &v1alpha1.GlobalService{
			ObjectMeta: metav1.ObjectMeta{Name: "gs", Namespace: "tenant-a"},
			Spec: v1alpha1.GlobalServiceSpec{
				Template: &v1alpha1.ServiceTemplate{ConfigurationRef: &corev1.SecretReference{Name: "shared", Namespace: ns}},
			},
		}
	}

	require.NoError(t, r.addConfigurationSecretRefs(context.Background(), gs("tenant-a")))
	requireCrossNamespaceError(t, r.addConfigurationSecretRefs(context.Background(), gs("tenant-b")), "spec.template.configurationRef")
}

func TestServiceContextSecretRefIsRestrictedToItsNamespace(t *testing.T) {
	c := tenantClient(t, tenantSecrets(func(string) map[string][]byte { return map[string][]byte{"key": []byte("v")} })...)
	r := &ServiceContextReconciler{Client: c}
	sc := &v1alpha1.ServiceContext{
		ObjectMeta: metav1.ObjectMeta{Name: "ctx", Namespace: "tenant-a"},
		Spec:       v1alpha1.ServiceContextSpec{SecretRef: &corev1.SecretReference{Name: "shared", Namespace: "tenant-b"}},
	}

	_, err := r.sync(context.Background(), sc, &v1alpha1.Project{})
	requireCrossNamespaceError(t, err, "spec.secretRef")
}
