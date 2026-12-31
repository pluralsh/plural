package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/internal/utils"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/mcp"
	pluralclient "github.com/pluralsh/plural/go/deployment-operator/pkg/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/harness/signals"
)

const (
	AgentRunFinalizer                    = "deployments.plural.sh/agentrun-protection"
	requeueAfterAgentRun                 = 2 * time.Minute
	agentRunMaxLifetime                  = 12 * time.Hour
	initContainerFailurePodDeletionDelay = 5 * time.Minute
	EnvConsoleURL                        = "PLRL_CONSOLE_URL"
	EnvDeployToken                       = "PLRL_DEPLOY_TOKEN"
	EnvAgentRunID                        = "PLRL_AGENT_RUN_ID"

	EnvOpenCodeProvider         = "PLRL_OPENCODE_PROVIDER"
	EnvOpenCodeEndpoint         = "PLRL_OPENCODE_ENDPOINT"
	EnvOpenCodeModel            = "PLRL_OPENCODE_MODEL"
	EnvOpenCodeMethod           = "PLRL_OPENCODE_METHOD"
	EnvOpenCodeToken            = "PLRL_OPENCODE_TOKEN"
	EnvOpenCodeOpenAICompatible = "PLRL_OPENCODE_OPENAI_COMPATIBLE"

	EnvClaudeModel              = "PLRL_CLAUDE_MODEL"
	EnvClaudeToken              = "PLRL_CLAUDE_TOKEN"
	EnvClaudeArgs               = "PLRL_CLAUDE_ARGS"
	EnvClaudeBashDefaultTimeout = "PLRL_CLAUDE_BASH_DEFAULT_TIMEOUT"
	EnvClaudeBashMaxTimeout     = "PLRL_CLAUDE_BASH_MAX_TIMEOUT"
	EnvClaudeEndpoint           = "PLRL_CLAUDE_ENDPOINT"

	EnvGeminiModel             = "PLRL_GEMINI_MODEL"
	EnvGeminiAPIKey            = "PLRL_GEMINI_API_KEY"
	EnvGeminiInactivityTimeout = "PLRL_GEMINI_INACTIVITY_TIMEOUT"
	EnvGeminiEndpoint          = "PLRL_GEMINI_ENDPOINT"

	EnvCodexModel    = "PLRL_CODEX_MODEL"
	EnvCodexAPIKey   = "PLRL_CODEX_API_KEY"
	EnvCodexEndpoint = "PLRL_CODEX_ENDPOINT"
	EnvCodexMethod   = "PLRL_CODEX_METHOD"

	EnvPiModel    = "PLRL_PI_MODEL"
	EnvPiAPIKey   = "PLRL_PI_API_KEY"
	EnvPiProvider = "PLRL_PI_PROVIDER"
	EnvPiEndpoint = "PLRL_PI_ENDPOINT"
	EnvPiMethod   = "PLRL_PI_METHOD"

	EnvDindEnabled    = "PLRL_DIND_ENABLED"
	EnvBrowserEnabled = "PLRL_BROWSER_ENABLED"
	EnvMemoryEnabled  = "PLRL_MEMORY_ENABLED"
	EnvMiseBootstrap  = "PLRL_MISE_BOOTSTRAP"
	EnvExecTimeout    = "PLRL_EXEC_TIMEOUT"

	EnvMiseGlobalConfigFile    = "MISE_GLOBAL_CONFIG_FILE"
	EnvMiseDataDir             = "MISE_DATA_DIR"
	EnvMiseErlangCompile       = "MISE_ERLANG_COMPILE"
	EnvMiseErlangPrecompiledOS = "MISE_ERLANG_PRECOMPILED_OS"

	EnvGitProxy = "PLRL_GIT_PROXY"

	EnvExaConnection   = "PLRL_EXA_CONNECTION"
	EnvMcpExcludeTools = "PLRL_EXCLUDE_TOOLS"
	EnvStreamingProxy  = "PLRL_STREAMING_PROXY"
	EnvMCPServers      = "PLRL_MCP_SERVERS"
	EnvWorkbenchMCPURL = "PLRL_WORKBENCH_MCP_URL"
)

var (
	terminalRunStatuses = []console.AgentRunStatus{
		console.AgentRunStatusSuccessful,
		console.AgentRunStatusFailed,
		console.AgentRunStatusCancelled,
	}
)

// AgentRunReconciler is a controller for the AgentRun custom resource.
// It manages the lifecycle of individual agent runs by:
// 1. Creating pods to execute agent tasks
// 2. Monitoring pod status and updating AgentRun status
// 3. Reporting status back to Console API
type AgentRunReconciler struct {
	client.Client
	Scheme           *runtime.Scheme
	ConsoleClient    pluralclient.Client
	ConsoleURL       string
	CacheSyncTimeout time.Duration
}

// SetupWithManager configures the controller with the manager.
func (r *AgentRunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1, CacheSyncTimeout: r.CacheSyncTimeout}).
		For(&v1alpha1.AgentRun{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&corev1.Pod{}).
		Complete(r)
}

func (r *AgentRunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ reconcile.Result, retErr error) {
	logger := log.FromContext(ctx)

	run := &v1alpha1.AgentRun{}
	if err := r.Get(ctx, req.NamespacedName, run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := NewDefaultScope(ctx, r.Client, run)
	if err != nil {
		return ctrl.Result{}, err
	}

	// Always patch object when exiting this function, so we can persist any object changes.
	defer func() {
		if err := scope.PatchObject(); err != nil && retErr == nil {
			retErr = err
		}
	}()

	// Finalizer is needed to ensure that the Pod and Secret are cleaned up after the AgentRun reaches
	// a terminal state and will be deleted by the controller.
	// The object can be deleted before defer patches the status update with terminal state,
	// so we need to ensure that the finalizer is removed and the object is deleted to avoid orphaned resources.
	if run.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(run, AgentRunFinalizer) {
		controllerutil.AddFinalizer(run, AgentRunFinalizer)
	}
	if !run.GetDeletionTimestamp().IsZero() {
		if err := r.deleteRunSecrets(ctx, run); err != nil {
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(run, AgentRunFinalizer)
		return ctrl.Result{}, nil
	}

	utils.MarkCondition(run.SetCondition, v1alpha1.ReadyConditionType, metav1.ConditionFalse, v1alpha1.ReadyConditionReason, "")
	utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReason, "")

	maxAgentPods := common.GetConfigurationManager().GetMaxAgentRunPods()
	activePods, err := r.getNumberOfActivePods(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}

	apiAgentRun, err := r.ConsoleClient.GetAgentRunStatus(ctx, run.GetAgentRunID())
	if err != nil {
		// If the error is different from not found, return it.
		if !errors.IsNotFound(err) {
			return ctrl.Result{}, err
		}

		// Agent run is gone, delete the Kubernetes resource.
		if err := r.Delete(ctx, run); err != nil && !errors.IsNotFound(err) {
			return ctrl.Result{}, err
		}

		return ctrl.Result{RequeueAfter: requeueAfterAgentRun}, nil
	}

	if activePods >= maxAgentPods && apiAgentRun.Status == console.AgentRunStatusPending && run.Status.PodRef == nil {
		logger.V(2).Info("maximum number of active pods reached", "activePods", activePods, "maxAgentPods", maxAgentPods)
		return jitterRequeue(requeueAfter, jitter), nil
	}

	run.Status.ID = &apiAgentRun.ID
	run.Status.Phase = getAgentRunPhase(apiAgentRun.Status)

	if lo.Contains(terminalRunStatuses, apiAgentRun.Status) {
		// Agent run is in a terminal state, delete the Kubernetes resource.
		if err := r.Delete(ctx, run); err != nil && !errors.IsNotFound(err) {
			return ctrl.Result{}, err
		}

		return ctrl.Result{RequeueAfter: requeueAfterAgentRun}, nil
	}

	agentRuntime, err := r.getRuntime(ctx, run)
	if err != nil {
		utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return jitterRequeue(requeueWaitForResources, jitter), nil
	}
	if agentRuntime.DeletionTimestamp != nil {
		utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, "agent runtime is being deleted")
		return ctrl.Result{}, nil
	}
	if !agentRuntime.Status.HasID() {
		utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, "agent runtime is not ready")
		return jitterRequeue(requeueWaitForResources, jitter), nil
	}

	pod, err := r.reconcilePod(ctx, run, runtimeForAgentRun(agentRuntime, apiAgentRun.RunnerType))
	if err != nil {
		utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	if replaceAgentRunPod(apiAgentRun, pod) {
		logger.V(2).Info("recreating agent run pod", "pod", pod.Name)
		if err := r.Delete(ctx, pod); err != nil && !errors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		run.Status.PodRef = nil
		return jitterRequeue(requeueWaitForResources, jitter), nil
	}

	if completion, ok, delay := getAgentRunPodCompletion(pod, agentRunMaxLifetimeForRuntime(agentRuntime)); ok {
		run.Status.Phase = completion.phase
		run.Status.Error = completion.reason

		if delay {
			logger.V(2).Info("delaying deletion of agent run pod after init container failure", "pod", pod.Name)
			return ctrl.Result{RequeueAfter: requeueAfterAgentRun}, nil
		}

		if err := r.Delete(ctx, pod); err != nil && !errors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		attrs := run.StatusAttributes(completion.status)
		attrs.Error = completion.reason
		if _, err := r.ConsoleClient.UpdateAgentRun(ctx, run.GetAgentRunID(), attrs); err != nil {
			return ctrl.Result{}, err
		}

		return jitterRequeue(requeueAfterAgentRun, jitter), nil
	}

	changed, sha, err := run.StatusDiff(utils.HashObject)
	if err != nil {
		logger.Error(err, "unable to calculate agent run SHA")
		utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	if changed {
		_, err = r.ConsoleClient.UpdateAgentRun(ctx, run.GetAgentRunID(), run.StatusAttributes(apiAgentRun.Status))
		if err != nil {
			utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
	}
	run.Status.SHA = &sha

	utils.MarkCondition(run.SetCondition, v1alpha1.ReadyConditionType, metav1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
	utils.MarkCondition(run.SetCondition, v1alpha1.SynchronizedConditionType, metav1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")

	return jitterRequeue(requeueAfterAgentRun, jitter), nil
}

func (r *AgentRunReconciler) getNumberOfActivePods(ctx context.Context) (int, error) {
	metaList := &v1alpha1.AgentRunList{}
	if err := r.List(ctx, metaList); err != nil {
		return 0, err
	}
	activeRuns := 0
	for _, item := range metaList.Items {
		if item.DeletionTimestamp == nil && item.Status.PodRef != nil {
			activeRuns++
		}
	}
	return activeRuns, nil
}

func (r *AgentRunReconciler) getRuntime(ctx context.Context, run *v1alpha1.AgentRun) (runtime *v1alpha1.AgentRuntime, err error) {
	runtime = &v1alpha1.AgentRuntime{}
	err = r.Get(ctx, client.ObjectKey{Name: run.Spec.RuntimeRef.Name}, runtime)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent runtime: %w", err)
	}

	return
}

func getAgentRunPhase(status console.AgentRunStatus) v1alpha1.AgentRunPhase {
	switch status {
	case console.AgentRunStatusRunning:
		return v1alpha1.AgentRunPhaseRunning
	case console.AgentRunStatusSuccessful:
		return v1alpha1.AgentRunPhaseSucceeded
	case console.AgentRunStatusFailed:
		return v1alpha1.AgentRunPhaseFailed
	case console.AgentRunStatusCancelled:
		return v1alpha1.AgentRunPhaseCancelled
	default:
		return v1alpha1.AgentRunPhasePending
	}
}

type agentRunPodCompletion struct {
	status console.AgentRunStatus
	phase  v1alpha1.AgentRunPhase
	reason *string
}

// Requeued runs restart from a finished pod. For a live devbox run, a
// coordinator interrupted by Kubernetes or exiting before Console observes
// completion can safely resume the same durable turns in a new pod.
func replaceAgentRunPod(run *console.AgentRunStatusFragment, pod *corev1.Pod) bool {
	if !isAgentRunPodTerminal(pod) {
		return false
	}
	if run.Status == console.AgentRunStatusPending {
		return true
	}
	if run.RunnerType != console.AgentRunnerTypeDevbox {
		return false
	}
	if _, evicted := podEvictionReason(pod); evicted || pod.Status.Phase == corev1.PodSucceeded {
		return true
	}
	for _, container := range pod.Status.ContainerStatuses {
		if terminated := container.State.Terminated; container.Name == defaultContainer && terminated != nil {
			return terminated.ExitCode == int32(signals.ExitCodeTerminated)
		}
	}
	return false
}

func getAgentRunPodCompletion(pod *corev1.Pod, ttl time.Duration) (*agentRunPodCompletion, bool, bool) {
	if isAgentRunPodTimedOut(pod, ttl) {
		return &agentRunPodCompletion{
			status: console.AgentRunStatusCancelled,
			phase:  v1alpha1.AgentRunPhaseCancelled,
		}, true, false
	}

	if failed, reason := isAgentRunPodFailed(pod); failed {
		return &agentRunPodCompletion{
			status: console.AgentRunStatusFailed,
			phase:  v1alpha1.AgentRunPhaseFailed,
			reason: &reason,
		}, true, delayInitContainerFailurePodDeletion(getAgentRunPodInitContainerFailureFinishedAt(pod))
	}

	return nil, false, false
}

func delayInitContainerFailurePodDeletion(finishedAt *metav1.Time) bool {
	if finishedAt == nil || finishedAt.IsZero() {
		return false
	}
	return time.Since(finishedAt.Time) < initContainerFailurePodDeletionDelay
}

func agentRunMaxLifetimeForRuntime(runtime *v1alpha1.AgentRuntime) time.Duration {
	if runtime != nil && runtime.Spec.AgentTTL != nil {
		return runtime.Spec.AgentTTL.Duration
	}
	return agentRunMaxLifetime
}

func isAgentRunPodTerminal(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func isAgentRunPodTimedOut(pod *corev1.Pod, ttl time.Duration) bool {
	if pod == nil {
		return false
	}
	if ttl <= 0 {
		ttl = agentRunMaxLifetime
	}
	// Don't time out pods that have already reached a terminal phase.
	if isAgentRunPodTerminal(pod) {
		return false
	}
	if !pod.Status.StartTime.IsZero() {
		return time.Now().After(pod.Status.StartTime.Add(ttl))
	}
	if !pod.CreationTimestamp.IsZero() {
		return time.Now().After(pod.CreationTimestamp.Add(ttl))
	}
	return false
}

func isAgentRunPodFailed(pod *corev1.Pod) (bool, string) {
	if pod == nil {
		return false, ""
	}
	if reason, evicted := podEvictionReason(pod); evicted {
		return true, reason
	}
	for _, status := range pod.Status.InitContainerStatuses {
		if reason, failed := containerFailureReason("init container", status); failed {
			return true, reason
		}
	}
	if pod.Status.Phase == corev1.PodFailed {
		for _, status := range pod.Status.ContainerStatuses {
			if reason, failed := containerFailureReason("container", status); failed {
				return true, reason
			}
		}
		if pod.Status.Message != "" {
			return true, pod.Status.Message
		}
		if pod.Status.Reason != "" {
			return true, pod.Status.Reason
		}
		return true, "agent run pod failed"
	}
	return false, ""
}

func podEvictionReason(pod *corev1.Pod) (string, bool) {
	if pod.Status.Phase != corev1.PodFailed || pod.Status.Reason != "Evicted" {
		return "", false
	}
	if pod.Status.Message != "" {
		return pod.Status.Message, true
	}
	return pod.Status.Reason, true
}

func containerFailureReason(kind string, status corev1.ContainerStatus) (string, bool) {
	if status.State.Terminated == nil || status.State.Terminated.ExitCode == 0 {
		return "", false
	}
	reason := fmt.Sprintf("%s %q failed with exit code %d", kind, status.Name, status.State.Terminated.ExitCode)
	if status.State.Terminated.Message != "" {
		reason = fmt.Sprintf("%s: %s", reason, status.State.Terminated.Message)
	} else if status.State.Terminated.Reason != "" {
		reason = fmt.Sprintf("%s: %s", reason, status.State.Terminated.Reason)
	}
	return reason, true
}

func getAgentRunPodInitContainerFailureFinishedAt(pod *corev1.Pod) *metav1.Time {
	if pod == nil {
		return nil
	}
	for _, status := range pod.Status.InitContainerStatuses {
		if status.State.Terminated != nil && status.State.Terminated.ExitCode != 0 {
			return &status.State.Terminated.FinishedAt
		}
	}
	return nil
}

// reconcilePod ensures the pod for the agent run exists and is in the desired state.
func (r *AgentRunReconciler) reconcilePod(ctx context.Context, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) (*corev1.Pod, error) {
	secret, err := r.reconcilePodSecret(ctx, run, runtime)
	if err != nil {
		return nil, fmt.Errorf("failed to reconcile run secret: %w", err)
	}

	pluralSecret, err := r.reconcilePluralSecret(ctx, run)
	if err != nil {
		return nil, fmt.Errorf("failed to reconcile plural secret: %w", err)
	}

	bootstrapCM, err := r.reconcileBootstrapConfigMap(ctx, run, runtime)
	if err != nil {
		return nil, fmt.Errorf("failed to reconcile bootstrap config map: %w", err)
	}

	miseCM, err := r.reconcileMiseConfigMap(ctx, run, runtime)
	if err != nil {
		return nil, fmt.Errorf("failed to reconcile mise config map: %w", err)
	}

	pod := &corev1.Pod{}
	if err := r.Get(ctx, client.ObjectKey{Name: run.Name, Namespace: run.Namespace}, pod); err != nil {
		if !errors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get pod: %w", err)
		}
		pod = buildAgentRunPod(run, runtime)

		if err := common.EnsureSpawnedCAConfigMap(ctx, r.Client, pod.Namespace); err != nil {
			return nil, fmt.Errorf("failed to ensure spawned CA configmap: %w", err)
		}

		// Set the controller reference on the pod so that it can be garbage collected when the agent run is deleted.
		// Set before creating the pod so that the pod can be owned by the agent run.
		if err := controllerutil.SetControllerReference(run, pod, r.Scheme); err != nil {
			return nil, err
		}
		if err = ensureWorkloadServiceAccount(ctx, r.Client, federation.KindAgentRun, run.Namespace, &pod.Spec); err != nil {
			return nil, fmt.Errorf("failed to ensure service account: %w", err)
		}
		if err = registerWorkloadIdentity(r.ConsoleClient, federation.KindAgentRun, run.GetAgentRunID(), run.Namespace, &pod.Spec, pod.Name, ""); err != nil {
			return nil, fmt.Errorf("failed to register the run's identity: %w", err)
		}
		if err = r.Create(ctx, pod); err != nil {
			return nil, fmt.Errorf("failed to create pod: %w", err)
		}
	}

	run.Status.PodRef = &corev1.ObjectReference{Name: pod.Name, Namespace: pod.Namespace}

	// add owner ref to pod secret if it doesn't exist
	if err := utils.TryAddOwnerRef(ctx, r.Client, pod, secret, r.Scheme); err != nil {
		return pod, fmt.Errorf("failed to add owner ref: %w", err)
	}

	if err := utils.TryAddOwnerRef(ctx, r.Client, pod, pluralSecret, r.Scheme); err != nil {
		return pod, fmt.Errorf("failed to add owner ref to plural secret: %w", err)
	}

	if bootstrapCM != nil {
		if err := utils.TryAddOwnerRef(ctx, r.Client, pod, bootstrapCM, r.Scheme); err != nil {
			return pod, fmt.Errorf("failed to add owner ref to bootstrap config map: %w", err)
		}
	}

	if miseCM != nil {
		if err := utils.TryAddOwnerRef(ctx, r.Client, pod, miseCM, r.Scheme); err != nil {
			return pod, fmt.Errorf("failed to add owner ref to mise config map: %w", err)
		}
	}

	return pod, nil
}

// reconcileBootstrapConfigMap creates a ConfigMap holding the bootstrap script.
func (r *AgentRunReconciler) reconcileBootstrapConfigMap(ctx context.Context, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) (*corev1.ConfigMap, error) {
	if runtime.Spec.BootstrapScript == nil || len(*runtime.Spec.BootstrapScript) == 0 {
		return nil, nil
	}

	logger := log.FromContext(ctx)
	name := run.Name + "-bootstrap"

	cm := &corev1.ConfigMap{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: run.Namespace}, cm); err != nil {
		if !errors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get bootstrap config map: %w", err)
		}

		cm = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: run.Namespace},
			Data: map[string]string{
				bootstrapScriptConfigMapKey: *runtime.Spec.BootstrapScript,
			},
		}

		logger.V(2).Info("creating bootstrap config map", "namespace", cm.Namespace, "name", cm.Name)
		if err = r.Create(ctx, cm); err != nil {
			return nil, fmt.Errorf("failed to create bootstrap config map: %w", err)
		}
	}

	return cm, nil
}

// reconcileMiseConfigMap creates a ConfigMap holding the runtime mise.toml.
func (r *AgentRunReconciler) reconcileMiseConfigMap(ctx context.Context, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) (*corev1.ConfigMap, error) {
	config := runtimeMiseConfig(runtime)
	if config == "" {
		return nil, nil
	}

	logger := log.FromContext(ctx)
	name := run.Name + "-mise"

	cm := &corev1.ConfigMap{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: run.Namespace}, cm); err != nil {
		if !errors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get mise config map: %w", err)
		}

		cm = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: run.Namespace},
			Data: map[string]string{
				miseConfigConfigMapKey: config,
			},
		}

		logger.V(2).Info("creating mise config map", "namespace", cm.Namespace, "name", cm.Name)
		if err = r.Create(ctx, cm); err != nil {
			return nil, fmt.Errorf("failed to create mise config map: %w", err)
		}
	}

	return cm, nil
}

func (r *AgentRunReconciler) reconcilePodSecret(ctx context.Context, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) (*corev1.Secret, error) {
	logger := log.FromContext(ctx)

	config, err := r.getAgentRuntimeConfig(ctx, run.Namespace, runtime.Spec.Config, runtime.IsAiProxyEnabled())
	if err != nil {
		return nil, fmt.Errorf("failed to get agent runtime config: %w", err)
	}

	signingKey, err := r.resolveSigningKey(ctx, runtime)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve git signing key: %w", err)
	}

	mcpServers, err := r.resolveMCPServers(ctx, run.Namespace, runtime.Spec.MCPServers)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve mcp servers: %w", err)
	}
	mcpServers = withWorkbenchMCPServer(mcpServers, run, runtime)

	var exaConnection *v1alpha1.ExaConnectionRaw
	if runtime.Spec.ExaConnection != nil {
		var err error
		exaConnection, err = r.getExaConnection(ctx, run.Namespace, *runtime.Spec.ExaConnection)
		if err != nil {
			return nil, fmt.Errorf("failed to get exa connection: %w", err)
		}
	}

	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: runSecretName(run.Name), Namespace: run.Namespace}, secret); err != nil {
		if !errors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get secret: %w", err)
		}

		secret = &corev1.Secret{
			ObjectMeta: runSecretMeta(runSecretName(run.Name), run),
			StringData: r.getSecretData(run, config, runtime.Spec.Type, signingKey, exaConnection, mcpServers),
		}

		logger.V(2).Info("creating secret", "namespace", secret.Namespace, "name", secret.Name)
		if err = r.Create(ctx, secret); err != nil {
			return nil, fmt.Errorf("failed to create secret: %w", err)
		}

		return secret, nil
	}

	if err := checkRunSecretOwner(secret, run); err != nil {
		return nil, err
	}

	if !r.hasSecretData(secret.Data, run) {
		logger.V(2).Info("updating secret", "namespace", secret.Namespace, "name", secret.Name)
		secret.StringData = r.getSecretData(run, config, runtime.Spec.Type, signingKey, exaConnection, mcpServers)
		if err := r.Update(ctx, secret); err != nil {
			logger.Error(err, "unable to update secret")
			return nil, err
		}
	}

	return secret, nil
}

func (r *AgentRunReconciler) getExaConnection(ctx context.Context, namespace string, config v1alpha1.ExaConnection) (*v1alpha1.ExaConnectionRaw, error) {
	return config.ToExaConnectionRaw(secretGetter(ctx, r.configurationFetcher(namespace)))
}

func (r *AgentRunReconciler) getAgentRuntimeConfig(ctx context.Context, namespace string, config *v1alpha1.AgentRuntimeConfig, aiProxy bool) (*v1alpha1.AgentRuntimeConfigRaw, error) {
	if config == nil {
		return nil, nil
	}

	return config.ToAgentRuntimeConfigRaw(secretGetter(ctx, r.configurationFetcher(namespace)), aiProxy)
}

// resolveSigningKey fetches the signing key value from the secret referenced in runtime.Spec.Git.SigningKeyRef.
// It looks up the secret in the AgentRuntime's own namespace so that the source secret does not need
// to exist in the pod's TargetNamespace. The returned bytes are later copied into the pod secret.
func (r *AgentRunReconciler) resolveSigningKey(ctx context.Context, runtime *v1alpha1.AgentRuntime) ([]byte, error) {
	if runtime.Spec.Git == nil || runtime.Spec.Git.SigningKeyRef == nil {
		return nil, nil
	}

	value, err := configurationSecretKey(ctx, r.configurationFetcher(runtime.Spec.TargetNamespace), *runtime.Spec.Git.SigningKeyRef)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve git signing key: %w", err)
	}
	return []byte(value), nil
}

func (r *AgentRunReconciler) getSecretData(run *v1alpha1.AgentRun, config *v1alpha1.AgentRuntimeConfigRaw, runtimeType console.AgentRuntimeType, signingKey []byte, exaConnection *v1alpha1.ExaConnectionRaw, mcpServers []mcp.Server) map[string]string {
	result := map[string]string{
		EnvAgentRunID: run.Status.GetID(),
	}

	if payload := mcpServersPayload(mcpServers); payload != "" {
		result[EnvMCPServers] = payload
	}

	if len(signingKey) > 0 {
		result[gitSigningKeySecretKey] = string(signingKey)
	}

	if exaConnection != nil {
		b, err := json.Marshal(exaConnection)
		if err == nil {
			result[EnvExaConnection] = string(b)
		}
	}

	if config == nil {
		return result
	}

	if runtimeType == console.AgentRuntimeTypeOpencode {
		if config.OpenCode == nil {
			return result
		}

		result[EnvOpenCodeProvider] = lo.FromPtr(config.OpenCode.Provider)
		result[EnvOpenCodeEndpoint] = lo.FromPtr(config.OpenCode.Endpoint)
		result[EnvOpenCodeModel] = lo.FromPtr(config.OpenCode.Model)
		result[EnvOpenCodeToken] = config.OpenCode.Token
		if config.OpenCode.Method != nil {
			result[EnvOpenCodeMethod] = config.OpenCode.Method.String()
		}
		if config.OpenCode.OpenAICompatible {
			result[EnvOpenCodeOpenAICompatible] = stringTrue
		}
		if config.OpenCode.Timeout != nil {
			result[EnvExecTimeout] = config.OpenCode.Timeout.Duration.String()
		}
	}
	if runtimeType == console.AgentRuntimeTypeClaude {
		if config.Claude == nil {
			return result
		}
		if len(config.Claude.ExtraArgs) > 0 {
			var quoted []string
			for _, a := range config.Claude.ExtraArgs {
				quoted = append(quoted, strconv.Quote(a))
			}
			result[EnvClaudeArgs] = strings.Join(quoted, ",")
		}

		result[EnvClaudeModel] = lo.FromPtr(config.Claude.Model)
		result[EnvClaudeToken] = config.Claude.ApiKey
		if config.Claude.Timeout != nil {
			result[EnvExecTimeout] = config.Claude.Timeout.Duration.String()
		}

		if config.Claude.BashTimeout != nil {
			result[EnvClaudeBashDefaultTimeout] = config.Claude.BashTimeout.Duration.String()
		}

		if config.Claude.BashMaxTimeout != nil {
			result[EnvClaudeBashMaxTimeout] = config.Claude.BashMaxTimeout.Duration.String()
		}
		if config.Claude.Endpoint != nil {
			result[EnvClaudeEndpoint] = lo.FromPtr(config.Claude.Endpoint)
		}
	}

	if runtimeType == console.AgentRuntimeTypeGemini {
		if config.Gemini == nil {
			return result
		}

		result[EnvGeminiModel] = lo.FromPtr(config.Gemini.Model)
		result[EnvGeminiAPIKey] = config.Gemini.APIKey
		if config.Gemini.Timeout != nil {
			result[EnvExecTimeout] = config.Gemini.Timeout.Duration.String()
		}

		if config.Gemini.InactivityTimeout != nil {
			result[EnvGeminiInactivityTimeout] = config.Gemini.InactivityTimeout.Duration.String()
		}
		if config.Gemini.Endpoint != nil {
			result[EnvGeminiEndpoint] = lo.FromPtr(config.Gemini.Endpoint)
		}
	}
	if runtimeType == console.AgentRuntimeTypeCodex {
		if config.Codex == nil {
			return result
		}
		result[EnvCodexModel] = lo.FromPtr(config.Codex.Model)
		result[EnvCodexAPIKey] = config.Codex.ApiKey
		if config.Codex.Method != nil {
			result[EnvCodexMethod] = config.Codex.Method.String()
		}
		if config.Codex.Timeout != nil {
			result[EnvExecTimeout] = config.Codex.Timeout.Duration.String()
		}
		if config.Codex.Endpoint != nil {
			result[EnvCodexEndpoint] = lo.FromPtr(config.Codex.Endpoint)
		}
	}
	if runtimeType == console.AgentRuntimeTypePi {
		if config.Pi == nil {
			return result
		}
		result[EnvPiModel] = lo.FromPtr(config.Pi.Model)
		result[EnvPiAPIKey] = config.Pi.APIKey
		result[EnvPiProvider] = lo.FromPtr(config.Pi.Provider)
		if config.Pi.Method != nil {
			result[EnvPiMethod] = config.Pi.Method.String()
		}
		if config.Pi.Timeout != nil {
			result[EnvExecTimeout] = config.Pi.Timeout.Duration.String()
		}
		if config.Pi.Endpoint != nil {
			result[EnvPiEndpoint] = lo.FromPtr(config.Pi.Endpoint)
		}
	}

	return result
}

// reconcilePluralSecret keeps the Console URL in a separate secret that is never mounted into the default container.
// Only the sidecar and bootstrap talk to Console directly, authenticating with the pod's projected service account token.
func (r *AgentRunReconciler) reconcilePluralSecret(ctx context.Context, run *v1alpha1.AgentRun) (*corev1.Secret, error) {
	data := map[string]string{EnvConsoleURL: r.ConsoleURL}

	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: pluralSecretName(run.Name), Namespace: run.Namespace}, secret); err != nil {
		if !errors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get plural secret: %w", err)
		}

		secret = &corev1.Secret{
			ObjectMeta: runSecretMeta(pluralSecretName(run.Name), run),
			StringData: data,
		}
		if err = r.Create(ctx, secret); err != nil {
			return nil, fmt.Errorf("failed to create plural secret: %w", err)
		}
		return secret, nil
	}

	if err := checkRunSecretOwner(secret, run); err != nil {
		return nil, err
	}

	_, hasToken := secret.Data[EnvDeployToken]
	// a secret from before federation carries the cluster's deploy token, which no run should have any more
	if hasToken || string(secret.Data[EnvConsoleURL]) != r.ConsoleURL {
		secret.Data = nil
		secret.StringData = data
		if err := r.Update(ctx, secret); err != nil {
			return nil, fmt.Errorf("failed to update plural secret: %w", err)
		}
	}

	return secret, nil
}

// agentRunUIDAnnotation records which run a run secret was created for.
const agentRunUIDAnnotation = "deployments.plural.sh/agent-run-uid"

func runSecretMeta(name string, run *v1alpha1.AgentRun) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:        name,
		Namespace:   run.Namespace,
		Annotations: map[string]string{agentRunUIDAnnotation: string(run.UID)},
	}
}

// checkRunSecretOwner refuses a secret this run didn't create, so its data never reaches another run's pod.
func checkRunSecretOwner(secret *corev1.Secret, run *v1alpha1.AgentRun) error {
	if uid, ok := secret.Annotations[agentRunUIDAnnotation]; !ok || uid != string(run.UID) {
		return fmt.Errorf("secret %s/%s was not created for agent run %s", secret.Namespace, secret.Name, run.Name)
	}
	return nil
}

func (r *AgentRunReconciler) hasSecretData(data map[string][]byte, run *v1alpha1.AgentRun) bool {
	id, hasID := data[EnvAgentRunID]
	return hasID && string(id) == run.Status.GetID()
}

// deleteRunSecrets removes this run's secrets. They are owned by the pod, so this only matters when the
// pod was never created, which would otherwise leave the deploy token behind.
func (r *AgentRunReconciler) deleteRunSecrets(ctx context.Context, run *v1alpha1.AgentRun) error {
	for _, name := range []string{runSecretName(run.Name), pluralSecretName(run.Name)} {
		secret := &corev1.Secret{}
		if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: run.Namespace}, secret); err != nil {
			if errors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("failed to get secret %s: %w", name, err)
		}
		if checkRunSecretOwner(secret, run) != nil {
			continue
		}
		if err := r.Delete(ctx, secret); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("failed to delete secret %s: %w", name, err)
		}
	}
	return nil
}
