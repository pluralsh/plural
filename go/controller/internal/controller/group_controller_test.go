package controller_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/samber/lo"
	"github.com/stretchr/testify/mock"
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

var _ = Describe("Group Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			groupName         = "test"
			readonlyGroupName = "readonly-test"
			readonlyGroupId   = "readonly-test-id"
			namespace         = "default"
			id                = "123"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{Name: groupName, Namespace: namespace}
		readonlyTypeNamespacedName := types.NamespacedName{Name: readonlyGroupName, Namespace: namespace}

		BeforeAll(func() {
			By("creating the custom group resource")
			resource := &v1alpha1.Group{
				ObjectMeta: metav1.ObjectMeta{
					Name:      groupName,
					Namespace: namespace,
				},
				Spec: v1alpha1.GroupSpec{
					Name:        lo.ToPtr(groupName),
					Description: lo.ToPtr("Test group"),
				},
			}
			Expect(common.MaybeCreate(k8sClient, resource, nil)).To(Succeed())

			By("creating the custom group resource")
			readonlyResource := &v1alpha1.Group{
				ObjectMeta: metav1.ObjectMeta{
					Name:      readonlyGroupName,
					Namespace: namespace,
				},
				Spec: v1alpha1.GroupSpec{
					Name:        lo.ToPtr(readonlyGroupName),
					Description: lo.ToPtr("Test readonly group"),
				},
			}
			Expect(common.MaybeCreate(k8sClient, readonlyResource, nil)).To(Succeed())
		})

		AfterAll(func() {
			group := &v1alpha1.Group{}
			if err := k8sClient.Get(ctx, typeNamespacedName, group); err == nil {
				By("Cleanup the specific group resource instance")
				Expect(k8sClient.Delete(ctx, group)).To(Succeed())
			}
		})

		It("should successfully reconcile the resource", func() {
			By("Create resource")
			test := struct {
				groupFragment  *gqlclient.GroupFragment
				expectedStatus v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr("123"),
					SHA: lo.ToPtr("XKHWPLH45GDBYOBUIMOLRZYKKEZPPO4DRVGJJHITB2BFNVECYSWA===="),
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
							Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
						},
						{
							Type:    v1alpha1.ReadonlyConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.ReadonlyConditionReason.String(),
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
				groupFragment: &gqlclient.GroupFragment{ID: id},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetGroup", mock.Anything, mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))
			fakeConsoleClient.On("IsGroupExists", mock.Anything, mock.Anything, mock.Anything).Return(false, nil)
			fakeConsoleClient.On("CreateGroup", mock.Anything, mock.Anything).Return(test.groupFragment, nil)

			nr := &controller.GroupReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := nr.Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			mns := &v1alpha1.Group{}
			err = k8sClient.Get(ctx, typeNamespacedName, mns)
			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(mns.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should successfully reconcile the resource", func() {
			By("Delete resource")
			Expect(common.MaybePatch(k8sClient, &v1alpha1.Group{
				ObjectMeta: metav1.ObjectMeta{Name: groupName, Namespace: namespace},
			}, func(p *v1alpha1.Group) {
				p.Status.ID = lo.ToPtr(id)
				p.Status.SHA = lo.ToPtr("XKHWPLH45GDBYOBUIMOLRZYKKEZPPO4DRVGJJHITB2BFNVECYSWA====")
			})).To(Succeed())
			resource := &v1alpha1.Group{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			err = k8sClient.Delete(ctx, resource)
			Expect(err).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetGroup", mock.Anything, mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))
			fakeConsoleClient.On("IsGroupExists", mock.Anything, mock.Anything, mock.Anything).Return(true, nil)
			fakeConsoleClient.On("DeleteGroup", mock.Anything, mock.Anything).Return(nil)

			nsReconciler := &controller.GroupReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err = nsReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			service := &v1alpha1.Group{}
			err = k8sClient.Get(ctx, typeNamespacedName, service)

			Expect(err.Error()).To(Equal("groups.deployments.plural.sh \"test\" not found"))
		})

		It("should successfully reconcile readonly group", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("IsGroupExists", mock.Anything, mock.Anything, mock.Anything).Return(true, nil)
			fakeConsoleClient.On("GetGroup", mock.Anything, mock.Anything, mock.Anything).Return(
				&gqlclient.GroupFragment{ID: readonlyGroupId}, nil)

			controllerReconciler := &controller.GroupReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: credentials.FakeNamespaceCredentialsCache(k8sClient),
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: readonlyTypeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			group := &v1alpha1.Group{}
			err = k8sClient.Get(ctx, readonlyTypeNamespacedName, group)
			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(group.Status)).To(Equal(common.SanitizeStatusConditions(v1alpha1.Status{
				ID:       lo.ToPtr(readonlyGroupId),
				ReadOnly: true,
				Conditions: []metav1.Condition{
					{
						Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
						Status:  metav1.ConditionFalse,
						Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
						Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
					},
					{
						Type:    v1alpha1.ReadonlyConditionType.String(),
						Status:  metav1.ConditionTrue,
						Reason:  v1alpha1.ReadonlyConditionReason.String(),
						Message: v1alpha1.ReadonlyTrueConditionMessage.String(),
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
			})))
		})

	})

})
