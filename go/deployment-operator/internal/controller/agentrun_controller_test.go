package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/mcp"
	pkgcommon "github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/samber/lo"
	"github.com/stretchr/testify/mock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/test/mocks"
)

var _ = Describe("AgentRun Controller", Ordered, func() {
	Context("When reconciling a resource", func() {
		const (
			runName        = "agent-test-run"
			namespace      = "default"
			runID          = "test-run-123"
			consoleURL     = "https://console.plural.sh"
			runtimeName    = "test-runtime"
			runtimeID      = "runtime-123"
			agentRunPrompt = "fix the bug in main.go"
			repository     = "https://github.com/test/repo"
		)

		ctx := context.Background()
		runNamespacedName := types.NamespacedName{Name: runName, Namespace: namespace}
		runtimeNamespacedName := types.NamespacedName{Name: runtimeName}

		BeforeAll(func() {
			By("Creating AgentRuntime")
			runtime := &v1alpha1.AgentRuntime{}
			err := kClient.Get(ctx, runtimeNamespacedName, runtime)
			if err != nil {
				Expect(errors.IsNotFound(err)).To(BeTrue(), "Unexpected error getting AgentRuntime: %v", err)
				runtime = &v1alpha1.AgentRuntime{
					ObjectMeta: metav1.ObjectMeta{
						Name: runtimeName,
					},
					Spec: v1alpha1.AgentRuntimeSpec{
						Type: console.AgentRuntimeTypeClaude,
					},
				}
				Expect(kClient.Create(ctx, runtime)).To(Succeed())

				// Now update the status on the created resource
				runtime.Status.ID = lo.ToPtr(runtimeID)
				Expect(kClient.Status().Update(ctx, runtime)).To(Succeed())

				// Verify the status was persisted
				freshRuntime := &v1alpha1.AgentRuntime{}
				Expect(kClient.Get(ctx, runtimeNamespacedName, freshRuntime)).To(Succeed())
				Expect(freshRuntime.Status.ID).NotTo(BeNil())
				Expect(*freshRuntime.Status.ID).To(Equal(runtimeID))
			}

			By("Creating AgentRun")
			err = kClient.Get(ctx, runNamespacedName, &v1alpha1.AgentRun{})
			if err != nil {
				Expect(errors.IsNotFound(err)).To(BeTrue(), "Unexpected error getting AgentRun: %v", err)
				resource := &v1alpha1.AgentRun{
					ObjectMeta: metav1.ObjectMeta{
						Name:      runName,
						Namespace: namespace,
					},
					Spec: v1alpha1.AgentRunSpec{
						RuntimeRef: v1alpha1.AgentRuntimeReference{
							Name: runtimeName,
						},
						Prompt:     agentRunPrompt,
						Repository: repository,
						Mode:       console.AgentRunModeAnalyze,
					},
				}
				Expect(kClient.Create(ctx, resource)).To(Succeed())
			}
		})

		BeforeEach(func() {
			// Clear any Lua scripts that might be set from other tests
			pkgcommon.ClearLuaScripts()
		})

		AfterAll(func() {
			By("Cleaning up AgentRun")
			resource := &v1alpha1.AgentRun{}
			err := kClient.Get(ctx, runNamespacedName, resource)
			if err == nil {
				Expect(kClient.Delete(ctx, resource)).To(Succeed())
			}

			// Clean up pod if exists
			pod := &corev1.Pod{}
			err = kClient.Get(ctx, runNamespacedName, pod)
			if err == nil && !errors.IsNotFound(err) {
				Expect(kClient.Delete(ctx, pod)).To(Succeed())
			}

			// Clean up secret if exists
			secret := &corev1.Secret{}
			err = kClient.Get(ctx, types.NamespacedName{Name: runSecretName(runNamespacedName.Name), Namespace: runNamespacedName.Namespace}, secret)
			if err == nil && !errors.IsNotFound(err) {
				Expect(kClient.Delete(ctx, secret)).To(Succeed())
			}

			// Clean up runtime
			runtime := &v1alpha1.AgentRuntime{}
			err = kClient.Get(ctx, runtimeNamespacedName, runtime)
			if err == nil {
				deleteErr := kClient.Delete(ctx, runtime)
				Expect(deleteErr).To(Succeed())
			}
		})

		It("should create secret and pod for AgentRun", func() {
			fakeConsoleClient := mocks.NewClientMock(mocks.TestingT)
			fakeConsoleClient.On("RegisterWorkloadIdentity", mock.Anything).Return(nil).Maybe()
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, runID).Return(&console.AgentRunStatusFragment{
				ID:     runID,
				Status: console.AgentRunStatusPending,
			}, nil)
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, mock.Anything, mock.Anything).Return(&console.AgentRunUpdateFragment{
				ID: runID,
			}, nil)

			reconciler := &AgentRunReconciler{
				Client:        kClient,
				ConsoleClient: fakeConsoleClient,
				Scheme:        kClient.Scheme(),
				ConsoleURL:    consoleURL,
			}

			// First, set the ID on the AgentRun status
			run := &v1alpha1.AgentRun{}
			Expect(kClient.Get(ctx, runNamespacedName, run)).To(Succeed())
			run.Status.ID = lo.ToPtr(runID)
			Expect(kClient.Status().Update(ctx, run)).To(Succeed())

			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: runNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify secret was created
			secret := &corev1.Secret{}
			Expect(kClient.Get(ctx, types.NamespacedName{Name: runSecretName(runNamespacedName.Name), Namespace: runNamespacedName.Namespace}, secret)).NotTo(HaveOccurred())
			Expect(secret.Data).ShouldNot(HaveKey(EnvConsoleURL))
			Expect(secret.Data).ShouldNot(HaveKey(EnvDeployToken))
			Expect(string(secret.Data[EnvAgentRunID])).Should(Equal(runID))

			pluralSecret := &corev1.Secret{}
			Expect(kClient.Get(ctx, types.NamespacedName{Name: pluralSecretName(runName), Namespace: runNamespacedName.Namespace}, pluralSecret)).NotTo(HaveOccurred())
			Expect(pluralSecret.Data).ShouldNot(HaveKey(EnvDeployToken))
			Expect(string(pluralSecret.Data[EnvConsoleURL])).Should(Equal(consoleURL))

			// Verify pod was created
			pod := &corev1.Pod{}
			Expect(kClient.Get(ctx, runNamespacedName, pod)).NotTo(HaveOccurred())
			Expect(pod.Spec.Containers).Should(HaveLen(1))
			Expect(pod.Spec.Containers[0].Name).Should(Equal(defaultContainer))

			// Verify AgentRun has pod reference
			agentRun := &v1alpha1.AgentRun{}
			Expect(kClient.Get(ctx, runNamespacedName, agentRun)).NotTo(HaveOccurred())
			Expect(agentRun.Status.PodRef).ShouldNot(BeNil())
			Expect(agentRun.Status.PodRef.Name).Should(Equal(runName))
		})

		It("should handle finalizer on deletion", func() {
			By("Creating a new AgentRun for finalizer test")
			finalizerRunName := "agent-test-run-finalizer"
			finalizerRunID := "test-run-finalizer-999"
			finalizerNamespacedName := types.NamespacedName{Name: finalizerRunName, Namespace: namespace}

			resource := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:       finalizerRunName,
					Namespace:  namespace,
					Finalizers: []string{AgentRunFinalizer},
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: runtimeName,
					},
					Prompt:     agentRunPrompt,
					Repository: repository,
					Mode:       console.AgentRunModeAnalyze,
				},
			}
			Expect(kClient.Create(ctx, resource)).To(Succeed())

			// Now update the status with the ID
			resource.Status.ID = lo.ToPtr(finalizerRunID)
			Expect(kClient.Status().Update(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewClientMock(mocks.TestingT)
			fakeConsoleClient.On("RegisterWorkloadIdentity", mock.Anything).Return(nil).Maybe()

			reconciler := &AgentRunReconciler{
				Client:        kClient,
				ConsoleClient: fakeConsoleClient,
				Scheme:        kClient.Scheme(),
				ConsoleURL:    consoleURL,
			}

			// Delete the AgentRun — with a finalizer, Kubernetes keeps the object in terminating
			// state until the finalizer is removed, so PatchObject in the reconcile defer succeeds.
			agentRun := &v1alpha1.AgentRun{}
			Expect(kClient.Get(ctx, finalizerNamespacedName, agentRun)).To(Succeed())
			Expect(kClient.Delete(ctx, agentRun)).To(Succeed())

			// Reconcile removes the finalizer; the object is only GC'd after the patch completes.
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: finalizerNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify finalizer was removed and resource can be deleted
			Eventually(func() bool {
				err := kClient.Get(ctx, finalizerNamespacedName, agentRun)
				return errors.IsNotFound(err) || len(agentRun.Finalizers) == 0
			}, 5*time.Second, 100*time.Millisecond).Should(BeTrue())

			// Clean up test-specific resources
			agentRunToDelete := &v1alpha1.AgentRun{}
			if err := kClient.Get(ctx, finalizerNamespacedName, agentRunToDelete); err == nil {
				_ = kClient.Delete(ctx, agentRunToDelete)
			}
			pod := &corev1.Pod{}
			if err := kClient.Get(ctx, finalizerNamespacedName, pod); err == nil {
				_ = kClient.Delete(ctx, pod)
			}
			secret := &corev1.Secret{}
			if err := kClient.Get(ctx, types.NamespacedName{Name: runSecretName(finalizerNamespacedName.Name), Namespace: finalizerNamespacedName.Namespace}, secret); err == nil {
				_ = kClient.Delete(ctx, secret)
			}
		})

		It("should handle terminal state cleanup", func() {
			By("Creating a new AgentRun for terminal state test")
			terminalRunName := "agent-test-run-terminal-success"
			terminalRunID := "test-run-terminal-success-123"
			terminalNamespacedName := types.NamespacedName{Name: terminalRunName, Namespace: namespace}

			resource := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:       terminalRunName,
					Namespace:  namespace,
					Finalizers: []string{AgentRunFinalizer},
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: runtimeName,
					},
					Prompt:     agentRunPrompt,
					Repository: repository,
					Mode:       console.AgentRunModeWrite,
				},
			}
			Expect(kClient.Create(ctx, resource)).To(Succeed())

			resource.Status.ID = lo.ToPtr(terminalRunID)
			Expect(kClient.Status().Update(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewClientMock(mocks.TestingT)
			fakeConsoleClient.On("RegisterWorkloadIdentity", mock.Anything).Return(nil).Maybe()
			// First return Pending so resources get created
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, terminalRunID).Return(&console.AgentRunStatusFragment{
				ID:     terminalRunID,
				Status: console.AgentRunStatusPending,
			}, nil)
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, mock.Anything, mock.Anything).Return(&console.AgentRunUpdateFragment{
				ID: terminalRunID,
			}, nil)

			reconciler := &AgentRunReconciler{
				Client:        kClient,
				ConsoleClient: fakeConsoleClient,
				Scheme:        kClient.Scheme(),
				ConsoleURL:    consoleURL,
			}

			// First reconcile to create pod and secret
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify pod and secret were created
			pod := &corev1.Pod{}
			Expect(kClient.Get(ctx, terminalNamespacedName, pod)).NotTo(HaveOccurred())
			secret := &corev1.Secret{}
			Expect(kClient.Get(ctx, types.NamespacedName{Name: runSecretName(terminalNamespacedName.Name), Namespace: terminalNamespacedName.Namespace}, secret)).NotTo(HaveOccurred())

			// Now update the mock to return terminal status
			fakeConsoleClient.ExpectedCalls = nil
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, terminalRunID).Return(&console.AgentRunStatusFragment{
				ID:     terminalRunID,
				Status: console.AgentRunStatusSuccessful,
			}, nil)

			// Second reconcile should trigger deletion since status is now terminal
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify AgentRun is marked for deletion
			agentRun := &v1alpha1.AgentRun{}
			Expect(kClient.Get(ctx, terminalNamespacedName, agentRun)).NotTo(HaveOccurred())
			Expect(agentRun.DeletionTimestamp).ShouldNot(BeNil())

			// Follow-up reconcile removes finalizer
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify AgentRun is deleted
			Eventually(func() bool {
				err := kClient.Get(ctx, terminalNamespacedName, &v1alpha1.AgentRun{})
				return errors.IsNotFound(err)
			}, 5*time.Second, 100*time.Millisecond).Should(BeTrue())

			// Cleanup any remaining resources
			pod = &corev1.Pod{}
			if err := kClient.Get(ctx, terminalNamespacedName, pod); err == nil {
				_ = kClient.Delete(ctx, pod)
			}
			secret = &corev1.Secret{}
			if err := kClient.Get(ctx, types.NamespacedName{Name: runSecretName(terminalNamespacedName.Name), Namespace: terminalNamespacedName.Namespace}, secret); err == nil {
				_ = kClient.Delete(ctx, secret)
			}
		})

		It("should delete pod and secret when agent run reaches terminal state (Failed)", func() {
			By("Creating a new AgentRun for terminal state failure test")
			terminalFailedRunName := "agent-test-run-terminal-failed"
			terminalFailedRunID := "test-run-terminal-failed-456"
			terminalFailedNamespacedName := types.NamespacedName{Name: terminalFailedRunName, Namespace: namespace}

			resource := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:       terminalFailedRunName,
					Namespace:  namespace,
					Finalizers: []string{AgentRunFinalizer},
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: runtimeName,
					},
					Prompt:     agentRunPrompt,
					Repository: repository,
					Mode:       console.AgentRunModeWrite,
				},
			}
			Expect(kClient.Create(ctx, resource)).To(Succeed())

			resource.Status.ID = lo.ToPtr(terminalFailedRunID)
			Expect(kClient.Status().Update(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewClientMock(mocks.TestingT)
			fakeConsoleClient.On("RegisterWorkloadIdentity", mock.Anything).Return(nil).Maybe()
			// First return Running so resources get created
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, terminalFailedRunID).Return(&console.AgentRunStatusFragment{
				ID:     terminalFailedRunID,
				Status: console.AgentRunStatusRunning,
			}, nil)
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, mock.Anything, mock.Anything).Return(&console.AgentRunUpdateFragment{
				ID: terminalFailedRunID,
			}, nil)

			reconciler := &AgentRunReconciler{
				Client:        kClient,
				ConsoleClient: fakeConsoleClient,
				Scheme:        kClient.Scheme(),
				ConsoleURL:    consoleURL,
			}

			// First reconcile to create pod and secret
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalFailedNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify pod and secret were created
			pod := &corev1.Pod{}
			Expect(kClient.Get(ctx, terminalFailedNamespacedName, pod)).NotTo(HaveOccurred())
			secret := &corev1.Secret{}
			Expect(kClient.Get(ctx, types.NamespacedName{Name: runSecretName(terminalFailedNamespacedName.Name), Namespace: terminalFailedNamespacedName.Namespace}, secret)).NotTo(HaveOccurred())

			// Now update the mock to return terminal status
			fakeConsoleClient.ExpectedCalls = nil
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, terminalFailedRunID).Return(&console.AgentRunStatusFragment{
				ID:     terminalFailedRunID,
				Status: console.AgentRunStatusFailed,
			}, nil)

			// Second reconcile should trigger deletion since status is now terminal
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalFailedNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify AgentRun is marked for deletion
			agentRun := &v1alpha1.AgentRun{}
			Expect(kClient.Get(ctx, terminalFailedNamespacedName, agentRun)).NotTo(HaveOccurred())
			Expect(agentRun.DeletionTimestamp).ShouldNot(BeNil())

			// Follow-up reconcile removes finalizer
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalFailedNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify AgentRun is deleted
			Eventually(func() bool {
				err := kClient.Get(ctx, terminalFailedNamespacedName, &v1alpha1.AgentRun{})
				return errors.IsNotFound(err)
			}, 5*time.Second, 100*time.Millisecond).Should(BeTrue())

			// Cleanup any remaining resources
			pod = &corev1.Pod{}
			if err := kClient.Get(ctx, terminalFailedNamespacedName, pod); err == nil {
				_ = kClient.Delete(ctx, pod)
			}
			secret = &corev1.Secret{}
			if err := kClient.Get(ctx, types.NamespacedName{Name: runSecretName(terminalFailedNamespacedName.Name), Namespace: terminalFailedNamespacedName.Namespace}, secret); err == nil {
				_ = kClient.Delete(ctx, secret)
			}
		})

		It("should delete pod and secret when agent run reaches terminal state (Cancelled)", func() {
			By("Creating a new AgentRun for terminal state cancelled test")
			terminalCancelledRunName := "agent-test-run-terminal-cancelled"
			terminalCancelledRunID := "test-run-terminal-cancelled-789"
			terminalCancelledNamespacedName := types.NamespacedName{Name: terminalCancelledRunName, Namespace: namespace}

			resource := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:       terminalCancelledRunName,
					Namespace:  namespace,
					Finalizers: []string{AgentRunFinalizer},
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: runtimeName,
					},
					Prompt:     agentRunPrompt,
					Repository: repository,
					Mode:       console.AgentRunModeAnalyze,
				},
			}
			Expect(kClient.Create(ctx, resource)).To(Succeed())

			resource.Status.ID = lo.ToPtr(terminalCancelledRunID)
			Expect(kClient.Status().Update(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewClientMock(mocks.TestingT)
			fakeConsoleClient.On("RegisterWorkloadIdentity", mock.Anything).Return(nil).Maybe()
			// First return Pending so resources get created
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, terminalCancelledRunID).Return(&console.AgentRunStatusFragment{
				ID:     terminalCancelledRunID,
				Status: console.AgentRunStatusPending,
			}, nil)
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, mock.Anything, mock.Anything).Return(&console.AgentRunUpdateFragment{
				ID: terminalCancelledRunID,
			}, nil)

			reconciler := &AgentRunReconciler{
				Client:        kClient,
				ConsoleClient: fakeConsoleClient,
				Scheme:        kClient.Scheme(),
				ConsoleURL:    consoleURL,
			}

			// First reconcile to create pod and secret
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalCancelledNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify pod and secret were created
			pod := &corev1.Pod{}
			Expect(kClient.Get(ctx, terminalCancelledNamespacedName, pod)).NotTo(HaveOccurred())
			secret := &corev1.Secret{}
			Expect(kClient.Get(ctx, types.NamespacedName{Name: runSecretName(terminalCancelledNamespacedName.Name), Namespace: terminalCancelledNamespacedName.Namespace}, secret)).NotTo(HaveOccurred())

			// Now update the mock to return terminal status
			fakeConsoleClient.ExpectedCalls = nil
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, terminalCancelledRunID).Return(&console.AgentRunStatusFragment{
				ID:     terminalCancelledRunID,
				Status: console.AgentRunStatusCancelled,
			}, nil)

			// Second reconcile should trigger deletion since status is now terminal
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalCancelledNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify AgentRun is marked for deletion
			agentRun := &v1alpha1.AgentRun{}
			Expect(kClient.Get(ctx, terminalCancelledNamespacedName, agentRun)).NotTo(HaveOccurred())
			Expect(agentRun.DeletionTimestamp).ShouldNot(BeNil())

			// Follow-up reconcile removes finalizer
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: terminalCancelledNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			// Verify AgentRun is deleted
			Eventually(func() bool {
				err := kClient.Get(ctx, terminalCancelledNamespacedName, &v1alpha1.AgentRun{})
				return errors.IsNotFound(err)
			}, 5*time.Second, 100*time.Millisecond).Should(BeTrue())

			// Cleanup any remaining resources
			pod = &corev1.Pod{}
			if err := kClient.Get(ctx, terminalCancelledNamespacedName, pod); err == nil {
				_ = kClient.Delete(ctx, pod)
			}
			secret = &corev1.Secret{}
			if err := kClient.Get(ctx, types.NamespacedName{Name: runSecretName(terminalCancelledNamespacedName.Name), Namespace: terminalCancelledNamespacedName.Namespace}, secret); err == nil {
				_ = kClient.Delete(ctx, secret)
			}
		})

		It("should cancel and kill pod after max lifetime", func() {
			By("Creating a new AgentRun for max lifetime timeout test")
			timeoutRunName := "agent-test-run-timeout"
			timeoutRunID := "test-run-timeout-987"
			timeoutNamespacedName := types.NamespacedName{Name: timeoutRunName, Namespace: namespace}

			resource := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:       timeoutRunName,
					Namespace:  namespace,
					Finalizers: []string{AgentRunFinalizer},
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: runtimeName,
					},
					Prompt:     agentRunPrompt,
					Repository: repository,
					Mode:       console.AgentRunModeAnalyze,
				},
			}
			Expect(kClient.Create(ctx, resource)).To(Succeed())

			resource.Status.ID = lo.ToPtr(timeoutRunID)
			Expect(kClient.Status().Update(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewClientMock(mocks.TestingT)
			fakeConsoleClient.On("RegisterWorkloadIdentity", mock.Anything).Return(nil).Maybe()
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, timeoutRunID).Return(&console.AgentRunStatusFragment{
				ID:     timeoutRunID,
				Status: console.AgentRunStatusPending,
			}, nil).Twice()
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, timeoutRunID, mock.MatchedBy(func(attrs console.AgentRunStatusAttributes) bool {
				return attrs.Status == console.AgentRunStatusPending
			})).Return(&console.AgentRunUpdateFragment{
				ID: timeoutRunID,
			}, nil).Once()
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, timeoutRunID, mock.MatchedBy(func(attrs console.AgentRunStatusAttributes) bool {
				return attrs.Status == console.AgentRunStatusCancelled
			})).Return(&console.AgentRunUpdateFragment{
				ID: timeoutRunID,
			}, nil).Once()

			reconciler := &AgentRunReconciler{
				Client:        kClient,
				ConsoleClient: fakeConsoleClient,
				Scheme:        kClient.Scheme(),
				ConsoleURL:    consoleURL,
			}

			// First reconcile creates pod and secret.
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: timeoutNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			pod := &corev1.Pod{}
			Expect(kClient.Get(ctx, timeoutNamespacedName, pod)).NotTo(HaveOccurred())
			oldTime := metav1.Time{Time: time.Now().Add(-13 * time.Hour)}
			pod.Status.StartTime = &oldTime
			Expect(kClient.Status().Update(ctx, pod)).To(Succeed())

			// Second reconcile should cancel and delete the pod.
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: timeoutNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			err = kClient.Get(ctx, timeoutNamespacedName, &corev1.Pod{})
			Expect(errors.IsNotFound(err)).To(BeTrue())

			// Cleanup.
			agentRun := &v1alpha1.AgentRun{}
			if err := kClient.Get(ctx, timeoutNamespacedName, agentRun); err == nil {
				_ = kClient.Delete(ctx, agentRun)
			}
			secret := &corev1.Secret{}
			if err := kClient.Get(ctx, types.NamespacedName{Name: runSecretName(timeoutNamespacedName.Name), Namespace: timeoutNamespacedName.Namespace}, secret); err == nil {
				_ = kClient.Delete(ctx, secret)
			}
		})

		It("should fail the run and delay pod deletion when an init container fails", func() {
			By("Creating a new AgentRun for failed init container test")
			failedInitRunName := "agent-test-run-failed-init"
			failedInitRunID := "test-run-failed-init-321"
			failedInitNamespacedName := types.NamespacedName{Name: failedInitRunName, Namespace: namespace}

			resource := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:       failedInitRunName,
					Namespace:  namespace,
					Finalizers: []string{AgentRunFinalizer},
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: runtimeName,
					},
					Prompt:     agentRunPrompt,
					Repository: repository,
					Mode:       console.AgentRunModeAnalyze,
				},
			}
			Expect(kClient.Create(ctx, resource)).To(Succeed())

			resource.Status.ID = lo.ToPtr(failedInitRunID)
			Expect(kClient.Status().Update(ctx, resource)).To(Succeed())

			fakeConsoleClient := mocks.NewClientMock(mocks.TestingT)
			fakeConsoleClient.On("RegisterWorkloadIdentity", mock.Anything).Return(nil).Maybe()
			fakeConsoleClient.On("GetAgentRunStatus", mock.Anything, failedInitRunID).Return(&console.AgentRunStatusFragment{
				ID:     failedInitRunID,
				Status: console.AgentRunStatusPending,
			}, nil).Times(3)
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, failedInitRunID, mock.MatchedBy(func(attrs console.AgentRunStatusAttributes) bool {
				return attrs.Status == console.AgentRunStatusPending
			})).Return(&console.AgentRunUpdateFragment{
				ID: failedInitRunID,
			}, nil).Once()
			fakeConsoleClient.On("UpdateAgentRun", mock.Anything, failedInitRunID, mock.MatchedBy(func(attrs console.AgentRunStatusAttributes) bool {
				return attrs.Status == console.AgentRunStatusFailed &&
					attrs.Error != nil &&
					*attrs.Error == "init container \"agent-bootstrap\" failed with exit code 1: bootstrap failed"
			})).Return(&console.AgentRunUpdateFragment{
				ID: failedInitRunID,
			}, nil).Once()

			reconciler := &AgentRunReconciler{
				Client:        kClient,
				ConsoleClient: fakeConsoleClient,
				Scheme:        kClient.Scheme(),
				ConsoleURL:    consoleURL,
			}

			// First reconcile creates pod and secret.
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: failedInitNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			pod := &corev1.Pod{}
			Expect(kClient.Get(ctx, failedInitNamespacedName, pod)).NotTo(HaveOccurred())
			pod.Status.InitContainerStatuses = []corev1.ContainerStatus{
				{
					Name: agentBootstrapContainerName,
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							ExitCode: 1,
							Message:  "bootstrap failed",
							FinishedAt: metav1.Time{
								Time: time.Now(),
							},
						},
					},
				},
			}
			Expect(kClient.Status().Update(ctx, pod)).To(Succeed())

			// Second reconcile should mark the run failed locally, but keep the failed pod for troubleshooting.
			result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: failedInitNamespacedName})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			pod = &corev1.Pod{}
			Expect(kClient.Get(ctx, failedInitNamespacedName, pod)).To(Succeed())

			agentRun := &v1alpha1.AgentRun{}
			Expect(kClient.Get(ctx, failedInitNamespacedName, agentRun)).To(Succeed())
			Expect(agentRun.Status.Phase).To(Equal(v1alpha1.AgentRunPhaseFailed))
			Expect(agentRun.Status.Error).NotTo(BeNil())
			Expect(*agentRun.Status.Error).To(Equal("init container \"agent-bootstrap\" failed with exit code 1: bootstrap failed"))

			pod.Status.InitContainerStatuses[0].State.Terminated.FinishedAt = metav1.Time{
				Time: time.Now().Add(-initContainerFailurePodDeletionDelay),
			}
			Expect(kClient.Status().Update(ctx, pod)).To(Succeed())

			// Follow-up reconcile after the delay should report failure to Console and remove the pod.
			_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: failedInitNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			err = kClient.Get(ctx, failedInitNamespacedName, &corev1.Pod{})
			Expect(errors.IsNotFound(err)).To(BeTrue())

			// Cleanup.
			if err := kClient.Get(ctx, failedInitNamespacedName, agentRun); err == nil {
				_ = kClient.Delete(ctx, agentRun)
			}
			secret := &corev1.Secret{}
			if err := kClient.Get(ctx, types.NamespacedName{Name: runSecretName(failedInitNamespacedName.Name), Namespace: failedInitNamespacedName.Namespace}, secret); err == nil {
				_ = kClient.Delete(ctx, secret)
			}
		})

	})

	Context("Secret reconciliation", func() {
		It("should create secret data correctly", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-456")

			data := reconciler.getSecretData(run, nil, console.AgentRuntimeTypeClaude, nil, nil, nil)
			Expect(data).Should(HaveLen(1))
			Expect(data).ShouldNot(HaveKey(EnvConsoleURL))
			Expect(data).ShouldNot(HaveKey(EnvDeployToken))
			Expect(data[EnvAgentRunID]).Should(Equal("run-456"))
		})

		It("should verify secret data correctly", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-789")

			secretData := map[string][]byte{
				EnvAgentRunID: []byte("run-789"),
			}

			Expect(reconciler.hasSecretData(secretData, run)).Should(BeTrue())

			// Wrong run ID
			wrongRunIDData := map[string][]byte{
				EnvAgentRunID: []byte("wrong-run-id"),
			}
			Expect(reconciler.hasSecretData(wrongRunIDData, run)).Should(BeFalse())
		})

		It("should include Claude config in secret data", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-123")

			config := &v1alpha1.AgentRuntimeConfigRaw{
				Claude: &v1alpha1.ClaudeConfigRaw{
					Model:     lo.ToPtr("claude-3-opus"),
					ApiKey:    "claude-api-key",
					ExtraArgs: []string{"--verbose", "--debug"},
				},
			}

			data := reconciler.getSecretData(run, config, console.AgentRuntimeTypeClaude, nil, nil, nil)
			Expect(data[EnvClaudeModel]).Should(Equal("claude-3-opus"))
			Expect(data[EnvClaudeToken]).Should(Equal("claude-api-key"))
			Expect(data[EnvClaudeArgs]).Should(ContainSubstring("--verbose"))
			Expect(data[EnvClaudeArgs]).Should(ContainSubstring("--debug"))
		})

		It("should include OpenCode config in secret data", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-123")
			method := console.OpenAiMethodChat

			config := &v1alpha1.AgentRuntimeConfigRaw{
				OpenCode: &v1alpha1.OpenCodeConfigRaw{
					Provider: new("openai"),
					Endpoint: new("https://api.openai.com"),
					Model:    lo.ToPtr("gpt-4"),
					Method:   &method,
					Token:    "openai-token",
				},
			}

			data := reconciler.getSecretData(run, config, console.AgentRuntimeTypeOpencode, nil, nil, nil)
			Expect(data[EnvOpenCodeProvider]).Should(Equal("openai"))
			Expect(data[EnvOpenCodeEndpoint]).Should(Equal("https://api.openai.com"))
			Expect(data[EnvOpenCodeModel]).Should(Equal("gpt-4"))
			Expect(data[EnvOpenCodeMethod]).Should(Equal("CHAT"))
			Expect(data[EnvOpenCodeToken]).Should(Equal("openai-token"))
		})

		It("should include OpenCode openaiCompatible flag in secret data", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-123")

			config := &v1alpha1.AgentRuntimeConfigRaw{
				OpenCode: &v1alpha1.OpenCodeConfigRaw{
					Provider:         new("openai-compatible"),
					Endpoint:         new("https://litellm.example/v1"),
					Model:            lo.ToPtr("gpt-4"),
					Token:            "litellm-token",
					OpenAICompatible: true,
				},
			}

			data := reconciler.getSecretData(run, config, console.AgentRuntimeTypeOpencode, nil, nil, nil)
			Expect(data[EnvOpenCodeOpenAICompatible]).Should(Equal("true"))
			Expect(data[EnvOpenCodeProvider]).Should(Equal("openai-compatible"))
			Expect(data[EnvOpenCodeEndpoint]).Should(Equal("https://litellm.example/v1"))
		})

		It("should include Gemini config in secret data", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-123")

			config := &v1alpha1.AgentRuntimeConfigRaw{
				Gemini: &v1alpha1.GeminiConfigRaw{
					Model:  lo.ToPtr("gemini-pro"),
					APIKey: "gemini-api-key",
				},
			}

			data := reconciler.getSecretData(run, config, console.AgentRuntimeTypeGemini, nil, nil, nil)
			Expect(data[EnvGeminiModel]).Should(Equal("gemini-pro"))
			Expect(data[EnvGeminiAPIKey]).Should(Equal("gemini-api-key"))
		})

		It("should include Codex config in secret data", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-123")
			method := console.OpenAiMethodChat

			config := &v1alpha1.AgentRuntimeConfigRaw{
				Codex: &v1alpha1.CodexConfigRaw{
					Model:    lo.ToPtr("gpt-5.4"),
					ApiKey:   "codex-api-key",
					Method:   &method,
					Endpoint: lo.ToPtr("https://litellm.example/v1"),
				},
			}

			data := reconciler.getSecretData(run, config, console.AgentRuntimeTypeCodex, nil, nil, nil)
			Expect(data[EnvCodexModel]).Should(Equal("gpt-5.4"))
			Expect(data[EnvCodexAPIKey]).Should(Equal("codex-api-key"))
			Expect(data[EnvCodexMethod]).Should(Equal("CHAT"))
			Expect(data[EnvCodexEndpoint]).Should(Equal("https://litellm.example/v1"))
		})

		It("should include Pi method in secret data", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-123")
			method := console.OpenAiMethodChat

			config := &v1alpha1.AgentRuntimeConfigRaw{
				Pi: &v1alpha1.PiConfigRaw{
					Model:  lo.ToPtr("gpt-5.4"),
					Method: &method,
				},
			}

			data := reconciler.getSecretData(run, config, console.AgentRuntimeTypePi, nil, nil, nil)
			Expect(data[EnvPiModel]).Should(Equal("gpt-5.4"))
			Expect(data[EnvPiMethod]).Should(Equal("CHAT"))
		})

		It("should include extra MCP servers in secret data", func() {
			reconciler := &AgentRunReconciler{
				ConsoleURL: "https://console.test.com",
			}
			run := &v1alpha1.AgentRun{}
			run.Status.ID = lo.ToPtr("run-123")

			data := reconciler.getSecretData(run, nil, console.AgentRuntimeTypeCodex, nil, nil, []mcp.Server{{
				Name: "linear",
				URL:  "https://mcp.linear.app/mcp",
				Headers: map[string]string{
					"Authorization": "Bearer token",
				},
			}})
			Expect(data[EnvMCPServers]).Should(ContainSubstring("linear"))
			Expect(data[EnvMCPServers]).Should(ContainSubstring("https://mcp.linear.app/mcp"))
			Expect(data[EnvMCPServers]).Should(ContainSubstring("Bearer token"))
		})
	})

	Context("Timeout helpers", func() {
		It("should detect timed out agent run pod", func() {
			oldPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					CreationTimestamp: metav1.Time{Time: time.Now().Add(-13 * time.Hour)},
				},
				Status: corev1.PodStatus{
					StartTime: &metav1.Time{Time: time.Now().Add(-13 * time.Hour)},
				},
			}
			Expect(isAgentRunPodTimedOut(oldPod, agentRunMaxLifetime)).To(BeTrue())

			recentPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					CreationTimestamp: metav1.Time{Time: time.Now().Add(-1 * time.Hour)},
				},
				Status: corev1.PodStatus{
					StartTime: &metav1.Time{Time: time.Now().Add(-1 * time.Hour)},
				},
			}
			Expect(isAgentRunPodTimedOut(recentPod, agentRunMaxLifetime)).To(BeFalse())
		})

		It("should resolve agent run max lifetime from runtime agent TTL override", func() {
			runtime := &v1alpha1.AgentRuntime{
				Spec: v1alpha1.AgentRuntimeSpec{
					AgentTTL: &metav1.Duration{Duration: 2 * time.Hour},
				},
			}

			Expect(agentRunMaxLifetimeForRuntime(runtime)).To(Equal(2 * time.Hour))
		})

		It("should use the default max lifetime when no runtime override is configured", func() {
			Expect(agentRunMaxLifetimeForRuntime(nil)).To(Equal(agentRunMaxLifetime))
		})
	})
})
