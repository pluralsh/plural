package controller_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/samber/lo"
	"github.com/stretchr/testify/mock"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/controller"
	common "github.com/pluralsh/plural/go/controller/internal/test/common"
	"github.com/pluralsh/plural/go/controller/internal/test/mocks"
)

var _ = Describe("Infrastructure Stack Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			secretName                 = "stack-secret"
			configMapName              = "stack-configmap"
			stackName                  = "stack-test"
			configMapStackName         = "stack-configmap-test"
			invalidClusterRefStackName = "invalid-cluster-ref-stack"
			invalidRepoRefStackName    = "invalid-repo-ref-stack"
			policyEngineStackName      = "stack-policy-engine-test"
			policyRepoName             = "policy-repo-test"
			clusterName                = "cluster-test"
			repoName                   = "repo-test"
			invalidRepoName            = "invalid-repo"
			namespace                  = "default"
			id                         = "123"
			policyRepoID               = "policy-repo-console-id"
			repoUrl                    = "https://test"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{Name: stackName, Namespace: namespace}
		configMapStackNamespacedName := types.NamespacedName{Name: configMapStackName, Namespace: namespace}
		invalidClusterRefTypeNamespacedName := types.NamespacedName{Name: invalidClusterRefStackName, Namespace: namespace}
		invalidRepoRefTypeNamespacedName := types.NamespacedName{Name: invalidRepoRefStackName, Namespace: namespace}
		policyEngineStackNamespacedName := types.NamespacedName{Name: policyEngineStackName, Namespace: namespace}

		BeforeAll(func() {
			By("creating the configuration secret")
			Expect(common.MaybeCreate(k8sClient, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
				Data: map[string][]byte{
					"secret": []byte("secret"),
				},
			}, nil)).To(Succeed())

			By("creating the configuration configmap")
			Expect(common.MaybeCreate(k8sClient, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: configMapName, Namespace: namespace},
				Data: map[string]string{
					"config-key": "config-value",
				},
			}, nil)).To(Succeed())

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

			By("creating the custom resource for the Kind InfrastructureStack")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: stackName, Namespace: namespace},
				Spec: v1alpha1.InfrastructureStackSpec{
					Name: lo.ToPtr(stackName),
					Type: gqlclient.StackTypePulumi,
					RepositoryRef: corev1.ObjectReference{
						Name:      repoName,
						Namespace: namespace,
					},
					ClusterRef: corev1.ObjectReference{
						Name:      clusterName,
						Namespace: namespace,
					},
					Git: v1alpha1.GitRef{
						Ref:    "main",
						Folder: "terraform",
					},
					Configuration: &v1alpha1.StackConfiguration{
						Version: lo.ToPtr("v0.0.1"),
						Pulumi: &v1alpha1.PulumiConfiguration{
							BackendUrl: lo.ToPtr("s3://pulumi-state"),
						},
					},
					Environment: []v1alpha1.StackEnvironment{
						{
							Name: "testSecret",
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: secretName,
								},
								Key: "secret",
							},
						},
						{
							Name:  "testValue",
							Value: lo.ToPtr("testValue"),
						},
					},
					Files: []v1alpha1.StackFile{
						{
							MountPath: "/opt/mnt",
							SecretRef: corev1.LocalObjectReference{
								Name: secretName,
							},
						},
					},
					JobSpec: &v1alpha1.JobSpec{
						Raw: &batchv1.JobSpec{
							Template: corev1.PodTemplateSpec{
								ObjectMeta: metav1.ObjectMeta{},
								Spec: corev1.PodSpec{
									Containers: []corev1.Container{
										{
											Name:  "test",
											Image: "test",
										},
									},
								},
							},
						},
					},
				},
			}, nil)).To(Succeed())

			By("creating a stack with both ConfigMapRef and SecretKeyRef environment variables")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: configMapStackName, Namespace: namespace},
				Spec: v1alpha1.InfrastructureStackSpec{
					Name: lo.ToPtr(configMapStackName),
					Type: gqlclient.StackTypeTerraform,
					RepositoryRef: corev1.ObjectReference{
						Name:      repoName,
						Namespace: namespace,
					},
					ClusterRef: corev1.ObjectReference{
						Name:      clusterName,
						Namespace: namespace,
					},
					Git: v1alpha1.GitRef{
						Ref:    "main",
						Folder: "terraform",
					},
					Configuration: &v1alpha1.StackConfiguration{
						Version: lo.ToPtr("v0.0.1"),
					},
					Environment: []v1alpha1.StackEnvironment{
						{
							Name: "testConfigMap",
							ConfigMapRef: &corev1.ConfigMapKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: configMapName,
								},
								Key: "config-key",
							},
						},
						{
							Name: "testSecret",
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: secretName,
								},
								Key: "secret",
							},
						},
						{
							Name:  "testValue",
							Value: lo.ToPtr("testValue"),
						},
					},
				},
			}, nil)).To(Succeed())

			By("creating stack")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: invalidClusterRefStackName, Namespace: namespace},
				Spec: v1alpha1.InfrastructureStackSpec{
					Name: lo.ToPtr(invalidClusterRefStackName),
					Type: gqlclient.StackTypeTerraform,
					RepositoryRef: corev1.ObjectReference{
						Name:      repoName,
						Namespace: namespace,
					},
					ClusterRef: corev1.ObjectReference{
						Name:      "invalid-cluster-ref",
						Namespace: namespace,
					},
					Git: v1alpha1.GitRef{
						Ref:    "main",
						Folder: "terraform",
					},
				},
			}, nil)).To(Succeed())

			By("creating repository")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.GitRepository{
				ObjectMeta: metav1.ObjectMeta{Name: invalidRepoName, Namespace: namespace},
				Spec:       v1alpha1.GitRepositorySpec{Url: repoUrl},
			}, nil)).To(Succeed())

			By("creating stack")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: invalidRepoRefStackName, Namespace: namespace},
				Spec: v1alpha1.InfrastructureStackSpec{
					Name: lo.ToPtr(invalidRepoRefStackName),
					Type: gqlclient.StackTypeTerraform,
					RepositoryRef: corev1.ObjectReference{
						Name:      invalidRepoName,
						Namespace: namespace,
					},
					ClusterRef: corev1.ObjectReference{
						Name:      clusterName,
						Namespace: namespace,
					},
					Git: v1alpha1.GitRef{
						Ref:    "main",
						Folder: "terraform",
					},
				},
			}, nil)).To(Succeed())

			By("creating GitRepository for policy engine")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.GitRepository{
				ObjectMeta: metav1.ObjectMeta{Name: policyRepoName, Namespace: namespace},
				Spec: v1alpha1.GitRepositorySpec{
					Url: "https://example.com/policies.git",
				},
			}, func(p *v1alpha1.GitRepository) {
				p.Status.ID = lo.ToPtr(policyRepoID)
				p.Status.Health = v1alpha1.GitHealthPullable
			})).To(Succeed())

			By("creating stack with policy engine repository settings")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: policyEngineStackName, Namespace: namespace},
				Spec: v1alpha1.InfrastructureStackSpec{
					Name: lo.ToPtr(policyEngineStackName),
					Type: gqlclient.StackTypeTerraform,
					RepositoryRef: corev1.ObjectReference{
						Name:      repoName,
						Namespace: namespace,
					},
					ClusterRef: corev1.ObjectReference{
						Name:      clusterName,
						Namespace: namespace,
					},
					Git: v1alpha1.GitRef{
						Ref:    "main",
						Folder: "terraform",
					},
					PolicyEngine: &v1alpha1.PolicyEngine{
						Type:           gqlclient.PolicyEngineTypeTrivy,
						CustomPolicies: lo.ToPtr(true),
						MaxSeverity:    lo.ToPtr(gqlclient.VulnSeverityHigh),
						RepositoryRef: &corev1.ObjectReference{
							Name:      policyRepoName,
							Namespace: namespace,
						},
						Git: &v1alpha1.GitRef{
							Ref:    "main",
							Folder: "policies",
						},
					},
				},
			}, nil)).To(Succeed())

		})

		AfterAll(func() {
			secret := &corev1.Secret{}
			err := k8sClient.Get(ctx, types.NamespacedName{Name: secretName, Namespace: namespace}, secret)
			Expect(err).NotTo(HaveOccurred())
			By("Cleanup the secret")
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())

			configMap := &corev1.ConfigMap{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: configMapName, Namespace: namespace}, configMap)
			Expect(err).NotTo(HaveOccurred())
			By("Cleanup the configmap")
			Expect(k8sClient.Delete(ctx, configMap)).To(Succeed())

			resource := &v1alpha1.Cluster{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, resource)
			Expect(err).NotTo(HaveOccurred())
			By("Cleanup the specific resource instance Cluster")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())

			repo := &v1alpha1.GitRepository{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: repoName, Namespace: namespace}, repo)
			Expect(err).NotTo(HaveOccurred())
			By("Cleanup the specific resource instance Repository")
			Expect(k8sClient.Delete(ctx, repo)).To(Succeed())

			stack := &v1alpha1.InfrastructureStack{}
			err = k8sClient.Get(ctx, typeNamespacedName, stack)
			if err == nil {
				By("Cleanup the specific resource instance InfrastructureStack")
				Expect(k8sClient.Delete(ctx, stack)).To(Succeed())
			}

			err = k8sClient.Get(ctx, configMapStackNamespacedName, stack)
			if err == nil {
				By("Cleanup the configmap stack resource")
				Expect(k8sClient.Delete(ctx, stack)).To(Succeed())
			}

			err = k8sClient.Get(ctx, invalidClusterRefTypeNamespacedName, stack)
			if err == nil {
				By("cleanup stack")
				Expect(k8sClient.Delete(ctx, stack)).To(Succeed())
			}

			err = k8sClient.Get(ctx, types.NamespacedName{Name: invalidRepoName, Namespace: namespace}, repo)
			Expect(err).NotTo(HaveOccurred())
			By("cleanup repository")
			Expect(k8sClient.Delete(ctx, repo)).To(Succeed())

			err = k8sClient.Get(ctx, invalidRepoRefTypeNamespacedName, stack)
			if err == nil {
				By("cleanup stack")
				Expect(k8sClient.Delete(ctx, stack)).To(Succeed())
			}

			err = k8sClient.Get(ctx, policyEngineStackNamespacedName, stack)
			if err == nil {
				By("cleanup policy engine stack")
				Expect(k8sClient.Delete(ctx, stack)).To(Succeed())
			}

			policyRepo := &v1alpha1.GitRepository{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: policyRepoName, Namespace: namespace}, policyRepo)
			Expect(err).NotTo(HaveOccurred())
			By("cleanup policy git repository")
			Expect(k8sClient.Delete(ctx, policyRepo)).To(Succeed())
		})

		It("should successfully reconcile the resource InfrastructureStack", func() {
			By("Create Stack")
			test := struct {
				returnCreateStack *gqlclient.InfrastructureStackFragment
				expectedStatus    v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID: lo.ToPtr(id),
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
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionFalse,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
				returnCreateStack: &gqlclient.InfrastructureStackFragment{
					ID: lo.ToPtr(id),
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetStackByName", mock.Anything, mock.Anything).Return(nil, nil)
			fakeConsoleClient.On("CreateStack", mock.Anything, mock.MatchedBy(func(attributes gqlclient.StackAttributes) bool {
				return attributes.Configuration != nil &&
					attributes.Configuration.Pulumi != nil &&
					lo.FromPtr(attributes.Configuration.Pulumi.BackendURL) == "s3://pulumi-state"
			})).Return(test.returnCreateStack, nil)
			reconciler := &controller.InfrastructureStackReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := reconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			resource := &v1alpha1.InfrastructureStack{}
			err = k8sClient.Get(ctx, typeNamespacedName, resource)

			Expect(err).NotTo(HaveOccurred())
			Expect(resource.Status.SHA).NotTo(BeNil())
			sanitized := common.SanitizeStatusConditions(resource.Status)
			sanitized.SHA = nil
			Expect(sanitized).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should successfully reconcile and update previously created stack", func() {
			test := struct {
				returnCreateStack *gqlclient.InfrastructureStackFragment
				returnResource    *gqlclient.InfrastructureStackIDFragment
				expectedStatus    v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID: lo.ToPtr(id),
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
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionFalse,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
				returnResource: &gqlclient.InfrastructureStackIDFragment{
					ID: lo.ToPtr(id),
				},
				returnCreateStack: &gqlclient.InfrastructureStackFragment{
					ID: lo.ToPtr(id),
				},
			}

			Expect(common.MaybePatchObject(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: stackName, Namespace: namespace},
			}, func(stack *v1alpha1.InfrastructureStack) {
				stack.Spec.JobSpec = &v1alpha1.JobSpec{
					Containers: []*v1alpha1.Container{
						{
							Image: "test",
							Args:  lo.ToSlicePtr([]string{"a", "b", "c"}),
							EnvFrom: []*v1alpha1.EnvFrom{
								{
									ConfigMap: "a",
								},
								{
									Secret: "b",
								},
							},
							Env: []*v1alpha1.Env{
								{
									Name:  "a",
									Value: "b",
								},
								{
									Name:  "c",
									Value: "d",
								},
							},
						},
					},
					ServiceAccount: lo.ToPtr("test2"),
				}
			})).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetStackByName", mock.Anything, mock.Anything).Return(test.returnResource, nil)
			fakeConsoleClient.On("UpdateStack", mock.Anything, mock.Anything, mock.Anything).Return(test.returnCreateStack, nil)
			fakeConsoleClient.On("GetStackStatus", mock.Anything, mock.Anything).Return(&gqlclient.InfrastructureStackStatusFragment{
				Status: gqlclient.StackStatusSuccessful,
			}, nil)

			reconciler := &controller.InfrastructureStackReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err := reconciler.Process(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			resource := &v1alpha1.InfrastructureStack{}
			err = k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			Expect(resource.Status.SHA).NotTo(BeNil())
			sanitized := common.SanitizeStatusConditions(resource.Status)
			sanitized.SHA = nil
			Expect(sanitized).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should successfully reconcile the resource", func() {
			By("Delete resource")
			test := struct {
				returnResource *gqlclient.InfrastructureStackFragment
			}{
				returnResource: &gqlclient.InfrastructureStackFragment{
					ID: lo.ToPtr(id),
				},
			}

			Expect(common.MaybePatch(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: stackName, Namespace: namespace},
			}, func(p *v1alpha1.InfrastructureStack) {
				p.Status.ID = lo.ToPtr(id)
			})).To(Succeed())
			resource := &v1alpha1.InfrastructureStack{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			err = k8sClient.Delete(ctx, resource)
			Expect(err).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetFullStackByName", mock.Anything, mock.Anything).Return(test.returnResource, nil)
			fakeConsoleClient.On("DeleteStack", mock.Anything, mock.Anything).Return(nil)
			reconciler := &controller.InfrastructureStackReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err = reconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			service := &v1alpha1.InfrastructureStack{}
			err = k8sClient.Get(ctx, typeNamespacedName, service)
			Expect(err).NotTo(HaveOccurred())
		})

		It("should successfully reconcile a stack with ConfigMapRef environment variable", func() {
			By("Create Stack with ConfigMapRef env")
			returnCreateStack := &gqlclient.InfrastructureStackFragment{
				ID: lo.ToPtr(id),
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetStackByName", mock.Anything, mock.Anything).Return(nil, nil)
			fakeConsoleClient.On("CreateStack", mock.Anything, mock.Anything).Return(returnCreateStack, nil)
			reconciler := &controller.InfrastructureStackReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := reconciler.Process(ctx, reconcile.Request{
				NamespacedName: configMapStackNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			resource := &v1alpha1.InfrastructureStack{}
			err = k8sClient.Get(ctx, configMapStackNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			Expect(resource.Status.ID).To(Equal(lo.ToPtr(id)))
			Expect(resource.Status.SHA).NotTo(BeNil())

			By("verifying the ConfigMap gets the owner-ref annotation")
			configMap := &corev1.ConfigMap{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: configMapName, Namespace: namespace}, configMap)
			Expect(err).NotTo(HaveOccurred())
			Expect(configMap.GetAnnotations()).To(HaveKeyWithValue("deployments.plural.sh/owner-ref", "deployments.plural.sh/InfrastructureStack/default/stack-configmap-test"))
		})

		It("should trigger update when ConfigMap value changes", func() {
			By("Set up existing stack ID")
			Expect(common.MaybePatch(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: configMapStackName, Namespace: namespace},
			}, func(p *v1alpha1.InfrastructureStack) {
				p.Status.ID = lo.ToPtr(id)
			})).To(Succeed())

			By("Recording initial SHA")
			resource := &v1alpha1.InfrastructureStack{}
			err := k8sClient.Get(ctx, configMapStackNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			initialSHA := resource.Status.SHA
			Expect(initialSHA).NotTo(BeNil())

			By("Updating ConfigMap value")
			Expect(common.MaybePatchObject(k8sClient, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: configMapName, Namespace: namespace},
			}, func(cm *corev1.ConfigMap) {
				cm.Data["config-key"] = "updated-config-value"
			})).To(Succeed())

			returnStack := &gqlclient.InfrastructureStackFragment{
				ID: lo.ToPtr(id),
			}
			returnStackID := &gqlclient.InfrastructureStackIDFragment{
				ID: lo.ToPtr(id),
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetStackByName", mock.Anything, mock.Anything).Return(returnStackID, nil)
			fakeConsoleClient.On("UpdateStack", mock.Anything, mock.Anything, mock.Anything).Return(returnStack, nil)
			fakeConsoleClient.On("GetStackStatus", mock.Anything, mock.Anything).Return(&gqlclient.InfrastructureStackStatusFragment{
				Status: gqlclient.StackStatusSuccessful,
			}, nil)
			reconciler := &controller.InfrastructureStackReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err = reconciler.Process(ctx, reconcile.Request{NamespacedName: configMapStackNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			By("verifying UpdateStack was called due to SHA change")
			fakeConsoleClient.AssertCalled(GinkgoT(), "UpdateStack", mock.Anything, mock.Anything, mock.Anything)

			By("verifying SHA was updated")
			err = k8sClient.Get(ctx, configMapStackNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			Expect(resource.Status.SHA).NotTo(BeNil())
			Expect(resource.Status.SHA).NotTo(Equal(initialSHA))
		})

		It("should trigger update when Secret value changes", func() {
			// Uses configMapStackName which also has a SecretKeyRef env var added in BeforeAll.
			By("Recording initial SHA from previous reconcile")
			resource := &v1alpha1.InfrastructureStack{}
			err := k8sClient.Get(ctx, configMapStackNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			initialSHA := resource.Status.SHA
			Expect(initialSHA).NotTo(BeNil())

			By("Updating the Secret value referenced by the stack")
			Expect(common.MaybePatchObject(k8sClient, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			}, func(s *corev1.Secret) {
				s.Data["secret"] = []byte("updated-secret-value")
			})).To(Succeed())

			returnStack := &gqlclient.InfrastructureStackFragment{ID: lo.ToPtr(id)}
			returnStackID := &gqlclient.InfrastructureStackIDFragment{ID: lo.ToPtr(id)}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetStackByName", mock.Anything, mock.Anything).Return(returnStackID, nil)
			fakeConsoleClient.On("UpdateStack", mock.Anything, mock.Anything, mock.Anything).Return(returnStack, nil)
			fakeConsoleClient.On("GetStackStatus", mock.Anything, mock.Anything).Return(&gqlclient.InfrastructureStackStatusFragment{
				Status: gqlclient.StackStatusSuccessful,
			}, nil)
			reconciler := &controller.InfrastructureStackReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err = reconciler.Process(ctx, reconcile.Request{NamespacedName: configMapStackNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			By("verifying UpdateStack was called due to secret value change")
			fakeConsoleClient.AssertCalled(GinkgoT(), "UpdateStack", mock.Anything, mock.Anything, mock.Anything)

			By("verifying SHA was updated to reflect new secret values")
			err = k8sClient.Get(ctx, configMapStackNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			Expect(resource.Status.SHA).NotTo(BeNil())
			Expect(resource.Status.SHA).NotTo(Equal(initialSHA))

			By("Restoring the secret value")
			Expect(common.MaybePatchObject(k8sClient, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			}, func(s *corev1.Secret) {
				s.Data["secret"] = []byte("secret")
			})).To(Succeed())
		})

		It("should detect invalid cluster ref and update conditions accordingly", func() {
			By("create stack")
			test := struct {
				returnCreateStack *gqlclient.InfrastructureStackFragment
				expectedStatus    v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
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
							Message: "clusters.deployments.plural.sh \"invalid-cluster-ref\" not found",
						},
					},
				},
				returnCreateStack: &gqlclient.InfrastructureStackFragment{
					ID: lo.ToPtr(id),
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("CreateStack", mock.Anything, mock.Anything).Return(test.returnCreateStack, nil)
			reconciler := &controller.InfrastructureStackReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			result, err := reconciler.Process(ctx, reconcile.Request{
				NamespacedName: invalidClusterRefTypeNamespacedName,
			})

			Expect(result).NotTo(BeNil())
			Expect(result.RequeueAfter).NotTo(BeZero())
			Expect(err).NotTo(HaveOccurred())

			resource := &v1alpha1.InfrastructureStack{}
			err = k8sClient.Get(ctx, invalidClusterRefTypeNamespacedName, resource)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(resource.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should pass policy engine repository and git settings to CreateStack", func() {
			var captured gqlclient.StackAttributes
			returnCreateStack := &gqlclient.InfrastructureStackFragment{
				ID: lo.ToPtr(id),
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetStackByName", mock.Anything, mock.Anything).Return(nil, nil)
			fakeConsoleClient.On("CreateStack", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
				captured = args.Get(1).(gqlclient.StackAttributes)
			}).Return(returnCreateStack, nil)

			reconciler := &controller.InfrastructureStackReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := reconciler.Process(ctx, reconcile.Request{
				NamespacedName: policyEngineStackNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(captured.PolicyEngine).NotTo(BeNil())
			pe := captured.PolicyEngine
			Expect(pe.Type).To(Equal(gqlclient.PolicyEngineTypeTrivy))
			Expect(pe.CustomPolicies).NotTo(BeNil())
			Expect(*pe.CustomPolicies).To(BeTrue())
			Expect(pe.MaxSeverity).NotTo(BeNil())
			Expect(*pe.MaxSeverity).To(Equal(gqlclient.VulnSeverityHigh))
			Expect(pe.RepositoryID).NotTo(BeNil())
			Expect(*pe.RepositoryID).To(Equal(policyRepoID))
			Expect(pe.Git).NotTo(BeNil())
			Expect(pe.Git.Ref).To(Equal("main"))
			Expect(pe.Git.Folder).To(Equal("policies"))
		})

		It("should send tags in a stable order so the attributes hash doesn't churn", func() {
			Expect(common.MaybePatchObject(k8sClient, &v1alpha1.InfrastructureStack{
				ObjectMeta: metav1.ObjectMeta{Name: policyEngineStackNamespacedName.Name, Namespace: policyEngineStackNamespacedName.Namespace},
			}, func(s *v1alpha1.InfrastructureStack) {
				s.Spec.Tags = map[string]string{"zeta": "1", "alpha": "2", "mid": "3", "beta": "4"}
			})).To(Succeed())
			DeferCleanup(func() {
				Expect(common.MaybePatchObject(k8sClient, &v1alpha1.InfrastructureStack{
					ObjectMeta: metav1.ObjectMeta{Name: policyEngineStackNamespacedName.Name, Namespace: policyEngineStackNamespacedName.Namespace},
				}, func(s *v1alpha1.InfrastructureStack) {
					s.Spec.Tags = nil
				})).To(Succeed())
			})

			var captured []gqlclient.StackAttributes
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetStackByName", mock.Anything, mock.Anything).Return(nil, nil)
			fakeConsoleClient.On("CreateStack", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
				captured = append(captured, args.Get(1).(gqlclient.StackAttributes))
			}).Return(&gqlclient.InfrastructureStackFragment{ID: lo.ToPtr(id)}, nil)

			reconciler := &controller.InfrastructureStackReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			for range 5 {
				_, err := reconciler.Process(ctx, reconcile.Request{NamespacedName: policyEngineStackNamespacedName})
				Expect(err).NotTo(HaveOccurred())
			}

			Expect(captured).To(HaveLen(5))
			for _, attrs := range captured {
				names := lo.Map(attrs.Tags, func(t *gqlclient.TagAttributes, _ int) string { return t.Name })
				Expect(names).To(Equal([]string{"alpha", "beta", "mid", "zeta"}))
			}
		})

		It("should detect invalid repo ref and set conditions accordingly", func() {
			By("create stack")
			test := struct {
				returnCreateStack *gqlclient.InfrastructureStackFragment
				expectedStatus    v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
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
							Message: "repository is not ready",
						},
					},
				},
				returnCreateStack: &gqlclient.InfrastructureStackFragment{
					ID: lo.ToPtr(id),
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("CreateStack", mock.Anything, mock.Anything).Return(test.returnCreateStack, nil)
			reconciler := &controller.InfrastructureStackReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			result, err := reconciler.Process(ctx, reconcile.Request{
				NamespacedName: invalidRepoRefTypeNamespacedName,
			})

			Expect(result).NotTo(BeNil())
			Expect(result.RequeueAfter).NotTo(BeZero())
			Expect(err).NotTo(HaveOccurred())

			resource := &v1alpha1.InfrastructureStack{}
			err = k8sClient.Get(ctx, invalidRepoRefTypeNamespacedName, resource)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(resource.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

	})

})
