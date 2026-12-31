defmodule Plrl.OpenAiMethod do
  @moduledoc false

  use Protobuf,
    enum: true,
    full_name: "plrl.OpenAiMethod",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :OPEN_AI_METHOD_UNSPECIFIED, 0
  field :CHAT, 1
  field :RESPONSES, 2
  field :AUTO, 3
end

defmodule Plrl.BedrockEndpoint do
  @moduledoc false

  use Protobuf,
    enum: true,
    full_name: "plrl.BedrockEndpoint",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :RUNTIME, 0
  field :MANTLE, 1
end

defmodule Plrl.AiConfigRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.AiConfigRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3
end

defmodule Plrl.AiConfig do
  @moduledoc false

  use Protobuf, full_name: "plrl.AiConfig", protoc_gen_elixir_version: "0.16.0", syntax: :proto3

  field :enabled, 1, type: :bool
  field :openai, 2, type: Plrl.OpenAiConfig
  field :anthropic, 3, type: Plrl.AnthropicConfig
  field :vertexAi, 4, type: Plrl.VertexAiConfig
  field :bedrock, 5, type: Plrl.BedrockConfig
  field :azure, 6, type: Plrl.AzureOpenAiConfig
  field :openaiCompatible, 7, type: Plrl.OpenAiConfig
  field :xai, 8, type: Plrl.OpenAiConfig
  field :provider, 9, proto3_optional: true, type: :string
  field :decisionProvider, 10, proto3_optional: true, type: :string
end

defmodule Plrl.HttpProxyConfig do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.HttpProxyConfig",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :url, 1, type: :string
  field :noProxy, 2, proto3_optional: true, type: :string
  field :enabled, 3, proto3_optional: true, type: :bool
end

defmodule Plrl.OpenAiTokenExchange do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.OpenAiTokenExchange",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :enabled, 1, proto3_optional: true, type: :bool
  field :tokenUrl, 2, proto3_optional: true, type: :string
  field :clientId, 3, proto3_optional: true, type: :string
  field :clientSecret, 4, proto3_optional: true, type: :string
end

defmodule Plrl.OpenAiConfig do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.OpenAiConfig",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :apiKey, 1, proto3_optional: true, type: :string
  field :model, 2, proto3_optional: true, type: :string
  field :embeddingModel, 3, proto3_optional: true, type: :string
  field :toolModel, 4, proto3_optional: true, type: :string
  field :baseUrl, 5, proto3_optional: true, type: :string
  field :proxyModels, 6, repeated: true, type: :string
  field :tokenExchange, 7, proto3_optional: true, type: Plrl.OpenAiTokenExchange
  field :method, 8, proto3_optional: true, type: Plrl.OpenAiMethod, enum: true
  field :proxy, 9, proto3_optional: true, type: Plrl.HttpProxyConfig
  field :decisionModel, 10, proto3_optional: true, type: :string
end

defmodule Plrl.AnthropicConfig do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.AnthropicConfig",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :baseUrl, 1, proto3_optional: true, type: :string
  field :apiKey, 2, proto3_optional: true, type: :string
  field :model, 3, proto3_optional: true, type: :string
  field :embeddingModel, 4, proto3_optional: true, type: :string
  field :toolModel, 5, proto3_optional: true, type: :string
  field :proxyModels, 6, repeated: true, type: :string
  field :proxy, 7, proto3_optional: true, type: Plrl.HttpProxyConfig
  field :decisionModel, 8, proto3_optional: true, type: :string
end

defmodule Plrl.VertexAiConfig do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.VertexAiConfig",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :apiKey, 1, proto3_optional: true, type: :string
  field :model, 2, proto3_optional: true, type: :string
  field :endpoint, 3, proto3_optional: true, type: :string
  field :serviceAccountJson, 4, proto3_optional: true, type: :string
  field :embeddingModel, 5, proto3_optional: true, type: :string
  field :toolModel, 6, proto3_optional: true, type: :string
  field :project, 7, proto3_optional: true, type: :string
  field :location, 8, proto3_optional: true, type: :string
  field :proxyModels, 9, repeated: true, type: :string
  field :proxy, 10, proto3_optional: true, type: Plrl.HttpProxyConfig
  field :decisionModel, 11, proto3_optional: true, type: :string
end

defmodule Plrl.BedrockModelSettings do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.BedrockModelSettings",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :modelId, 1, type: :string
  field :inferenceProfileArn, 2, type: :string
end

defmodule Plrl.BedrockConfig.DeploymentsEntry do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.BedrockConfig.DeploymentsEntry",
    map: true,
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :key, 1, type: :string
  field :value, 2, type: :string
end

defmodule Plrl.BedrockConfig do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.BedrockConfig",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :modelId, 1, proto3_optional: true, type: :string
  field :toolModelId, 2, proto3_optional: true, type: :string
  field :accessToken, 3, proto3_optional: true, type: :string
  field :region, 4, proto3_optional: true, type: :string
  field :embeddingModelId, 5, proto3_optional: true, type: :string
  field :awsAccessKeyId, 6, proto3_optional: true, type: :string
  field :awsSecretAccessKey, 7, proto3_optional: true, type: :string
  field :proxyModels, 8, repeated: true, type: :string
  field :deployments, 9, repeated: true, type: Plrl.BedrockConfig.DeploymentsEntry, map: true
  field :endpoint, 10, proto3_optional: true, type: Plrl.BedrockEndpoint, enum: true
  field :modelSettings, 11, repeated: true, type: Plrl.BedrockModelSettings
  field :proxy, 12, proto3_optional: true, type: Plrl.HttpProxyConfig
  field :decisionModelId, 13, proto3_optional: true, type: :string
end

defmodule Plrl.AzureOpenAiConfig.DeploymentsEntry do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.AzureOpenAiConfig.DeploymentsEntry",
    map: true,
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :key, 1, type: :string
  field :value, 2, type: :string
end

defmodule Plrl.AzureOpenAiConfig do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.AzureOpenAiConfig",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :apiVersion, 1, proto3_optional: true, type: :string
  field :model, 2, proto3_optional: true, type: :string
  field :endpoint, 4, proto3_optional: true, type: :string
  field :embeddingModel, 5, proto3_optional: true, type: :string
  field :toolModel, 6, proto3_optional: true, type: :string
  field :accessToken, 7, proto3_optional: true, type: :string
  field :proxyModels, 8, repeated: true, type: :string
  field :deployments, 9, repeated: true, type: Plrl.AzureOpenAiConfig.DeploymentsEntry, map: true
  field :proxy, 10, proto3_optional: true, type: Plrl.HttpProxyConfig
  field :decisionModel, 11, proto3_optional: true, type: :string
end

defmodule Plrl.ProxyAuthenticationRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.ProxyAuthenticationRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :token, 1, type: :string
end

defmodule Plrl.ProxyAuthenticationResponse do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.ProxyAuthenticationResponse",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :authenticated, 1, type: :bool
  field :paymentRequired, 2, proto3_optional: true, type: :string
  field :paymentRequiredProviders, 3, repeated: true, type: :string
end

defmodule Plrl.VerifyClusterRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.VerifyClusterRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :token, 1, type: :string
end

defmodule Plrl.VerifyClusterResponse do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.VerifyClusterResponse",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :id, 1, type: :string
  field :name, 2, type: :string
end

defmodule Plrl.ObservabilityConfig do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.ObservabilityConfig",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :prometheusUsername, 1, proto3_optional: true, type: :string
  field :prometheusPassword, 2, proto3_optional: true, type: :string
  field :elasticUsername, 3, proto3_optional: true, type: :string
  field :elasticPassword, 4, proto3_optional: true, type: :string
  field :elasticIndex, 5, proto3_optional: true, type: :string
  field :elasticHost, 6, proto3_optional: true, type: :string
  field :prometheusHost, 7, proto3_optional: true, type: :string
  field :lokiHost, 8, proto3_optional: true, type: :string
end

defmodule Plrl.MeterMetricsRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.MeterMetricsRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :bytes, 1, type: :int64
end

defmodule Plrl.MeterMetricsResponse do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.MeterMetricsResponse",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :success, 1, type: :bool
end

defmodule Plrl.ObservabilityConfigRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.ObservabilityConfigRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3
end

defmodule Plrl.AiUsage do
  @moduledoc false

  use Protobuf, full_name: "plrl.AiUsage", protoc_gen_elixir_version: "0.16.0", syntax: :proto3

  field :provider, 1, type: :string
  field :model, 2, type: :string
  field :inputTokens, 3, type: :int64
  field :outputTokens, 4, type: :int64
  field :cachedTokens, 5, type: :int64
  field :reasoningTokens, 6, type: :int64
end

defmodule Plrl.MeterAiUsageRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.MeterAiUsageRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :usages, 1, repeated: true, type: Plrl.AiUsage
  field :id, 2, type: :string
end

defmodule Plrl.MeterAiUsageResponse do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.MeterAiUsageResponse",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :success, 1, type: :bool
end

defmodule Plrl.JwtSaltRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.JwtSaltRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3
end

defmodule Plrl.JwtSaltResponse do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.JwtSaltResponse",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :salt, 1, type: :string
end

defmodule Plrl.JwksRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.JwksRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3
end

defmodule Plrl.JwksResponse do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.JwksResponse",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :jwks, 1, type: :string
end

defmodule Plrl.ClusterDistroRequest do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.ClusterDistroRequest",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :id, 1, type: :string
end

defmodule Plrl.ClusterDistroResponse do
  @moduledoc false

  use Protobuf,
    full_name: "plrl.ClusterDistroResponse",
    protoc_gen_elixir_version: "0.16.0",
    syntax: :proto3

  field :distro, 1, proto3_optional: true, type: :string
end

defmodule Plrl.PluralServer.Service do
  @moduledoc false

  use GRPC.Service, name: "plrl.PluralServer", protoc_gen_elixir_version: "0.16.0"

  rpc :MeterMetrics, Plrl.MeterMetricsRequest, Plrl.MeterMetricsResponse

  rpc :MeterAiUsage, Plrl.MeterAiUsageRequest, Plrl.MeterAiUsageResponse

  rpc :GetAiConfig, Plrl.AiConfigRequest, Plrl.AiConfig

  rpc :GetObservabilityConfig, Plrl.ObservabilityConfigRequest, Plrl.ObservabilityConfig

  rpc :ProxyAuthentication, Plrl.ProxyAuthenticationRequest, Plrl.ProxyAuthenticationResponse

  rpc :VerifyCluster, Plrl.VerifyClusterRequest, Plrl.VerifyClusterResponse

  rpc :GetJwtSalt, Plrl.JwtSaltRequest, Plrl.JwtSaltResponse

  rpc :GetJwks, Plrl.JwksRequest, Plrl.JwksResponse

  rpc :GetClusterDistro, Plrl.ClusterDistroRequest, Plrl.ClusterDistroResponse
end

defmodule Plrl.PluralServer.Stub do
  @moduledoc false

  use GRPC.Stub, service: Plrl.PluralServer.Service
end
