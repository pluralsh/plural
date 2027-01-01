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
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/controller"
	"github.com/pluralsh/plural/go/controller/internal/identity"
	common "github.com/pluralsh/plural/go/controller/internal/test/common"
	"github.com/pluralsh/plural/go/controller/internal/test/mocks"
)

var _ = Describe("TemporaryCredential Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			credentialName        = "temporary-credential-test"
			pendingCredentialName = "temporary-credential-pending"
			readyClusterName      = "temporary-credential-cluster"
			pendingClusterName    = "temporary-credential-cluster-pending"
			readyProjectName      = "temporary-credential-project"
			pendingProjectName    = "temporary-credential-project-pending"
			projectCredentialName = "temporary-credential-project-wait"
			consoleCredentialName = "temporary-credential-console"
			consoleID             = "temporary-credential-console-123"
			namespace             = "default"
			id                    = "temporary-credential-123"
			clusterID             = "temporary-credential-cluster-123"
			projectID             = "temporary-credential-project-123"
			groupID               = "group-123"
			userID                = "user-123"
		)

		ctx := context.Background()
		credentialKey := types.NamespacedName{Name: credentialName, Namespace: namespace}
		pendingKey := types.NamespacedName{Name: pendingCredentialName, Namespace: namespace}
		projectPendingKey := types.NamespacedName{Name: projectCredentialName, Namespace: namespace}
		consoleKey := types.NamespacedName{Name: consoleCredentialName, Namespace: namespace}

		fragment := func(credentialID, name string) *gqlclient.TemporaryCredentialFragment {
			return &gqlclient.TemporaryCredentialFragment{
				ID:                credentialID,
				Name:              name,
				GroupName:         "plrl:jit:" + name,
				Duration:          "30m",
				ApprovalsRequired: 2,
			}
		}

		newReconciler := func(consoleClient *mocks.ConsoleClientMock) *controller.TemporaryCredentialReconciler {
			consoleClient.On("ForNamespace", mock.Anything, mock.Anything).Return(consoleClient, "", nil).Maybe()
			return &controller.TemporaryCredentialReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: consoleClient,
			}
		}

		BeforeAll(func() {
			By("creating a ready and a pending Cluster")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: readyClusterName, Namespace: namespace},
				Spec:       v1alpha1.ClusterSpec{Cloud: "aws"},
			}, func(c *v1alpha1.Cluster) {
				c.Status.ID = lo.ToPtr(clusterID)
			})).To(Succeed())
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: pendingClusterName, Namespace: namespace},
				Spec:       v1alpha1.ClusterSpec{Cloud: "aws"},
			}, nil)).To(Succeed())

			By("creating a ready and a pending Project")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.Project{
				ObjectMeta: metav1.ObjectMeta{Name: readyProjectName},
				Spec:       v1alpha1.ProjectSpec{Name: readyProjectName},
			}, func(p *v1alpha1.Project) {
				p.Status.ID = lo.ToPtr(projectID)
			})).To(Succeed())
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.Project{
				ObjectMeta: metav1.ObjectMeta{Name: pendingProjectName},
				Spec:       v1alpha1.ProjectSpec{Name: pendingProjectName},
			}, nil)).To(Succeed())

			By("creating the TemporaryCredential resources")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.TemporaryCredential{
				ObjectMeta: metav1.ObjectMeta{Name: credentialName, Namespace: namespace},
				Spec: v1alpha1.TemporaryCredentialSpec{
					Description:       lo.ToPtr("break glass access"),
					GroupName:         "plrl:jit:" + credentialName,
					Duration:          "30m",
					ApprovalsRequired: lo.ToPtr(int64(2)),
					ClusterRefs:       []corev1.ObjectReference{{Name: readyClusterName}},
					RequestBindings:   []v1alpha1.Binding{{UserEmail: lo.ToPtr("requester@plural.sh")}},
					ApproveBindings:   []v1alpha1.Binding{{GroupName: lo.ToPtr("approvers")}},
				},
			}, nil)).To(Succeed())
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.TemporaryCredential{
				ObjectMeta: metav1.ObjectMeta{Name: pendingCredentialName, Namespace: namespace},
				Spec: v1alpha1.TemporaryCredentialSpec{
					GroupName:   "plrl:jit:" + pendingCredentialName,
					Duration:    "30m",
					ClusterRefs: []corev1.ObjectReference{{Name: pendingClusterName, Namespace: namespace}},
				},
			}, nil)).To(Succeed())
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.TemporaryCredential{
				ObjectMeta: metav1.ObjectMeta{Name: projectCredentialName, Namespace: namespace},
				Spec: v1alpha1.TemporaryCredentialSpec{
					GroupName:  "plrl:jit:" + projectCredentialName,
					Duration:   "30m",
					ProjectRef: &corev1.ObjectReference{Name: pendingProjectName},
				},
			}, nil)).To(Succeed())
		})

		AfterAll(func() {
			for _, name := range []string{credentialName, pendingCredentialName, projectCredentialName, consoleCredentialName} {
				credential := &v1alpha1.TemporaryCredential{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, credential); err == nil {
					credential.Finalizers = nil
					Expect(k8sClient.Update(ctx, credential)).To(Succeed())
					Expect(k8sClient.Delete(ctx, credential)).To(Succeed())
				}
			}
			for _, name := range []string{readyClusterName, pendingClusterName} {
				cluster := &v1alpha1.Cluster{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, cluster); err == nil {
					Expect(k8sClient.Delete(ctx, cluster)).To(Succeed())
				}
			}
			for _, name := range []string{readyProjectName, pendingProjectName} {
				project := &v1alpha1.Project{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: name}, project); err == nil {
					Expect(k8sClient.Delete(ctx, project)).To(Succeed())
				}
			}
		})

		It("should reject a group name without the plrl:jit: prefix", func() {
			err := k8sClient.Create(ctx, &v1alpha1.TemporaryCredential{
				ObjectMeta: metav1.ObjectMeta{Name: "temporary-credential-invalid", Namespace: namespace},
				Spec: v1alpha1.TemporaryCredentialSpec{
					GroupName: "system:masters",
					Duration:  "30m",
				},
			})
			Expect(err).To(HaveOccurred())
			Expect(errors.IsInvalid(err)).To(BeTrue())
		})

		It("should accept and sync a credential without a project, tags or clusters", func() {
			Expect(k8sClient.Create(ctx, &v1alpha1.TemporaryCredential{
				ObjectMeta: metav1.ObjectMeta{Name: consoleCredentialName, Namespace: namespace},
				Spec: v1alpha1.TemporaryCredentialSpec{
					GroupName: "plrl:jit:" + consoleCredentialName,
					Duration:  "30m",
					// no selectors, so it applies to no cluster and only elevates console permissions
					Tags: map[string]string{},
				},
			})).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("UpsertTemporaryCredential", mock.Anything, mock.MatchedBy(func(attrs gqlclient.TemporaryCredentialAttributes) bool {
				return attrs.Name == consoleCredentialName &&
					attrs.ProjectID == nil && attrs.Tags == nil && len(attrs.Clusters) == 0
			})).Return(fragment(consoleID, consoleCredentialName), nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: consoleKey})
			Expect(err).NotTo(HaveOccurred())
			fakeConsoleClient.AssertCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)

			credential := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, consoleKey, credential)).To(Succeed())
			Expect(credential.Status.ID).To(Equal(lo.ToPtr(consoleID)))
		})

		It("should wait for the referenced project to be ready", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)

			result, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: projectPendingKey})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			fakeConsoleClient.AssertNotCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)

			credential := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, projectPendingKey, credential)).To(Succeed())
			Expect(credential.Status.ID).To(BeNil())
			Expect(common.SanitizeStatusConditions(credential.Status).Conditions).To(ContainElement(
				metav1.Condition{
					Type:    v1alpha1.SynchronizedConditionType.String(),
					Status:  metav1.ConditionFalse,
					Reason:  v1alpha1.SynchronizedConditionReasonError.String(),
					Message: "project is not ready",
				},
			))
		})

		It("should wait for referenced clusters to be ready", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)

			result, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: pendingKey})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			fakeConsoleClient.AssertNotCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)

			credential := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, pendingKey, credential)).To(Succeed())
			Expect(credential.Status.ID).To(BeNil())
			Expect(common.SanitizeStatusConditions(credential.Status).Conditions).To(ContainElement(
				metav1.Condition{
					Type:    v1alpha1.SynchronizedConditionType.String(),
					Status:  metav1.ConditionFalse,
					Reason:  v1alpha1.SynchronizedConditionReasonError.String(),
					Message: "cluster default/" + pendingClusterName + " is not ready",
				},
			))
		})

		It("should successfully create the resource", func() {
			cacheConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			cacheConsoleClient.On("GetUserId", "requester@plural.sh").Return(userID, nil)
			cacheConsoleClient.On("GetGroupId", "approvers").Return(groupID, nil)
			identity.ResetCache(cacheConsoleClient)

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("UpsertTemporaryCredential", mock.Anything, mock.MatchedBy(func(attrs gqlclient.TemporaryCredentialAttributes) bool {
				return attrs.Name == credentialName &&
					attrs.GroupName == "plrl:jit:"+credentialName &&
					attrs.Duration == "30m" &&
					lo.FromPtr(attrs.Description) == "break glass access" &&
					lo.FromPtr(attrs.ApprovalsRequired) == 2 &&
					attrs.ProjectID == nil && attrs.Tags == nil &&
					attrs.AllowAdminSelfApproval != nil && !*attrs.AllowAdminSelfApproval &&
					lo.FromPtr(attrs.SudoRequired) &&
					len(attrs.Clusters) == 1 && attrs.Clusters[0].ClusterID == clusterID &&
					len(attrs.RequestBindings) == 1 && lo.FromPtr(attrs.RequestBindings[0].UserID) == userID &&
					len(attrs.ApproveBindings) == 1 && lo.FromPtr(attrs.ApproveBindings[0].GroupID) == groupID
			})).Return(fragment(id, credentialName), nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: credentialKey})
			Expect(err).NotTo(HaveOccurred())

			credential := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, credentialKey, credential)).To(Succeed())
			Expect(credential.Status.ID).To(Equal(lo.ToPtr(id)))
			Expect(credential.Status.SHA).NotTo(BeNil())
			Expect(controllerutil.ContainsFinalizer(credential, controller.TemporaryCredentialFinalizer)).To(BeTrue())
			Expect(common.SanitizeStatusConditions(credential.Status).Conditions).To(ContainElements(
				metav1.Condition{
					Type:   v1alpha1.ReadyConditionType.String(),
					Status: metav1.ConditionTrue,
					Reason: v1alpha1.ReadyConditionReason.String(),
				},
				metav1.Condition{
					Type:   v1alpha1.SynchronizedConditionType.String(),
					Status: metav1.ConditionTrue,
					Reason: v1alpha1.SynchronizedConditionReason.String(),
				},
			))
		})

		It("should not upsert an unchanged resource", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetTemporaryCredential", mock.Anything, lo.ToPtr(id), (*string)(nil)).
				Return(fragment(id, credentialName), nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: credentialKey})
			Expect(err).NotTo(HaveOccurred())
			fakeConsoleClient.AssertNotCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)
		})

		It("should upsert when the spec changes and clear removed lists", func() {
			credential := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, credentialKey, credential)).To(Succeed())
			credential.Spec.Duration = "1h"
			credential.Spec.ApprovalsRequired = nil
			credential.Spec.ClusterRefs = nil
			credential.Spec.RequestBindings = nil
			// a credential needs a selector, so scope it by project and tags instead of clusters
			credential.Spec.ProjectRef = &corev1.ObjectReference{Name: readyProjectName}
			credential.Spec.Tags = map[string]string{"env": "prod"}
			Expect(k8sClient.Update(ctx, credential)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetTemporaryCredential", mock.Anything, lo.ToPtr(id), (*string)(nil)).
				Return(fragment(id, credentialName), nil)
			fakeConsoleClient.On("UpsertTemporaryCredential", mock.Anything, mock.MatchedBy(func(attrs gqlclient.TemporaryCredentialAttributes) bool {
				return attrs.Duration == "1h" &&
					lo.FromPtr(attrs.ApprovalsRequired) == 1 &&
					attrs.Clusters != nil && len(attrs.Clusters) == 0 &&
					len(attrs.RequestBindings) == 0 &&
					lo.FromPtr(attrs.ProjectID) == projectID &&
					lo.FromPtr(attrs.Tags) == `{"env":"prod"}`
			})).Return(fragment(id, credentialName), nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: credentialKey})
			Expect(err).NotTo(HaveOccurred())
			fakeConsoleClient.AssertCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)
		})

		It("should not upsert unchanged project and tags", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetTemporaryCredential", mock.Anything, lo.ToPtr(id), (*string)(nil)).
				Return(fragment(id, credentialName), nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: credentialKey})
			Expect(err).NotTo(HaveOccurred())
			fakeConsoleClient.AssertNotCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)
		})

		It("should upsert when the tags change", func() {
			credential := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, credentialKey, credential)).To(Succeed())
			credential.Spec.Tags = map[string]string{"env": "prod", "tier": "critical"}
			Expect(k8sClient.Update(ctx, credential)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetTemporaryCredential", mock.Anything, lo.ToPtr(id), (*string)(nil)).
				Return(fragment(id, credentialName), nil)
			fakeConsoleClient.On("UpsertTemporaryCredential", mock.Anything, mock.MatchedBy(func(attrs gqlclient.TemporaryCredentialAttributes) bool {
				return lo.FromPtr(attrs.ProjectID) == projectID &&
					lo.FromPtr(attrs.Tags) == `{"env":"prod","tier":"critical"}`
			})).Return(fragment(id, credentialName), nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: credentialKey})
			Expect(err).NotTo(HaveOccurred())
			fakeConsoleClient.AssertCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)
		})

		It("should clear the project and tags when they are removed", func() {
			credential := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, credentialKey, credential)).To(Succeed())
			credential.Spec.ProjectRef = nil
			credential.Spec.Tags = nil
			credential.Spec.ClusterRefs = []corev1.ObjectReference{{Name: readyClusterName}}
			Expect(k8sClient.Update(ctx, credential)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetTemporaryCredential", mock.Anything, lo.ToPtr(id), (*string)(nil)).
				Return(fragment(id, credentialName), nil)
			fakeConsoleClient.On("UpsertTemporaryCredential", mock.Anything, mock.MatchedBy(func(attrs gqlclient.TemporaryCredentialAttributes) bool {
				// the client sends a nil project as null and nil tags as {}, clearing both
				return attrs.ProjectID == nil && attrs.Tags == nil &&
					len(attrs.Clusters) == 1 && attrs.Clusters[0].ClusterID == clusterID
			})).Return(fragment(id, credentialName), nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: credentialKey})
			Expect(err).NotTo(HaveOccurred())
			fakeConsoleClient.AssertCalled(mocks.TestingT, "UpsertTemporaryCredential", mock.Anything, mock.Anything)
		})

		It("should successfully delete the resource", func() {
			resource := &v1alpha1.TemporaryCredential{}
			Expect(k8sClient.Get(ctx, credentialKey, resource)).To(Succeed())
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetTemporaryCredential", mock.Anything, lo.ToPtr(id), (*string)(nil)).
				Return(fragment(id, credentialName), nil)
			fakeConsoleClient.On("DeleteTemporaryCredential", mock.Anything, id).Return(nil)

			_, err := newReconciler(fakeConsoleClient).Reconcile(ctx, reconcile.Request{NamespacedName: credentialKey})
			Expect(err).NotTo(HaveOccurred())
			fakeConsoleClient.AssertCalled(mocks.TestingT, "DeleteTemporaryCredential", mock.Anything, id)

			err = k8sClient.Get(ctx, credentialKey, &v1alpha1.TemporaryCredential{})
			Expect(errors.IsNotFound(err)).To(BeTrue())
		})
	})
})
