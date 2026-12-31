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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/controller"
	common "github.com/pluralsh/plural/go/controller/internal/test/common"
	"github.com/pluralsh/plural/go/controller/internal/test/mocks"
)

var _ = Describe("Workbench Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			workbenchName    = "test"
			namespace        = "default"
			id               = "123"
			clusterHandle    = "test-cluster"
			agentRuntimeName = "test-agent-runtime"
			agentRuntimeID   = "agent-runtime-123"
			clusterID        = "cluster-123"
			tool1Name        = "workbenchtool1"
			tool2Name        = "workbenchtool2"
			tool1ID          = "tool-id-1"
			tool2ID          = "tool-id-2"
		)

		ctx := context.Background()
		typeNamespacedName := types.NamespacedName{Name: workbenchName, Namespace: namespace}
		tool1NamespacedName := types.NamespacedName{Name: tool1Name, Namespace: namespace}
		tool2NamespacedName := types.NamespacedName{Name: tool2Name, Namespace: namespace}

		BeforeAll(func() {
			By("creating the WorkbenchTool resources")
			for _, tc := range []struct {
				name string
				id   string
			}{
				{tool1Name, tool1ID},
				{tool2Name, tool2ID},
			} {
				tool := &v1alpha1.WorkbenchTool{}
				err := k8sClient.Get(ctx, types.NamespacedName{Name: tc.name, Namespace: namespace}, tool)
				if err != nil && errors.IsNotFound(err) {
					resource := &v1alpha1.WorkbenchTool{
						ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: namespace},
						Spec: v1alpha1.WorkbenchToolSpec{
							Name: lo.ToPtr(tc.name),
							Tool: gqlclient.WorkbenchToolTypeHTTP,
							Configuration: &v1alpha1.WorkbenchToolConfiguration{
								HTTP: &v1alpha1.WorkbenchToolHTTPConfig{
									URL:    "https://example.com",
									Method: gqlclient.WorkbenchToolHTTPMethodGet,
									InputSchema: &runtime.RawExtension{
										Raw: []byte(`{"type":"object"}`),
									},
								},
							},
						},
					}
					Expect(common.MaybeCreate(k8sClient, resource, nil)).To(Succeed())
				}
				Expect(common.MaybePatch(k8sClient, &v1alpha1.WorkbenchTool{
					ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: namespace},
				}, func(p *v1alpha1.WorkbenchTool) {
					p.Status.ID = lo.ToPtr(tc.id)
				})).To(Succeed())
			}

			By("creating the custom resource for the Kind Workbench")
			workbench := &v1alpha1.Workbench{}
			err := k8sClient.Get(ctx, typeNamespacedName, workbench)
			if err != nil && errors.IsNotFound(err) {
				resource := &v1alpha1.Workbench{
					ObjectMeta: metav1.ObjectMeta{
						Name:      workbenchName,
						Namespace: namespace,
					},
					Spec: v1alpha1.WorkbenchSpec{
						Name:         lo.ToPtr(workbenchName),
						AgentRuntime: lo.ToPtr(clusterHandle + "/" + agentRuntimeName),
						ToolRefs: []corev1.ObjectReference{
							{Name: tool1Name, Namespace: namespace},
							{Name: tool2Name, Namespace: namespace},
						},
					},
				}
				Expect(common.MaybeCreate(k8sClient, resource, nil)).To(Succeed())
			}
		})

		AfterAll(func() {
			workbench := &v1alpha1.Workbench{}
			if err := k8sClient.Get(ctx, typeNamespacedName, workbench); err == nil {
				By("Cleanup the specific resource instance Workbench")
				Expect(k8sClient.Delete(ctx, workbench)).To(Succeed())
			}
			for _, nn := range []types.NamespacedName{tool1NamespacedName, tool2NamespacedName} {
				tool := &v1alpha1.WorkbenchTool{}
				if err := k8sClient.Get(ctx, nn, tool); err == nil {
					Expect(k8sClient.Delete(ctx, tool)).To(Succeed())
				}
			}
		})

		It("should successfully reconcile the resource", func() {
			By("Create resource")
			test := struct {
				workbenchFragment *gqlclient.WorkbenchFragment
				expectedStatus    v1alpha1.Status
			}{
				expectedStatus: v1alpha1.Status{
					ID: lo.ToPtr("123"),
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
				workbenchFragment: &gqlclient.WorkbenchFragment{
					ID: id,
				},
			}

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("GetWorkbenchTiny", mock.Anything, mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))
			fakeConsoleClient.On("GetWorkbench", mock.Anything, mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, id))
			fakeConsoleClient.On("GetClusterByHandle", lo.ToPtr(clusterHandle)).Return(&gqlclient.ClusterFragment{ID: clusterID, Handle: lo.ToPtr(clusterHandle)}, nil)
			fakeConsoleClient.On("GetAgentRuntime", mock.Anything, agentRuntimeName, clusterID).Return(&gqlclient.AgentRuntimeFragment{ID: agentRuntimeID, Name: agentRuntimeName}, nil)
			fakeConsoleClient.On("CreateWorkbench", mock.Anything, mock.Anything).Return(test.workbenchFragment, nil)

			reconciler := &controller.WorkbenchReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: nil,
			}

			_, err := reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			wb := &v1alpha1.Workbench{}
			err = k8sClient.Get(ctx, typeNamespacedName, wb)

			Expect(err).NotTo(HaveOccurred())
			Expect(wb.Status.ID).To(Equal(test.expectedStatus.ID))
			Expect(wb.Status.SHA).NotTo(BeNil())
			test.expectedStatus.SHA = wb.Status.SHA
			Expect(common.SanitizeStatusConditions(wb.Status)).To(Equal(common.SanitizeStatusConditions(test.expectedStatus)))
		})

		It("should successfully delete the resource", func() {
			By("Delete resource")
			Expect(common.MaybePatch(k8sClient, &v1alpha1.Workbench{
				ObjectMeta: metav1.ObjectMeta{Name: workbenchName, Namespace: namespace},
			}, func(p *v1alpha1.Workbench) {
				p.Status.ID = lo.ToPtr(id)
				p.Status.SHA = lo.ToPtr("WAXTBLTM6PFWW6BBRLCPV2ILX2J4EOHQKDISWH4QAM5IODNRMBJQ====")
			})).To(Succeed())
			resource := &v1alpha1.Workbench{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			err = k8sClient.Delete(ctx, resource)
			Expect(err).NotTo(HaveOccurred())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(fakeConsoleClient, "", nil)
			fakeConsoleClient.On("IsWorkbenchExists", mock.Anything, mock.Anything, mock.Anything).Return(true, nil)
			fakeConsoleClient.On("DeleteWorkbench", mock.Anything, mock.Anything).Return(nil)

			reconciler := &controller.WorkbenchReconciler{
				Client:           k8sClient,
				Scheme:           k8sClient.Scheme(),
				ConsoleClient:    fakeConsoleClient,
				CredentialsCache: nil,
			}

			_, err = reconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: typeNamespacedName,
			})

			Expect(err).NotTo(HaveOccurred())

			workbench := &v1alpha1.Workbench{}
			err = k8sClient.Get(ctx, typeNamespacedName, workbench)

			Expect(err.Error()).To(Equal("workbenches.deployments.plural.sh \"test\" not found"))
		})
	})
})

var _ = Describe("Workbench Controller list updates", func() {
	const (
		namespace     = "default"
		toolName      = "clear-lists-tool"
		clusterHandle = "test-cluster"
		runtimeName   = "test-agent-runtime"
		clearToolRefs = `{"spec":{"toolRefs":[]}}`
	)

	emptyToolAssociations := func(attrs gqlclient.WorkbenchAttributes) bool {
		return attrs.ToolAssociations != nil && len(attrs.ToolAssociations) == 0
	}

	DescribeTable("sends explicit empty lists to UpdateWorkbench", func(spec v1alpha1.WorkbenchSpec, patch string, matchesUpdate func(gqlclient.WorkbenchAttributes) bool) {
		ctx := context.Background()
		for _, ref := range spec.ToolRefs {
			tool := &v1alpha1.WorkbenchTool{
				ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: namespace},
				Spec:       v1alpha1.WorkbenchToolSpec{Tool: gqlclient.WorkbenchToolTypeHTTP},
			}
			Expect(common.MaybeCreate(k8sClient, tool, func(tool *v1alpha1.WorkbenchTool) {
				tool.Status.ID = lo.ToPtr("tool-id")
			})).To(Succeed())
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, tool)).To(Succeed()) })
		}

		spec.AgentRuntime = lo.ToPtr(clusterHandle + "/" + runtimeName)
		workbench := &v1alpha1.Workbench{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "clear-lists-", Namespace: namespace},
			Spec:       spec,
		}
		Expect(k8sClient.Create(ctx, workbench)).To(Succeed())
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(workbench)}
		DeferCleanup(func() {
			Expect(common.MaybePatchObject(k8sClient, workbench, func(w *v1alpha1.Workbench) {
				w.Finalizers = nil
			})).To(Succeed())
			Expect(k8sClient.Delete(ctx, workbench)).To(Succeed())
		})

		fragment := &gqlclient.WorkbenchFragment{ID: "workbench-id"}
		notFound := errors.NewNotFound(schema.GroupResource{Resource: "workbenches"}, workbench.Name)
		consoleClient := mocks.NewConsoleClientMock(GinkgoT())
		consoleClient.On("ForNamespace", namespace, mock.Anything).Return(consoleClient, "", nil)
		consoleClient.On("GetClusterByHandle", lo.ToPtr(clusterHandle)).Return(&gqlclient.ClusterFragment{ID: "cluster-id"}, nil)
		consoleClient.On("GetAgentRuntime", mock.Anything, runtimeName, "cluster-id").Return(&gqlclient.AgentRuntimeFragment{ID: "runtime-id"}, nil)
		consoleClient.On("GetWorkbenchTiny", mock.Anything, (*string)(nil), &workbench.Name).Return(nil, notFound).Once()
		consoleClient.On("GetWorkbench", mock.Anything, (*string)(nil), &workbench.Name).Return(nil, notFound).Once()
		consoleClient.On("CreateWorkbench", mock.Anything, mock.Anything).Return(fragment, nil).Once()
		reconciler := &controller.WorkbenchReconciler{
			Client:        k8sClient,
			Scheme:        k8sClient.Scheme(),
			ConsoleClient: consoleClient,
		}

		_, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, workbench)).To(Succeed())
		Expect(workbench.Status.GetID()).To(Equal(fragment.ID))
		Expect(workbench.Status.GetSHA()).NotTo(BeEmpty())
		Expect(workbench.Spec.ToolRefs).To(Equal(spec.ToolRefs))
		Expect(workbench.Spec.Bindings).To(Equal(spec.Bindings))

		// A typed merge patch would omit empty slices because the spec fields use omitempty.
		Expect(k8sClient.Patch(ctx, workbench, client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
		consoleClient.On("GetWorkbench", mock.Anything, (*string)(nil), &workbench.Name).Return(fragment, nil)
		consoleClient.On("UpdateWorkbench", mock.Anything, fragment.ID, mock.MatchedBy(matchesUpdate)).Return(fragment, nil).Once()
		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
	},
		Entry("when omitted toolRefs becomes an empty list",
			v1alpha1.WorkbenchSpec{}, clearToolRefs, emptyToolAssociations),
		Entry("when a referenced tool is removed",
			v1alpha1.WorkbenchSpec{ToolRefs: []corev1.ObjectReference{{Name: toolName}}},
			clearToolRefs, emptyToolAssociations),
		Entry("when read and write bindings are cleared",
			v1alpha1.WorkbenchSpec{Bindings: &v1alpha1.Bindings{
				Read: []v1alpha1.Binding{{UserID: lo.ToPtr("user-id")}},
			}},
			`{"spec":{"bindings":{"read":[],"write":[]}}}`,
			func(attrs gqlclient.WorkbenchAttributes) bool {
				return attrs.ReadBindings != nil && len(attrs.ReadBindings) == 0 &&
					attrs.WriteBindings != nil && len(attrs.WriteBindings) == 0
			}),
	)
})
