package controller

import (
	"fmt"
	"os"
	"strings"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	console "github.com/pluralsh/console/go/client"
	"github.com/pluralsh/console/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/agentrun-harness/dind"
	"github.com/pluralsh/console/go/deployment-operator/pkg/common"
	"github.com/pluralsh/console/go/deployment-operator/pkg/federation"
	"github.com/pluralsh/console/go/polly/algorithms"
)

const (
	podDefaultContainerAnnotation = "kubectl.kubernetes.io/default-container"
	defaultContainer              = "default"
	defaultTmpVolumeName          = "default-tmp"
	defaultTmpVolumePath          = "/tmp"
	codebaseMemoryCacheVolumeName = "codebase-memory-cache"
	sharedContextVolumeName       = dind.SharedContextVolumeName
	sharedContextVolumePath       = dind.SharedContextMountPath
	nonRootUID                    = int64(65532)
	nonRootGID                    = nonRootUID

	// podmanSocketPath is the DOCKER_HOST URI that points the Docker CLI at the rootful
	// Podman socket started by the container entrypoint when PLRL_DIND_ENABLED=true.
	podmanSocketPath = "unix:///run/podman/podman.sock"

	browserContainerName              = "browser"
	defaultContainerBrowser           = v1alpha1.BrowserChrome
	defaultContainerBrowserServerPort = 3000

	bootstrapScriptVolumeName   = "bootstrap-script"
	bootstrapScriptMountPath    = "/bootstrap/bootstrap.sh"
	bootstrapScriptConfigMapKey = "bootstrap.sh"

	miseConfigVolumeName   = "mise-config"
	miseConfigMountPath    = "/mise/config.toml"
	miseConfigConfigMapKey = "config.toml"
	miseDataDir            = defaultTmpVolumePath + "/mise"
	// Bob publishes OTP for Ubuntu, not Debian. Pin a glibc-compatible target so
	// mise downloads a precompiled Erlang instead of compiling with kerl.
	miseErlangPrecompiledOS = "ubuntu-24.04"

	gitSigningKeyVolumeName = "git-signing-key"
	gitSigningKeySecretKey  = "git-signing.key"

	agentBootstrapContainerName    = "agent-bootstrap"
	mcpServerContainerName         = "mcpserver"
	repositoryPrebakeContainerName = "repository-prebake"
	repositoryPrebakeImageDataDir  = "/data"
	repositoryPrebakeCopyCommand   = "if command -v fcp >/dev/null 2>&1; then " +
		"fcp " + repositoryPrebakeImageDataDir + " " + common.AgentRunRepositoryPrebakeDir + "; " +
		"else mkdir -p " + common.AgentRunRepositoryPrebakeDir + " && " +
		"cp -a " + repositoryPrebakeImageDataDir + "/. " + common.AgentRunRepositoryPrebakeDir + "/; fi"

	// Keep this above mcpserver's internal 10s graceful shutdown timeout.
	defaultPodTerminationGracePeriodSeconds = int64(30)

	analyzeModeExcludedTools = "createBranch,createCommit,agentPullRequest,agentPrReview,fetchAgentRunTodos,updateAgentRunTodos,getCILogs,reactToComment,downloadServiceManifests"
	writeModeExcludedTools   = "agentPrReview"
	reviewModeExcludedTools  = "createBranch,createCommit,agentPullRequest,fetchAgentRunTodos,updateAgentRunTodos,getCILogs,reactToComment,downloadServiceManifests"
)

var dindClientEnvs = []corev1.EnvVar{
	{Name: dind.DockerHostEnv, Value: podmanSocketPath},
}

func runtimeDindEnabled(runtime *v1alpha1.AgentRuntime) bool {
	return runtime.Spec.Dind != nil && *runtime.Spec.Dind
}

func runtimeMemoryEnabled(runtime *v1alpha1.AgentRuntime) bool {
	return runtime.Spec.Memory != nil && *runtime.Spec.Memory
}

func runtimeReadOnlyRootFilesystem(runtime *v1alpha1.AgentRuntime) bool {
	if runtime == nil {
		return false
	}
	if runtime.Spec.Template != nil {
		for _, container := range runtime.Spec.Template.Spec.Containers {
			if container.Name == defaultContainer && container.SecurityContext != nil && container.SecurityContext.ReadOnlyRootFilesystem != nil {
				return *container.SecurityContext.ReadOnlyRootFilesystem
			}
		}
	}
	return runtime.Spec.ReadOnlyRootFilesystem != nil && *runtime.Spec.ReadOnlyRootFilesystem
}

func runtimeMiseConfig(runtime *v1alpha1.AgentRuntime) string {
	if runtime == nil || runtime.Spec.Mise == nil || runtime.Spec.Mise.Config == nil {
		return ""
	}
	return strings.TrimSpace(*runtime.Spec.Mise.Config)
}

func runtimeMiseBootstrap(runtime *v1alpha1.AgentRuntime) bool {
	return runtimeMiseConfig(runtime) != "" && !runtimeReadOnlyRootFilesystem(runtime)
}

func upsertEnvVar(envs []corev1.EnvVar, want corev1.EnvVar) []corev1.EnvVar {
	for i := range envs {
		if envs[i].Name == want.Name {
			envs[i].Value = want.Value
			return envs
		}
	}
	return append(envs, want)
}

func ensureDindClientEnvs(envs []corev1.EnvVar) []corev1.EnvVar {
	for _, want := range dindClientEnvs {
		envs = upsertEnvVar(envs, want)
	}
	return envs
}

func wireDindClientContainer(pod *corev1.Pod) {
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name != defaultContainer {
			continue
		}
		pod.Spec.Containers[i].Env = ensureDindClientEnvs(pod.Spec.Containers[i].Env)
	}
}

var (
	defaultTmpVolume = corev1.Volume{
		Name: defaultTmpVolumeName,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{},
		},
	}

	defaultTmpContainerVolumeMount = corev1.VolumeMount{
		Name:      defaultTmpVolumeName,
		MountPath: defaultTmpVolumePath,
	}

	codebaseMemoryCacheVolume = corev1.Volume{
		Name: codebaseMemoryCacheVolumeName,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{},
		},
	}

	codebaseMemoryCacheVolumeMount = corev1.VolumeMount{
		Name:      codebaseMemoryCacheVolumeName,
		MountPath: common.CodebaseMemoryCacheDir,
	}

	defaultContainerImage    = "ghcr.io/pluralsh/agent-harness"
	defaultContainerImageTag = "0.6.18"

	// Check .github/workflows/deployment-operator-cd-agent-harness.yaml to see images being published.
	defaultContainerVersions = map[console.AgentRuntimeType]string{
		console.AgentRuntimeTypeClaude:   "%s-claude-2.1.358",
		console.AgentRuntimeTypeGemini:   "%s-gemini-0.71.1",
		console.AgentRuntimeTypeOpencode: "%s-opencode-1.19.6",
		console.AgentRuntimeTypeCodex:    "%s-codex-0.180.0",
		console.AgentRuntimeTypePi:       "%s-pi-1.6.1",
	}

	defaultBrowserImages = map[v1alpha1.Browser]string{
		v1alpha1.BrowserChrome:           "ghcr.io/browserless/chrome:v2.38.4",
		v1alpha1.BrowserChromium:         "ghcr.io/browserless/chromium:v2.38.4",
		v1alpha1.BrowserFirefox:          "ghcr.io/browserless/firefox:v2.38.4",
		v1alpha1.BrowserSeleniumChrome:   "selenium/standalone-chrome:144.0",
		v1alpha1.BrowserSeleniumChromium: "selenium/standalone-chromium:144.0",
		v1alpha1.BrowserSeleniumFirefox:  "selenium/standalone-firefox:147.0",
		v1alpha1.BrowserSeleniumEdge:     "selenium/standalone-edge:144.0",
		v1alpha1.BrowserPuppeteer:        "ghcr.io/browserless/chromium:v2.38.4",
	}
)

func init() {
	if os.Getenv("IMAGE_TAG") != "" {
		defaultContainerImageTag = os.Getenv("IMAGE_TAG")
	}
}

// The run retains its runner when an administrator edits the runtime. Only the
// harness pod template is meaningful to a remote run: the devbox supplies its
// execution environment, SCM credentials and agent configuration.
func runtimeForAgentRun(runtime *v1alpha1.AgentRuntime, runner console.AgentRunnerType) *v1alpha1.AgentRuntime {
	copy := *runtime
	if runner == console.AgentRunnerTypeDevbox {
		copy.Spec = v1alpha1.AgentRuntimeSpec{
			Runner:                 &v1alpha1.AgentRuntimeRunner{Type: "devbox"},
			Template:               runtime.Spec.Template,
			ReadOnlyRootFilesystem: runtime.Spec.ReadOnlyRootFilesystem,
			Type:                   runtime.Spec.Type,
		}
	} else {
		copy.Spec.Runner = nil
	}
	return &copy
}

func buildAgentRunPod(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) *corev1.Pod {
	template := &corev1.PodTemplateSpec{}
	if runtime.Spec.Template != nil {
		template = runtime.Spec.Template.DeepCopy()
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        run.Name,
			Namespace:   run.Namespace,
			Labels:      ensureDefaultLabels(template.Labels, run),
			Annotations: ensureAnnotations(template.Annotations),
		},
		Spec: template.Spec,
	}

	pod.Spec.Containers = ensureDefaultContainer(pod.Spec.Containers, run, runtime)
	pod.Spec.RestartPolicy = corev1.RestartPolicyNever
	// A shared PID namespace would expose the sidecar's process (and its in-memory token) via /proc.
	pod.Spec.ShareProcessNamespace = lo.ToPtr(false)
	if pod.Spec.TerminationGracePeriodSeconds == nil {
		pod.Spec.TerminationGracePeriodSeconds = lo.ToPtr(defaultPodTerminationGracePeriodSeconds)
	}
	pod.Spec.Volumes = ensureDefaultVolumes(pod.Spec.Volumes)
	if !runtime.IsDevboxRunner() {
		enableAgentBootstrap(run, runtime, pod)
	}
	enableMCPServer(run, runtime, pod)

	// only the bootstrap and the sidecar talk to the console, as the run, with a projected service account token
	applyWorkloadIdentity(&pod.Spec, federation.KindAgentRun, agentBootstrapContainerName, mcpServerContainerName)

	// Ensure automountServiceAccountToken is disabled by default for security
	if pod.Spec.AutomountServiceAccountToken == nil {
		pod.Spec.AutomountServiceAccountToken = lo.ToPtr(false)
	}

	if runtimeDindEnabled(runtime) {
		enableDind(pod)
	}

	pod.Spec.SecurityContext = ensureDefaultPodSecurityContext(pod.Spec.SecurityContext)

	if runtime.Spec.Browser.IsEnabled() {
		enableBrowser(runtime.Spec.Browser, pod)
	}

	if runtime.Spec.BootstrapScript != nil && len(*runtime.Spec.BootstrapScript) > 0 {
		enableBootstrapScript(run.Name+"-bootstrap", pod)
	}

	if runtimeMiseConfig(runtime) != "" {
		enableMiseConfig(run.Name+"-mise", pod)
	}

	if runtime.Spec.Git != nil && runtime.Spec.Git.SigningKeyRef != nil {
		enableGitSigningKey(runSecretName(run.Name), pod)
	}

	enableRepositoryPrebake(runtime, pod)

	common.ApplySpawnedCAToPodSpec(&pod.Spec)

	return pod
}

func ensureDefaultLabels(labels map[string]string, run *v1alpha1.AgentRun) map[string]string {
	if labels == nil {
		labels = map[string]string{}
	}

	// Add standard labels for agent runs
	labels["app.kubernetes.io/name"] = "agent-harness"
	labels["app.kubernetes.io/component"] = "agent-run"
	labels[v1alpha1.AgentRunIDLabel] = run.Status.GetID()

	return labels
}

func ensureAnnotations(annotations map[string]string) map[string]string {
	if annotations == nil {
		annotations = map[string]string{}
	}

	annotations[podDefaultContainerAnnotation] = defaultContainer

	return annotations
}

func ensureDefaultContainer(containers []corev1.Container, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) []corev1.Container {
	if index := algorithms.Index(containers, func(container corev1.Container) bool {
		return container.Name == defaultContainer
	}); index == -1 {
		containers = append(containers, getDefaultContainer(run, runtime))
	} else {
		if containers[index].Image == "" {
			containers[index].Image = getDefaultContainerImage(runtime)
		}

		containers[index].SecurityContext = ensureDefaultContainerSecurityContext(containers[index].SecurityContext, runtimeReadOnlyRootFilesystem(runtime))
		containers[index].EnvFrom = getDefaultContainerEnvFrom(runSecretName(run.Name))
		containers[index].VolumeMounts = ensureDefaultVolumeMounts(containers[index].VolumeMounts)
		containers[index].Env = ensureDefaultEnvVars(containers[index].Env, runtime)
		containers[index].TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError

		// Do not allow command to be overridden. Only args can be overridden.
		containers[index].Command = nil
	}

	return containers
}

func ensureDefaultVolumeMounts(mounts []corev1.VolumeMount) []corev1.VolumeMount {
	return append(
		algorithms.Filter(mounts, func(v corev1.VolumeMount) bool {
			return v.Name != defaultTmpVolumeName && v.Name != codebaseMemoryCacheVolumeName
		}),
		defaultTmpContainerVolumeMount,
		codebaseMemoryCacheVolumeMount,
		corev1.VolumeMount{
			Name:      sharedContextVolumeName,
			MountPath: sharedContextVolumePath,
		},
	)
}

func ensureDefaultVolumes(volumes []corev1.Volume) []corev1.Volume {
	return append(
		algorithms.Filter(volumes, func(v corev1.Volume) bool {
			return v.Name != defaultTmpVolumeName && v.Name != codebaseMemoryCacheVolumeName
		}),
		defaultTmpVolume,
		codebaseMemoryCacheVolume,
		corev1.Volume{
			Name: sharedContextVolumeName,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
	)
}

func ensureDefaultPodSecurityContext(psc *corev1.PodSecurityContext) *corev1.PodSecurityContext {
	if psc != nil {
		if psc.FSGroup == nil {
			psc.FSGroup = lo.ToPtr(nonRootGID)
		}
		return psc
	}

	return &corev1.PodSecurityContext{
		RunAsNonRoot: lo.ToPtr(true),
		RunAsUser:    lo.ToPtr(nonRootUID),
		RunAsGroup:   lo.ToPtr(nonRootGID),
		FSGroup:      lo.ToPtr(nonRootGID),
	}
}

func getDefaultContainer(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) corev1.Container {
	return corev1.Container{
		Name:                     defaultContainer,
		Image:                    getDefaultContainerImage(runtime),
		VolumeMounts:             ensureDefaultVolumeMounts(nil),
		SecurityContext:          ensureDefaultContainerSecurityContext(nil, runtimeReadOnlyRootFilesystem(runtime)),
		EnvFrom:                  getDefaultContainerEnvFrom(runSecretName(run.Name)),
		Env:                      getDefaultEnvVars(runtime),
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
}

func getDefaultContainerImage(runtime *v1alpha1.AgentRuntime) string {
	if runtime.IsDevboxRunner() {
		return common.GetConfigurationManager().SwapBaseRegistry(defaultContainerImage+"-base") + ":" + defaultContainerImageTag
	}

	tag := fmt.Sprintf(defaultContainerVersions[runtime.Spec.Type], defaultContainerImageTag)
	return fmt.Sprintf("%s:%s", common.GetConfigurationManager().SwapBaseRegistry(defaultContainerImage), tag)
}

// runSecretName is the per-run secret every container loads. Each kind of run secret has its own
// suffix, so no run's secret name can match another run's.
func runSecretName(runName string) string {
	return runName + "-env"
}

// pluralSecretName is the per-run secret holding the deploy token; only bootstrap and mcpserver may load it.
func pluralSecretName(runName string) string {
	return runName + "-plural"
}

func getPrivilegedContainerEnvFrom(runName string) []corev1.EnvFromSource {
	return append(getDefaultContainerEnvFrom(runSecretName(runName)), getDefaultContainerEnvFrom(pluralSecretName(runName))...)
}

func getDefaultContainerEnvFrom(secretName string) []corev1.EnvFromSource {
	return []corev1.EnvFromSource{{
		SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: secretName}},
	}}
}

func getDefaultEnvVars(runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	envVars := []corev1.EnvVar{
		{Name: EnvDindEnabled, Value: fmt.Sprintf("%t", runtimeDindEnabled(runtime))},
		{Name: EnvBrowserEnabled, Value: fmt.Sprintf("%t", runtime.Spec.Browser.IsEnabled())},
		{Name: EnvMemoryEnabled, Value: fmt.Sprintf("%t", runtimeMemoryEnabled(runtime))},
		{Name: EnvMiseBootstrap, Value: fmt.Sprintf("%t", runtimeMiseBootstrap(runtime))},
		{Name: common.CodebaseMemoryCacheEnv, Value: common.CodebaseMemoryCacheDir},
	}

	if runtimeMiseConfig(runtime) != "" {
		envVars = append(envVars,
			corev1.EnvVar{Name: EnvMiseGlobalConfigFile, Value: miseConfigMountPath},
			corev1.EnvVar{Name: EnvMiseDataDir, Value: miseDataDir},
			// The harness image is Debian, which has no Bob OTP build. Pin Ubuntu
			// precompiled binaries so mise does not fall back to kerl/source.
			corev1.EnvVar{Name: EnvMiseErlangCompile, Value: "false"},
			corev1.EnvVar{Name: EnvMiseErlangPrecompiledOS, Value: miseErlangPrecompiledOS},
		)
	}

	if runtimeDindEnabled(runtime) {
		envVars = append(envVars, dindClientEnvs...)
	}

	if runtime.Spec.Git != nil && runtime.Spec.Git.Proxy != nil {
		envVars = append(envVars, corev1.EnvVar{Name: EnvGitProxy, Value: *runtime.Spec.Git.Proxy})
	}

	envVars = append(envVars, streamingProxyEnvVars(runtime)...)

	return envVars
}

func ensureDefaultEnvVars(existing []corev1.EnvVar, runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	defaultEnvs := getDefaultEnvVars(runtime)

	// Add default env vars if they don't already exist
	for _, defaultEnv := range defaultEnvs {
		found := false
		for _, existingEnv := range existing {
			if existingEnv.Name == defaultEnv.Name {
				found = true
				break
			}
		}
		if !found {
			existing = append(existing, defaultEnv)
		}
	}

	if runtimeDindEnabled(runtime) {
		existing = ensureDindClientEnvs(existing)
	}

	return existing
}

func ensureDefaultContainerSecurityContext(sc *corev1.SecurityContext, readOnlyRootFilesystem bool) *corev1.SecurityContext {
	if sc != nil {
		if sc.ReadOnlyRootFilesystem == nil {
			sc.ReadOnlyRootFilesystem = lo.ToPtr(readOnlyRootFilesystem)
		}
		return sc
	}

	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: lo.ToPtr(false),
		ReadOnlyRootFilesystem:   lo.ToPtr(readOnlyRootFilesystem),
		RunAsNonRoot:             lo.ToPtr(true),
		RunAsUser:                lo.ToPtr(nonRootUID),
		RunAsGroup:               lo.ToPtr(nonRootGID),
	}
}

func enableAgentBootstrap(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime, pod *corev1.Pod) {
	defaultImage := getPodDefaultContainerImage(pod, run, runtime)
	index := algorithms.Index(pod.Spec.InitContainers, func(container corev1.Container) bool {
		return container.Name == agentBootstrapContainerName
	})

	if index == -1 {
		pod.Spec.InitContainers = append([]corev1.Container{getAgentBootstrapContainer(run, runtime, defaultImage)}, pod.Spec.InitContainers...)
		return
	}

	if pod.Spec.InitContainers[index].Image == "" {
		pod.Spec.InitContainers[index].Image = defaultImage
	}

	pod.Spec.InitContainers[index].SecurityContext = ensureAgentBootstrapSecurityContext(pod.Spec.InitContainers[index].SecurityContext)
	pod.Spec.InitContainers[index].EnvFrom = getPrivilegedContainerEnvFrom(run.Name)
	pod.Spec.InitContainers[index].Env = ensureAgentBootstrapEnvVars(pod.Spec.InitContainers[index].Env, run, runtime)
	pod.Spec.InitContainers[index].VolumeMounts = ensureMCPServerVolumeMounts(pod.Spec.InitContainers[index].VolumeMounts, runtime)

	if len(pod.Spec.InitContainers[index].Command) == 0 {
		pod.Spec.InitContainers[index].Command = []string{"/agent-bootstrap"}
	}
	if len(pod.Spec.InitContainers[index].Args) == 0 {
		pod.Spec.InitContainers[index].Args = []string{"--working-dir", common.AgentRunSharedWorkDir}
	}
	pod.Spec.InitContainers[index].TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError
}

func getAgentBootstrapContainer(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime, image string) corev1.Container {
	return corev1.Container{
		Name:                     agentBootstrapContainerName,
		Image:                    image,
		SecurityContext:          ensureAgentBootstrapSecurityContext(nil),
		EnvFrom:                  getPrivilegedContainerEnvFrom(run.Name),
		Env:                      getAgentBootstrapEnvVars(run, runtime),
		Command:                  []string{"/agent-bootstrap"},
		Args:                     []string{"--working-dir", common.AgentRunSharedWorkDir},
		VolumeMounts:             ensureMCPServerVolumeMounts(nil, runtime),
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
}

// ensureAgentBootstrapSecurityContext pins a restricted container profile.
// Bootstrap only writes the clone and git metadata into the shared emptyDir
// (/plural/shared) and uses the /tmp emptyDir for git's global config, so a
// read-only root filesystem is safe.
func ensureAgentBootstrapSecurityContext(sc *corev1.SecurityContext) *corev1.SecurityContext {
	if sc != nil {
		return sc
	}

	sc = ensureDefaultContainerSecurityContext(nil, true)
	sc.Capabilities = &corev1.Capabilities{
		Drop: []corev1.Capability{"ALL"},
	}
	return sc
}

func getAgentBootstrapEnvVars(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	return ensureAgentBootstrapEnvVars(getMCPServerEnvVars(run, runtime), run, runtime)
}

func ensureAgentBootstrapEnvVars(existing []corev1.EnvVar, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	existing = ensureMCPServerEnvVars(existing, run, runtime)
	for _, env := range existing {
		if env.Name == "HOME" {
			return existing
		}
	}
	// git config --global writes $HOME/.gitconfig; keep that on the writable /tmp volume.
	return append(existing, corev1.EnvVar{Name: "HOME", Value: defaultTmpVolumePath})
}

func enableMCPServer(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime, pod *corev1.Pod) {
	defaultImage := getPodDefaultContainerImage(pod, run, runtime)
	index := algorithms.Index(pod.Spec.InitContainers, func(container corev1.Container) bool {
		return container.Name == mcpServerContainerName
	})

	if index == -1 {
		pod.Spec.InitContainers = append(pod.Spec.InitContainers, getMCPServerContainer(run, runtime, defaultImage))
		return
	}

	if pod.Spec.InitContainers[index].Image == "" {
		pod.Spec.InitContainers[index].Image = defaultImage
	}

	pod.Spec.InitContainers[index].SecurityContext = ensureDefaultContainerSecurityContext(pod.Spec.InitContainers[index].SecurityContext, false)
	pod.Spec.InitContainers[index].EnvFrom = getPrivilegedContainerEnvFrom(run.Name)
	pod.Spec.InitContainers[index].Env = ensureMCPServerEnvVars(pod.Spec.InitContainers[index].Env, run, runtime)
	pod.Spec.InitContainers[index].Env = ensureWorkbenchMCPProxyEnvVar(pod.Spec.InitContainers[index].Env, run, runtime)
	pod.Spec.InitContainers[index].VolumeMounts = ensureMCPServerVolumeMounts(pod.Spec.InitContainers[index].VolumeMounts, runtime)
	pod.Spec.InitContainers[index].RestartPolicy = lo.ToPtr(corev1.ContainerRestartPolicyAlways)
	if pod.Spec.InitContainers[index].StartupProbe == nil {
		pod.Spec.InitContainers[index].StartupProbe = getMCPServerStartupProbe()
	}
	if len(pod.Spec.InitContainers[index].Args) == 0 {
		pod.Spec.InitContainers[index].Args = []string{
			"--address", common.AgentMCPServerAddress,
			"--grpc-address", common.AgentMCPGRPCServerAddress,
		}
	}
	if len(pod.Spec.InitContainers[index].Command) == 0 {
		pod.Spec.InitContainers[index].Command = []string{"/agent-mcpserver"}
	}
}

func getMCPServerContainer(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime, image string) corev1.Container {
	return corev1.Container{
		Name:            mcpServerContainerName,
		Image:           image,
		SecurityContext: ensureDefaultContainerSecurityContext(nil, false),
		EnvFrom:         getPrivilegedContainerEnvFrom(run.Name),
		Env:             ensureWorkbenchMCPProxyEnvVar(getMCPServerEnvVars(run, runtime), run, runtime),
		Command:         []string{"/agent-mcpserver"},
		Args: []string{
			"--address", common.AgentMCPServerAddress,
			"--grpc-address", common.AgentMCPGRPCServerAddress,
		},
		Ports: []corev1.ContainerPort{
			{
				Name:          "mcp",
				ContainerPort: common.AgentMCPServerPort,
			},
			{
				Name:          "mcp-grpc",
				ContainerPort: common.AgentMCPGRPCPort,
			},
		},
		VolumeMounts:  ensureMCPServerVolumeMounts(nil, runtime),
		RestartPolicy: lo.ToPtr(corev1.ContainerRestartPolicyAlways),
		StartupProbe:  getMCPServerStartupProbe(),
	}
}

func getPodDefaultContainerImage(pod *corev1.Pod, _ *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) string {
	for _, c := range pod.Spec.Containers {
		if c.Name == defaultContainer && c.Image != "" {
			return c.Image
		}
	}

	return getDefaultContainerImage(runtime)
}

func getMCPServerStartupProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{
				Port: intstr.FromInt32(common.AgentMCPServerPort),
			},
		},
		PeriodSeconds:    2,
		FailureThreshold: 30,
	}
}

func getMCPServerEnvVars(run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	result := make([]corev1.EnvVar, 0, 3)

	switch run.Spec.Mode {
	case console.AgentRunModeAnalyze:
		result = append(result, corev1.EnvVar{Name: EnvMcpExcludeTools, Value: analyzeModeExcludedTools})
	case console.AgentRunModeWrite:
		result = append(result, corev1.EnvVar{Name: EnvMcpExcludeTools, Value: writeModeExcludedTools})
	case console.AgentRunModeReview:
		result = append(result, corev1.EnvVar{Name: EnvMcpExcludeTools, Value: reviewModeExcludedTools})
	}

	if runtime.Spec.Git != nil && runtime.Spec.Git.Proxy != nil {
		result = append(result, corev1.EnvVar{Name: EnvGitProxy, Value: *runtime.Spec.Git.Proxy})
	}

	result = append(result, streamingProxyEnvVars(runtime)...)

	return result
}

func streamingProxyEnvVars(runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	if !runtime.IsStreamingProxyEnabled() {
		return nil
	}

	return []corev1.EnvVar{{Name: EnvStreamingProxy, Value: "true"}}
}

func ensureMCPServerEnvVars(existing []corev1.EnvVar, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	defaultEnvs := getMCPServerEnvVars(run, runtime)

	for _, defaultEnv := range defaultEnvs {
		found := false
		for _, existingEnv := range existing {
			if existingEnv.Name == defaultEnv.Name {
				found = true
				break
			}
		}
		if !found {
			existing = append(existing, defaultEnv)
		}
	}

	return existing
}

func ensureWorkbenchMCPProxyEnvVar(existing []corev1.EnvVar, run *v1alpha1.AgentRun, runtime *v1alpha1.AgentRuntime) []corev1.EnvVar {
	upstream := workbenchMCPUpstreamURL(run, runtime)
	if upstream == "" {
		return existing
	}
	return upsertEnvVar(existing, corev1.EnvVar{Name: EnvWorkbenchMCPURL, Value: upstream})
}

func ensureMCPServerVolumeMounts(mounts []corev1.VolumeMount, runtime *v1alpha1.AgentRuntime) []corev1.VolumeMount {
	result := append(
		algorithms.Filter(mounts, func(v corev1.VolumeMount) bool {
			return v.Name != defaultTmpVolumeName && v.Name != sharedContextVolumeName && v.Name != gitSigningKeyVolumeName
		}),
		defaultTmpContainerVolumeMount,
		corev1.VolumeMount{
			Name:      sharedContextVolumeName,
			MountPath: sharedContextVolumePath,
		},
	)

	if runtime.Spec.Git != nil && runtime.Spec.Git.SigningKeyRef != nil {
		result = append(result, corev1.VolumeMount{
			Name:      gitSigningKeyVolumeName,
			MountPath: "/plural/git",
			ReadOnly:  true,
		})
	}

	return result
}

func repositoryImage(runtime *v1alpha1.AgentRuntime) string {
	if runtime != nil && runtime.Spec.RepositoryImage != nil {
		return strings.TrimSpace(*runtime.Spec.RepositoryImage)
	}
	return ""
}

func getRepositoryPrebakeContainer(image string) corev1.Container {
	sc := ensureDefaultContainerSecurityContext(nil, true)
	sc.Capabilities = &corev1.Capabilities{
		Drop: []corev1.Capability{"ALL"},
	}
	return corev1.Container{
		Name:            repositoryPrebakeContainerName,
		Image:           image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"/bin/sh", "-c"},
		Args:            []string{repositoryPrebakeCopyCommand},
		SecurityContext: sc,
		VolumeMounts: []corev1.VolumeMount{{
			Name:      sharedContextVolumeName,
			MountPath: sharedContextVolumePath,
		}},
	}
}

func enableRepositoryPrebake(runtime *v1alpha1.AgentRuntime, pod *corev1.Pod) {
	image := repositoryImage(runtime)
	if image == "" {
		return
	}

	copyContainer := getRepositoryPrebakeContainer(image)
	pod.Spec.InitContainers = append(
		[]corev1.Container{copyContainer},
		algorithms.Filter(pod.Spec.InitContainers, func(container corev1.Container) bool {
			return container.Name != repositoryPrebakeContainerName
		})...,
	)
}

func enableDind(pod *corev1.Pod) {
	// Inject DOCKER_HOST so the Docker CLI finds the Podman socket.
	wireDindClientContainer(pod)

	// Running `podman system service` + nested containers inside the main container requires
	// privileged mode.
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name != defaultContainer {
			continue
		}
		sc := pod.Spec.Containers[i].SecurityContext
		if sc == nil {
			sc = ensureDefaultContainerSecurityContext(nil, false)
		}
		sc.Privileged = lo.ToPtr(true)
		sc.RunAsNonRoot = lo.ToPtr(false)
		sc.AllowPrivilegeEscalation = lo.ToPtr(true)
		sc.ReadOnlyRootFilesystem = lo.ToPtr(false)
		// Run as root so Podman operates in rootful mode, avoiding newuidmap
		// user-namespace issues with rootless Podman inside a privileged pod.
		sc.RunAsUser = lo.ToPtr(int64(0))
		sc.RunAsGroup = lo.ToPtr(int64(0))
		pod.Spec.Containers[i].SecurityContext = sc
	}
}

func enableBrowser(browserConfig *v1alpha1.BrowserConfig, pod *corev1.Pod) {
	if browserConfig == nil {
		browserConfig = &v1alpha1.BrowserConfig{}
	}

	browser := defaultContainerBrowser
	if browserConfig.Browser != nil {
		browser = *browserConfig.Browser
	}

	container := corev1.Container{
		Name:          browserContainerName,
		RestartPolicy: lo.ToPtr(corev1.ContainerRestartPolicyAlways),
		Env: []corev1.EnvVar{
			{Name: "PORT", Value: fmt.Sprintf("%d", defaultContainerBrowserServerPort)},
			// Required by selenium-based browsers
			{Name: "SE_OPTS", Value: fmt.Sprintf("--port %d", defaultContainerBrowserServerPort)},
		},
	}

	image, exists := defaultBrowserImages[browser]
	switch {
	case exists:
		container.Image = common.GetConfigurationManager().SwapBaseRegistry(image)
	case browser == v1alpha1.BrowserCustom && browserConfig.Container != nil:
		container = *browserConfig.Container
		container.Name = browserContainerName
	}

	if browser != v1alpha1.BrowserCustom && browserConfig.Container != nil {
		// partial merge of overridable entries
		container.Env = append(container.Env, browserConfig.Container.Env...)
		container.Resources = browserConfig.Container.Resources
		container.ImagePullPolicy = browserConfig.Container.ImagePullPolicy
	}

	pod.Spec.InitContainers = append(pod.Spec.InitContainers, container)
}

// enableBootstrapScript mounts a ConfigMap containing the bootstrap script as an
// executable file at bootstrapScriptMountPath inside the default container.
func enableBootstrapScript(configMapName string, pod *corev1.Pod) {
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
		Name: bootstrapScriptVolumeName,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: configMapName},
				DefaultMode:          lo.ToPtr(int32(0755)),
			},
		},
	})

	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == defaultContainer {
			pod.Spec.Containers[i].VolumeMounts = append(
				pod.Spec.Containers[i].VolumeMounts,
				corev1.VolumeMount{
					Name:      bootstrapScriptVolumeName,
					MountPath: bootstrapScriptMountPath,
					SubPath:   bootstrapScriptConfigMapKey,
				},
			)
			break
		}
	}
}

// enableMiseConfig mounts a ConfigMap containing mise.toml at miseConfigMountPath
// inside the default container.
func enableMiseConfig(configMapName string, pod *corev1.Pod) {
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
		Name: miseConfigVolumeName,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: configMapName},
				DefaultMode:          lo.ToPtr(int32(0444)),
			},
		},
	})

	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == defaultContainer {
			pod.Spec.Containers[i].VolumeMounts = append(
				pod.Spec.Containers[i].VolumeMounts,
				corev1.VolumeMount{
					Name:      miseConfigVolumeName,
					MountPath: miseConfigMountPath,
					SubPath:   miseConfigConfigMapKey,
				},
			)
			break
		}
	}
}

// enableGitSigningKey mounts the signing key secret as a directory inside the default container.
// The volume is mounted without SubPath so that fsGroup ownership applies correctly,
// making the key readable by the non-root container process.
func enableGitSigningKey(podSecretName string, pod *corev1.Pod) {
	pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
		Name: gitSigningKeyVolumeName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName:  podSecretName,
				DefaultMode: lo.ToPtr(int32(0440)),
				Items: []corev1.KeyToPath{
					{Key: gitSigningKeySecretKey, Path: gitSigningKeySecretKey},
				},
			},
		},
	})

	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == defaultContainer {
			pod.Spec.Containers[i].VolumeMounts = append(
				pod.Spec.Containers[i].VolumeMounts,
				corev1.VolumeMount{
					Name:      gitSigningKeyVolumeName,
					MountPath: "/plural/git", // mount as directory; fsGroup chown applies to the whole dir
					ReadOnly:  true,
				},
			)
			break
		}
	}

	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == mcpServerContainerName {
			pod.Spec.InitContainers[i].VolumeMounts = append(
				algorithms.Filter(pod.Spec.InitContainers[i].VolumeMounts, func(v corev1.VolumeMount) bool {
					return v.Name != gitSigningKeyVolumeName
				}),
				corev1.VolumeMount{
					Name:      gitSigningKeyVolumeName,
					MountPath: "/plural/git",
					ReadOnly:  true,
				},
			)
			break
		}
	}
}
