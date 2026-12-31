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

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/controller"
	common "github.com/pluralsh/plural/go/controller/internal/test/common"
	"github.com/pluralsh/plural/go/controller/internal/test/mocks"
)

var _ = Describe("SCM Connection Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			scmName         = "scm-connection-test"
			scmType         = gqlclient.ScmTypeGithub
			namespace       = "default"
			id              = "123"
			secretName      = "test-secret"
			readonlyScmName = "readonly-scm-connection"
			readonlyScmID   = "readonly"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      scmName,
			Namespace: namespace,
		}

		readonlyTypeNamespacedName := types.NamespacedName{
			Namespace: namespace,
			Name:      readonlyScmName,
		}

		secretNamespacedName := types.NamespacedName{
			Name:      secretName,
			Namespace: namespace,
		}

		BeforeAll(func() {
			By("creating the secret")
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: namespace,
				},
				StringData: map[string]string{
					"token": "test-token",
				},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())

			By("creating the custom resource for the Kind ScmConnection")
			scm := &v1alpha1.ScmConnection{}
			if err := k8sClient.Get(ctx, typeNamespacedName, scm); err == nil {
				Expect(k8sClient.Delete(ctx, scm)).To(Succeed())
			}
			resource := &v1alpha1.ScmConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      scmName,
					Namespace: namespace,
				},
				Spec: v1alpha1.ScmConnectionSpec{
					Name: scmName,
					Type: scmType,
					TokenSecretRef: &corev1.SecretReference{
						Name:      "test-secret",
						Namespace: namespace,
					},
				},
			}
			Expect(k8sClient.Create(ctx, resource)).To(Succeed())

			By("creating readonly custom resource for the Kind ScmConnection")
			scm = &v1alpha1.ScmConnection{}
			if err := k8sClient.Get(ctx, readonlyTypeNamespacedName, scm); err == nil {
				Expect(k8sClient.Delete(ctx, scm)).To(Succeed())
			}
			resource = &v1alpha1.ScmConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      readonlyScmName,
					Namespace: namespace,
				},
				Spec: v1alpha1.ScmConnectionSpec{
					Name: readonlyScmName,
					Type: scmType,
				},
			}
			Expect(k8sClient.Create(ctx, resource)).To(Succeed())
		})

		AfterAll(func() {
			secret := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, secretNamespacedName, secret)).To(Succeed())
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())

			scm := &v1alpha1.ScmConnection{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: scmName, Namespace: namespace}, scm); err == nil {
				By("Cleanup the specific resource instance ScmConnection")
				Expect(k8sClient.Delete(ctx, scm)).To(Succeed())
			}
		})

		It("should successfully reconcile the resource on create", func() {
			By("Create resource")
			test := struct {
				returnGetScmConnection *gqlclient.ScmConnectionFragment
				expectedStatus         v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: nil,
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.ReadonlyConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.ReadonlyConditionType.String(),
							Message: "",
						},
						{
							Type:    v1alpha1.ReadyConditionType.String(),
							Status:  metav1.ConditionTrue,
							Reason:  v1alpha1.ReadyConditionReason.String(),
							Message: "",
						},
						{
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionTrue,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
				returnGetScmConnection: &gqlclient.ScmConnectionFragment{
					ID: id,
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetScmConnectionByName", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, scmName)).Once()
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(false, nil).Once()
			fakeConsoleClient.On("CreateScmConnection", mock.Anything, mock.Anything).Return(test.returnGetScmConnection, nil)
			scmReconciler := &controller.ScmConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := scmReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			scm := &v1alpha1.ScmConnection{}
			err = k8sClient.Get(ctx, typeNamespacedName, scm)

			Expect(err).NotTo(HaveOccurred())
			Expect(scm.Status.SHA).NotTo(BeNil())
			test.expectedStatus.SHA = scm.Status.SHA
			Expect(common.SanitizeStatusConditions(scm.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))

		})

		It("updates the managed SCM connection when the referenced Secret changes", func() {
			By("Update resource")
			test := struct {
				returnGetScmConnection *gqlclient.ScmConnectionFragment
				expectedStatus         v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: nil,
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.ReadonlyConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.ReadonlyConditionType.String(),
							Message: "",
						},
						{
							Type:    v1alpha1.ReadyConditionType.String(),
							Status:  metav1.ConditionTrue,
							Reason:  v1alpha1.ReadyConditionReason.String(),
							Message: "",
						},
						{
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionTrue,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
				returnGetScmConnection: &gqlclient.ScmConnectionFragment{
					ID: id,
				},
			}

			scmBeforeSecretChange := &v1alpha1.ScmConnection{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, scmBeforeSecretChange)).To(Succeed())
			Expect(scmBeforeSecretChange.Status.SHA).NotTo(BeNil())

			secret := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, secretNamespacedName, secret)).To(Succeed())
			secret.Data["token"] = []byte("rotated-token")
			Expect(k8sClient.Update(ctx, secret)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(true, nil).Once()
			fakeConsoleClient.On("UpdateScmConnection", mock.Anything, mock.Anything, mock.Anything).Return(test.returnGetScmConnection, nil).Once()
			serviceReconciler := &controller.ScmConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := serviceReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			scm := &v1alpha1.ScmConnection{}
			err = k8sClient.Get(ctx, typeNamespacedName, scm)

			Expect(err).NotTo(HaveOccurred())
			Expect(scm.Status.SHA).NotTo(BeNil())
			Expect(*scm.Status.SHA).NotTo(Equal(*scmBeforeSecretChange.Status.SHA))
			test.expectedStatus.SHA = scm.Status.SHA
			Expect(common.SanitizeStatusConditions(scm.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should successfully reconcile the resource", func() {
			By("Delete resource")
			resource := &v1alpha1.ScmConnection{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			err = k8sClient.Delete(ctx, resource)
			Expect(err).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetScmConnectionByName", mock.Anything, mock.Anything).Return(nil, nil).Once()
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(true, nil).Once()
			fakeConsoleClient.On("DeleteScmConnection", mock.Anything, mock.Anything).Return(nil).Once()
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(false, nil).Once()
			scmReconciler := &controller.ScmConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			// Reconcile once to initiate ScmConnection deletion from the API
			_, err = scmReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			// Second reconcile sees that the object no longer exists in the API and removes the finalizer.
			_, err = scmReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			scm := &v1alpha1.ScmConnection{}
			err = k8sClient.Get(ctx, typeNamespacedName, scm)
			Expect(err).To(HaveOccurred())
		})

		It("should requeue reconcile when tokenSecretRef is nil", func() {
			test := struct {
				returnGetScmConnection *gqlclient.ScmConnectionFragment
				expectedStatus         v1alpha1.Status
			}{
				&gqlclient.ScmConnectionFragment{
					ID:   readonlyScmID,
					Name: readonlyScmName,
				},
				v1alpha1.Status{
					ID:  nil,
					SHA: nil,
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.ReadonlyConditionType.String(),
							Status:  metav1.ConditionTrue,
							Reason:  v1alpha1.ReadonlyConditionType.String(),
							Message: v1alpha1.ReadonlyTrueConditionMessage.String(),
						},
						{
							Type:   v1alpha1.ReadyConditionType.String(),
							Status: metav1.ConditionFalse,
							Reason: v1alpha1.ReadyConditionReason.String(),
						},
						{
							Type:    v1alpha1.SynchronizedConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.SynchronizedConditionReasonNotFound.String(),
							Message: v1alpha1.SynchronizedNotFoundConditionMessage.String(),
						},
					},
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetScmConnectionByName", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, readonlyScmName))
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(false, nil)

			scmReconciler := &controller.ScmConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := scmReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: readonlyTypeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			scm := &v1alpha1.ScmConnection{}
			err = k8sClient.Get(ctx, readonlyTypeNamespacedName, scm)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(scm.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should successfully reconcile readonly resource", func() {
			test := struct {
				returnGetScmConnection *gqlclient.ScmConnectionFragment
				expectedStatus         v1alpha1.Status
			}{
				&gqlclient.ScmConnectionFragment{
					ID:   readonlyScmID,
					Name: readonlyScmName,
				},
				v1alpha1.Status{
					ID:  lo.ToPtr(readonlyScmID),
					SHA: nil,
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.ReadonlyConditionType.String(),
							Status:  metav1.ConditionTrue,
							Reason:  v1alpha1.ReadonlyConditionType.String(),
							Message: v1alpha1.ReadonlyTrueConditionMessage.String(),
						},
						{
							Type:    v1alpha1.ReadyConditionType.String(),
							Status:  metav1.ConditionTrue,
							Reason:  v1alpha1.ReadyConditionReason.String(),
							Message: "",
						},
						{
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionTrue,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetScmConnectionByName", mock.Anything, mock.Anything).Return(test.returnGetScmConnection, nil)
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(true, nil)

			scmReconciler := &controller.ScmConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := scmReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: readonlyTypeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			scm := &v1alpha1.ScmConnection{}
			err = k8sClient.Get(ctx, readonlyTypeNamespacedName, scm)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(scm.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})
	})
})

var _ = Describe("GitRepository owner reference cleanup", Ordered, func() {
	Context("when reconciling a resource with GitRepository owner refs", func() {
		const (
			scmName    = "scm-with-owner-refs"
			scmType    = gqlclient.ScmTypeGithub
			namespace  = "default"
			id         = "456"
			secretName = "test-secret-owner-refs"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      scmName,
			Namespace: namespace,
		}

		secretNamespacedName := types.NamespacedName{
			Name:      secretName,
			Namespace: namespace,
		}

		BeforeAll(func() {
			By("creating the secret")
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: namespace,
				},
				StringData: map[string]string{
					"token": "test-token",
				},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())

			By("creating the custom resource for the Kind ScmConnection with GitRepository owner refs")
			scm := &v1alpha1.ScmConnection{}
			if err := k8sClient.Get(ctx, typeNamespacedName, scm); err == nil {
				Expect(k8sClient.Delete(ctx, scm)).To(Succeed())
			}
			resource := &v1alpha1.ScmConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      scmName,
					Namespace: namespace,
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: "deployments.plural.sh/v1alpha1",
							Kind:       "GitRepository",
							Name:       "test-repo-1",
							UID:        "11111111-1111-1111-1111-111111111111",
						},
						{
							APIVersion: "deployments.plural.sh/v1alpha1",
							Kind:       "GitRepository",
							Name:       "test-repo-2",
							UID:        "22222222-2222-2222-2222-222222222222",
						},
						{
							APIVersion: "apps/v1",
							Kind:       "Deployment",
							Name:       "some-deployment",
							UID:        "33333333-3333-3333-3333-333333333333",
						},
					},
				},
				Spec: v1alpha1.ScmConnectionSpec{
					Name: scmName,
					Type: scmType,
					TokenSecretRef: &corev1.SecretReference{
						Name:      secretName,
						Namespace: namespace,
					},
				},
			}
			Expect(k8sClient.Create(ctx, resource)).To(Succeed())
		})

		AfterAll(func() {
			secret := &corev1.Secret{}
			if err := k8sClient.Get(ctx, secretNamespacedName, secret); err == nil {
				Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
			}

			scm := &v1alpha1.ScmConnection{}
			if err := k8sClient.Get(ctx, typeNamespacedName, scm); err == nil {
				By("Cleanup the specific resource instance ScmConnection")
				Expect(k8sClient.Delete(ctx, scm)).To(Succeed())
			}
		})

		It("should remove GitRepository owner references but keep other owner refs", func() {
			By("Reconciling the resource")
			test := struct {
				returnGetScmConnection *gqlclient.ScmConnectionFragment
				expectedStatus         v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr(id),
					SHA: nil,
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.ReadonlyConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.ReadonlyConditionType.String(),
							Message: "",
						},
						{
							Type:    v1alpha1.ReadyConditionType.String(),
							Status:  metav1.ConditionTrue,
							Reason:  v1alpha1.ReadyConditionReason.String(),
							Message: "",
						},
						{
							Type:   v1alpha1.SynchronizedConditionType.String(),
							Status: metav1.ConditionTrue,
							Reason: v1alpha1.SynchronizedConditionReason.String(),
						},
					},
				},
				returnGetScmConnection: &gqlclient.ScmConnectionFragment{
					ID: id,
				},
			}

			// Verify the SCMConnection has owner references before reconciliation
			scmBefore := &v1alpha1.ScmConnection{}
			err := k8sClient.Get(ctx, typeNamespacedName, scmBefore)
			Expect(err).NotTo(HaveOccurred())
			Expect(scmBefore.GetOwnerReferences()).To(HaveLen(3))

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetScmConnectionByName", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, scmName)).Once()
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(false, nil).Once()
			fakeConsoleClient.On("CreateScmConnection", mock.Anything, mock.Anything).Return(test.returnGetScmConnection, nil)
			scmReconciler := &controller.ScmConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err = scmReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			scm := &v1alpha1.ScmConnection{}
			err = k8sClient.Get(ctx, typeNamespacedName, scm)

			Expect(err).NotTo(HaveOccurred())
			Expect(scm.Status.SHA).NotTo(BeNil())
			test.expectedStatus.SHA = scm.Status.SHA
			Expect(common.SanitizeStatusConditions(scm.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))

			// Verify that GitRepository owner references were removed
			ownerRefs := scm.GetOwnerReferences()
			Expect(ownerRefs).To(HaveLen(1), "Should only have 1 owner reference left (the Deployment)")

			// Verify that non-GitRepository owner reference is still present
			Expect(ownerRefs[0].Kind).To(Equal("Deployment"))
			Expect(ownerRefs[0].Name).To(Equal("some-deployment"))
			Expect(ownerRefs[0].APIVersion).To(Equal("apps/v1"))

			// Verify that GitRepository owner references were actually removed
			for _, ref := range ownerRefs {
				Expect(ref.Kind).NotTo(Equal("GitRepository"))
			}
		})
	})
})

var _ = Describe("waiting for Secret", Ordered, func() {
	Context("when reconciling a resource", func() {
		const (
			scmName   = "scm-connection-wait"
			scmType   = gqlclient.ScmTypeGithub
			namespace = "default"
			id        = "123"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      scmName,
			Namespace: namespace,
		}

		BeforeAll(func() {
			By("creating the custom resource for the Kind ScmConnection")
			scm := &v1alpha1.ScmConnection{}
			if err := k8sClient.Get(ctx, typeNamespacedName, scm); err == nil {
				Expect(k8sClient.Delete(ctx, scm)).To(Succeed())
			}
			resource := &v1alpha1.ScmConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      scmName,
					Namespace: namespace,
				},
				Spec: v1alpha1.ScmConnectionSpec{
					Name: scmName,
					Type: scmType,
					TokenSecretRef: &corev1.SecretReference{
						Name:      "test-secret",
						Namespace: namespace,
					},
				},
			}
			Expect(k8sClient.Create(ctx, resource)).To(Succeed())
		})

		AfterAll(func() {
			scm := &v1alpha1.ScmConnection{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: scmName, Namespace: namespace}, scm); err == nil {
				By("Cleanup the specific resource instance ScmConnection")
				Expect(k8sClient.Delete(ctx, scm)).To(Succeed())
			}
		})

		It("should wait for secret on create", func() {
			By("Create resource")
			test := struct {
				returnGetScmConnection *gqlclient.ScmConnectionFragment
				expectedStatus         v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.ReadonlyConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.ReadonlyConditionType.String(),
							Message: "",
						},
						{
							Type:    v1alpha1.ReadyConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.ReadyConditionReason.String(),
							Message: "",
						},
						{
							Type:    v1alpha1.SynchronizedConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.SynchronizedConditionReasonError.String(),
							Message: "secrets \"test-secret\" not found",
						},
					},
				},
				returnGetScmConnection: &gqlclient.ScmConnectionFragment{
					ID: id,
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetScmConnectionByName", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, scmName)).Once()
			fakeConsoleClient.On("IsScmConnectionExists", mock.Anything, mock.Anything).Return(false, nil).Once()
			scmReconciler := &controller.ScmConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			resp, err := scmReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())
			Expect(resp.RequeueAfter).ToNot(BeZero())
			scm := &v1alpha1.ScmConnection{}
			err = k8sClient.Get(ctx, typeNamespacedName, scm)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(scm.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

	})
})
