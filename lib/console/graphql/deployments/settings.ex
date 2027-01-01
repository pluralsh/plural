defmodule Console.GraphQl.Deployments.Settings do
  use Console.GraphQl.Schema.Base
  alias Console.Deployments.Settings
  alias Console.GraphQl.Resolvers.{Deployments, User}
  alias Console.Schema.{DeploymentSettings, CloudConnection}

  ecto_enum :ai_provider, DeploymentSettings.AIProvider
  ecto_enum :log_driver, DeploymentSettings.LogDriver
  ecto_enum :vector_store, DeploymentSettings.VectorStore
  ecto_enum :open_ai_method, DeploymentSettings.OpenAIMethod
  ecto_enum :bedrock_endpoint, DeploymentSettings.BedrockEndpoint
  ecto_enum :siem_provider, DeploymentSettings.SiemProvider
  ecto_enum :provider, CloudConnection.Provider

  @bedrock_model_id_doc "AWS Bedrock model or inference profile identifier. Use a foundation model ID (e.g. anthropic.claude-3-5-sonnet-20241022-v2:0) or a regional inference profile ID with three dot-separated segments (e.g. us.anthropic.claude-3-5-sonnet-20241022-v2:0, global.anthropic.claude-haiku-4-5-20251001-v1:0). Nexus registers the bare model ID for routing and auto-maps 3-part profile IDs to Bifrost aliases."

  @bedrock_proxy_models_doc "Additional Bedrock model or inference profile IDs exposed through the Nexus OpenAI-compatible proxy beyond modelId, toolModelId, and embeddingModel. Same ID formats as modelId."

  @bedrock_deployments_doc "Deprecated for most configurations: prefer regional-prefixed inference profile IDs in modelId or proxyModels (aliases are inferred automatically), and modelSettings for application inference profiles. Still supported for explicit client model name overrides or when alias mapping cannot be inferred. Maps client-facing model ID to Bedrock model or profile ID."

  @bedrock_endpoint_doc "AWS Bedrock API surface to use. RUNTIME (default) uses InvokeModel or Converse on bedrock-runtime; MANTLE uses the Bedrock Mantle Anthropic/OpenAI-compatible APIs."
  @decision_model_doc "a cheap, fast model for decision (classification) calls, like reviewing devbox agent tool calls. Models without native decision support are emulated"
  @bedrock_model_settings_doc "Per-model Bedrock settings. Associates a foundation model ID with an application inference profile ARN while retaining the model ID for request formatting and metadata."

  input_object :project_attributes do
    field :name, non_null(:string)
    field :description, :string
    field :disable_insights, :boolean
    field :allow_agents, :boolean, description: "whether every cluster in this project can run agent workloads (AgentRuntimes and DevboxRunners), admin only"
    field :read_bindings, list_of(:policy_binding_attributes)
    field :write_bindings, list_of(:policy_binding_attributes)
  end

  input_object :deployment_settings_attributes do
    field :artifact_repository_id, :id
    field :deployer_repository_id, :id

    field :agent_helm_values, :string,
      description:
        "custom helm values to apply to all agents (useful for things like adding customary annotations/labels)"

    field :agent_helm_values_templateable, :boolean,
      description: "whether to render agent helm values as a template"

    field :stacks, :stack_settings_attributes,
      description: "global configuration for stack execution"

    field :prometheus_connection, :http_connection_attributes,
      description: "connection details for a prometheus instance to use"

    field :loki_connection, :http_connection_attributes,
      description: "connection details for a loki instance to use"

    field :logging, :logging_settings_attributes
    field :siem, :siem_settings_attributes, description: "configuration for exporting audit events to SIEM providers"
    field :security, :security_settings_attributes, description: "settings hardening how users and machines authenticate"
    field :mgmt_repo, :string

    field :smtp, :smtp_settings_attributes,
      description: "configuration for smtp message delivery"

    field :ai, :ai_settings_attributes, description: "configuration for LLM provider clients"

    field :cost, :cost_settings_attributes,
      description: "settings for cost management functionality"

    field :metrics, :metrics_settings_attributes,
      description: "settings for OpenTelemetry metrics export"

    field :read_bindings, list_of(:policy_binding_attributes)
    field :write_bindings, list_of(:policy_binding_attributes)
    field :git_bindings, list_of(:policy_binding_attributes)
    field :create_bindings, list_of(:policy_binding_attributes)
  end

  @desc "Settings for OpenTelemetry metrics export"
  input_object :metrics_settings_attributes do
    field :enabled, :boolean, description: "whether to enable metrics export"

    field :endpoint, :string,
      description: "the OpenTelemetry collector endpoint to send metrics to"

    field :crontab, :string,
      description: "cron expression for how often to export metrics (e.g. '*/5 * * * *')"
  end

  input_object :http_connection_attributes do
    field :host, non_null(:string)
    field :user, :string, description: "user to connect w/ for basic auth"
    field :password, :string, description: "password to connect w/ for basic auth"
  end

  input_object :stack_settings_attributes do
    field :job_spec, :gate_job_attributes
    field :connection_id, :id
  end

  @desc "Settings for cost management"
  input_object :cost_settings_attributes do
    field :enabled, :boolean

    field :recommendation_threshold, :integer,
      description: "the percentage change needed to generate a recommendation, default 30%"

    field :recommendation_cushion, :integer,
      description: "the percentage change needed to generate a recommendation, default 20%"
  end

  input_object :logging_settings_attributes do
    field :enabled, :boolean
    field :driver, :log_driver
    field :levels, :boolean, description: "whether the log store supports filtering and grouping by log level"
    field :level_field, :string, description: "the field holding a log's level, for elasticsearch, opensearch and victoria"
    field :victoria, :http_connection_attributes
    field :elastic, :elasticsearch_connection_attributes
    field :opensearch, :opensearch_connection_attributes
    field :loki, :loki_logging_connection_attributes
  end

  input_object :security_settings_attributes do
    field :prohibit_static_tokens, :boolean,
      description: "refuse api requests to create static access tokens, leaving federated identities as the way in"
    field :prohibit_unscoped_tokens, :boolean,
      description: "refuse api requests to create access tokens without scopes"
  end

  input_object :siem_settings_attributes do
    field :enabled, :boolean, description: "whether audit events are exported to the configured sinks"
    field :sinks,   list_of(:siem_sink_attributes),
      description: "the destinations audit events are exported to.  This replaces the existing list, so omit it (or pass an empty list) to remove every sink"
  end

  input_object :siem_sink_attributes do
    field :name,     non_null(:string), description: "a unique name for this sink"
    field :provider, non_null(:siem_provider), description: "the SIEM provider this sink delivers to"
    field :enabled,  :boolean, description: "whether to export to this sink, defaults to true"
    field :splunk,   :splunk_sink_attributes, description: "configuration for a splunk http event collector, required for the splunk provider"
  end

  input_object :splunk_sink_attributes do
    field :endpoint,    non_null(:string), description: "the base url of the HEC endpoint, eg https://splunk.example.com:8088"
    field :token,       non_null(:string), description: "the HEC token events are authenticated with"
    field :index,       :string, description: "the splunk index to write events to, defaults to the token's default index"
    field :source,      :string, description: "the event source, defaults to plural"
    field :source_type, :string, description: "the event source type, defaults to plural:audit"
    field :host,        :string, description: "the host to attribute events to"
  end

  input_object :loki_logging_connection_attributes do
    field :host,     non_null(:string)
    field :user,     :string, description: "user to connect w/ for basic auth"
    field :password, :string, description: "password to connect w/ for basic auth"
    field :cluster_label, :string,
      description: "the stream label identifying the cluster a log came from, defaults to cluster"
    field :namespace_label, :string,
      description: "the stream label identifying the namespace a log came from, defaults to namespace"
  end

  input_object :elasticsearch_connection_attributes do
    field :host, non_null(:string)
    field :index, non_null(:string)
    field :user, :string
    field :password, :string
  end

  input_object :opensearch_connection_attributes do
    field :host, non_null(:string)
    field :index, non_null(:string)
    field :aws_access_key_id, :string
    field :aws_secret_access_key, :string
    field :aws_region, :string

    field :use_pod_identity, :boolean,
      description:
        "whether to use pod identity (IRSA/Workload Identity) for AWS authentication instead of static credentials"
  end

  input_object :ai_settings_attributes do
    field :enabled, :boolean
    field :tools, :tool_config_attributes
    field :analysis_rates, :analysis_rates_attributes
    field :provider, :ai_provider
    field :tool_provider, :ai_provider, description: "ai provider to use with tool calls"
    field :streaming, :boolean, description: "whether to stream responses from LLM providers"

    field :embedding_provider, :ai_provider,
      description: "ai provider to use with embeddings (for vector indexing)"

    field :decision_provider, :ai_provider,
      description: "ai provider to use for decision (classification) calls, like reviewing devbox agent tool calls"

    field :log_analysis, :boolean,
      description:
        "whether to enable log analysis in AI insights (turn off to save on log query costs)"

    field :openai, :openai_settings_attributes
    field :openai_compatible, :openai_settings_attributes
    field :xai, :openai_settings_attributes
    field :anthropic, :anthropic_settings_attributes
    field :ollama, :ollama_attributes
    field :azure, :azure_openai_attributes
    field :bedrock, :bedrock_ai_attributes
    field :vertex, :vertex_ai_attributes
    field :vector_store, :vector_store_attributes
    field :graph, :graph_store_attributes
    field :price_sheets, list_of(:ai_price_sheet_attributes),
      description: "per-model token prices used to calculate AI usage costs"
  end

  input_object :ai_price_sheet_attributes do
    field :provider,     :ai_provider
    field :model,        :string
    field :input_price,  :float
    field :output_price, :float
  end

  input_object :analysis_rates_attributes do
    field :fast, :integer,
      description:
        "the rate in seconds for fast analysis, eg when the prompt has seen a material change"

    field :slow, :integer,
      description:
        "the rate in seconds for slow analysis, eg when the prompt has not seen a material change"
  end

  input_object :tool_config_attributes do
    field :create_pr, :create_pr_config_attributes
  end

  input_object :create_pr_config_attributes do
    field :connection_id, :id, description: "a scm connection id to use for pr automations"
  end

  input_object :openai_settings_attributes do
    field :base_url, :string
    field :access_token, :string
    field :model, :string
    field :proxy, :http_proxy_attributes, description: "an HTTP proxy to use for this provider's API calls"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :decision_model, :string, description: @decision_model_doc

    field :method, :open_ai_method,
      description:
        "the method to use for openai api calls (defaults to auto, but can be used to restrict to only responses or chat completions)"

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"

    field :token_exchange, :openai_token_exchange_attributes,
      description: "OAuth2 client credentials against a token endpoint to obtain access tokens"

    field :headers, list_of(:openai_header_attributes),
      description: "custom HTTP headers to include in OpenAI-compatible API requests"
  end

  input_object :openai_header_attributes do
    field :name,  non_null(:string)
    field :value, non_null(:string)
  end

  input_object :openai_token_exchange_attributes do
    field :enabled, :boolean
    field :type, :oauth_token_exchange_type
    field :token_url, :string, description: "token endpoint URL"
    field :client_id, :string
    field :client_secret, :string
    field :private_key, :string
    field :key_id, :string
    field :audience, :string
    field :resource, :string
    field :scopes, list_of(:string)
  end

  input_object :anthropic_settings_attributes do
    field :base_url, :string,
      description: "a custom base url for an Anthropic compatible API, leave blank for Anthropic"

    field :access_token, :string
    field :model, :string
    field :proxy, :http_proxy_attributes, description: "an HTTP proxy to use for this provider's API calls"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :decision_model, :string, description: @decision_model_doc

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"
  end

  input_object :ollama_attributes do
    field :model, non_null(:string)
    field :proxy, :http_proxy_attributes, description: "an HTTP proxy to use for this provider's API calls"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :url, non_null(:string)

    field :authorization, :string,
      description: "An http authorization header to use on calls to the Ollama api"

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"
  end

  input_object :azure_openai_attributes do
    field :endpoint, non_null(:string),
      description:
        "the endpoint of your azure openai version, should look like: https://{endpoint}/openai/deployments"

    field :api_version, :string, description: "the api version you want to use"
    field :model, :string, description: "the exact model you wish to use"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :decision_model, :string, description: @decision_model_doc
    field :access_token, non_null(:string), description: "the azure openai access token to use"
    field :proxy, :http_proxy_attributes, description: "an HTTP proxy to use for this provider's API calls"

    field :deployments, :json,
      description: "mapping from model id to azure openai deployment name"

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"
  end

  input_object :bedrock_ai_attributes do
    field :model_id, :string, description: @bedrock_model_id_doc

    field :tool_model_id, :string,
      description:
        "Bedrock model or inference profile for tool calls. Same ID formats as modelId."

    field :access_token, :string, description: "the openai bedrock access token to use"
    field :region, :string, description: "the aws region the model is hosted in"
    field :proxy, :http_proxy_attributes, description: "an HTTP proxy to use for this provider's API calls"
    field :aws_access_key_id, :string, description: "the aws access key id to use (DEPRECATED)"

    field :aws_secret_access_key, :string,
      description: "the aws secret access key to use (DEPRECATED)"

    field :embedding_model, :string,
      description:
        "Bedrock model or inference profile for embeddings. Same ID formats as modelId."

    field :decision_model, :string, description: @decision_model_doc
    field :endpoint, :bedrock_endpoint, description: @bedrock_endpoint_doc
    field :proxy_models, list_of(:string), description: @bedrock_proxy_models_doc
    field :deployments, :json, description: @bedrock_deployments_doc
    field :model_settings, list_of(:bedrock_model_settings_attributes),
      description: @bedrock_model_settings_doc
  end

  input_object :bedrock_model_settings_attributes do
    field :model_id, non_null(:string),
      description: "the foundation model ID served by the inference profile"

    field :inference_profile_arn, non_null(:string),
      description: "the full ARN of the Bedrock application inference profile"
  end

  input_object :vertex_ai_attributes do
    field :model, :string, description: "the vertex model id to use"
    field :proxy, :http_proxy_attributes, description: "an HTTP proxy to use for this provider's API calls"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :decision_model, :string, description: @decision_model_doc

    field :service_account_json, :string,
      description: "optional service account json to auth to the GCP vertex apis"

    field :endpoint, :string,
      description: "custom vertexai endpoint if for dedicated customer deployments"

    field :project, non_null(:string), description: "the gcp project id to use"
    field :location, non_null(:string), description: "the gcp region the model is hosted in"

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"
  end

  input_object :vector_store_attributes do
    field :enabled, :boolean
    field :store, :vector_store
    field :elastic, :elasticsearch_connection_attributes
    field :opensearch, :opensearch_connection_attributes
    field :plural, :plural_vector_connection_attributes
  end

  input_object :plural_vector_connection_attributes do
    field :host, non_null(:string),
      description: "base url of the plural vector cluster api, including any configured path prefix"

    field :namespace, :string, description: "the namespace to store vectors in, defaults to console"
    field :user, :string, description: "user to connect w/ for basic auth"
    field :password, :string, description: "password to connect w/ for basic auth"
    field :token, :string, description: "a bearer token (jwt) to authenticate with, takes precedence over basic auth"

    field :defer_embeddings, :boolean,
      description: "whether to let the vector db embed text with its own configured embedding model, rather than computing embeddings in the console"
  end

  input_object :graph_store_attributes do
    field :enabled, :boolean
    field :store, :vector_store
    field :elastic, :elasticsearch_connection_attributes
  end

  input_object :smtp_settings_attributes do
    field :server, non_null(:string)
    field :port, non_null(:integer)
    field :sender, non_null(:string)
    field :user, non_null(:string)
    field :password, non_null(:string)
    field :ssl, non_null(:boolean)
  end

  input_object :cloud_connection_attributes do
    field :name, non_null(:string)
    field :provider, non_null(:provider)
    field :configuration, non_null(:cloud_connection_configuration_attributes)
    field :read_bindings, list_of(:policy_binding_attributes)
  end

  input_object :cloud_connection_configuration_attributes do
    field :aws, :aws_cloud_connection_attributes
    field :gcp, :gcp_cloud_connection_attributes
    field :azure, :azure_cloud_connection_attributes
    field :vsphere, :vsphere_cloud_connection_attributes
  end

  input_object :aws_cloud_connection_attributes do
    field :access_key_id, :string
    field :secret_access_key, :string
    field :region, :string
    field :regions, list_of(:string)

    field :assume_role_arn, :string,
      description: "optional IAM role ARN for the console to assume when using this connection"
  end

  input_object :gcp_cloud_connection_attributes do
    field :service_account_key, non_null(:string)
    field :project_id, non_null(:string)
  end

  input_object :azure_cloud_connection_attributes do
    field :subscription_id, non_null(:string)
    field :tenant_id, non_null(:string)
    field :client_id, non_null(:string)
    field :client_secret, non_null(:string)
  end

  input_object :vsphere_cloud_connection_attributes do
    field :server, non_null(:string),
      description: "the vCenter SDK endpoint, for example https://vcenter.example.com/sdk"

    field :user, non_null(:string), description: "the vCenter user"
    field :password, non_null(:string), description: "the vCenter password"

    field :allow_unverified_ssl, :boolean,
      description: "whether to allow unverified vCenter TLS certificates"
  end

  @desc "A federated credential is a way to authenticate users from an external identity provider"
  input_object :federated_credential_attributes do
    field :issuer, :string, description: "the issuer of the tokens, required unless the credential is for a kubernetes service account, whose cluster it is"

    field :aud, :string,
      description: "expected audience of tokens exchanged with this credential. When unset, any audience is accepted"

    field :claims_like, :json
    field :scopes, list_of(:string)
    field :user_id, non_null(:id)

    field :jwks_source, :federated_jwks_source,
      description: "where the keys verifying this credential's tokens come from, the issuer's discovery document by default"
    field :jwks, list_of(:map),
      description: "the public keys to verify tokens with when jwks_source is STATIC, for issuers with no discovery document the console can reach"

    field :kubernetes, :federated_credential_kubernetes_attributes,
      description: "a service account of a cluster this credential is for, whose keys the console reads from the cluster through KAS"
  end

  @desc "A service account of a kubernetes cluster, whose projected tokens a federated credential is for"
  input_object :federated_credential_kubernetes_attributes do
    field :cluster_id,      non_null(:id)
    field :namespace,       non_null(:string)
    field :service_account, non_null(:string)
  end

  enum :federated_jwks_source do
    value :discovery, description: "read from the issuer's openid discovery document"
    value :static,    description: "the keys set on the credential"
  end

  @desc "A unit of organization to control permissions for a set of objects within your Console instance"
  object :project do
    field :id, non_null(:id)
    field :name, non_null(:string)
    field :description, :string
    field :default, :boolean
    field :disable_insights, :boolean
    field :allow_agents, :boolean, description: "whether every cluster in this project can run agent workloads (AgentRuntimes and DevboxRunners)"

    @desc "list all alerts discovered for this project"
    connection field :alerts, node_type: :alert do
      resolve &Deployments.list_alerts/3
    end

    field :read_bindings, list_of(:policy_binding),
      resolve: dataloader(Deployments),
      description: "read policy across this project"

    field :write_bindings, list_of(:policy_binding),
      resolve: dataloader(Deployments),
      description: "write policy across this project"

    timestamps()
  end

  @desc "global settings for CD, these specify global read/write policies and also allow for customization of the repos for CAPI resources and the deploy operator"
  object :deployment_settings do
    field :id, non_null(:id)

    field :enabled, non_null(:boolean),
      description: "whether you've yet to enable CD for this instance"

    field :name, non_null(:string)

    field :self_managed, :boolean,
      description: "whether the byok cluster has been brought under self-management"

    field :loki_connection, :http_connection,
      description: "the way we can connect to your loki instance"

    field :prometheus_connection, :http_connection,
      description: "the way we can connect to your prometheus instance"

    field :agent_helm_values, :string,
      description:
        "custom helm values to apply to all agents (useful for things like adding customary annotations/labels)"

    field :agent_helm_values_templateable, :boolean,
      description: "whether to render agent helm values as a template"

    field :stacks, :stack_settings, description: "global settings for stack configuration"
    field :smtp, :smtp_settings, description: "smtp server configuration for email notifications"
    field :ai, :ai_settings, description: "settings for LLM provider clients"
    field :cost, :cost_settings, description: "settings for cost management"

    field :siem, :siem_settings, description: "configuration for exporting audit events to SIEM providers"
    field :security, :security_settings, description: "settings hardening how users and machines authenticate"

    field :logging, :logging_settings,
      description: "settings for connections to log aggregation datastores"

    field :metrics, :metrics_settings, description: "settings for OpenTelemetry metrics export"
    field :mgmt_repo, :string, description: "the root repo you used to run `plural up`"

    field :onboarded, :boolean,
      description:
        "whether the console has been onboarded and getting started pages need to be shown"

    field :agent_vsn, non_null(:string),
      description: "The console's expected agent version",
      resolve: fn _, _, _ -> {:ok, Settings.agent_vsn()} end

    field :latest_k8s_vsn, non_null(:string),
      description: "the latest known k8s version",
      resolve: fn _, _, _ -> {:ok, Settings.kube_vsn()} end

    field :compliant_k8s_vsn, non_null(:string),
      description: "your compliant k8s version",
      resolve: fn _, _, _ -> {:ok, Settings.compliant_vsn()} end

    field :artifact_repository, :git_repository,
      resolve: dataloader(Deployments),
      description: "the repo to fetch CAPI manifests from, for both providers and clusters"

    field :deployer_repository, :git_repository,
      resolve: dataloader(Deployments),
      description: "the repo to fetch the deploy operators manifests from"

    field :read_bindings, list_of(:policy_binding),
      resolve: dataloader(Deployments),
      description: "read policy across all objects"

    field :write_bindings, list_of(:policy_binding),
      resolve: dataloader(Deployments),
      description: "write policy across all objects"

    field :git_bindings, list_of(:policy_binding),
      resolve: dataloader(Deployments),
      description: "policy for managing git repos"

    field :create_bindings, list_of(:policy_binding),
      resolve: dataloader(Deployments),
      description: "policy for creation of new objects"

    timestamps()
  end

  object :stack_settings do
    field :job_spec, :job_gate_spec
    field :connection_id, :id
  end

  @desc "the details of how to connect to a http service like prometheus"
  object :http_connection do
    field :host, non_null(:string)
    field :user, :string, description: "user to connect w/ for basic auth"
  end

  @desc "SMTP server configuration for email notifications"
  object :smtp_settings do
    field :server, non_null(:string)
    field :port, non_null(:integer)
    field :sender, non_null(:string)
    field :user, non_null(:string)
    field :ssl, non_null(:boolean)
  end

  @desc "Settings for cost management"
  object :cost_settings do
    field :enabled, :boolean

    field :recommendation_threshold, :integer,
      description: "the percentage change needed to generate a recommendation, default 30%"

    field :recommendation_cushion, :integer,
      description:
        "the percentage cushion above baseline usage to give when generation recommendations, default 20%"
  end

  @desc "Settings for OpenTelemetry metrics export"
  object :metrics_settings do
    field :enabled, :boolean, description: "whether metrics export is enabled"
    field :endpoint, :string, description: "the OpenTelemetry collector endpoint"
    field :crontab, :string, description: "cron expression for export schedule"
  end

  @desc "Settings for configuring access to common LLM providers"
  object :ai_settings do
    field :enabled, :boolean
    field :analysis_rates, :ai_analysis_rates

    field :tools_enabled, :boolean,
      resolve: fn _, _, _ -> {:ok, Console.AI.Provider.tools?()} end

    field :provider, :ai_provider
    field :tool_provider, :ai_provider, description: "ai provider to use with tool calls"
    field :streaming, :boolean, description: "whether to stream responses from LLM providers"

    field :embedding_provider, :ai_provider, description: "ai provider to use with embeddings (for vector indexing)"
    field :decision_provider, :ai_provider, description: "ai provider to use for decision (classification) calls"
    field :log_analysis, :boolean, description: "whether to enable log analysis in AI insights (turn off to save on log query costs)"

    field :vector_store, :vector_store_settings, description: "settings for vector-backed search"
    field :openai, :openai_settings
    field :openai_compatible, :openai_settings
    field :xai, :openai_settings
    field :anthropic, :anthropic_settings
    field :ollama, :ollama_settings
    field :azure, :azure_openai_settings
    field :bedrock, :bedrock_ai_settings
    field :vertex, :vertex_ai_settings
    field :price_sheets, list_of(:ai_price_sheet),
      description: "per-model token prices used to calculate AI usage costs"
  end

  object :ai_price_sheet do
    field :provider,     :ai_provider
    field :model,        :string
    field :input_price,  :float
    field :output_price, :float
  end

  object :vector_store_settings do
    field :enabled, :boolean
    field :store, :vector_store
  end

  object :ai_analysis_rates do
    field :fast, :integer,
      description:
        "the rate in seconds for fast analysis, eg when the prompt has seen a material change"

    field :slow, :integer,
      description:
        "the rate in seconds for slow analysis, eg when the prompt has not seen a material change"
  end

  @desc "OpenAI connection information"
  object :openai_settings do
    field :base_url, :string,
      description:
        "the base url to use when querying an OpenAI compatible API, leave blank for OpenAI"

    field :model, :string, description: "the openai model version to use"
    field :proxy, :http_proxy_configuration, description: "the HTTP proxy used for this provider's API calls"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :decision_model, :string, description: @decision_model_doc

    field :method, :open_ai_method,
      description:
        "the method to use for openai api calls (defaults to auto, but can be used to restrict to only responses or chat completions)"

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"

    field :token_exchange, :openai_token_exchange,
      description: "OAuth2 client credentials configured for token endpoint exchange"

    field :headers, list_of(:openai_header),
      description: "custom HTTP headers included in OpenAI-compatible API requests"
  end

  object :openai_header do
    field :name,  non_null(:string)
    field :value, non_null(:string)
  end

  @desc "OAuth2 token endpoint client credentials for OpenAI-compatible APIs"
  object :openai_token_exchange do
    field :enabled, :boolean
    field :type, :oauth_token_exchange_type
    field :token_url, :string, description: "token endpoint URL"
    field :client_id, :string
    field :key_id, :string
    field :audience, :string
    field :resource, :string
    field :scopes, list_of(:string)
  end

  @desc "Anthropic connection information"
  object :anthropic_settings do
    field :base_url, :string,
      description: "the base url to use when querying an Anthropic compatible API, leave blank for Anthropic"

    field :model, :string, description: "the anthropic model version to use"
    field :proxy, :http_proxy_configuration, description: "the HTTP proxy used for this provider's API calls"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :decision_model, :string, description: @decision_model_doc

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"
  end

  @desc "Settings for a self-hosted ollama-based LLM deployment"
  object :ollama_settings do
    field :model, non_null(:string)
    field :proxy, :http_proxy_configuration, description: "the HTTP proxy used for this provider's API calls"

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :url, non_null(:string), description: "the url your ollama deployment is hosted on"
  end

  @desc "Settings for configuring against Azure OpenAI"
  object :azure_openai_settings do
    field :endpoint, non_null(:string),
      description:
        "the endpoint of your azure openai version, should look like: https://{endpoint}/openai/deployments/{deployment-id}"

    field :model, :string
    field :proxy, :http_proxy_configuration, description: "the HTTP proxy used for this provider's API calls"
    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :decision_model, :string, description: @decision_model_doc

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :api_version, :string, description: "the api version you want to use"

    field :deployments, :map,
      description: "mapping from model id to azure openai deployment name"

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"
  end

  @desc "Settings for usage of AWS Bedrock for LLMs"
  object :bedrock_ai_settings do
    field :model_id, :string, description: @bedrock_model_id_doc <> " Omit for Plural defaults."
    field :proxy, :http_proxy_configuration, description: "the HTTP proxy used for this provider's API calls"

    field :tool_model_id, :string,
      description:
        "Bedrock model or inference profile for tool calls. Same ID formats as modelId."

    field :access_key_id, :string,
      description: "the openai bedrock aws access key id to use (DEPRECATED)",
      resolve: fn b, _, _ -> {:ok, Map.get(b, :aws_access_key_id)} end

    field :region, :string, description: "the aws region the model is hosted in"

    field :embedding_model, :string,
      description:
        "Bedrock model or inference profile for embeddings. Same ID formats as modelId."

    field :decision_model, :string, description: @decision_model_doc
    field :endpoint, :bedrock_endpoint, description: @bedrock_endpoint_doc
    field :proxy_models, list_of(:string), description: @bedrock_proxy_models_doc
    field :deployments, :map, description: @bedrock_deployments_doc
    field :model_settings, list_of(:bedrock_model_settings),
      description: @bedrock_model_settings_doc
  end

  object :bedrock_model_settings do
    field :model_id, :string
    field :inference_profile_arn, :string
  end

  @desc "Settings for usage of GCP VertexAI for LLMs"
  object :vertex_ai_settings do
    field :model, :string, description: "the vertex ai model to use"
    field :proxy, :http_proxy_configuration, description: "the HTTP proxy used for this provider's API calls"
    field :embedding_model, :string, description: "the model to use for vector embeddings"
    field :decision_model, :string, description: @decision_model_doc

    field :tool_model, :string,
      description:
        "the model to use for tool calls, which are less frequent and require more complex reasoning"

    field :project, non_null(:string), description: "the gcp project id to use"
    field :location, non_null(:string), description: "the gcp region the model"

    field :endpoint, :string,
      description: "custom vertexai endpoint if for dedicated customer deployments"

    field :proxy_models, list_of(:string),
      description: "addditional models to support within the integrated ai proxy"
  end

  @desc "Settings for configuring log aggregation throughout Plural"
  object :logging_settings do
    field :enabled, :boolean

    field :driver, :log_driver,
      description: "the type of log aggregation solution you wish to use"

    field :levels, :boolean,
      description: "whether the log store supports filtering and grouping by log level, eg loki's detected_level"

    field :level_field, :string,
      description: "the field holding a log's level, for elasticsearch, opensearch and victoria"

    field :victoria, :http_connection, description: "configures a connection to victoria metrics"

    field :elastic, :elasticsearch_connection,
      description: "configures a connection to elasticsearch for logging"

    field :opensearch, :opensearch_connection,
      description: "configures a connection to aws opensearch for logging"

    field :loki, :loki_logging_connection,
      description: "configures a connection to grafana loki for logging"
  end

  @desc "Settings for exporting audit events to external SIEM providers"
  object :security_settings do
    field :prohibit_static_tokens, :boolean,
      description: "whether api requests to create static access tokens are refused"
    field :prohibit_unscoped_tokens, :boolean,
      description: "whether api requests to create access tokens without scopes are refused"
  end

  object :siem_settings do
    field :enabled, :boolean
    field :sinks,   list_of(:siem_sink)
  end

  @desc "A SIEM destination audit events are exported to"
  object :siem_sink do
    field :id,       non_null(:id)
    field :name,     non_null(:string)
    field :provider, non_null(:siem_provider)
    field :enabled,  :boolean
    field :splunk,   :splunk_sink
  end

  @desc "A splunk http event collector, its token is write-only"
  object :splunk_sink do
    field :endpoint,    non_null(:string)
    field :index,       :string
    field :source,      :string
    field :source_type, :string
    field :host,        :string
  end

  object :loki_logging_connection do
    field :host, non_null(:string)
    field :user, :string, description: "user to connect w/ for basic auth"
    field :cluster_label, :string, description: "the stream label identifying the cluster a log came from"
    field :namespace_label, :string, description: "the stream label identifying the namespace a log came from"
  end

  object :elasticsearch_connection do
    field :host, non_null(:string)
    field :index, non_null(:string), description: "the index to query for log data"
    field :user, :string
  end

  object :opensearch_connection do
    field :host, non_null(:string)
    field :index, non_null(:string), description: "the index to query for log data"
    field :aws_access_key_id, :string
    field :aws_region, :string

    field :use_pod_identity, :boolean,
      description: "whether to use pod identity (IRSA/Workload Identity) for AWS authentication"
  end

  @desc "A read-only connection to a cloud provider"
  object :cloud_connection do
    field :id, non_null(:id)
    field :name, non_null(:string), description: "the name of the cloud connection"
    field :provider, non_null(:provider), description: "the provider of the cloud connection"

    field :configuration, non_null(:cloud_connection_configuration),
      description: "the configuration for the cloud connection"

    field :read_bindings, list_of(:policy_binding),
      resolve: dataloader(Deployments),
      description: "read policy across this cloud connection"

    timestamps()
  end

  @desc "The configuration for a cloud provider"
  object :cloud_connection_configuration do
    field :aws, :aws_connection_attributes, description: "the credentials for aws"
    field :gcp, :gcp_connection_attributes, description: "the credentials for gcp"
    field :azure, :azure_connection_attributes, description: "the credentials for azure"
    field :vsphere, :vsphere_connection_attributes, description: "the credentials for vSphere"
  end

  @desc "The configuration for a cloud provider"
  object :aws_connection_attributes do
    field :access_key_id, :string, description: "the access key id for aws"
    field :region, :string, description: "the region for aws"
    field :regions, list_of(:string), description: "the regions for aws"

    field :assume_role_arn, :string,
      description: "IAM role ARN for the console to assume when using this connection"
  end

  @desc "The configuration for a cloud provider"
  object :gcp_connection_attributes do
    field :project_id, non_null(:string), description: "the project id for gcp"
  end

  @desc "The configuration for a cloud provider"
  object :azure_connection_attributes do
    field :subscription_id, non_null(:string), description: "the subscription id for azure"
    field :tenant_id, non_null(:string), description: "the tenant id for azure"
    field :client_id, non_null(:string), description: "the client id for azure"
  end

  @desc "The configuration for a vSphere cloud provider"
  object :vsphere_connection_attributes do
    field :server, non_null(:string), description: "the vCenter SDK endpoint"
    field :user, non_null(:string), description: "the vCenter user"

    field :allow_unverified_ssl, :boolean,
      description: "whether unverified vCenter TLS certificates are allowed"
  end

  @desc "A federated credential is a way to authenticate users from an external identity provider"
  object :federated_credential do
    field :id, non_null(:id)
    field :issuer, non_null(:string)

    field :aud, :string,
      description: "expected audience of tokens exchanged with this credential. When unset, any audience is accepted"

    field :claims_like, :map
    field :scopes, list_of(:string)
    field :mgmt, :boolean, description: "whether this is the credential the management cluster's console controller authenticates with"
    field :kubernetes, :federated_credential_kubernetes,
      description: "the kubernetes service account this credential is for, if it is for one"
    field :jwks_source, :string, description: "where the keys verifying this credential's tokens come from",
      resolve: fn %{jwks_source: src}, _, _ -> {:ok, src && to_string(src)} end
    field :user, :user, resolve: dataloader(User)

    timestamps()
  end

  @desc "A service account of a kubernetes cluster, whose projected tokens a federated credential is for"
  object :federated_credential_kubernetes do
    field :cluster_id,      non_null(:id)
    field :namespace,       non_null(:string)
    field :service_account, non_null(:string)
  end

  object :available_model do
    field :provider, non_null(:ai_provider)
    field :model,    non_null(:string)
  end

  object :model_default do
    field :provider,        non_null(:ai_provider)
    field :model,           :string
    field :tool_model,      :string
    field :embedding_model, :string
    field :decision_model,  :string
  end

  connection node_type: :project
  connection node_type: :cloud_connection

  object :settings_queries do
    field :deployment_settings, :deployment_settings do
      middleware Authenticated, :cluster

      middleware Scope,
        resource: :settings,
        action: :read,
        api: "deploymentSettings"

      resolve &Deployments.settings/2
    end

    @desc "The model defaults for each configurable provider"
    field :default_models, list_of(:model_default) do
      middleware Authenticated, :cluster

      middleware Scope,
        resource: :settings,
        action: :read

      resolve &Deployments.default_models/2
    end

    field :available_models, list_of(:available_model) do
      middleware Authenticated, :cluster

      middleware Scope,
        resource: :settings,
        action: :read

      resolve &Deployments.available_models/2
    end

    connection field :projects, node_type: :project do
      middleware Authenticated

      middleware Scope,
        resource: :project,
        action: :read,
        api: "projects"

      arg :q, :string

      resolve &Deployments.list_projects/2
    end

    field :project, :project do
      middleware Authenticated

      middleware Scope,
        resource: :project,
        action: :read,
        api: "project"

      arg :id, :id
      arg :name, :string

      resolve &Deployments.get_project/2
    end

    field :cloud_connection, :cloud_connection do
      middleware Authenticated

      middleware Scope,
        resource: :settings,
        action: :read,
        api: "cloudConnection"

      arg :id, :id
      arg :name, :string

      resolve &Deployments.get_cloud_connection/2
    end

    connection field :cloud_connections, node_type: :cloud_connection do
      middleware Authenticated

      middleware Scope,
        resource: :settings,
        action: :read,
        api: "cloudConnections"

      arg :q, :string
      arg :provider, :provider

      resolve &Deployments.list_cloud_connections/2
    end

    field :federated_credential, :federated_credential do
      middleware Authenticated
      arg :id, non_null(:id)

      resolve &Deployments.get_federated_credential/2
    end
  end

  object :settings_mutations do
    field :update_deployment_settings, :deployment_settings do
      middleware Authenticated

      middleware Scope,
        resource: :settings,
        action: :write

      arg :attributes, non_null(:deployment_settings_attributes)

      safe_resolve &Deployments.update_settings/2
    end

    field :enable_deployments, :deployment_settings do
      middleware Authenticated

      safe_resolve &Deployments.enable/2
    end

    field :create_project, :project do
      middleware Authenticated

      middleware Scope,
        resource: :project,
        action: :write

      arg :attributes, non_null(:project_attributes)

      resolve &Deployments.create_project/2
    end

    field :update_project, :project do
      middleware Authenticated

      middleware Scope,
        resource: :project,
        action: :write

      arg :id, non_null(:id)
      arg :attributes, non_null(:project_attributes)

      resolve &Deployments.update_project/2
    end

    field :delete_project, :project do
      middleware Authenticated

      middleware Scope,
        resource: :project,
        action: :write

      arg :id, non_null(:id)

      resolve &Deployments.delete_project/2
    end

    field :upsert_cloud_connection, :cloud_connection do
      middleware Authenticated

      middleware Scope,
        resource: :settings,
        action: :write,
        api: "upsertCloudConnection"

      arg :attributes, non_null(:cloud_connection_attributes)

      resolve &Deployments.upsert_cloud_connection/2
    end

    field :update_cloud_connection, :cloud_connection do
      middleware Authenticated

      middleware Scope,
        resource: :settings,
        action: :write,
        api: "updateCloudConnection"

      arg :id, non_null(:id)
      arg :attributes, non_null(:cloud_connection_attributes)

      resolve &Deployments.update_cloud_connection/2
    end

    field :delete_cloud_connection, :cloud_connection do
      middleware Authenticated

      middleware Scope,
        resource: :settings,
        action: :write,
        api: "deleteCloudConnection"

      arg :id, non_null(:id)

      resolve &Deployments.delete_cloud_connection/2
    end

    field :dismiss_onboarding, :deployment_settings do
      middleware Authenticated

      resolve &Deployments.dismiss_onboarding/2
    end

    field :create_federated_credential, :federated_credential do
      middleware Authenticated
      middleware SudoRequired, :session
      arg :attributes, non_null(:federated_credential_attributes)

      resolve &Deployments.create_federated_credential/2
    end

    field :update_federated_credential, :federated_credential do
      middleware Authenticated
      middleware SudoRequired, :session
      arg :id, non_null(:id)
      arg :attributes, non_null(:federated_credential_attributes)

      resolve &Deployments.update_federated_credential/2
    end

    field :delete_federated_credential, :federated_credential do
      middleware Authenticated
      arg :id, non_null(:id)

      resolve &Deployments.delete_federated_credential/2
    end
  end
end
