package controller

import (
	"testing"
	"time"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/common"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

func TestBuildAgentRunPod_AutomountServiceAccountToken(t *testing.T) {
	tests := []struct {
		name                                 string
		runtimeTemplate                      *corev1.PodTemplateSpec
		expectedAutomountServiceAccountToken *bool
		description                          string
	}{
		{
			name:                                 "should set automountServiceAccountToken to false by default",
			runtimeTemplate:                      nil,
			expectedAutomountServiceAccountToken: lo.ToPtr(false),
			description:                          "When no template is provided, automountServiceAccountToken should default to false",
		},
		{
			name: "should set automountServiceAccountToken to false when not specified",
			runtimeTemplate: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{},
			},
			expectedAutomountServiceAccountToken: lo.ToPtr(false),
			description:                          "When template is provided but automountServiceAccountToken is not set, it should default to false",
		},
		{
			name: "should respect user-specified true value",
			runtimeTemplate: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: lo.ToPtr(true),
				},
			},
			expectedAutomountServiceAccountToken: lo.ToPtr(true),
			description:                          "When user explicitly sets automountServiceAccountToken to true, it should be preserved",
		},
		{
			name: "should respect user-specified false value",
			runtimeTemplate: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					AutomountServiceAccountToken: lo.ToPtr(false),
				},
			},
			expectedAutomountServiceAccountToken: lo.ToPtr(false),
			description:                          "When user explicitly sets automountServiceAccountToken to false, it should be preserved",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			run := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-run",
					Namespace: "default",
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: "test-runtime",
					},
					Prompt:     "test prompt",
					Repository: "https://github.com/test/repo",
					Mode:       console.AgentRunModeAnalyze,
				},
				Status: v1alpha1.AgentRunStatus{
					Status: v1alpha1.Status{
						ID: lo.ToPtr("test-run-id"),
					},
				},
			}

			runtime := &v1alpha1.AgentRuntime{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-runtime",
				},
				Spec: v1alpha1.AgentRuntimeSpec{
					Type:            console.AgentRuntimeTypeClaude,
					TargetNamespace: "default",
					Template:        tt.runtimeTemplate,
				},
			}

			// Act
			pod := buildAgentRunPod(run, runtime)

			// Assert
			assert.NotNil(t, pod, "Pod should not be nil")
			assert.Equal(t, tt.expectedAutomountServiceAccountToken, pod.Spec.AutomountServiceAccountToken, tt.description)
		})
	}
}

func TestBuildAgentRunPod_TerminationGracePeriodSeconds(t *testing.T) {
	tests := []struct {
		name                string
		runtimeTemplate     *corev1.PodTemplateSpec
		expectedGracePeriod int64
	}{
		{
			name:                "should set terminationGracePeriodSeconds to default when template is nil",
			runtimeTemplate:     nil,
			expectedGracePeriod: defaultPodTerminationGracePeriodSeconds,
		},
		{
			name: "should set terminationGracePeriodSeconds to default when not specified",
			runtimeTemplate: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{},
			},
			expectedGracePeriod: defaultPodTerminationGracePeriodSeconds,
		},
		{
			name: "should respect user-specified terminationGracePeriodSeconds",
			runtimeTemplate: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					TerminationGracePeriodSeconds: lo.ToPtr(int64(90)),
				},
			},
			expectedGracePeriod: 90,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := &v1alpha1.AgentRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-run",
					Namespace: "default",
				},
				Spec: v1alpha1.AgentRunSpec{
					RuntimeRef: v1alpha1.AgentRuntimeReference{
						Name: "test-runtime",
					},
					Prompt:     "test prompt",
					Repository: "https://github.com/test/repo",
					Mode:       console.AgentRunModeAnalyze,
				},
				Status: v1alpha1.AgentRunStatus{
					Status: v1alpha1.Status{
						ID: lo.ToPtr("test-run-id"),
					},
				},
			}

			runtime := &v1alpha1.AgentRuntime{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-runtime",
				},
				Spec: v1alpha1.AgentRuntimeSpec{
					Type:            console.AgentRuntimeTypeClaude,
					TargetNamespace: "default",
					Template:        tt.runtimeTemplate,
				},
			}

			pod := buildAgentRunPod(run, runtime)

			if pod.Spec.TerminationGracePeriodSeconds == nil {
				t.Fatal("TerminationGracePeriodSeconds should be set")
			}

			assert.Equal(t, tt.expectedGracePeriod, *pod.Spec.TerminationGracePeriodSeconds)
		})
	}
}

func TestBuildAgentRunPod_BasicStructure(t *testing.T) {
	// Arrange
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-run",
			Namespace: "default",
		},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{
				Name: "test-runtime",
			},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{
				ID: lo.ToPtr("test-run-id"),
			},
		},
	}

	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-runtime",
		},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:            console.AgentRuntimeTypeClaude,
			TargetNamespace: "default",
		},
	}

	// Act
	pod := buildAgentRunPod(run, runtime)

	// Assert
	assert.NotNil(t, pod, "Pod should not be nil")
	assert.Equal(t, "test-run", pod.Name)
	assert.Equal(t, "default", pod.Namespace)
	assert.Equal(t, corev1.RestartPolicyNever, pod.Spec.RestartPolicy)
	assert.NotNil(t, pod.Spec.AutomountServiceAccountToken, "AutomountServiceAccountToken should be set")
	assert.False(t, *pod.Spec.AutomountServiceAccountToken, "AutomountServiceAccountToken should be false by default")

	defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
	assert.Contains(t, defaultC.VolumeMounts, codebaseMemoryCacheVolumeMount)
	assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: common.CodebaseMemoryCacheEnv, Value: common.CodebaseMemoryCacheDir})
	assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMemoryEnabled, Value: "false"})
	codebaseMemoryCache := requireVolume(t, pod.Spec.Volumes, codebaseMemoryCacheVolumeName)
	assert.NotNil(t, codebaseMemoryCache.EmptyDir)
}

func TestBuildAgentRunPod_MemoryEnabled(t *testing.T) {
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Name: "test-run", Namespace: "default"},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}

	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:            console.AgentRuntimeTypeClaude,
			TargetNamespace: "default",
			Memory:          lo.ToPtr(true),
		},
	}

	pod := buildAgentRunPod(run, runtime)
	defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
	assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMemoryEnabled, Value: "true"})
}

func TestBuildAgentRunPod_AppliesCertificateBundleTemplate(t *testing.T) {
	var manifest struct {
		Template corev1.PodTemplateSpec `json:"template"`
	}
	err := yaml.Unmarshal([]byte(`
template:
  spec:
    containers:
    - name: default
      volumeMounts:
      - mountPath: /etc/ssl/certs/
        name: ca-certificate-only
        readOnly: true
    initContainers:
    - name: agent-bootstrap
      volumeMounts:
      - mountPath: /etc/ssl/certs/
        name: ca-certificate-only
        readOnly: true
    - name: mcpserver
      volumeMounts:
      - mountPath: /etc/ssl/certs/
        name: ca-certificate-only
        readOnly: true
    volumes:
    - configMap:
        defaultMode: 420
        items:
        - key: ca-certificates.crt
          path: ca-certificates.crt
        name: plrl-bundle
        optional: false
      name: ca-certificate-only
`), &manifest)
	assert.NoError(t, err)

	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-run",
			Namespace: "default",
		},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}
	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:            console.AgentRuntimeTypeClaude,
			TargetNamespace: "default",
			Template:        &manifest.Template,
		},
	}

	pod := buildAgentRunPod(run, runtime)

	assert.NotNil(t, pod)
	assertContainerNamesUnique(t, pod)
	assert.Len(t, pod.Spec.Containers, 1)
	assert.Equal(t, defaultContainer, pod.Spec.Containers[0].Name)

	defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
	mcpServer := requireContainer(t, pod.Spec.InitContainers, mcpServerContainerName)
	bootstrap := requireContainer(t, pod.Spec.InitContainers, agentBootstrapContainerName)

	expectedMount := corev1.VolumeMount{
		Name:      "ca-certificate-only",
		MountPath: "/etc/ssl/certs/",
		ReadOnly:  true,
	}
	assert.Contains(t, defaultC.VolumeMounts, expectedMount)
	assert.Contains(t, mcpServer.VolumeMounts, expectedMount)
	assert.Contains(t, bootstrap.VolumeMounts, expectedMount)
	assert.Equal(t, corev1.TerminationMessageFallbackToLogsOnError, defaultC.TerminationMessagePolicy)
	assert.Equal(t, corev1.TerminationMessageFallbackToLogsOnError, bootstrap.TerminationMessagePolicy)

	volume := requireVolume(t, pod.Spec.Volumes, "ca-certificate-only")
	if assert.NotNil(t, volume.ConfigMap) {
		assert.Equal(t, "plrl-bundle", volume.ConfigMap.Name)
		assert.Equal(t, int32(420), lo.FromPtr(volume.ConfigMap.DefaultMode))
		assert.Equal(t, lo.ToPtr(false), volume.ConfigMap.Optional)
		assert.Equal(t, []corev1.KeyToPath{{
			Key:  "ca-certificates.crt",
			Path: "ca-certificates.crt",
		}}, volume.ConfigMap.Items)
	}
}

func TestBuildAgentRunPod_IncludesMCPServerSidecar(t *testing.T) {
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-run",
			Namespace: "default",
		},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}

	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:            console.AgentRuntimeTypeClaude,
			TargetNamespace: "default",
		},
	}

	pod := buildAgentRunPod(run, runtime)

	var mcp *corev1.Container
	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == mcpServerContainerName {
			mcp = &pod.Spec.InitContainers[i]
			break
		}
	}
	if mcp == nil {
		t.Fatalf("expected %s init container to be present", mcpServerContainerName)
	}

	assert.Equal(t, corev1.ContainerRestartPolicyAlways, lo.FromPtr(mcp.RestartPolicy))
	assert.Equal(t, []string{"/agent-mcpserver"}, mcp.Command)
	assert.Contains(t, mcp.Args, "--address")
	assert.Contains(t, mcp.Args, common.AgentMCPServerAddress)
	assert.Contains(t, mcp.Args, "--grpc-address")
	assert.Contains(t, mcp.Args, common.AgentMCPGRPCServerAddress)
	assert.Equal(t, getPrivilegedContainerEnvFrom(run.Name), mcp.EnvFrom)

	var excludeTools string
	for _, e := range mcp.Env {
		if e.Name == EnvMcpExcludeTools {
			excludeTools = e.Value
		}
	}
	assert.Equal(t, analyzeModeExcludedTools, excludeTools)

	var bootstrap *corev1.Container
	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == agentBootstrapContainerName {
			bootstrap = &pod.Spec.InitContainers[i]
			break
		}
	}
	if bootstrap == nil {
		t.Fatalf("expected %s init container to be present", agentBootstrapContainerName)
	}
	assert.Equal(t, []string{"/agent-bootstrap"}, bootstrap.Command)
	assert.Contains(t, bootstrap.Args, "--working-dir")
	assert.Contains(t, bootstrap.Args, common.AgentRunSharedWorkDir)
	assert.Equal(t, corev1.TerminationMessageFallbackToLogsOnError, bootstrap.TerminationMessagePolicy)
	assertAgentBootstrapRestrictedSecurityContext(t, *bootstrap)
	assert.Contains(t, bootstrap.Env, corev1.EnvVar{Name: "HOME", Value: defaultTmpVolumePath})

	defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
	assert.Equal(t, corev1.TerminationMessageFallbackToLogsOnError, defaultC.TerminationMessagePolicy)
	if assert.NotNil(t, defaultC.SecurityContext) && assert.NotNil(t, defaultC.SecurityContext.ReadOnlyRootFilesystem) {
		assert.False(t, *defaultC.SecurityContext.ReadOnlyRootFilesystem)
	}
}

func TestGetMCPServerEnvVars_ModeToolExclusions(t *testing.T) {
	runtime := &v1alpha1.AgentRuntime{}

	for _, tc := range []struct {
		mode     console.AgentRunMode
		excluded string
	}{
		{console.AgentRunModeAnalyze, analyzeModeExcludedTools},
		{console.AgentRunModeWrite, writeModeExcludedTools},
		{console.AgentRunModeReview, reviewModeExcludedTools},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			env := getMCPServerEnvVars(&v1alpha1.AgentRun{
				Spec: v1alpha1.AgentRunSpec{Mode: tc.mode},
			}, runtime)

			assert.Contains(t, env, corev1.EnvVar{Name: EnvMcpExcludeTools, Value: tc.excluded})
		})
	}
}

func TestBuildAgentRunPod_WorkbenchMCPUpstreamIsSidecarOnly(t *testing.T) {
	upstream := "https://console.example/mcp/workbench/workbench-id"
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Name: "test-run", Namespace: "default"},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef:      v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Mode:            console.AgentRunModeAnalyze,
			WorkbenchMCPURL: &upstream,
		},
	}
	runtime := &v1alpha1.AgentRuntime{
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:         console.AgentRuntimeTypeClaude,
			WorkbenchMCP: &v1alpha1.WorkbenchMCPConfig{Enabled: true},
		},
	}

	pod := buildAgentRunPod(run, runtime)
	mcp := requireContainer(t, pod.Spec.InitContainers, mcpServerContainerName)
	assert.Contains(t, mcp.Env, corev1.EnvVar{
		Name:  EnvWorkbenchMCPURL,
		Value: "https://console.example/mcp/workbench/workbench-id?categories=metrics%2Clogs%2Ctraces%2Cticketing%2Csearch%2Cscm%2Cinfrastructure%2Cfilesystem",
	})

	bootstrap := requireContainer(t, pod.Spec.InitContainers, agentBootstrapContainerName)
	assert.NotContains(t, bootstrap.Env, corev1.EnvVar{Name: EnvWorkbenchMCPURL})
	assert.NotContains(t, requireContainer(t, pod.Spec.Containers, defaultContainer).Env, corev1.EnvVar{Name: EnvWorkbenchMCPURL})
}

func TestBuildAgentRunPod_PreservesCustomAgentBootstrapSecurityContext(t *testing.T) {
	customSC := &corev1.SecurityContext{
		ReadOnlyRootFilesystem: lo.ToPtr(false),
		RunAsUser:              lo.ToPtr(int64(1000)),
	}
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-run",
			Namespace: "default",
		},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}
	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:            console.AgentRuntimeTypeClaude,
			TargetNamespace: "default",
			Template: &corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{
						Name:            agentBootstrapContainerName,
						SecurityContext: customSC,
					}},
				},
			},
		},
	}

	pod := buildAgentRunPod(run, runtime)
	bootstrap := requireContainer(t, pod.Spec.InitContainers, agentBootstrapContainerName)
	if assert.NotNil(t, bootstrap.SecurityContext) {
		assert.Equal(t, customSC.RunAsUser, bootstrap.SecurityContext.RunAsUser)
		if assert.NotNil(t, bootstrap.SecurityContext.ReadOnlyRootFilesystem) {
			assert.False(t, *bootstrap.SecurityContext.ReadOnlyRootFilesystem)
		}
	}
}

func TestBuildAgentRunPod_RepositoryImage(t *testing.T) {
	image := "ghcr.io/pluralsh/repos:latest"
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Name: "test-run", Namespace: "default"},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}
	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:            console.AgentRuntimeTypeClaude,
			TargetNamespace: "default",
			RepositoryImage: &image,
		},
	}

	pod := buildAgentRunPod(run, runtime)
	for _, volume := range pod.Spec.Volumes {
		assert.Nil(t, volume.Image, "prebake must not add an image volume")
	}

	prebake := requireContainer(t, pod.Spec.InitContainers, repositoryPrebakeContainerName)
	assert.Equal(t, image, prebake.Image)
	assert.Equal(t, []string{"/bin/sh", "-c"}, prebake.Command)
	assert.Equal(t, []string{repositoryPrebakeCopyCommand}, prebake.Args)
	assert.Contains(t, prebake.Args[0], "command -v fcp")
	assert.Contains(t, prebake.Args[0], "cp -a")
	assert.Contains(t, prebake.VolumeMounts, corev1.VolumeMount{
		Name:      sharedContextVolumeName,
		MountPath: sharedContextVolumePath,
	})
	if assert.GreaterOrEqual(t, len(pod.Spec.InitContainers), 2) {
		assert.Equal(t, repositoryPrebakeContainerName, pod.Spec.InitContainers[0].Name)
		assert.Equal(t, agentBootstrapContainerName, pod.Spec.InitContainers[1].Name)
	}
}

func TestBuildAgentRunPod_OmitsRepositoryImageWhenUnset(t *testing.T) {
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Name: "test-run", Namespace: "default"},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}
	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:            console.AgentRuntimeTypeClaude,
			TargetNamespace: "default",
		},
	}

	pod := buildAgentRunPod(run, runtime)
	for _, container := range pod.Spec.InitContainers {
		assert.NotEqual(t, repositoryPrebakeContainerName, container.Name)
	}
}

func TestBuildAgentRunPod_ReadOnlyRootFilesystemAndMise(t *testing.T) {
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Name: "test-run", Namespace: "default"},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}
	miseConfig := "[tools]\nnode = \"24\"\n"

	t.Run("writable root bootstraps mise", func(t *testing.T) {
		runtime := &v1alpha1.AgentRuntime{
			ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
			Spec: v1alpha1.AgentRuntimeSpec{
				Type:            console.AgentRuntimeTypeClaude,
				TargetNamespace: "default",
				Mise:            &v1alpha1.MiseSpec{Config: &miseConfig},
			},
		}
		pod := buildAgentRunPod(run, runtime)
		defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
		if assert.NotNil(t, defaultC.SecurityContext) && assert.NotNil(t, defaultC.SecurityContext.ReadOnlyRootFilesystem) {
			assert.False(t, *defaultC.SecurityContext.ReadOnlyRootFilesystem)
		}
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseBootstrap, Value: "true"})
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseGlobalConfigFile, Value: miseConfigMountPath})
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseDataDir, Value: miseDataDir})
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseErlangCompile, Value: "false"})
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseErlangPrecompiledOS, Value: miseErlangPrecompiledOS})
		assert.Contains(t, defaultC.VolumeMounts, corev1.VolumeMount{
			Name:      miseConfigVolumeName,
			MountPath: miseConfigMountPath,
			SubPath:   miseConfigConfigMapKey,
		})
		requireVolume(t, pod.Spec.Volumes, miseConfigVolumeName)
	})

	t.Run("read-only root skips mise bootstrap", func(t *testing.T) {
		runtime := &v1alpha1.AgentRuntime{
			ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
			Spec: v1alpha1.AgentRuntimeSpec{
				Type:                   console.AgentRuntimeTypeClaude,
				TargetNamespace:        "default",
				ReadOnlyRootFilesystem: lo.ToPtr(true),
				Mise:                   &v1alpha1.MiseSpec{Config: &miseConfig},
			},
		}
		pod := buildAgentRunPod(run, runtime)
		defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
		if assert.NotNil(t, defaultC.SecurityContext) && assert.NotNil(t, defaultC.SecurityContext.ReadOnlyRootFilesystem) {
			assert.True(t, *defaultC.SecurityContext.ReadOnlyRootFilesystem)
		}
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseBootstrap, Value: "false"})
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseGlobalConfigFile, Value: miseConfigMountPath})
		requireVolume(t, pod.Spec.Volumes, miseConfigVolumeName)
	})

	t.Run("template security context wins", func(t *testing.T) {
		runtime := &v1alpha1.AgentRuntime{
			ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
			Spec: v1alpha1.AgentRuntimeSpec{
				Type:                   console.AgentRuntimeTypeClaude,
				TargetNamespace:        "default",
				ReadOnlyRootFilesystem: lo.ToPtr(false),
				Mise:                   &v1alpha1.MiseSpec{Config: &miseConfig},
				Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name: defaultContainer,
							SecurityContext: &corev1.SecurityContext{
								ReadOnlyRootFilesystem: lo.ToPtr(true),
							},
						}},
					},
				},
			},
		}
		pod := buildAgentRunPod(run, runtime)
		defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
		if assert.NotNil(t, defaultC.SecurityContext) && assert.NotNil(t, defaultC.SecurityContext.ReadOnlyRootFilesystem) {
			assert.True(t, *defaultC.SecurityContext.ReadOnlyRootFilesystem)
		}
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseBootstrap, Value: "false"})
	})

	t.Run("partial template security context fills read-only", func(t *testing.T) {
		runtime := &v1alpha1.AgentRuntime{
			ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
			Spec: v1alpha1.AgentRuntimeSpec{
				Type:                   console.AgentRuntimeTypeClaude,
				TargetNamespace:        "default",
				ReadOnlyRootFilesystem: lo.ToPtr(true),
				Mise:                   &v1alpha1.MiseSpec{Config: &miseConfig},
				Template: &corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name: defaultContainer,
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: lo.ToPtr(int64(1000)),
							},
						}},
					},
				},
			},
		}
		pod := buildAgentRunPod(run, runtime)
		defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
		if assert.NotNil(t, defaultC.SecurityContext) {
			if assert.NotNil(t, defaultC.SecurityContext.RunAsUser) {
				assert.Equal(t, int64(1000), *defaultC.SecurityContext.RunAsUser)
			}
			if assert.NotNil(t, defaultC.SecurityContext.ReadOnlyRootFilesystem) {
				assert.True(t, *defaultC.SecurityContext.ReadOnlyRootFilesystem)
			}
		}
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseBootstrap, Value: "false"})
	})

	t.Run("omits mise volume when unset", func(t *testing.T) {
		runtime := &v1alpha1.AgentRuntime{
			ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
			Spec: v1alpha1.AgentRuntimeSpec{
				Type:            console.AgentRuntimeTypeClaude,
				TargetNamespace: "default",
			},
		}
		pod := buildAgentRunPod(run, runtime)
		defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
		assert.Contains(t, defaultC.Env, corev1.EnvVar{Name: EnvMiseBootstrap, Value: "false"})
		for _, volume := range pod.Spec.Volumes {
			assert.NotEqual(t, miseConfigVolumeName, volume.Name)
		}
	})
}

func TestBuildAgentRunPod_DindClearsReadOnlyRootFilesystem(t *testing.T) {
	run := &v1alpha1.AgentRun{
		ObjectMeta: metav1.ObjectMeta{Name: "test-run", Namespace: "default"},
		Spec: v1alpha1.AgentRunSpec{
			RuntimeRef: v1alpha1.AgentRuntimeReference{Name: "test-runtime"},
			Prompt:     "test prompt",
			Repository: "https://github.com/test/repo",
			Mode:       console.AgentRunModeAnalyze,
		},
		Status: v1alpha1.AgentRunStatus{
			Status: v1alpha1.Status{ID: lo.ToPtr("test-run-id")},
		},
	}
	runtime := &v1alpha1.AgentRuntime{
		ObjectMeta: metav1.ObjectMeta{Name: "test-runtime"},
		Spec: v1alpha1.AgentRuntimeSpec{
			Type:                   console.AgentRuntimeTypeClaude,
			TargetNamespace:        "default",
			Dind:                   lo.ToPtr(true),
			ReadOnlyRootFilesystem: lo.ToPtr(true),
		},
	}

	pod := buildAgentRunPod(run, runtime)
	defaultC := requireContainer(t, pod.Spec.Containers, defaultContainer)
	if !assert.NotNil(t, defaultC.SecurityContext) {
		return
	}
	if assert.NotNil(t, defaultC.SecurityContext.ReadOnlyRootFilesystem) {
		assert.False(t, *defaultC.SecurityContext.ReadOnlyRootFilesystem)
	}
	if assert.NotNil(t, defaultC.SecurityContext.Privileged) {
		assert.True(t, *defaultC.SecurityContext.Privileged)
	}
}

func TestGetAgentRunPodCompletion(t *testing.T) {
	tests := []struct {
		name       string
		pod        *corev1.Pod
		wantStatus console.AgentRunStatus
		wantPhase  v1alpha1.AgentRunPhase
		wantReason string
		wantOK     bool
		wantDelay  bool
	}{
		{
			name: "completes failed init container",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					InitContainerStatuses: []corev1.ContainerStatus{
						{
							Name: agentBootstrapContainerName,
							State: corev1.ContainerState{
								Terminated: &corev1.ContainerStateTerminated{
									ExitCode: 1,
									Message:  "bootstrap failed",
								},
							},
						},
					},
				},
			},
			wantStatus: console.AgentRunStatusFailed,
			wantPhase:  v1alpha1.AgentRunPhaseFailed,
			wantReason: "init container \"agent-bootstrap\" failed with exit code 1: bootstrap failed",
			wantOK:     true,
		},
		{
			name: "delays recent failed init container",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					InitContainerStatuses: []corev1.ContainerStatus{
						{
							Name: agentBootstrapContainerName,
							State: corev1.ContainerState{
								Terminated: &corev1.ContainerStateTerminated{
									ExitCode:   1,
									Message:    "bootstrap failed",
									FinishedAt: metav1.Time{Time: time.Now()},
								},
							},
						},
					},
				},
			},
			wantStatus: console.AgentRunStatusFailed,
			wantPhase:  v1alpha1.AgentRunPhaseFailed,
			wantReason: "init container \"agent-bootstrap\" failed with exit code 1: bootstrap failed",
			wantOK:     true,
			wantDelay:  true,
		},
		{
			name: "completes failed harness container",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase:   corev1.PodFailed,
					Message: "agent run pod failed",
					ContainerStatuses: []corev1.ContainerStatus{
						{
							Name: defaultContainer,
							State: corev1.ContainerState{
								Terminated: &corev1.ContainerStateTerminated{
									ExitCode: 255,
									Message:  "agent run failed: could not start",
								},
							},
						},
					},
				},
			},
			wantStatus: console.AgentRunStatusFailed,
			wantPhase:  v1alpha1.AgentRunPhaseFailed,
			wantReason: "container \"default\" failed with exit code 255: agent run failed: could not start",
			wantOK:     true,
		},
		{
			name: "prefers eviction message over container exit",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase:   corev1.PodFailed,
					Reason:  "Evicted",
					Message: "The node was low on resource: memory.",
					ContainerStatuses: []corev1.ContainerStatus{
						{
							Name: defaultContainer,
							State: corev1.ContainerState{
								Terminated: &corev1.ContainerStateTerminated{
									ExitCode: 137,
									Message:  "agent run failed: signal: killed",
								},
							},
						},
					},
				},
			},
			wantStatus: console.AgentRunStatusFailed,
			wantPhase:  v1alpha1.AgentRunPhaseFailed,
			wantReason: "The node was low on resource: memory.",
			wantOK:     true,
		},
		{
			name: "falls back to pod message when no container failed",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					Phase:   corev1.PodFailed,
					Message: "evicted",
				},
			},
			wantStatus: console.AgentRunStatusFailed,
			wantPhase:  v1alpha1.AgentRunPhaseFailed,
			wantReason: "evicted",
			wantOK:     true,
		},
		{
			name: "completes timed out pod",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					CreationTimestamp: metav1.Time{Time: time.Now().Add(-13 * time.Hour)},
				},
				Status: corev1.PodStatus{
					StartTime: &metav1.Time{Time: time.Now().Add(-13 * time.Hour)},
				},
			},
			wantStatus: console.AgentRunStatusCancelled,
			wantPhase:  v1alpha1.AgentRunPhaseCancelled,
			wantOK:     true,
		},
		{
			name: "ignores successful init container",
			pod: &corev1.Pod{
				Status: corev1.PodStatus{
					InitContainerStatuses: []corev1.ContainerStatus{
						{
							Name: agentBootstrapContainerName,
							State: corev1.ContainerState{
								Terminated: &corev1.ContainerStateTerminated{
									ExitCode: 0,
								},
							},
						},
					},
				},
			},
			wantOK: false,
		},
		{
			name:   "ignores nil pod",
			pod:    nil,
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			completion, ok, delay := getAgentRunPodCompletion(tt.pod, agentRunMaxLifetime)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantDelay, delay)
			if !tt.wantOK {
				assert.Nil(t, completion)
				return
			}

			assert.Equal(t, tt.wantStatus, completion.status)
			assert.Equal(t, tt.wantPhase, completion.phase)
			if tt.wantReason == "" {
				assert.Nil(t, completion.reason)
			} else {
				assert.NotNil(t, completion.reason)
				assert.Equal(t, tt.wantReason, *completion.reason)
			}
		})
	}
}

func assertAgentBootstrapRestrictedSecurityContext(t *testing.T, bootstrap corev1.Container) {
	t.Helper()
	if !assert.NotNil(t, bootstrap.SecurityContext) {
		return
	}
	sc := bootstrap.SecurityContext
	if assert.NotNil(t, sc.ReadOnlyRootFilesystem) {
		assert.True(t, *sc.ReadOnlyRootFilesystem)
	}
	if assert.NotNil(t, sc.AllowPrivilegeEscalation) {
		assert.False(t, *sc.AllowPrivilegeEscalation)
	}
	if assert.NotNil(t, sc.RunAsNonRoot) {
		assert.True(t, *sc.RunAsNonRoot)
	}
	if assert.NotNil(t, sc.Capabilities) {
		assert.Equal(t, []corev1.Capability{"ALL"}, sc.Capabilities.Drop)
	}
}

func requireContainer(t *testing.T, containers []corev1.Container, name string) corev1.Container {
	t.Helper()
	for _, container := range containers {
		if container.Name == name {
			return container
		}
	}
	t.Fatalf("expected container %s to be present", name)
	return corev1.Container{}
}

func requireVolume(t *testing.T, volumes []corev1.Volume, name string) corev1.Volume {
	t.Helper()
	for _, volume := range volumes {
		if volume.Name == name {
			return volume
		}
	}
	t.Fatalf("expected volume %s to be present", name)
	return corev1.Volume{}
}

func assertContainerNamesUnique(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	names := map[string]struct{}{}
	for _, container := range append(pod.Spec.Containers, pod.Spec.InitContainers...) {
		if _, ok := names[container.Name]; ok {
			t.Fatalf("container name %s is duplicated", container.Name)
		}
		names[container.Name] = struct{}{}
	}
}

func TestBuildAgentRunPod_DeployTokenIsolation(t *testing.T) {
	run := &v1alpha1.AgentRun{ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: "ns"}}
	runtime := &v1alpha1.AgentRuntime{Spec: v1alpha1.AgentRuntimeSpec{
		Template: &corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			ShareProcessNamespace: lo.ToPtr(true),
			Containers: []corev1.Container{{
				Name:    defaultContainer,
				EnvFrom: getDefaultContainerEnvFrom(pluralSecretName("run")),
			}},
		}},
	}}

	pod := buildAgentRunPod(run, runtime)

	assert.False(t, lo.FromPtr(pod.Spec.ShareProcessNamespace))
	hasPlural := func(c corev1.Container) bool {
		return lo.ContainsBy(c.EnvFrom, func(e corev1.EnvFromSource) bool {
			return e.SecretRef != nil && e.SecretRef.Name == pluralSecretName("run")
		})
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == defaultContainer {
			assert.False(t, hasPlural(c))
			assert.Equal(t, getDefaultContainerEnvFrom(runSecretName("run")), c.EnvFrom)
		}
	}
	found := 0
	for _, c := range pod.Spec.InitContainers {
		if c.Name == agentBootstrapContainerName || c.Name == mcpServerContainerName {
			found++
			assert.True(t, hasPlural(c), c.Name)
		}
	}
	assert.Equal(t, 2, found)
}

func TestBuildAgentRunPod_TemplateMetadata(t *testing.T) {
	var manifest struct {
		Template corev1.PodTemplateSpec `json:"template"`
	}
	err := yaml.Unmarshal([]byte(`
template:
  metadata:
    labels:
      team: platform
      app.kubernetes.io/name: user-override
    annotations:
      example.com/owner: agents
      kubectl.kubernetes.io/default-container: user-override
`), &manifest)
	assert.NoError(t, err)

	run := &v1alpha1.AgentRun{ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: "ns"}}
	runtime := &v1alpha1.AgentRuntime{Spec: v1alpha1.AgentRuntimeSpec{Template: &manifest.Template}}

	pod := buildAgentRunPod(run, runtime)

	assert.Equal(t, "platform", pod.Labels["team"])
	assert.Equal(t, "agent-harness", pod.Labels["app.kubernetes.io/name"])
	assert.Equal(t, "agent-run", pod.Labels["app.kubernetes.io/component"])
	assert.Equal(t, "agents", pod.Annotations["example.com/owner"])
	assert.Equal(t, defaultContainer, pod.Annotations[podDefaultContainerAnnotation])

	assert.Equal(t, map[string]string{"team": "platform", "app.kubernetes.io/name": "user-override"}, runtime.Spec.Template.Labels)
	assert.Equal(t, "user-override", runtime.Spec.Template.Annotations[podDefaultContainerAnnotation])
}

func TestPodUsesFrozenAgentRunRunner(t *testing.T) {
	runtime := &v1alpha1.AgentRuntime{Spec: v1alpha1.AgentRuntimeSpec{
		Type:   console.AgentRuntimeTypeCodex,
		Config: &v1alpha1.AgentRuntimeConfig{Codex: &v1alpha1.CodexConfig{}},
		Dind:   lo.ToPtr(true), BootstrapScript: lo.ToPtr("echo hello"), RepositoryImage: lo.ToPtr("example/image"),
		Template:               &corev1.PodTemplateSpec{Spec: corev1.PodSpec{NodeSelector: map[string]string{"pool": "harness"}}},
		ReadOnlyRootFilesystem: lo.ToPtr(true),
	}}
	run := &v1alpha1.AgentRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}}
	remote := runtimeForAgentRun(runtime, console.AgentRunnerTypeDevbox)
	assert.Nil(t, remote.Spec.Config)
	pod := buildAgentRunPod(run, remote)
	assert.Equal(t, "harness", pod.Spec.NodeSelector["pool"])
	assert.Len(t, pod.Spec.InitContainers, 1)
	assert.Equal(t, mcpServerContainerName, pod.Spec.InitContainers[0].Name)
	assert.Len(t, pod.Spec.Containers, 1)
	tokenMount := corev1.VolumeMount{Name: workloadTokenVolume, MountPath: workloadTokenMountPath, ReadOnly: true}
	assert.Contains(t, pod.Spec.InitContainers[0].VolumeMounts, tokenMount)
	for _, mount := range pod.Spec.Containers[0].VolumeMounts {
		assert.NotEqual(t, workloadTokenVolume, mount.Name)
	}
	assert.Contains(t, pod.Spec.Containers[0].Image, "agent-harness-base:")
	assert.Equal(t, true, lo.FromPtr(pod.Spec.Containers[0].SecurityContext.ReadOnlyRootFilesystem))
	assert.Equal(t, false, lo.FromPtr(pod.Spec.ShareProcessNamespace))
	assert.Equal(t, false, lo.FromPtr(pod.Spec.AutomountServiceAccountToken))
	assert.Nil(t, runtime.Spec.Runner)

	runtime.Spec.Runner = &v1alpha1.AgentRuntimeRunner{Type: "devbox"}
	local := runtimeForAgentRun(runtime, console.AgentRunnerTypeKubernetes)
	assert.NotNil(t, local.Spec.Config)
	localPod := buildAgentRunPod(run, local)
	assert.NotContains(t, localPod.Spec.Containers[0].Image, "agent-harness-base:")
	assert.True(t, runtime.IsDevboxRunner())
}

func TestReplaceAgentRunPodOnCoordinatorInterruption(t *testing.T) {
	run := &console.AgentRunStatusFragment{Status: console.AgentRunStatusRunning, RunnerType: console.AgentRunnerTypeDevbox}
	pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}
	assert.True(t, replaceAgentRunPod(run, pod))
	pod.Status.Phase = corev1.PodFailed
	assert.False(t, replaceAgentRunPod(run, pod))
	pod.Status.Reason = "Evicted"
	assert.True(t, replaceAgentRunPod(run, pod))
	run.RunnerType = console.AgentRunnerTypeKubernetes
	assert.False(t, replaceAgentRunPod(run, pod))
	run.Status = console.AgentRunStatusPending
	assert.True(t, replaceAgentRunPod(run, pod))
}
