package controller_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pluralsh/plural/go/controller/internal/identity"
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

var _ = Describe("Flow Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			flowName      = "test"
			workbenchName = "flow-workbench"
			namespace     = "default"
			id            = "123"
		)

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      flowName,
			Namespace: namespace,
		}

		BeforeAll(func() {
			By("creating a referenced Workbench")
			workbench := &v1alpha1.Workbench{}
			err := k8sClient.Get(ctx, types.NamespacedName{Name: workbenchName, Namespace: namespace}, workbench)
			if err != nil && errors.IsNotFound(err) {
				resource := &v1alpha1.Workbench{
					ObjectMeta: metav1.ObjectMeta{
						Name:      workbenchName,
						Namespace: namespace,
					},
					Spec: v1alpha1.WorkbenchSpec{
						Name: lo.ToPtr(workbenchName),
					},
				}
				Expect(common.MaybeCreate(k8sClient, resource, func(p *v1alpha1.Workbench) {
					p.Status.ID = lo.ToPtr("wb-123")
				})).To(Succeed())
			}

			By("creating the custom resource for the Kind Flow")
			flow := &v1alpha1.Flow{}
			err = k8sClient.Get(ctx, typeNamespacedName, flow)
			if err != nil && errors.IsNotFound(err) {
				resource := &v1alpha1.Flow{
					ObjectMeta: metav1.ObjectMeta{
						Name:      flowName,
						Namespace: namespace,
					},
					Spec: v1alpha1.FlowSpec{
						Name: lo.ToPtr(flowName),
					},
				}
				Expect(common.MaybeCreate(k8sClient, resource, nil)).To(Succeed())
			}
		})

		AfterAll(func() {
			flow := &v1alpha1.Flow{}
			if err := k8sClient.Get(ctx, typeNamespacedName, flow); err == nil {
				By("Cleanup the specific resource instance Flow")
				Expect(k8sClient.Delete(ctx, flow)).To(Succeed())
			}

			workbench := &v1alpha1.Workbench{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: workbenchName, Namespace: namespace}, workbench); err == nil {
				By("Cleanup the specific resource instance Workbench")
				Expect(k8sClient.Delete(ctx, workbench)).To(Succeed())
			}
		})

		It("should successfully reconcile the resource", func() {
			By("Create resource")
			test := struct {
				flowFragment   *gqlclient.FlowFragment
				expectedStatus v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID:  lo.ToPtr("123"),
					SHA: lo.ToPtr("PWP5EBI7YMVTF7VLCCKG7K3LXEKCNK36HGVFIOJIT3MJFBSKVEOQ===="),
					Conditions: []metav1.Condition{
						{
							Type:    v1alpha1.NamespacedCredentialsConditionType.String(),
							Status:  metav1.ConditionFalse,
							Reason:  v1alpha1.NamespacedCredentialsReasonDefault.String(),
							Message: v1alpha1.NamespacedCredentialsConditionMessage.String(),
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
				flowFragment: &gqlclient.FlowFragment{
					ID: id,
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetFlow", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))
			fakeConsoleClient.On("UpsertFlow", mock.Anything, mock.Anything).Return(test.flowFragment, nil)

			nr := &controller.FlowReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := nr.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			flw := &v1alpha1.Flow{}
			err = k8sClient.Get(ctx, typeNamespacedName, flw)

			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(flw.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should recreate the API flow when status points to a missing resource", func() {
			const recreatedID = "456"
			const missingID = "missing-flow"

			Expect(common.MaybePatch(k8sClient, &v1alpha1.Flow{
				ObjectMeta: metav1.ObjectMeta{Name: flowName, Namespace: namespace},
			}, func(p *v1alpha1.Flow) {
				p.Status.ID = lo.ToPtr(missingID)
				p.Status.SHA = lo.ToPtr("PWP5EBI7YMVTF7VLCCKG7K3LXEKCNK36HGVFIOJIT3MJFBSKVEOQ====")
			})).To(Succeed())

			flowFragment := &gqlclient.FlowFragment{ID: recreatedID}
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetFlow", mock.Anything, missingID).Return(nil, errors.NewNotFound(schema.GroupResource{}, missingID))
			fakeConsoleClient.
				On("UpsertFlow", mock.Anything, mock.MatchedBy(func(attrs gqlclient.FlowAttributes) bool {
					return attrs.Name == flowName
				})).
				Return(flowFragment, nil)

			reconciler := &controller.FlowReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := reconciler.Process(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			flow := &v1alpha1.Flow{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, flow)).To(Succeed())
			Expect(flow.Status.GetID()).To(Equal(recreatedID))
			Expect(flow.Status.GetSHA()).To(Equal("PWP5EBI7YMVTF7VLCCKG7K3LXEKCNK36HGVFIOJIT3MJFBSKVEOQ===="))
		})

		It("should requeue when binding is not ready", func() {
			Expect(common.MaybePatchObject(k8sClient, &v1alpha1.Flow{
				ObjectMeta: metav1.ObjectMeta{Name: flowName, Namespace: namespace},
			}, func(p *v1alpha1.Flow) {
				p.Spec.Bindings = &v1alpha1.Bindings{
					Read: []v1alpha1.Binding{
						{
							UserEmail: lo.ToPtr("user@example.com"),
						},
					},
				}
			})).To(Succeed())

			cacheConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			cacheConsoleClient.On("GetUserId", mock.Anything).Return("", errors.NewNotFound(schema.GroupResource{}, "user@example.com"))
			identity.ResetCache(cacheConsoleClient)

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetFlow", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))

			fr := &controller.FlowReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			result, err := fr.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).ToNot(BeZero())
		})

		It("should include workbench associations in flow attributes", func() {
			Expect(common.MaybePatchObject(k8sClient, &v1alpha1.Flow{
				ObjectMeta: metav1.ObjectMeta{Name: flowName, Namespace: namespace},
			}, func(p *v1alpha1.Flow) {
				p.Spec.WorkbenchAssociations = []v1alpha1.FlowWorkbenchAssociation{
					{
						WorkbenchRef: corev1.ObjectReference{
							Name:      workbenchName,
							Namespace: namespace,
						},
					},
				}
			})).To(Succeed())

			flowFragment := &gqlclient.FlowFragment{ID: id}
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetFlow", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))
			fakeConsoleClient.
				On("UpsertFlow", mock.Anything, mock.MatchedBy(func(attrs gqlclient.FlowAttributes) bool {
					if len(attrs.FlowWorkbenches) != 1 {
						return false
					}
					return attrs.FlowWorkbenches[0] != nil && lo.FromPtr(attrs.FlowWorkbenches[0].WorkbenchID) == "wb-123"
				})).
				Return(flowFragment, nil)

			reconciler := &controller.FlowReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := reconciler.Process(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
		})

		It("should include maxPreviews in flow attributes", func() {
			Expect(common.MaybePatchObject(k8sClient, &v1alpha1.Flow{
				ObjectMeta: metav1.ObjectMeta{Name: flowName, Namespace: namespace},
			}, func(p *v1alpha1.Flow) {
				p.Spec.MaxPreviews = lo.ToPtr(int64(5))
			})).To(Succeed())

			flowFragment := &gqlclient.FlowFragment{ID: id}
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetFlow", mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))
			fakeConsoleClient.
				On("UpsertFlow", mock.Anything, mock.MatchedBy(func(attrs gqlclient.FlowAttributes) bool {
					return attrs.MaxPreviews != nil && *attrs.MaxPreviews == 5
				})).
				Return(flowFragment, nil)

			reconciler := &controller.FlowReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := reconciler.Process(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
		})

		It("should successfully reconcile the resource", func() {
			By("Delete resource")
			Expect(common.MaybePatch(k8sClient, &v1alpha1.Flow{
				ObjectMeta: metav1.ObjectMeta{Name: flowName, Namespace: namespace},
			}, func(p *v1alpha1.Flow) {
				p.Status.ID = lo.ToPtr(id)
				p.Status.SHA = lo.ToPtr("WAXTBLTM6PFWW6BBRLCPV2ILX2J4EOHQKDISWH4QAM5IODNRMBJQ====")
			})).To(Succeed())
			resource := &v1alpha1.Flow{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			err = k8sClient.Delete(ctx, resource)
			Expect(err).NotTo(HaveOccurred())

			flowFragment := &gqlclient.FlowFragment{
				ID: id,
			}
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetFlow", mock.Anything, mock.Anything).Return(flowFragment, nil)
			fakeConsoleClient.On("DeleteFlow", mock.Anything, mock.Anything).Return(nil)

			nsReconciler := &controller.FlowReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err = nsReconciler.Process(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			flow := &v1alpha1.Flow{}
			err = k8sClient.Get(ctx, typeNamespacedName, flow)

			Expect(err.Error()).To(Equal("flows.deployments.plural.sh \"test\" not found"))
		})

	})

})
