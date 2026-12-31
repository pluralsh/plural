package controller_test

import (
	"context"

	"github.com/pluralsh/plural/go/controller/internal/controller"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	common "github.com/pluralsh/plural/go/controller/internal/test/common"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/test/mocks"
	"github.com/samber/lo"
	"github.com/stretchr/testify/mock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

var _ = Describe("DeploymentSettings Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			deploymentSettingsName = "global"
			namespace              = "plrl-deploy-operator"
			id                     = "123"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      deploymentSettingsName,
			Namespace: namespace,
		}

		ds := &v1alpha1.DeploymentSettings{}
		ns := &corev1.Namespace{}
		BeforeAll(func() {
			By("creating the custom resource for the Kind Namespace")
			err := k8sClient.Get(ctx, types.NamespacedName{Name: namespace}, ns)
			if err != nil && errors.IsNotFound(err) {
				newNamespace := &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{
						Name: namespace,
					},
				}
				Expect(k8sClient.Create(ctx, newNamespace)).To(Succeed())
			}
			By("creating the custom resource for the Kind DeploymentSettings")
			err = k8sClient.Get(ctx, typeNamespacedName, ds)
			if err != nil && errors.IsNotFound(err) {
				resource := &v1alpha1.DeploymentSettings{
					ObjectMeta: metav1.ObjectMeta{
						Name:      deploymentSettingsName,
						Namespace: namespace,
					},
					Spec: v1alpha1.DeploymentSettingsSpec{
						AgentHelmValues:             &runtime.RawExtension{Raw: []byte(`{"foo":"bar"}`)},
						AgentHelmValuesTemplateable: lo.ToPtr(true),
					},
				}
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
			}
		})

		AfterAll(func() {
			resource := &v1alpha1.DeploymentSettings{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance DeploymentSettings")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})

		It("should successfully reconcile the update resource", func() {
			By("Reconciling the update resource")
			test := struct {
				returnResource *gqlclient.DeploymentSettingsFragment
				expectedStatus v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: lo.ToPtr("U6Z5LZ3OTX5VXTK3KPRJS7FFO6XRVW22ZW3AGZWZVF2HVVWXXPAQ===="),
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
							Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
						},
						{
							Type:   v1alpha1.ReadyConditionType.String(),
							Status: metav1.ConditionTrue,
							Reason: v1alpha1.ReadyConditionReason.String(),
						},
						{
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionTrue,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
				returnResource: &gqlclient.DeploymentSettingsFragment{
					ID: id,
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetDeploymentSettings", mock.Anything).Return(test.returnResource, nil)
			fakeConsoleClient.On("UpdateDeploymentSettings", mock.Anything, mock.MatchedBy(func(attr gqlclient.DeploymentSettingsAttributes) bool {
				return attr.AgentHelmValuesTemplateable != nil && *attr.AgentHelmValuesTemplateable
			})).Return(nil, nil)

			controllerReconciler := &controller.DeploymentSettingsReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			resource := &v1alpha1.DeploymentSettings{}
			err = k8sClient.Get(ctx, typeNamespacedName, resource)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(resource.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})
		It("should wait for PrometheusConnection secret", func() {
			test := struct {
				returnResource *gqlclient.DeploymentSettingsFragment
				expectedStatus v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: lo.ToPtr("U6Z5LZ3OTX5VXTK3KPRJS7FFO6XRVW22ZW3AGZWZVF2HVVWXXPAQ===="),
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
							Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
						},
						{
							Type:   v1alpha1.ReadyConditionType.String(),
							Status: metav1.ConditionFalse,
							Reason: v1alpha1.ReadyConditionReason.String(),
						},
						{
							Type:    v1alpha1.SynchronizedConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.SynchronizedConditionReasonError.String(),
							Message: "secrets \"test\" not found",
						},
					},
				},
				returnResource: &gqlclient.DeploymentSettingsFragment{
					ID: id,
				},
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			ds.Spec.PrometheusConnection = &v1alpha1.HTTPConnection{
				Host: "test",
				PasswordSecretRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: "test",
					},
					Key: "password",
				},
			}
			Expect(k8sClient.Update(ctx, ds)).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetDeploymentSettings", mock.Anything).Return(test.returnResource, nil)

			controllerReconciler := &controller.DeploymentSettingsReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Not(BeZero()))
			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(ds.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))

		})

		It("should wait for Loki secret", func() {
			test := struct {
				returnResource *gqlclient.DeploymentSettingsFragment
				expectedStatus v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: lo.ToPtr("U6Z5LZ3OTX5VXTK3KPRJS7FFO6XRVW22ZW3AGZWZVF2HVVWXXPAQ===="),
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
							Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
						},
						{
							Type:   v1alpha1.ReadyConditionType.String(),
							Status: metav1.ConditionFalse,
							Reason: v1alpha1.ReadyConditionReason.String(),
						},
						{
							Type:    v1alpha1.SynchronizedConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.SynchronizedConditionReasonError.String(),
							Message: "secrets \"test\" not found",
						},
					},
				},
				returnResource: &gqlclient.DeploymentSettingsFragment{
					ID: id,
				},
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			ds.Spec.LokiConnection = &v1alpha1.HTTPConnection{
				Host: "test",
				PasswordSecretRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: "test",
					},
					Key: "password",
				},
			}
			Expect(k8sClient.Update(ctx, ds)).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetDeploymentSettings", mock.Anything).Return(test.returnResource, nil)

			controllerReconciler := &controller.DeploymentSettingsReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Not(BeZero()))
			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(ds.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))

		})

		It("should wait for AI OpenAPI secret", func() {
			test := struct {
				returnResource *gqlclient.DeploymentSettingsFragment
				expectedStatus v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: lo.ToPtr("U6Z5LZ3OTX5VXTK3KPRJS7FFO6XRVW22ZW3AGZWZVF2HVVWXXPAQ===="),
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
							Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
						},
						{
							Type:   v1alpha1.ReadyConditionType.String(),
							Status: metav1.ConditionFalse,
							Reason: v1alpha1.ReadyConditionReason.String(),
						},
						{
							Type:    v1alpha1.SynchronizedConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.SynchronizedConditionReasonError.String(),
							Message: "secrets \"test\" not found",
						},
					},
				},
				returnResource: &gqlclient.DeploymentSettingsFragment{
					ID: id,
				},
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			ds.Spec.AI = &v1alpha1.AISettings{
				Enabled:  lo.ToPtr(true),
				Provider: lo.ToPtr(gqlclient.AiProviderOpenai),
				OpenAI: &v1alpha1.OpenAISettings{
					TokenSecretRef: corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "test",
						},
						Key: "password",
					},
				},
			}
			Expect(k8sClient.Update(ctx, ds)).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetDeploymentSettings", mock.Anything).Return(test.returnResource, nil)

			controllerReconciler := &controller.DeploymentSettingsReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Not(BeZero()))
			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(ds.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))

		})

		It("should wait for OpenAI token exchange client secret", func() {
			tokenSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "openai-token-secret",
					Namespace: namespace,
				},
				Data: map[string][]byte{
					"token": []byte("sk-test"),
				},
			}
			Expect(k8sClient.Create(ctx, tokenSecret)).To(Succeed())
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, tokenSecret)
			})

			test := struct {
				returnResource *gqlclient.DeploymentSettingsFragment
				expectedStatus v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: lo.ToPtr("U6Z5LZ3OTX5VXTK3KPRJS7FFO6XRVW22ZW3AGZWZVF2HVVWXXPAQ===="),
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
							Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
						},
						{
							Type:   v1alpha1.ReadyConditionType.String(),
							Status: metav1.ConditionFalse,
							Reason: v1alpha1.ReadyConditionReason.String(),
						},
						{
							Type:    v1alpha1.SynchronizedConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.SynchronizedConditionReasonError.String(),
							Message: `secrets "openai-oauth-secret" not found`,
						},
					},
				},
				returnResource: &gqlclient.DeploymentSettingsFragment{
					ID: id,
				},
			}

			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			// Earlier tests leave Prometheus/Loki specs that still reference a missing secret; those are
			// resolved before AI in genDeploymentSettingsAttr and would mask the token-exchange error.
			ds.Spec.PrometheusConnection = nil
			ds.Spec.LokiConnection = nil
			ds.Spec.AI = &v1alpha1.AISettings{
				Enabled:  lo.ToPtr(true),
				Provider: lo.ToPtr(gqlclient.AiProviderOpenai),
				OpenAI: &v1alpha1.OpenAISettings{
					TokenSecretRef: corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "openai-token-secret",
						},
						Key: "token",
					},
					TokenExchange: &v1alpha1.OAuth2TokenExchange{
						Enabled:  lo.ToPtr(true),
						TokenURL: lo.ToPtr("https://example.com/oauth/token"),
						ClientID: lo.ToPtr("client-id"),
						ClientSecretSecretRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "openai-oauth-secret",
							},
							Key: "clientSecret",
						},
					},
				},
			}
			Expect(k8sClient.Update(ctx, ds)).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetDeploymentSettings", mock.Anything).Return(test.returnResource, nil)

			controllerReconciler := &controller.DeploymentSettingsReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			result, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Not(BeZero()))
			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(ds.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should set xAI settings", func() {
			xaiSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "xai-secret",
					Namespace: namespace,
				},
				Data: map[string][]byte{
					"token": []byte("xai-token"),
				},
			}
			Expect(k8sClient.Create(ctx, xaiSecret)).To(Succeed())
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, xaiSecret)
			})

			Expect(k8sClient.Get(ctx, typeNamespacedName, ds)).NotTo(HaveOccurred())
			ds.Spec.PrometheusConnection = nil
			ds.Spec.LokiConnection = nil
			ds.Spec.AI = &v1alpha1.AISettings{
				Enabled:  lo.ToPtr(true),
				Provider: lo.ToPtr(gqlclient.AiProviderXai),
				XAI: &v1alpha1.OpenAISettings{
					Model:     lo.ToPtr("grok-4.5"),
					ToolModel: lo.ToPtr("grok-4.5"),
					BaseUrl:   lo.ToPtr("https://api.x.ai/v1"),
					TokenSecretRef: corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: "xai-secret",
						},
						Key: "token",
					},
				},
			}
			Expect(k8sClient.Update(ctx, ds)).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetDeploymentSettings", mock.Anything).Return(&gqlclient.DeploymentSettingsFragment{ID: id}, nil)
			fakeConsoleClient.On("UpdateDeploymentSettings", mock.Anything, mock.MatchedBy(func(attr gqlclient.DeploymentSettingsAttributes) bool {
				if attr.Ai == nil || attr.Ai.Provider == nil || *attr.Ai.Provider != gqlclient.AiProviderXai {
					return false
				}
				if attr.Ai.Xai == nil || attr.Ai.Xai.AccessToken == nil {
					return false
				}
				return *attr.Ai.Xai.AccessToken == "xai-token" &&
					lo.FromPtr(attr.Ai.Xai.Model) == "grok-4.5" &&
					lo.FromPtr(attr.Ai.Xai.ToolModel) == "grok-4.5" &&
					lo.FromPtr(attr.Ai.Xai.BaseURL) == "https://api.x.ai/v1"
			})).Return(nil, nil)

			controllerReconciler := &controller.DeploymentSettingsReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
		})
	})
})
