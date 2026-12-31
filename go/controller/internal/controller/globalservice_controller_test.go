package controller_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	"github.com/stretchr/testify/mock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/internal/credentials"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/controller"
	common "github.com/pluralsh/plural/go/controller/internal/test/common"
	"github.com/pluralsh/plural/go/controller/internal/test/mocks"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

var _ = Describe("Global Service Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			serviceName = "global-service-test"
			clusterName = "cluster-test"
			repoName    = "repo-test"
			namespace   = "default"
			id          = "123"
			repoUrl     = "https://test"
			notExisting = "not-existing"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      serviceName,
			Namespace: namespace,
		}

		service := &v1alpha1.ServiceDeployment{}
		BeforeAll(func() {
			By("creating the custom resource for the Kind GlobalService")
			err := k8sClient.Get(ctx, typeNamespacedName, service)
			if err != nil && errors.IsNotFound(err) {
				resource := &v1alpha1.ServiceDeployment{
					ObjectMeta: metav1.ObjectMeta{
						Name:      serviceName,
						Namespace: namespace,
					},
					Spec: v1alpha1.ServiceSpec{
						Version:       lo.ToPtr("1.24"),
						ClusterRef:    corev1.ObjectReference{Name: clusterName, Namespace: namespace},
						RepositoryRef: &corev1.ObjectReference{Name: repoName, Namespace: namespace},
					},
				}
				Expect(common.MaybeCreate(k8sClient, resource, func(p *v1alpha1.ServiceDeployment) {
					p.Status.ID = lo.ToPtr(id)
				})).To(Succeed())

			}
			By("creating the custom resource for the Kind Cluster")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
				Spec: v1alpha1.ClusterSpec{
					Cloud: "aws",
				},
			}, func(p *v1alpha1.Cluster) {
				p.Status.ID = lo.ToPtr(id)
			})).To(Succeed())
			By("creating the custom resource for the Kind Repository")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.GitRepository{
				ObjectMeta: metav1.ObjectMeta{Name: repoName, Namespace: namespace},
				Spec: v1alpha1.GitRepositorySpec{
					Url: repoUrl,
				},
			}, func(p *v1alpha1.GitRepository) {
				p.Status.ID = lo.ToPtr(id)
				p.Status.Health = v1alpha1.GitHealthPullable
			})).To(Succeed())

			By("creating the custom resource for the Kind GlobalService")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.GlobalService{
				ObjectMeta: metav1.ObjectMeta{Name: serviceName, Namespace: namespace},
				Spec: v1alpha1.GlobalServiceSpec{
					Distro: lo.ToPtr(gqlclient.ClusterDistroGeneric),
					ServiceRef: &corev1.ObjectReference{
						Name:      serviceName,
						Namespace: namespace,
					},
					Template: &v1alpha1.ServiceTemplate{
						SyncConfig: &v1alpha1.SyncConfigAttributes{
							CreateNamespace: lo.ToPtr(false),
							Labels:          map[string]string{"a": "a"},
							Annotations:     map[string]string{"b": "b"},
						},
					},
				},
			}, nil)).To(Succeed())

		})

		AfterAll(func() {
			resource := &v1alpha1.Cluster{}
			err := k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance Cluster")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
			repo := &v1alpha1.GitRepository{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: repoName, Namespace: namespace}, repo)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance Repository")
			Expect(k8sClient.Delete(ctx, repo)).To(Succeed())
			notExistingSD := &v1alpha1.ServiceDeployment{}
			if k8sClient.Get(ctx, types.NamespacedName{Name: notExisting, Namespace: namespace}, notExistingSD) == nil {
				Expect(k8sClient.Delete(ctx, notExistingSD)).To(Succeed())
			}
		})

		It("should successfully reconcile the resource", func() {
			By("Create resource")
			test := struct {
				returnCreateService *gqlclient.GlobalServiceFragment
				expectedStatus      v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr("123"),
					SHA: lo.ToPtr("IOYJWGBAUZ7L7SUE6YN3HLM7VXTGIJ3ONLNW6WZ5NPBU52KSSUAA===="),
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
				returnCreateService: &gqlclient.GlobalServiceFragment{
					ID: "123",
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetGlobalServiceByName", mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, serviceName))
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("CreateGlobalService", mock.Anything, mock.Anything).Return(test.returnCreateService, nil)
			fakeConsoleClient.On("GetGlobalService", mock.Anything).Return(test.returnCreateService, nil)

			serviceReconciler := &controller.GlobalServiceReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err := serviceReconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			service := &v1alpha1.GlobalService{}
			err = k8sClient.Get(ctx, typeNamespacedName, service)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(service.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))

			controllerRef := metav1.GetControllerOf(service)
			Expect(controllerRef).NotTo(BeNil())
			Expect(controllerRef.Kind).To(Equal("ServiceDeployment"))
			Expect(controllerRef.Name).To(Equal(serviceName))
		})

		It("should wait for service deployment", func() {
			By("Service deployment not found")
			test := struct {
				returnCreateService *gqlclient.GlobalServiceFragment
				expectedStatus      v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr("123"),
					SHA: lo.ToPtr("IOYJWGBAUZ7L7SUE6YN3HLM7VXTGIJ3ONLNW6WZ5NPBU52KSSUAA===="),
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
							Message: "servicedeployments.deployments.plural.sh \"not-existing\" not found",
						},
					},
				},
				returnCreateService: &gqlclient.GlobalServiceFragment{
					ID: "123",
				},
			}

			gs := &v1alpha1.GlobalService{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, gs)).To(Succeed())
			gs.Spec.ServiceRef = &corev1.ObjectReference{
				Name:      "not-existing",
				Namespace: namespace,
			}
			Expect(k8sClient.Update(ctx, gs)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			serviceReconciler := &controller.GlobalServiceReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			resp, err := serviceReconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.RequeueAfter).ToNot(BeZero())

			service := &v1alpha1.GlobalService{}
			err = k8sClient.Get(ctx, typeNamespacedName, service)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(service.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should wait for service deployment", func() {
			By("Service deployment not ready yet")
			test := struct {
				returnCreateService *gqlclient.GlobalServiceFragment
				expectedStatus      v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr("123"),
					SHA: lo.ToPtr("IOYJWGBAUZ7L7SUE6YN3HLM7VXTGIJ3ONLNW6WZ5NPBU52KSSUAA===="),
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
							Message: "service is not ready",
						},
					},
				},
				returnCreateService: &gqlclient.GlobalServiceFragment{
					ID: "123",
				},
			}

			gs := &v1alpha1.GlobalService{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, gs)).To(Succeed())
			gs.Spec.ServiceRef = &corev1.ObjectReference{
				Name:      "not-existing",
				Namespace: namespace,
			}
			Expect(k8sClient.Update(ctx, gs)).To(Succeed())
			resource := &v1alpha1.ServiceDeployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "not-existing",
					Namespace: namespace,
				},
				Spec: v1alpha1.ServiceSpec{
					Version:       lo.ToPtr("1.24"),
					ClusterRef:    corev1.ObjectReference{Name: clusterName, Namespace: namespace},
					RepositoryRef: &corev1.ObjectReference{Name: repoName, Namespace: namespace},
				},
			}
			Expect(k8sClient.Create(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			serviceReconciler := &controller.GlobalServiceReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			resp, err := serviceReconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.RequeueAfter).ToNot(BeZero())

			service := &v1alpha1.GlobalService{}
			err = k8sClient.Get(ctx, typeNamespacedName, service)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(service.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should successfully reconcile the resource", func() {
			By("Delete resource")
			test := struct {
				returnCreateService *gqlclient.GlobalServiceFragment
			}{
				returnCreateService: &gqlclient.GlobalServiceFragment{
					ID: "123",
				},
			}

			Expect(common.MaybePatch(k8sClient, &v1alpha1.GlobalService{
				ObjectMeta: metav1.ObjectMeta{Name: serviceName, Namespace: namespace},
			}, func(p *v1alpha1.GlobalService) {
				p.Status.ID = lo.ToPtr(id)
				p.Status.SHA = lo.ToPtr("WAXTBLTM6PFWW6BBRLCPV2ILX2J4EOHQKDISWH4QAM5IODNRMBJQ====")
			})).To(Succeed())
			resource := &v1alpha1.GlobalService{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			err = k8sClient.Delete(ctx, resource)
			Expect(err).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetGlobalServiceByName", mock.Anything).Return(test.returnCreateService, nil)
			fakeConsoleClient.On("DeleteGlobalService", mock.Anything).Return(nil)
			serviceReconciler := &controller.GlobalServiceReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err = serviceReconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			service := &v1alpha1.GlobalService{}
			err = k8sClient.Get(ctx, typeNamespacedName, service)

			Expect(err.Error()).To(Equal("globalservices.deployments.plural.sh \"global-service-test\" not found"))
		})
		It("should successfully reconcile the resource", func() {
			By("Create from template")
			test := struct {
				returnCreateService *gqlclient.GlobalServiceFragment
				expectedStatus      v1alpha1.Status
			}{
				returnCreateService: &gqlclient.GlobalServiceFragment{
					ID: "123",
				},
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr("123"),
					SHA: lo.ToPtr("UGRGWOH2SGNMBJCLILLWETDKRMFIDDZ4NAVFMY7MW76QTW7QDTYQ===="),
					Conditions: []metav1.Condition{
						{
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionTrue,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
			}

			Expect(common.MaybeCreate(k8sClient, &v1alpha1.GlobalService{
				ObjectMeta: metav1.ObjectMeta{Name: serviceName, Namespace: namespace},
				Spec: v1alpha1.GlobalServiceSpec{
					Distro: lo.ToPtr(gqlclient.ClusterDistroGeneric),
					Template: &v1alpha1.ServiceTemplate{
						SyncConfig: &v1alpha1.SyncConfigAttributes{
							CreateNamespace: lo.ToPtr(false),
							Labels:          map[string]string{"a": "a"},
							Annotations:     map[string]string{"b": "b"},
						},
						RepositoryRef: &corev1.ObjectReference{
							Name:      repoName,
							Namespace: namespace,
						},
						Git: &v1alpha1.GitRef{
							Ref:    "main",
							Folder: "test",
						},
					},
				},
			}, nil)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetGlobalServiceByName", mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, serviceName))
			fakeConsoleClient.On("CreateGlobalServiceFromTemplate", mock.Anything, mock.Anything).Return(test.returnCreateService, nil)
			fakeConsoleClient.On("GetGlobalService", mock.Anything).Return(test.returnCreateService, nil)

			serviceReconciler := &controller.GlobalServiceReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err := serviceReconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			service := &v1alpha1.GlobalService{}
			err = k8sClient.Get(ctx, typeNamespacedName, service)
			Expect(err).NotTo(HaveOccurred())
		})

		It("should annotate configuration secrets referenced by the template", func() {
			const (
				configSecretName = "global-service-config"
				templateName     = "global-service-template-config"
			)

			configSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: configSecretName, Namespace: namespace},
				Data: map[string][]byte{
					"key": []byte("value"),
				},
			}
			Expect(k8sClient.Create(ctx, configSecret)).To(Succeed())
			defer func() {
				Expect(k8sClient.Delete(ctx, configSecret)).To(Succeed())
			}()

			templateNamespacedName := types.NamespacedName{Name: templateName, Namespace: namespace}
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.GlobalService{
				ObjectMeta: metav1.ObjectMeta{Name: templateName, Namespace: namespace},
				Spec: v1alpha1.GlobalServiceSpec{
					Distro: lo.ToPtr(gqlclient.ClusterDistroGeneric),
					Template: &v1alpha1.ServiceTemplate{
						ConfigurationRef: &corev1.SecretReference{
							Name:      configSecretName,
							Namespace: namespace,
						},
						RepositoryRef: &corev1.ObjectReference{
							Name:      repoName,
							Namespace: namespace,
						},
						Git: &v1alpha1.GitRef{
							Ref:    "main",
							Folder: "test",
						},
					},
				},
			}, nil)).To(Succeed())
			defer func() {
				Expect(k8sClient.Delete(ctx, &v1alpha1.GlobalService{
					ObjectMeta: metav1.ObjectMeta{Name: templateName, Namespace: namespace},
				})).To(Succeed())
			}()

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetGlobalServiceByName", mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, templateName))
			fakeConsoleClient.On("CreateGlobalServiceFromTemplate", mock.Anything, mock.Anything).Return(&gqlclient.GlobalServiceFragment{ID: "456"}, nil)
			fakeConsoleClient.On("GetGlobalService", mock.Anything).Return(&gqlclient.GlobalServiceFragment{ID: "456"}, nil)

			serviceReconciler := &controller.GlobalServiceReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err := serviceReconciler.Process(ctx, reconcile.Request{
				NamespacedName: templateNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())

			updatedSecret := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: configSecretName, Namespace: namespace}, updatedSecret)).To(Succeed())
			Expect(updatedSecret.GetAnnotations()).NotTo(BeNil())
			Expect(updatedSecret.GetAnnotations()[utils.OwnerRefAnnotation]).To(ContainSubstring(namespace + "/" + templateName))
		})
	})

})
