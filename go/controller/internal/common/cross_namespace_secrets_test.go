package common_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

// ServiceTemplateAttributes is shared by GlobalService, ManagedNamespace and preview environment templates, so this
// covers the configuration secret each of them can reference.
func TestServiceTemplateConfigurationRefIsRestrictedToTheOwnersNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	secret := func(ns string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: ns}, Data: map[string][]byte{"key": []byte(ns)}}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret("tenant-a"), secret("tenant-b")).Build()
	tpl := func(ns string) *v1alpha1.ServiceTemplate {
		return &v1alpha1.ServiceTemplate{ConfigurationRef: &corev1.SecretReference{Name: "shared", Namespace: ns}}
	}
	t.Cleanup(func() { utils.AllowCrossNamespaceSecrets(false) })
	utils.AllowCrossNamespaceSecrets(false)

	attr, err := common.ServiceTemplateAttributes(context.Background(), c, "tenant-a", tpl("tenant-a"), nil)
	require.NoError(t, err)
	require.Equal(t, "tenant-a", *attr.Configuration[0].Value)

	attr, err = common.ServiceTemplateAttributes(context.Background(), c, "tenant-a", tpl(""), nil)
	require.NoError(t, err)
	require.Equal(t, "tenant-a", *attr.Configuration[0].Value, "an empty namespace is the owner's")

	_, err = common.ServiceTemplateAttributes(context.Background(), c, "tenant-a", tpl("tenant-b"), nil)
	var cross *utils.CrossNamespaceSecretError
	require.ErrorAs(t, err, &cross)

	utils.AllowCrossNamespaceSecrets(true)
	attr, err = common.ServiceTemplateAttributes(context.Background(), c, "tenant-a", tpl("tenant-b"), nil)
	require.NoError(t, err)
	require.Equal(t, "tenant-b", *attr.Configuration[0].Value)
}
