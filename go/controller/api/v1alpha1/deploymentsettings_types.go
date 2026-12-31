/*
Copyright 2023.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	console "github.com/pluralsh/plural/go/client"
	utils "github.com/pluralsh/plural/go/controller/internal/utils/safe"
)

func init() {
	SchemeBuilder.Register(&DeploymentSettings{}, &DeploymentSettingsList{})
}

// +kubebuilder:object:root=true

// DeploymentSettingsList contains a list of DeploymentSettings resources.
type DeploymentSettingsList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []DeploymentSettings `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:subresource:status

// DeploymentSettings provides global configuration settings for
// Continuous Deployment (CD) operations. This resource defines
// cluster-wide settings that control how the Plural deployment
// system operates, including access policies, repository configuration,
// monitoring integrations, and AI-powered features.
//
// Example usage:
//
//	```yaml
//	apiVersion: deployments.plural.sh/v1alpha1
//	kind: DeploymentSettings
//	metadata:
//	  name: global-deployment-settings
//	  namespace: plrl-deploy-operator
//	spec:
//	  agentHelmValues:
//	    annotations:
//	      company.com/team: "platform"
//	  managementRepo: "https://github.com/company/infrastructure"
//	  bindings:
//	    read:
//	      - user:
//	          email: "dev-team@company.com"
//	    write:
//	      - group:
//	          name: "platform-engineers"
//	  deploymentRepositoryRef:
//	    name: "main-deployment-repo"
//	    namespace: "plrl-deploy-operator"
//	  prometheusConnection:
//	    host: "https://prometheus.company.com"
//	    user: "monitoring"
//	    passwordSecretRef:
//	      name: "prometheus-creds"
//	      key: "password"
//	  ai:
//	    enabled: true
//	    provider: OPENAI
//	    openAI:
//	      model: "gpt-4"
//	      tokenSecretRef:
//	        name: "openai-secret"
//	        key: "token"
//	      tokenExchange:
//	        enabled: true
//	        tokenUrl: "https://idp.example.com/oauth/token"
//	        clientId: "console-ai"
//	        clientSecretSecretRef:
//	          name: "openai-oauth-client"
//	          key: "clientSecret"
//	  cost:
//	    recommendationCushion: 20
//	    recommendationThreshold: 100
//	```
type DeploymentSettings struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   DeploymentSettingsSpec `json:"spec,omitempty"`
	Status Status                 `json:"status,omitempty"`
}

func (in *DeploymentSettings) SetCondition(condition metav1.Condition) {
	meta.SetStatusCondition(&in.Status.Conditions, condition)
}

// DeploymentSettingsSpec defines the desired state of DeploymentSettings
type DeploymentSettingsSpec struct {
	// AgentHelmValues custom helm values to apply
	// to all agents (useful for things like adding
	// customary annotations/labels)
	//
	// +kubebuilder:validation:Optional
	AgentHelmValues *runtime.RawExtension `json:"agentHelmValues,omitempty"`

	// AgentHelmValuesTemplateable indicates whether to render
	// agent helm values as a template.
	//
	// +kubebuilder:validation:Optional
	AgentHelmValuesTemplateable *bool `json:"agentHelmValuesTemplateable,omitempty"`

	// AgentHelmValuesTemplate is a raw string template of custom helm values to
	// apply to all agents. Unlike AgentHelmValues it is not parsed as YAML by the
	// operator, so it may contain template expressions that would not be valid YAML
	// on their own (for example, unquoted Liquid tags).
	//
	// When set to a non-empty string, it takes precedence over AgentHelmValues,
	// which is ignored, and AgentHelmValuesTemplateable is always treated as true.
	//
	// +kubebuilder:validation:Optional
	AgentHelmValuesTemplate *string `json:"agentHelmValuesTemplate,omitempty"`

	// ManagementRepo is the root repo for setting up
	// your infrastructure with Plural. Usually this
	// will be your `plural up repo`
	//
	// +kubebuilder:validation:Optional
	ManagementRepo *string `json:"managementRepo,omitempty"`

	// Stacks global configuration for stack execution.
	//
	// +kubebuilder:validation:Optional
	Stacks *StackSettings `json:"stacks,omitempty"`

	// Bindings global configuration for access control.
	//
	// +kubebuilder:validation:Optional
	Bindings *DeploymentSettingsBindings `json:"bindings,omitempty"`

	// PrometheusConnection connection details for a prometheus instance to use
	//
	// +kubebuilder:validation:Optional
	PrometheusConnection *HTTPConnection `json:"prometheusConnection,omitempty"`

	// LokiConnection connection details for a loki instance to use
	//
	// +kubebuilder:validation:Optional
	LokiConnection *HTTPConnection `json:"lokiConnection,omitempty"`

	// AI settings specifies a configuration for LLM provider clients
	//
	// +kubebuilder:validation:Optional
	AI *AISettings `json:"ai,omitempty"`

	// Logging settings for connections to log aggregation datastores
	//
	// +kubebuilder:validation:Optional
	Logging *LoggingSettings `json:"logging,omitempty"`

	// SIEM settings for exporting audit events to external SIEM providers
	//
	// +kubebuilder:validation:Optional
	Siem *SiemSettings `json:"siem,omitempty"`

	// Cost settings for managing Plural's cost management features
	//
	// +kubebuilder:validation:Optional
	Cost *CostSettings `json:"cost,omitempty"`

	// Security settings hardening how users and machines authenticate to the console
	//
	// +kubebuilder:validation:Optional
	Security *SecuritySettings `json:"security,omitempty"`

	// Metrics settings for OpenTelemetry metrics export
	//
	// +kubebuilder:validation:Optional
	Metrics *MetricsSettings `json:"metrics,omitempty"`

	// DeploymentRepositoryRef is a pointer to the deployment GIT repository to use
	//
	// +kubebuilder:validation:Optional
	DeploymentRepositoryRef *NamespacedName `json:"deploymentRepositoryRef,omitempty"`

	// ScaffoldsRepositoryRef is a pointer to the Scaffolds GIT repository to use
	//
	// +kubebuilder:validation:Optional
	ScaffoldsRepositoryRef *NamespacedName `json:"scaffoldsRepositoryRef,omitempty"`

	// Reconciliation settings for this resource.
	// Controls drift detection and reconciliation intervals.
	// +kubebuilder:validation:Optional
	Reconciliation *Reconciliation `json:"reconciliation,omitempty"`
}

type LoggingSettings struct {
	// Enabled defines whether to enable the logging integration or not.
	//
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// Driver is the type of log aggregation solution you wish to use.
	//
	// +kubebuilder:validation:Enum=VICTORIA;ELASTIC;OPENSEARCH;LOKI
	// +kubebuilder:default=VICTORIA
	// +kubebuilder:validation:Optional
	Driver *console.LogDriver `json:"driver,omitempty"`

	// Levels declares the log store can filter and group by log level, eg loki's detected_level.
	// Leave off for stores without level support, where a level filter would match nothing.
	//
	// +kubebuilder:validation:Optional
	Levels *bool `json:"levels,omitempty"`

	// LevelField is the field holding a log's level, for elasticsearch, opensearch and victoria.
	//
	// +kubebuilder:validation:Optional
	LevelField *string `json:"levelField,omitempty"`

	// Victoria configures a connection to VictoriaMetrics
	//
	// +kubebuilder:validation:Optional
	Victoria *HTTPConnection `json:"victoria,omitempty"`

	// Elastic configures a connection to elasticsearch
	//
	// +kubebuilder:validation:Optional
	Elastic *ElasticsearchConnection `json:"elastic,omitempty"`

	// Opensearch configures a connection to opensearch
	//
	// +kubebuilder:validation:Optional
	Opensearch *OpensearchConnection `json:"opensearch,omitempty"`

	// Loki configures a connection to grafana loki
	//
	// +kubebuilder:validation:Optional
	Loki *LokiConnection `json:"loki,omitempty"`
}

// SiemSettings configures exporting audit events (api write actions and cluster proxy requests) to SIEM providers.
type SiemSettings struct {
	// Enabled defines whether audit events are exported to the configured sinks.
	//
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// Sinks are the destinations audit events are exported to, each delivering to one SIEM provider.
	//
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=name
	Sinks []SiemSink `json:"sinks,omitempty"`
}

type SiemSink struct {
	// Name uniquely identifies this sink.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9\-_.]{1,64}$`
	Name string `json:"name"`

	// Provider is the SIEM provider this sink delivers to.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=SPLUNK
	Provider console.SiemProvider `json:"provider"`

	// Enabled defines whether events are exported to this sink, defaults to true.
	//
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// Splunk configures a Splunk HTTP Event Collector, required for the SPLUNK provider.
	//
	// +kubebuilder:validation:Optional
	Splunk *SplunkSink `json:"splunk,omitempty"`
}

type SplunkSink struct {
	// Endpoint is the base url of the HTTP Event Collector, eg https://splunk.example.com:8088.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^https?://.+`
	Endpoint string `json:"endpoint"`

	// TokenSecretRef is a reference to a secret containing the HEC token events are authenticated with.
	//
	// +kubebuilder:validation:Required
	TokenSecretRef corev1.SecretKeySelector `json:"tokenSecretRef"`

	// Index is the splunk index to write events to, defaults to the token's default index.
	//
	// +kubebuilder:validation:Optional
	Index *string `json:"index,omitempty"`

	// Source is the event source, defaults to plural.
	//
	// +kubebuilder:validation:Optional
	Source *string `json:"source,omitempty"`

	// SourceType is the event source type, defaults to plural:audit.
	//
	// +kubebuilder:validation:Optional
	SourceType *string `json:"sourceType,omitempty"`

	// Host is the host to attribute events to.
	//
	// +kubebuilder:validation:Optional
	Host *string `json:"host,omitempty"`
}

func (in *SiemSettings) Attributes(ctx context.Context, c client.Client, namespace string) (*console.SiemSettingsAttributes, error) {
	attr := &console.SiemSettingsAttributes{Enabled: in.Enabled}
	for _, sink := range in.Sinks {
		sinkAttr, err := sink.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		attr.Sinks = append(attr.Sinks, sinkAttr)
	}
	return attr, nil
}

// Tokens reads the secrets the sinks reference, keyed by sink name.  The controller only syncs when the spec's hash
// changes, and rotating a token in its Secret doesn't change the spec, so it hashes these along with the spec for a
// rotated token to reach Console.
func (in *SiemSettings) Tokens(ctx context.Context, c client.Client, namespace string) (map[string]string, error) {
	tokens := map[string]string{}
	if in == nil {
		return tokens, nil
	}

	for _, sink := range in.Sinks {
		if sink.Splunk == nil {
			continue
		}
		token, err := utils.GetSecretKey(ctx, c, &sink.Splunk.TokenSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		tokens[sink.Name] = token
	}

	return tokens, nil
}

func (in *SiemSink) Attributes(ctx context.Context, c client.Client, namespace string) (*console.SiemSinkAttributes, error) {
	attr := &console.SiemSinkAttributes{
		Name:     in.Name,
		Provider: in.Provider,
		Enabled:  in.Enabled,
	}
	if in.Splunk != nil {
		token, err := utils.GetSecretKey(ctx, c, &in.Splunk.TokenSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.Splunk = &console.SplunkSinkAttributes{
			Endpoint:   in.Splunk.Endpoint,
			Token:      token,
			Index:      in.Splunk.Index,
			Source:     in.Splunk.Source,
			SourceType: in.Splunk.SourceType,
			Host:       in.Splunk.Host,
		}
	}
	return attr, nil
}

type ElasticsearchConnection struct {
	// Host is the elasticsearch host to connect to.
	//
	// +kubebuilder:validation:Required
	Host string `json:"host"`

	// Index to query in elasticsearch.
	//
	// +kubebuilder:validation:Optional
	Index string `json:"index"`

	// User to connect with basic auth.
	//
	// +kubebuilder:validation:Optional
	User *string `json:"user,omitempty"`

	// PasswordSecretRef is a reference to a secret containing the password to connect with basic auth.
	//
	// +kubebuilder:validation:Optional
	PasswordSecretRef *corev1.SecretKeySelector `json:"passwordSecretRef,omitempty"`
}

func (r *ElasticsearchConnection) Attributes(ctx context.Context, c client.Client, namespace string) (*console.ElasticsearchConnectionAttributes, error) {
	attr := &console.ElasticsearchConnectionAttributes{
		Host:  r.Host,
		User:  r.User,
		Index: r.Index,
	}
	if r.PasswordSecretRef != nil {
		password, err := utils.GetSecretKey(ctx, c, r.PasswordSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.Password = lo.ToPtr(password)
	}
	return attr, nil
}

type OpensearchConnection struct {
	// Host is the opensearch host to connect to.
	//
	// +kubebuilder:validation:Required
	Host string `json:"host"`

	// Index to query in opensearch.
	//
	// +kubebuilder:validation:Optional
	Index string `json:"index"`

	// AWS Access Key ID to use, can also use IRSA to acquire credentials.
	//
	// +kubebuilder:validation:Optional
	AWSAccessKeyID *string `json:"awsAccessKeyId,omitempty"`

	// AWS Secret Access Key to use, can also use IRSA to acquire credentials.
	//
	// +kubebuilder:validation:Optional
	AwsSecretAccessKeySecretRef *corev1.SecretKeySelector `json:"awsSecretAccessKeySecretRef,omitempty"`

	// AWS Region to use.
	//
	// +kubebuilder:validation:Optional
	AWSRegion *string `json:"awsRegion,omitempty"`

	// UsePodIdentity enables Workload Identity for AWS authentication instead of static credentials.
	// When enabled, the controller will use the default AWS credential chain which supports EKS Pod Identity or instance metadata credentials.
	//
	// +kubebuilder:validation:Optional
	UsePodIdentity *bool `json:"usePodIdentity,omitempty"`
}

func (r *OpensearchConnection) Attributes(ctx context.Context, c client.Client, namespace string) (*console.OpensearchConnectionAttributes, error) {
	attr := &console.OpensearchConnectionAttributes{
		Host:           r.Host,
		Index:          r.Index,
		AWSAccessKeyID: r.AWSAccessKeyID,
		AWSRegion:      r.AWSRegion,
		UsePodIdentity: r.UsePodIdentity,
	}
	if r.AwsSecretAccessKeySecretRef != nil {
		awsSecretAccessKeyValue, err := utils.GetSecretKey(ctx, c, r.AwsSecretAccessKeySecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.AWSSecretAccessKey = lo.ToPtr(awsSecretAccessKeyValue)
	}
	return attr, nil
}

type HTTPConnection struct {
	// Host is the host to connect to.
	//
	// +kubebuilder:validation:Required
	Host string `json:"host"`

	// User to connect with basic auth.
	//
	// +kubebuilder:validation:Optional
	User *string `json:"user,omitempty"`

	// Password to connect w/ for basic auth.
	//
	// +kubebuilder:validation:Optional
	Password *string `json:"password,omitempty"`

	// PasswordSecretRef is a reference to a secret containing the password to connect with basic auth.
	//
	// +kubebuilder:validation:Optional
	PasswordSecretRef *corev1.SecretKeySelector `json:"passwordSecretRef,omitempty"`
}

func (r *HTTPConnection) Attributes(ctx context.Context, c client.Client, namespace string) (*console.HTTPConnectionAttributes, error) {
	attr := &console.HTTPConnectionAttributes{
		Host:     r.Host,
		User:     r.User,
		Password: r.Password,
	}
	if r.PasswordSecretRef != nil {
		password, err := utils.GetSecretKey(ctx, c, r.PasswordSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.Password = lo.ToPtr(password)
	}
	return attr, nil
}

type LokiConnection struct {
	HTTPConnection `json:",inline"`

	// ClusterLabel is the stream label identifying the cluster a log came from. Defaults to "cluster".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[a-zA-Z_][a-zA-Z0-9_]*$`
	ClusterLabel *string `json:"clusterLabel,omitempty"`

	// NamespaceLabel is the stream label identifying the namespace a log came from. Defaults to "namespace".
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Pattern=`^[a-zA-Z_][a-zA-Z0-9_]*$`
	NamespaceLabel *string `json:"namespaceLabel,omitempty"`
}

func (r *LokiConnection) Attributes(ctx context.Context, c client.Client, namespace string) (*console.LokiLoggingConnectionAttributes, error) {
	conn, err := r.HTTPConnection.Attributes(ctx, c, namespace)
	if err != nil {
		return nil, err
	}

	return &console.LokiLoggingConnectionAttributes{
		Host:           conn.Host,
		User:           conn.User,
		Password:       conn.Password,
		ClusterLabel:   r.ClusterLabel,
		NamespaceLabel: r.NamespaceLabel,
	}, nil
}

type DeploymentSettingsBindings struct {
	// Read bindings.
	//
	// +kubebuilder:validation:Optional
	Read []Binding `json:"read,omitempty"`

	// Write bindings.
	//
	// +kubebuilder:validation:Optional
	Write []Binding `json:"write,omitempty"`

	// Create bindings.
	//
	// +kubebuilder:validation:Optional
	Create []Binding `json:"create,omitempty"`

	// Git bindings.
	//
	// +kubebuilder:validation:Optional
	Git []Binding `json:"git,omitempty"`
}

type StackSettings struct {
	// JobSpec optional k8s job configuration for the job that will apply this stack.
	//
	// +kubebuilder:validation:Optional
	JobSpec *JobSpec `json:"jobSpec,omitempty"`

	// ConnectionRef reference to ScmConnection.
	//
	// +kubebuilder:validation:Optional
	ConnectionRef *corev1.ObjectReference `json:"connectionRef,omitempty"`
}

// SecuritySettings hardens how users and machines authenticate to the console.
type SecuritySettings struct {
	// ProhibitStaticTokens refuses api requests to create static access tokens, leaving federated identities
	// (federated credentials, and the service account tokens of deployment operators and their workloads) as the way in.
	//
	// +kubebuilder:validation:Optional
	ProhibitStaticTokens *bool `json:"prohibitStaticTokens,omitempty"`

	// ProhibitUnscopedTokens refuses api requests to create access tokens without scopes, so every new token is limited
	// to the apis it names.
	//
	// +kubebuilder:validation:Optional
	ProhibitUnscopedTokens *bool `json:"prohibitUnscopedTokens,omitempty"`
}

func (in *SecuritySettings) Attributes() *console.SecuritySettingsAttributes {
	if in == nil {
		return nil
	}

	return &console.SecuritySettingsAttributes{
		ProhibitStaticTokens:   in.ProhibitStaticTokens,
		ProhibitUnscopedTokens: in.ProhibitUnscopedTokens,
	}
}

type CostSettings struct {
	// RecommendationCushion is a percentage amount of cushion
	// to give over the average discovered utilization to generate
	// a scaling recommendation, should be between 1-99.
	//
	// +kubebuilder:validation:Optional
	RecommendationCushion *int64 `json:"recommendationCushion,omitempty"`

	// RecommendationThreshold is the minimal monthly cost for
	// a recommendation to be covered by a controller.
	//
	// +kubebuilder:validation:Optional
	RecommendationThreshold *int64 `json:"recommendationThreshold,omitempty"`
}

func (cost *CostSettings) Attributes() *console.CostSettingsAttributes {
	if cost == nil {
		return nil
	}

	return &console.CostSettingsAttributes{
		RecommendationThreshold: cost.RecommendationThreshold,
		RecommendationCushion:   cost.RecommendationCushion,
	}
}

// MetricsSettings holds configuration for OpenTelemetry metrics export.
type MetricsSettings struct {
	// Enabled defines whether to enable the metrics export or not.
	//
	// +kubebuilder:default=false
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// Endpoint is the OpenTelemetry collector endpoint to send metrics to.
	//
	// +kubebuilder:validation:Optional
	Endpoint *string `json:"endpoint,omitempty"`

	// Crontab is the cron expression for how often to export metrics.
	// Example: "*/5 * * * *" for every 5 minutes.
	//
	// +kubebuilder:validation:Optional
	Crontab *string `json:"crontab,omitempty"`
}

func (m *MetricsSettings) Attributes() *console.MetricsSettingsAttributes {
	if m == nil {
		return nil
	}

	return &console.MetricsSettingsAttributes{
		Enabled:  m.Enabled,
		Endpoint: m.Endpoint,
		Crontab:  m.Crontab,
	}
}

// AISettings holds the configuration for LLM provider clients.
type AISettings struct {
	// Enabled defines whether to enable the AI integration or not.
	//
	// +kubebuilder:default=false
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// Configure the pace at which AI insight analysis should run. Useful if you want to minimize impacts on inference costs.
	//
	// +kubebuilder:validation:Optional
	AnalysisRates *AnalysisRates `json:"analysisRates,omitempty"`

	// Tools holds the configuration for the tools that can be used with the AI integration.
	//
	// +kubebuilder:validation:Optional
	Tools *Tools `json:"tools,omitempty"`

	// Provider defines which of the supported LLM providers should be used.
	//
	// +kubebuilder:validation:Enum=OPENAI;OPENAI_COMPATIBLE;XAI;ANTHROPIC;OLLAMA;AZURE;BEDROCK;VERTEX
	// +kubebuilder:default=OPENAI
	// +kubebuilder:validation:Optional
	Provider *console.AiProvider `json:"provider,omitempty"`

	// ToolProvider to use for tool calling, in case you want to use a different LLM more optimized to those tasks
	//
	// +kubebuilder:validation:Enum=OPENAI;OPENAI_COMPATIBLE;XAI;ANTHROPIC;OLLAMA;AZURE;BEDROCK;VERTEX
	// +kubebuilder:validation:Optional
	ToolProvider *console.AiProvider `json:"toolProvider,omitempty"`

	// Streaming defines whether to stream responses from LLM providers.
	//
	// +kubebuilder:default=true
	// +kubebuilder:validation:Optional
	Streaming *bool `json:"streaming,omitempty"`

	// EmbeddingProvider to use for generating embeddings. Oftentimes foundational
	// model providers do not have embeddings models, and it's better to simply use OpenAI.
	//
	// +kubebuilder:validation:Enum=OPENAI;OPENAI_COMPATIBLE;ANTHROPIC;OLLAMA;AZURE;BEDROCK;VERTEX
	// +kubebuilder:validation:Optional
	EmbeddingProvider *console.AiProvider `json:"embeddingProvider,omitempty"`

	// DecisionProvider to use for decision (classification) calls, like reviewing devbox agent tool calls.
	// Defaults to the first provider with a decision model, falling back to the main provider's models.
	//
	// +kubebuilder:validation:Enum=OPENAI;OPENAI_COMPATIBLE;ANTHROPIC;AZURE;BEDROCK;VERTEX;XAI
	// +kubebuilder:validation:Optional
	DecisionProvider *console.AiProvider `json:"decisionProvider,omitempty"`

	// LogAnalysis defines whether to enable log analysis in AI insights (turn off to save on log query costs)
	//
	// +kubebuilder:validation:Optional
	LogAnalysis *bool `json:"logAnalysis,omitempty"`

	// OpenAI holds the OpenAI provider configuration.
	//
	// +kubebuilder:validation:Optional
	OpenAI *OpenAISettings `json:"openAI,omitempty"`

	// OpenAICompatible holds the OpenAI-compatible provider configuration.
	//
	// +kubebuilder:validation:Optional
	OpenAICompatible *OpenAISettings `json:"openAICompatible,omitempty"`

	// XAI holds the xAI provider configuration.  This is OpenAI compatible, so uses an equivalent typing.
	//
	// +kubebuilder:validation:Optional
	XAI *OpenAISettings `json:"xai,omitempty"`

	// Anthropic holds the Anthropic provider configuration.
	//
	// +kubebuilder:validation:Optional
	Anthropic *AIProviderSettings `json:"anthropic,omitempty"`

	// Ollama holds configuration for a self-hosted Ollama deployment,
	// more details available at https://github.com/ollama/ollama
	//
	// +kubebuilder:validation:Optional
	Ollama *OllamaSettings `json:"ollama,omitempty"`

	// Azure holds configuration for using AzureOpenAI to generate LLM insights
	//
	// +kubebuilder:validation:Optional
	Azure *AzureOpenAISettings `json:"azure,omitempty"`

	// Bedrock holds configuration for using AWS Bedrock to generate LLM insights
	//
	// +kubebuilder:validation:Optional
	Bedrock *BedrockSettings `json:"bedrock,omitempty"`

	// Vertex holds configuration for using GCP VertexAI to generate LLM insights
	//
	// +kubebuilder:validation:Optional
	Vertex *VertexSettings `json:"vertex,omitempty"`

	// Nexus holds configuration for using the Nexus embeddings proxy
	//
	// +kubebuilder:validation:Optional
	Nexus *NexusSettings `json:"nexus,omitempty"`

	// VectorStore holds configuration for using a vector store to store embeddings.
	//
	// +kubebuilder:validation:Optional
	VectorStore *VectorStore `json:"vectorStore,omitempty"`

	// Configuration for the cloud graph store, which uses similar datastores to the vector store.
	//
	// +kubebuilder:validation:Optional
	Graph *GraphStore `json:"graph,omitempty"`
}

type AnalysisRates struct {
	// Fast is the rate in seconds for fast analysis, eg when the prompt used has seen a material change. Example 1h
	//
	// +kubebuilder:validation:Optional
	Fast *string `json:"fast,omitempty"`

	// Slow is the rate in seconds for slow analysis, eg when the prompt used has not seen a material change. Example 2h
	//
	// +kubebuilder:validation:Optional
	Slow *string `json:"slow,omitempty"`
}

type Tools struct {
	// CreatePr holds the configuration for the pr automation tool.
	//
	// +kubebuilder:validation:Optional
	CreatePr *CreatePr `json:"createPr,omitempty"`
}

type CreatePr struct {
	// ScmConnectionRef the SCM connection to use for pr automations
	//
	// +kubebuilder:validation:Optional
	ScmConnectionRef *corev1.ObjectReference `json:"scmConnectionRef,omitempty"`
}

func (in *LoggingSettings) Attributes(ctx context.Context, c client.Client, namespace string) (*console.LoggingSettingsAttributes, error) {
	attr := &console.LoggingSettingsAttributes{
		Enabled:    in.Enabled,
		Driver:     in.Driver,
		Levels:     in.Levels,
		LevelField: in.LevelField,
	}

	if in.Victoria != nil {
		connection, err := in.Victoria.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		attr.Victoria = connection
	}

	if in.Elastic != nil {
		connection, err := in.Elastic.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		attr.Elastic = connection
	}

	if in.Opensearch != nil {
		connection, err := in.Opensearch.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		attr.Opensearch = connection
	}

	if in.Loki != nil {
		connection, err := in.Loki.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		attr.Loki = connection
	}
	return attr, nil
}

//nolint:gocyclo // AI settings conversion maps a broad CRD schema into GraphQL attributes.
func (in *AISettings) Attributes(ctx context.Context, c client.Client, namespace string) (*console.AiSettingsAttributes, error) {
	vectorStoreAttributes, err := in.VectorStore.Attributes(ctx, c, namespace)
	if err != nil {
		return nil, err
	}

	graphStoreAttributes, err := in.Graph.Attributes(ctx, c, namespace)
	if err != nil {
		return nil, err
	}

	attr := &console.AiSettingsAttributes{
		Enabled:           in.Enabled,
		Provider:          in.Provider,
		ToolProvider:      in.ToolProvider,
		Streaming:         in.Streaming,
		EmbeddingProvider: in.EmbeddingProvider,
		DecisionProvider:  in.DecisionProvider,
		VectorStore:       vectorStoreAttributes,
		Graph:             graphStoreAttributes,
		LogAnalysis:       in.LogAnalysis,
	}

	if in.Tools != nil && in.Tools.CreatePr != nil {
		if in.Tools.CreatePr.ScmConnectionRef != nil {
			scm := in.Tools.CreatePr.ScmConnectionRef
			connection := &ScmConnection{}
			if err := c.Get(ctx, types.NamespacedName{Name: scm.Name, Namespace: scm.Namespace}, connection); err != nil {
				return nil, err
			}

			attr.Tools = &console.ToolConfigAttributes{
				CreatePr: &console.CreatePrConfigAttributes{
					ConnectionID: connection.Status.ID,
				},
			}
		}
	}

	analysisRates, err := in.AnalysisRates.Attributes()
	if err != nil {
		return nil, err
	}
	attr.AnalysisRates = analysisRates

	if err := in.validateProviders(); err != nil {
		return nil, err
	}

	if in.OpenAI != nil {
		openai, err := in.OpenAI.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Openai = openai
	}

	if in.OpenAICompatible != nil {
		openaiCompatible, err := in.OpenAICompatible.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.OpenaiCompatible = openaiCompatible
	}

	if in.XAI != nil {
		xai, err := in.XAI.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Xai = xai
	}

	if in.Anthropic != nil {
		token, err := in.Anthropic.Token(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Anthropic = &console.AnthropicSettingsAttributes{
			BaseURL:        in.Anthropic.BaseUrl,
			AccessToken:    lo.ToPtr(token),
			Model:          in.Anthropic.Model,
			ToolModel:      in.Anthropic.ToolModel,
			EmbeddingModel: in.Anthropic.EmbeddingModel,
			DecisionModel:  in.Anthropic.DecisionModel,
			ProxyModels:    lo.ToSlicePtr(in.Anthropic.ProxyModels),
			Proxy:          in.Anthropic.Proxy.Attributes(),
		}
	}

	if in.Azure != nil {
		token, err := in.Azure.Token(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		var deployments *string

		if len(in.Azure.Deployments) > 0 {
			json, err := json.Marshal(in.Azure.Deployments)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal azure deployments field: %w", err)
			}
			deployments = lo.ToPtr(string(json))
		}

		attr.Azure = &console.AzureOpenaiAttributes{
			Endpoint:       in.Azure.Endpoint,
			APIVersion:     in.Azure.ApiVersion,
			Model:          in.Azure.Model,
			ToolModel:      in.Azure.ToolModel,
			EmbeddingModel: in.Azure.EmbeddingModel,
			DecisionModel:  in.Azure.DecisionModel,
			AccessToken:    token,
			Deployments:    deployments,
			ProxyModels:    lo.ToSlicePtr(in.Azure.ProxyModels),
			Proxy:          in.Azure.Proxy.Attributes(),
		}
	}

	if in.Vertex != nil {
		if in.Vertex == nil {
			return nil, fmt.Errorf("must provide vertex ai configuration to set the provider to VERTEX")
		}

		json, err := in.Vertex.ServiceAccountJSON(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Vertex = &console.VertexAiAttributes{
			Model:              in.Vertex.Model,
			ServiceAccountJSON: json,
			Project:            in.Vertex.Project,
			Location:           in.Vertex.Location,
			Endpoint:           in.Vertex.Endpoint,
			EmbeddingModel:     in.Vertex.EmbeddingModel,
			DecisionModel:      in.Vertex.DecisionModel,
			ToolModel:          in.Vertex.ToolModel,
			ProxyModels:        lo.ToSlicePtr(in.Vertex.ProxyModels),
			Proxy:              in.Vertex.Proxy.Attributes(),
		}
	}

	if in.Bedrock != nil {
		if in.Bedrock == nil {
			return nil, fmt.Errorf("must provide bedrock configuration to set the provider to BEDROCK")
		}

		secret, err := in.Bedrock.Token(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		secretKey, err := in.Bedrock.AwsSecretAccessKey(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		var deployments *string

		if len(in.Bedrock.Deployments) > 0 {
			json, err := json.Marshal(in.Bedrock.Deployments)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal bedrock deployments field: %w", err)
			}
			deployments = lo.ToPtr(string(json))
		}

		modelSettings := lo.Map(in.Bedrock.ModelSettings, func(settings BedrockModelSettings, _ int) *console.BedrockModelSettingsAttributes {
			return &console.BedrockModelSettingsAttributes{
				ModelID:             settings.ModelID,
				InferenceProfileArn: settings.InferenceProfileARN,
			}
		})

		attr.Bedrock = &console.BedrockAiAttributes{
			ModelID:            in.Bedrock.ModelID,
			ToolModelID:        in.Bedrock.ToolModelId,
			AccessToken:        secret,
			Region:             lo.ToPtr(in.Bedrock.Region),
			EmbeddingModel:     in.Bedrock.EmbeddingModel,
			DecisionModel:      in.Bedrock.DecisionModel,
			Endpoint:           in.Bedrock.Endpoint,
			ProxyModels:        lo.ToSlicePtr(in.Bedrock.ProxyModels),
			AWSSecretAccessKey: secretKey,
			AWSAccessKeyID:     in.Bedrock.AwsAccessKeyID,
			Deployments:        deployments,
			ModelSettings:      modelSettings,
			Proxy:              in.Bedrock.Proxy.Attributes(),
		}
	}

	if in.Ollama != nil {
		auth, err := in.Ollama.Authorization(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Ollama = &console.OllamaAttributes{
			URL:           in.Ollama.URL,
			Model:         in.Ollama.Model,
			ToolModel:     in.Ollama.ToolModel,
			Authorization: auth,
			Proxy:         in.Ollama.Proxy.Attributes(),
		}
	}

	// if in.Nexus != nil {
	// 	token, err := in.Nexus.Token(ctx, c, namespace)
	// 	if err != nil {
	// 		return nil, err
	// 	}
	//
	// 	attr.Nexus = &console.NexusSettingsAttributes{
	// 		URL:            in.Nexus.URL,
	// 		AccessToken:    lo.EmptyableToPtr(token),
	// 		Model:          in.Nexus.Model,
	// 		ToolModel:      in.Nexus.ToolModel,
	// 		EmbeddingModel: in.Nexus.EmbeddingModel,
	// 	}
	// }

	return attr, nil
}

func (in *AISettings) validateProviders() error {
	if in.Provider == nil {
		return fmt.Errorf("must set a provider")
	}

	if err := in.checkProvider(in.Provider, "provider"); err != nil {
		return err
	}

	if err := in.checkProvider(in.ToolProvider, "tool provider"); err != nil {
		return err
	}

	if err := in.checkProvider(in.DecisionProvider, "decision provider"); err != nil {
		return err
	}

	if in.EmbeddingProvider != nil {
		if *in.EmbeddingProvider == console.AiProviderXai {
			return fmt.Errorf("xai does not support embeddings and cannot be set as the embedding provider")
		}

		if err := in.checkProvider(in.EmbeddingProvider, "embedding provider"); err != nil {
			return err
		}
	}

	return nil
}

func (in *AISettings) checkProvider(provider *console.AiProvider, ptype string) error {
	if provider == nil {
		return nil
	}

	switch *provider {
	case console.AiProviderOpenai:
		if in.OpenAI == nil {
			return fmt.Errorf("must provide openai configuration to set the %s to OPENAI", ptype)
		}
	case console.AiProviderOpenaiCompatible:
		if in.OpenAICompatible == nil {
			return fmt.Errorf("must provide openai compatible configuration to set the %s to OPENAI_COMPATIBLE", ptype)
		}
	case console.AiProviderXai:
		if in.XAI == nil {
			return fmt.Errorf("must provide xai configuration to set the %s to XAI", ptype)
		}
	case console.AiProviderAnthropic:
		if in.Anthropic == nil {
			return fmt.Errorf("must provide anthropic configuration to set the %s to ANTHROPIC", ptype)
		}
	case console.AiProviderAzure:
		if in.Azure == nil {
			return fmt.Errorf("must provide azure openai configuration to set the %s to AZURE", ptype)
		}
	case console.AiProviderVertex:
		if in.Vertex == nil {
			return fmt.Errorf("must provide vertex ai configuration to set the %s to VERTEX", ptype)
		}
	case console.AiProviderBedrock:
		if in.Bedrock == nil {
			return fmt.Errorf("must provide bedrock configuration to set the %s to BEDROCK", ptype)
		}
	case console.AiProviderOllama:
		if in.Ollama == nil {
			return fmt.Errorf("must provide ollama configuration to set the %s to OLLAMA", ptype)
		}
	}
	return nil
}

type AIProviderSettings struct {
	// Proxy configures an HTTP proxy for this provider's API calls.
	//
	// +kubebuilder:validation:Optional
	Proxy *HttpProxyConfiguration `json:"proxy,omitempty"`

	// Model is the LLM model name to use.
	//
	// +kubebuilder:validation:Optional
	Model *string `json:"model,omitempty"`

	// ToolModel to use for tool calling, which is less frequent and often requires more advanced reasoning
	//
	// +kubebuilder:validation:Optional
	ToolModel *string `json:"toolModel,omitempty"`

	// EmbeddingModel to use for generating embeddings
	//
	// +kubebuilder:validation:Optional
	EmbeddingModel *string `json:"embeddingModel,omitempty"`

	// DecisionModel is a cheap, fast model for decision (classification) calls, like reviewing devbox agent
	// tool calls. Models without native decision support are emulated through the AI proxy.
	//
	// +kubebuilder:validation:Optional
	DecisionModel *string `json:"decisionModel,omitempty"`

	// ProxyModels are additional models to support within our integrated ai proxy.
	//
	// +kubebuilder:validation:Optional
	ProxyModels []string `json:"proxyModels,omitempty"`

	// BaseUrl is a custom base url to use, for reimplementations
	// of the same API scheme (for instance Together.ai uses the OpenAI API spec)
	//
	// +kubebuilder:validation:Optional
	BaseUrl *string `json:"baseUrl,omitempty"`

	// TokenSecretRef is a reference to the local secret holding the token to access
	// the configured AI provider.
	//
	// +kubebuilder:validation:Required
	TokenSecretRef corev1.SecretKeySelector `json:"tokenSecretRef"`
}

type OpenAISettings struct {
	// Proxy configures an HTTP proxy for this provider's API calls.
	//
	// +kubebuilder:validation:Optional
	Proxy *HttpProxyConfiguration `json:"proxy,omitempty"`

	// Model is the LLM model name to use.
	//
	// +kubebuilder:validation:Optional
	Model *string `json:"model,omitempty"`

	// ToolModel to use for tool calling, which is less frequent and often requires more advanced reasoning
	//
	// +kubebuilder:validation:Optional
	ToolModel *string `json:"toolModel,omitempty"`

	// EmbeddingModel to use for generating embeddings
	//
	// +kubebuilder:validation:Optional
	EmbeddingModel *string `json:"embeddingModel,omitempty"`

	// DecisionModel is a cheap, fast model for decision (classification) calls, like reviewing devbox agent
	// tool calls. Models without native decision support are emulated through the AI proxy.
	//
	// +kubebuilder:validation:Optional
	DecisionModel *string `json:"decisionModel,omitempty"`

	// ProxyModels are additional models to support within our integrated ai proxy.
	//
	// +kubebuilder:validation:Optional
	ProxyModels []string `json:"proxyModels,omitempty"`

	// BaseUrl is a custom base url to use, for reimplementations of the same API scheme (for instance Together.ai uses the OpenAI API spec).  Should be similar to https://api.openai.com/v1
	//
	// +kubebuilder:validation:Optional
	BaseUrl *string `json:"baseUrl,omitempty"`

	// TokenExchange configures OAuth2 client credentials against a token endpoint to obtain access tokens for OpenAI-compatible APIs.
	//
	// +kubebuilder:validation:Optional
	TokenExchange *OAuth2TokenExchange `json:"tokenExchange,omitempty"`

	// Headers are custom HTTP headers to include in OpenAI-compatible API requests.
	//
	// +kubebuilder:validation:Optional
	Headers []HTTPHeader `json:"headers,omitempty"`

	// Method to use for openai api calls (defaults to auto, but can be used to restrict to only responses or chart completions apis, useful for configuring against common AI proxies)
	//
	// +kubebuilder:validation:Enum=CHAT;RESPONSES;AUTO
	// +kubebuilder:validation:Optional
	Method *console.OpenAiMethod `json:"method,omitempty"`

	// TokenSecretRef is a reference to the local secret holding the token to access
	// the configured AI provider.
	//
	// +kubebuilder:validation:Required
	TokenSecretRef corev1.SecretKeySelector `json:"tokenSecretRef"`
}

type HTTPHeader struct {
	// Name is the HTTP header name.
	//
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// Value is the HTTP header value.
	//
	// +kubebuilder:validation:Required
	Value string `json:"value"`
}

// OAuth2TokenExchange configures OAuth2 client credentials token endpoint exchange.
type OAuth2TokenExchange struct {
	// Enabled turns token exchange on for obtaining access tokens via the configured token endpoint.
	//
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// Type selects client secret or signed JWT client assertion authentication.
	//
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=CLIENT_SECRET
	// +kubebuilder:validation:Enum=CLIENT_SECRET;CLIENT_ASSERTION
	Type *console.OauthTokenExchangeType `json:"type,omitempty"`

	// TokenURL is the OAuth2 token endpoint URL.
	//
	// +kubebuilder:validation:Optional
	TokenURL *string `json:"tokenUrl,omitempty"`

	// ClientID is the OAuth2 client identifier.
	//
	// +kubebuilder:validation:Optional
	ClientID *string `json:"clientId,omitempty"`

	// ClientSecretSecretRef is a reference to a Kubernetes secret key holding the OAuth2 client secret.
	//
	// +kubebuilder:validation:Optional
	ClientSecretSecretRef *corev1.SecretKeySelector `json:"clientSecretSecretRef,omitempty"`

	// PrivateKeySecretRef references a PEM-encoded RSA private key used to sign client assertions.
	//
	// +kubebuilder:validation:Optional
	PrivateKeySecretRef *corev1.SecretKeySelector `json:"privateKeySecretRef,omitempty"`

	// KeyID is added to the signed JWT header as kid when configured.
	//
	// +kubebuilder:validation:Optional
	KeyID *string `json:"keyId,omitempty"`

	// Audience overrides the JWT aud claim. It defaults to tokenUrl.
	//
	// +kubebuilder:validation:Optional
	Audience *string `json:"audience,omitempty"`

	// Resource is the OAuth resource parameter requested from the token endpoint.
	//
	// +kubebuilder:validation:Optional
	Resource *string `json:"resource,omitempty"`

	// Scopes are sent as a space-separated OAuth scope parameter.
	//
	// +kubebuilder:validation:Optional
	Scopes []string `json:"scopes,omitempty"`
}

func (in *OAuth2TokenExchange) Attributes(ctx context.Context, c client.Client, namespace string) (*console.OpenaiTokenExchangeAttributes, error) {
	if in == nil {
		return nil, nil
	}
	attr := &console.OpenaiTokenExchangeAttributes{
		Enabled:  in.Enabled,
		Type:     in.Type,
		TokenURL: in.TokenURL,
		ClientID: in.ClientID,
		KeyID:    in.KeyID,
		Audience: in.Audience,
		Resource: in.Resource,
		Scopes:   lo.ToSlicePtr(in.Scopes),
	}
	if in.ClientSecretSecretRef != nil {
		clientSecret, err := utils.GetSecretKey(ctx, c, in.ClientSecretSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.ClientSecret = lo.ToPtr(clientSecret)
	}
	if in.PrivateKeySecretRef != nil {
		privateKey, err := utils.GetSecretKey(ctx, c, in.PrivateKeySecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.PrivateKey = lo.ToPtr(privateKey)
	}
	return attr, nil
}

func (in *OAuth2TokenExchange) TokenExchangeAttributes(ctx context.Context, c client.Client, namespace string) (*console.OauthTokenExchangeAttributes, error) {
	if in == nil {
		return nil, nil
	}

	attr := &console.OauthTokenExchangeAttributes{
		Enabled:  in.Enabled,
		Type:     in.Type,
		TokenURL: in.TokenURL,
		ClientID: in.ClientID,
		KeyID:    in.KeyID,
		Audience: in.Audience,
		Resource: in.Resource,
		Scopes:   lo.ToSlicePtr(in.Scopes),
	}
	if in.ClientSecretSecretRef != nil {
		clientSecret, err := utils.GetSecretKey(ctx, c, in.ClientSecretSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.ClientSecret = lo.ToPtr(clientSecret)
	}
	if in.PrivateKeySecretRef != nil {
		privateKey, err := utils.GetSecretKey(ctx, c, in.PrivateKeySecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.PrivateKey = lo.ToPtr(privateKey)
	}

	return attr, nil
}

// OllamaSettings for configuring a self-hosted Ollama LLM, more details at https://github.com/ollama/ollama
type OllamaSettings struct {
	// Proxy configures an HTTP proxy for this provider's API calls.
	//
	// +kubebuilder:validation:Optional
	Proxy *HttpProxyConfiguration `json:"proxy,omitempty"`

	// URL is the url this model is queryable on
	//
	// +kubebuilder:validation:Required
	URL string `json:"url"`

	// Model is the Ollama model to use when querying the /chat api
	//
	// +kubebuilder:validation:Required
	Model string `json:"model"`

	// ToolModel to use for tool calling, which is less frequent and often requires more advanced reasoning
	//
	// +kubebuilder:validation:Optional
	ToolModel *string `json:"toolModel,omitempty"`

	// AuthorizationSecretRef is a reference to the local secret holding the contents of a HTTP Authorization header
	// to send to your ollama api in case authorization is required (eg for an instance hosted on a public network)
	//
	// +kubebuilder:validation:Optional
	AuthorizationSecretRef *corev1.SecretKeySelector `json:"tokenSecretRef"`
}

type AzureOpenAISettings struct {
	// Proxy configures an HTTP proxy for this provider's API calls.
	//
	// +kubebuilder:validation:Optional
	Proxy *HttpProxyConfiguration `json:"proxy,omitempty"`

	// Endpoint is your Azure OpenAI endpoint,
	// should be formatted like: https://{endpoint}/openai/deployments/{deployment-id}"
	//
	// +kubebuilder:validation:Required
	Endpoint string `json:"endpoint"`

	// The azure openai Data plane - inference api version to use,
	// defaults to 2024-10-01-preview or the latest available
	//
	// +kubebuilder:validation:Optional
	ApiVersion *string `json:"apiVersion,omitempty"`

	// Model - the OpenAi model you wish to use. If not specified, Plural will provide a default.
	//
	// +kubebuilder:validation:Optional
	Model *string `json:"model,omitempty"`

	// ToolModel to use for tool calling, which is less frequent and often requires more advanced reasoning.
	//
	// +kubebuilder:validation:Optional
	ToolModel *string `json:"toolModel,omitempty"`

	// EmbeddingModel to use for generating embeddings.
	//
	// +kubebuilder:validation:Optional
	EmbeddingModel *string `json:"embeddingModel,omitempty"`

	// DecisionModel is a cheap, fast model for decision (classification) calls, like reviewing devbox agent
	// tool calls. Models without native decision support are emulated through the AI proxy.
	//
	// +kubebuilder:validation:Optional
	DecisionModel *string `json:"decisionModel,omitempty"`

	// Deployments is a mapping from model id to azure OpenAI deployment if those require additional configuration
	//
	// +kubebuilder:validation:Optional
	Deployments map[string]string `json:"deployments,omitempty"`

	// ProxyModels are additional models to support within the integrated ai proxy.
	//
	// +kubebuilder:validation:Optional
	ProxyModels []string `json:"proxyModels,omitempty"`

	// TokenSecretRef is a reference to the local secret holding the token to access
	// the configured AI provider.
	//
	// +kubebuilder:validation:Required
	TokenSecretRef corev1.SecretKeySelector `json:"tokenSecretRef"`
}

type BedrockModelSettings struct {
	// ModelID is the foundation model served by the application inference profile.
	//
	// +kubebuilder:validation:Required
	ModelID string `json:"modelId"`

	// InferenceProfileARN is the full ARN of the Bedrock application inference profile.
	//
	// +kubebuilder:validation:Required
	InferenceProfileARN string `json:"inferenceProfileArn"`
}

type BedrockSettings struct {
	// Proxy configures an HTTP proxy for this provider's API calls.
	//
	// +kubebuilder:validation:Optional
	Proxy *HttpProxyConfiguration `json:"proxy,omitempty"`

	// ModelID is the primary AWS Bedrock model or inference profile identifier.
	// Use a egional inference profile ID with three dot-separated segments (e.g. us.anthropic.claude-3-5-sonnet-20241022-v2:0,
	// global.anthropic.claude-haiku-4-5-20251001-v1:0).
	//
	// +kubebuilder:validation:Optional
	ModelID *string `json:"modelId"`

	// ToolModelId is the Bedrock model or inference profile for tool calling. Same ID formats as modelId.
	//
	// +kubebuilder:validation:Optional
	ToolModelId *string `json:"toolModelId,omitempty"`

	// EmbeddingModel is the Bedrock model or inference profile for embeddings. Same ID formats as modelId.
	//
	// +kubebuilder:validation:Optional
	EmbeddingModel *string `json:"embeddingModel,omitempty"`

	// DecisionModel is a cheap, fast model for decision (classification) calls, like reviewing devbox agent
	// tool calls. Models without native decision support are emulated through the AI proxy.
	//
	// +kubebuilder:validation:Optional
	DecisionModel *string `json:"decisionModel,omitempty"`

	// Endpoint selects the AWS Bedrock API surface. RUNTIME (the default) uses InvokeModel or
	// Converse on bedrock-runtime; MANTLE uses the Bedrock Mantle Anthropic/OpenAI-compatible APIs.
	//
	// +kubebuilder:default=RUNTIME
	// +kubebuilder:validation:Enum=RUNTIME;MANTLE
	// +kubebuilder:validation:Optional
	Endpoint *console.BedrockEndpoint `json:"endpoint,omitempty"`

	// ProxyModels lists additional Bedrock model or inference profile IDs exposed through the Nexus
	// OpenAI-compatible proxy beyond modelId, toolModelId, and embeddingModel. Same ID formats as modelId.
	//
	// +kubebuilder:validation:Optional
	ProxyModels []string `json:"proxyModels,omitempty"`

	// Region is the AWS region the model is hosted in
	//
	// +kubebuilder:validation:Required
	Region string `json:"region"`

	// TokenSecretRef is a reference to the local secret holding the token to access
	// the configured AI provider.
	//
	// +kubebuilder:validation:Optional
	TokenSecretRef *corev1.SecretKeySelector `json:"tokenSecretRef,omitempty"`

	// AWS Access Key ID to use for authentication
	//
	// +kubebuilder:validation:Optional
	AwsAccessKeyID *string `json:"awsAccessKeyId,omitempty"`

	// AWS Secret Access Key to use for authentication
	//
	// +kubebuilder:validation:Optional
	AwsSecretAccessKeyRef *corev1.SecretKeySelector `json:"awsSecretAccessKeyRef,omitempty"`

	// Deployments is deprecated for most configurations: prefer regional-prefixed inference profile IDs in
	// modelId, toolModelId, embeddingModel, or proxyModels (Nexus infers Bifrost aliases automatically).
	// Still needed when clients use a logical model name that must resolve to a different Bedrock identifier,
	// for application inference profile resource IDs (use the profile resource suffix, not the full ARN),
	// or other explicit alias overrides. Maps client-facing model ID to inference profile ID. Example:
	// {"anthropic.claude-3-5-sonnet-20241022-v2:0": "us.anthropic.claude-3-5-sonnet-20241022-v2:0"}
	//
	// +kubebuilder:validation:Optional
	Deployments map[string]string `json:"deployments,omitempty"`

	// ModelSettings configures per-model Bedrock options, including application inference profiles.
	//
	// +kubebuilder:validation:Optional
	ModelSettings []BedrockModelSettings `json:"modelSettings,omitempty"`
}

type VertexSettings struct {
	// Proxy configures an HTTP proxy for this provider's API calls.
	//
	// +kubebuilder:validation:Optional
	Proxy *HttpProxyConfiguration `json:"proxy,omitempty"`

	// Model is the Vertex AI model to use. This should be a model listed currently on models.dev, for instance here: https://models.dev/?search=google-vertex
	//
	// +kubebuilder:validation:Optional
	Model *string `json:"model,omitempty"`

	// ToolModel to use for tool calling, which is less frequent and often requires more advanced reasoning. This should be a model listed currently on models.dev, for instance here: https://models.dev/?search=google-vertex
	//
	// +kubebuilder:validation:Optional
	ToolModel *string `json:"toolModel,omitempty"`

	// EmbeddingModel to use for generating embeddings.
	// This should be a model listed currently on models.dev, for instance here: https://models.dev/?search=google-vertex.
	// Default is gemini-embedding-001.
	//
	// +kubebuilder:validation:Optional
	EmbeddingModel *string `json:"embeddingModel,omitempty"`

	// DecisionModel is a cheap, fast model for decision (classification) calls, like reviewing devbox agent
	// tool calls. Models without native decision support are emulated through the AI proxy.
	//
	// +kubebuilder:validation:Optional
	DecisionModel *string `json:"decisionModel,omitempty"`

	// ProxyModels are additional models to support within the integrated ai proxy.
	//
	// +kubebuilder:validation:Optional
	ProxyModels []string `json:"proxyModels,omitempty"`

	// Project is the GCP project you'll be using
	//
	// +kubebuilder:validation:Required
	Project string `json:"project"`

	// Location is the GCP region Vertex is queried from
	//
	// +kubebuilder:validation:Required
	Location string `json:"location"`

	// Endpoint is a custom endpoint for self-deployed models
	//
	// +kubebuilder:validation:Optional
	Endpoint *string `json:"endpoint,omitempty"`

	// ServiceAccountJsonSecretRef is a Service Account json file stored w/in a kubernetes secret to use for authentication to GCP
	//
	// +kubebuilder:validation:Optional
	ServiceAccountJsonSecretRef *corev1.SecretKeySelector `json:"serviceAccountJsonSecretRef,omitempty"`
}

// NexusSettings holds configuration for using the Nexus proxy
type NexusSettings struct {
	// URL is the URL of the Nexus proxy
	//
	// +kubebuilder:validation:Required
	URL string `json:"url"`

	// Model to use for completions
	//
	// +kubebuilder:validation:Optional
	Model *string `json:"model,omitempty"`

	// ToolModel to use for tool calling
	//
	// +kubebuilder:validation:Optional
	ToolModel *string `json:"toolModel,omitempty"`

	// EmbeddingModel to use for generating embeddings
	//
	// +kubebuilder:validation:Optional
	EmbeddingModel *string `json:"embeddingModel,omitempty"`

	// TokenSecretRef is a reference to the local secret holding the access token
	// for the Nexus proxy
	//
	// +kubebuilder:validation:Optional
	TokenSecretRef *corev1.SecretKeySelector `json:"tokenSecretRef,omitempty"`
}

func (in *NexusSettings) Token(ctx context.Context, c client.Client, namespace string) (string, error) {
	if in == nil {
		return "", nil
	}

	return utils.GetSecretKey(ctx, c, in.TokenSecretRef, namespace)
}

func (in *AnalysisRates) Attributes() (*console.AnalysisRatesAttributes, error) {
	if in == nil {
		return nil, nil
	}

	var fast, slow *int64
	if in.Fast != nil {
		fDur, err := time.ParseDuration(*in.Fast)
		if err != nil {
			return nil, err
		}
		fast = lo.ToPtr(int64(fDur.Minutes()))
	}
	if in.Slow != nil {
		sDur, err := time.ParseDuration(*in.Fast)
		if err != nil {
			return nil, err
		}
		slow = lo.ToPtr(int64(sDur.Minutes()))
	}

	return &console.AnalysisRatesAttributes{
		Fast: fast,
		Slow: slow,
	}, nil
}

func (in *AIProviderSettings) Token(ctx context.Context, c client.Client, namespace string) (string, error) {
	if in == nil {
		return "", fmt.Errorf("configured ai provider settings cannot be nil")
	}

	return utils.GetSecretKey(ctx, c, &in.TokenSecretRef, namespace)
}

func (in *OpenAISettings) Token(ctx context.Context, c client.Client, namespace string) (string, error) {
	if in == nil {
		return "", fmt.Errorf("configured ai provider settings cannot be nil")
	}

	return utils.GetSecretKey(ctx, c, &in.TokenSecretRef, namespace)
}

func (in *OpenAISettings) Attributes(ctx context.Context, c client.Client, namespace string) (*console.OpenaiSettingsAttributes, error) {
	token, err := in.Token(ctx, c, namespace)
	if err != nil {
		return nil, err
	}

	attr := &console.OpenaiSettingsAttributes{
		AccessToken:    &token,
		Model:          in.Model,
		BaseURL:        in.BaseUrl,
		ToolModel:      in.ToolModel,
		EmbeddingModel: in.EmbeddingModel,
		DecisionModel:  in.DecisionModel,
		Method:         in.Method,
		ProxyModels:    lo.ToSlicePtr(in.ProxyModels),
		Headers:        httpHeaderAttributes(in.Headers),
		Proxy:          in.Proxy.Attributes(),
	}
	if in.TokenExchange != nil {
		tokenExchange, err := in.TokenExchange.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		attr.TokenExchange = tokenExchange
	}

	return attr, nil
}

func httpHeaderAttributes(headers []HTTPHeader) []*console.OpenaiHeaderAttributes {
	if len(headers) == 0 {
		return nil
	}

	return lo.Map(headers, func(header HTTPHeader, _ int) *console.OpenaiHeaderAttributes {
		return &console.OpenaiHeaderAttributes{
			Name:  header.Name,
			Value: header.Value,
		}
	})
}

func (in *AzureOpenAISettings) Token(ctx context.Context, c client.Client, namespace string) (string, error) {
	if in == nil {
		return "", fmt.Errorf("configured ai provider settings cannot be nil")
	}

	return utils.GetSecretKey(ctx, c, &in.TokenSecretRef, namespace)
}

func (in *OllamaSettings) Authorization(ctx context.Context, c client.Client, namespace string) (*string, error) {
	if in == nil {
		return nil, fmt.Errorf("configured ollama settings cannot be nil")
	}

	if in.AuthorizationSecretRef == nil {
		return nil, nil
	}

	res, err := utils.GetSecretKey(ctx, c, in.AuthorizationSecretRef, namespace)
	return lo.ToPtr(res), err
}

func (in *BedrockSettings) Token(ctx context.Context, c client.Client, namespace string) (*string, error) {
	if in == nil {
		return nil, fmt.Errorf("configured bedrock settings cannot be nil")
	}

	if in.TokenSecretRef == nil {
		return nil, nil
	}

	res, err := utils.GetSecretKey(ctx, c, in.TokenSecretRef, namespace)
	return lo.ToPtr(res), err
}

func (in *BedrockSettings) AwsSecretAccessKey(ctx context.Context, c client.Client, namespace string) (*string, error) {
	if in == nil {
		return nil, fmt.Errorf("configured bedrock settings cannot be nil")
	}

	if in.AwsSecretAccessKeyRef == nil {
		return nil, nil
	}

	res, err := utils.GetSecretKey(ctx, c, in.AwsSecretAccessKeyRef, namespace)
	return lo.ToPtr(res), err
}

func (in *VertexSettings) ServiceAccountJSON(ctx context.Context, c client.Client, namespace string) (*string, error) {
	if in == nil {
		return nil, fmt.Errorf("configured vertex ai settings cannot be nil")
	}

	if in.ServiceAccountJsonSecretRef == nil {
		return nil, nil
	}

	res, err := utils.GetSecretKey(ctx, c, in.ServiceAccountJsonSecretRef, namespace)
	return lo.ToPtr(res), err
}

type GraphStore struct {
	// Enabled controls whether the graph store is enabled or not.
	//
	// +kubebuilder:default=false
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// Store is the type of the graph store to use.
	//
	// +kubebuilder:validation:Enum=ELASTIC
	// +kubebuilder:validation:Optional
	Store *console.VectorStore `json:"store,omitempty"`

	// Elastic configuration for the graph store.
	//
	// +kubebuilder:validation:Optional
	Elastic *ElasticsearchConnectionSettings `json:"elastic,omitempty"`
}

func (in *GraphStore) Attributes(ctx context.Context, c client.Client, namespace string) (*console.GraphStoreAttributes, error) {
	if in == nil {
		return nil, nil
	}

	if lo.FromPtr(in.Enabled) && in.Store == nil {
		return nil, fmt.Errorf("vector store type has to be set if it is enabled")
	}

	attr := &console.GraphStoreAttributes{
		Enabled: in.Enabled,
		Store:   in.Store,
	}

	if in.Store != nil && *in.Store == console.VectorStoreElastic {
		if in.Elastic == nil {
			return nil, fmt.Errorf("must provide elastic configuration to set the provider to ELASTIC")
		}

		password, err := in.Elastic.Password(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Elastic = &console.ElasticsearchConnectionAttributes{
			Host:     in.Elastic.Host,
			Index:    in.Elastic.Index,
			User:     in.Elastic.User,
			Password: password,
		}
	}
	return attr, nil
}

type VectorStore struct {
	// Enabled controls whether the vector store is enabled or not..
	//
	// +kubebuilder:default=false
	// +kubebuilder:validation:Optional
	Enabled *bool `json:"enabled,omitempty"`

	// VectorStore is the type of the vector store to use.
	//
	// +kubebuilder:validation:Enum=ELASTIC;OPENSEARCH;POSTGRES;PLURAL
	// +kubebuilder:validation:Optional
	VectorStore *console.VectorStore `json:"vectorStore,omitempty"`

	// Elastic configuration for the vector store.
	//
	// +kubebuilder:validation:Optional
	Elastic *ElasticsearchConnectionSettings `json:"elastic,omitempty"`

	// Opensearch configuration for the vector store.
	//
	// +kubebuilder:validation:Optional
	Opensearch *OpensearchConnectionSettings `json:"opensearch,omitempty"`

	// Plural vector db configuration for the vector store.
	//
	// +kubebuilder:validation:Optional
	Plural *PluralVectorConnectionSettings `json:"plural,omitempty"`
}

func (in *VectorStore) Attributes(ctx context.Context, c client.Client, namespace string) (*console.VectorStoreAttributes, error) {
	if in == nil {
		return nil, nil
	}

	if lo.FromPtr(in.Enabled) && in.VectorStore == nil {
		return nil, fmt.Errorf("vector store type has to be set if it is enabled")
	}

	attr := &console.VectorStoreAttributes{
		Enabled: in.Enabled,
		Store:   in.VectorStore,
	}

	if in.VectorStore == nil {
		return attr, nil
	}

	switch *in.VectorStore {
	case console.VectorStoreElastic:
		if in.Elastic == nil {
			return nil, fmt.Errorf("must provide elastic configuration to set the provider to ELASTIC")
		}

		password, err := in.Elastic.Password(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Elastic = &console.ElasticsearchConnectionAttributes{
			Host:     in.Elastic.Host,
			Index:    in.Elastic.Index,
			User:     in.Elastic.User,
			Password: password,
		}
	case console.VectorStoreOpensearch:
		if in.Opensearch == nil {
			return nil, fmt.Errorf("must provide opensearch configuration to set the provider to OPENSEARCH")
		}

		awsSecretAccessKey, err := in.Opensearch.AwsSecretAccessKey(ctx, c, namespace)
		if err != nil {
			return nil, err
		}

		attr.Opensearch = &console.OpensearchConnectionAttributes{
			Host:               in.Opensearch.Host,
			Index:              in.Opensearch.Index,
			AWSAccessKeyID:     in.Opensearch.AWSAccessKeyID,
			AWSSecretAccessKey: awsSecretAccessKey,
			AWSRegion:          in.Opensearch.AwsRegion,
		}
	case console.VectorStorePlural:
		if in.Plural == nil {
			return nil, fmt.Errorf("must provide plural configuration to set the provider to PLURAL")
		}

		plural, err := in.Plural.Attributes(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		attr.Plural = plural
	case console.VectorStorePostgres:
	}
	return attr, nil
}

type PluralVectorConnectionSettings struct {
	// Host is the base url of the plural vector cluster api, including any configured path prefix.
	//
	// +kubebuilder:validation:Required
	Host string `json:"host"`

	// Namespace is the vector db namespace to store embeddings in, defaults to console.
	//
	// +kubebuilder:validation:Optional
	Namespace *string `json:"namespace,omitempty"`

	// User is the user to authenticate with basic auth.
	//
	// +kubebuilder:validation:Optional
	User *string `json:"user,omitempty"`

	// PasswordSecretRef is a reference to the local secret holding the basic auth password.
	//
	// +kubebuilder:validation:Optional
	PasswordSecretRef *corev1.SecretKeySelector `json:"passwordSecretRef,omitempty"`

	// TokenSecretRef is a reference to the local secret holding a bearer token, which takes precedence over basic auth.
	//
	// +kubebuilder:validation:Optional
	TokenSecretRef *corev1.SecretKeySelector `json:"tokenSecretRef,omitempty"`

	// DeferEmbeddings lets the vector db embed text with its own configured embedding model,
	// rather than computing embeddings in the console.
	//
	// +kubebuilder:validation:Optional
	DeferEmbeddings *bool `json:"deferEmbeddings,omitempty"`
}

func (in *PluralVectorConnectionSettings) Attributes(ctx context.Context, c client.Client, namespace string) (*console.PluralVectorConnectionAttributes, error) {
	attr := &console.PluralVectorConnectionAttributes{
		Host:            in.Host,
		Namespace:       in.Namespace,
		User:            in.User,
		DeferEmbeddings: in.DeferEmbeddings,
	}

	if in.PasswordSecretRef != nil {
		password, err := utils.GetSecretKey(ctx, c, in.PasswordSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.Password = lo.ToPtr(password)
	}

	if in.TokenSecretRef != nil {
		token, err := utils.GetSecretKey(ctx, c, in.TokenSecretRef, namespace)
		if err != nil {
			return nil, err
		}
		attr.Token = lo.ToPtr(token)
	}

	return attr, nil
}

type ElasticsearchConnectionSettings struct {
	// Host is the host of the elasticsearch cluster.
	//
	// +kubebuilder:validation:Required
	Host string `json:"host"`

	// Index is the index of the elasticsearch cluster.
	//
	// +kubebuilder:validation:Required
	Index string `json:"index"`

	// User is the user to authenticate with.
	//
	// +kubebuilder:validation:Optional
	User *string `json:"user,omitempty"`

	// PasswordSecretRef is a reference to the local secret holding the password to authenticate with.
	//
	// +kubebuilder:validation:Optional
	PasswordSecretRef *corev1.SecretKeySelector `json:"passwordSecretRef,omitempty"`
}

func (in *ElasticsearchConnectionSettings) Password(ctx context.Context, c client.Client, namespace string) (*string, error) {
	if in == nil {
		return nil, fmt.Errorf("configured elastic settings cannot be nil")
	}

	if in.PasswordSecretRef == nil {
		return nil, nil
	}

	res, err := utils.GetSecretKey(ctx, c, in.PasswordSecretRef, namespace)
	return lo.ToPtr(res), err
}

type OpensearchConnectionSettings struct {
	// Host is the host of the opensearch cluster.
	//
	// +kubebuilder:validation:Required
	Host string `json:"host"`

	// Index is the index of the opensearch cluster.
	//
	// +kubebuilder:validation:Required
	Index string `json:"index"`

	// AWSAccessKeyID is the AWS Access Key ID to use, can also use IRSA to acquire credentials.
	//
	// +kubebuilder:validation:Optional
	AWSAccessKeyID *string `json:"awsAccessKeyId,omitempty"`

	// AWSSecretAccessKeyRef is a reference to the local secret holding the AWS Secret Access Key to use,
	// can also use IRSA to acquire credentials.
	//
	// +kubebuilder:validation:Optional
	AWSSecretAccessKeyRef *corev1.SecretKeySelector `json:"awsSecretAccessKeyRef,omitempty"`

	// AwsRegion is the AWS region to use, defaults to us-east-1
	//
	// +kubebuilder:validation:Optional
	AwsRegion *string `json:"awsRegion,omitempty"`
}

func (in *OpensearchConnectionSettings) AwsSecretAccessKey(ctx context.Context, c client.Client, namespace string) (*string, error) {
	if in == nil {
		return nil, fmt.Errorf("configured opensearch settings cannot be nil")
	}

	if in.AWSSecretAccessKeyRef == nil {
		return nil, nil
	}

	res, err := utils.GetSecretKey(ctx, c, in.AWSSecretAccessKeyRef, namespace)
	return lo.ToPtr(res), err
}
