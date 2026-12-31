defmodule Console.GRPC.Server do
  use GRPC.Server, service: Plrl.PluralServer.Service
  alias Console.AI.Provider
  alias Console.Deployments.{Settings, Agents, Clusters}
  alias Console.Devboxes.Credentials
  alias Console.Schema.{DeploymentSettings, User, Cluster}

  @dummy_key "ignore"

  def meter_metrics(%Plrl.MeterMetricsRequest{bytes: bytes}, _) do
    Console.Prom.Meter.incr(max(bytes, 0))
    %Plrl.MeterMetricsResponse{success: true}
  end

  def meter_ai_usage(%Plrl.MeterAiUsageRequest{id: id, usages: usages}, _) do
    Console.AI.Billing.record_report(id, Enum.map(usages, fn %Plrl.AiUsage{} = usage ->
      {%{
        input_tokens: usage.inputTokens,
        output_tokens: usage.outputTokens,
        cached_tokens: usage.cachedTokens,
        reasoning_tokens: usage.reasoningTokens
      }, usage.provider, usage.model}
    end))
    %Plrl.MeterAiUsageResponse{success: true}
  end

  def get_ai_config(_req, _) do
    Settings.fetch()
    |> to_pb()
  end

  def get_observability_config(_req, _) do
    inst = Console.cloud_instance()
    %Plrl.ObservabilityConfig{}
    |> add_prometheus_configs(inst)
    |> add_elastic_configs(inst)
    |> add_loki_configs()
  end

  def proxy_authentication(%Plrl.ProxyAuthenticationRequest{token: token}, _) do
    token
    |> authenticate_proxy()
    |> billing_cutoff()
  end

  defp authenticate_proxy(token) do
    if Credentials.devbox_token?(token),
      do: %Plrl.ProxyAuthenticationResponse{authenticated: match?({:ok, _}, Credentials.verify_ai_proxy(token))},
      else: user_authentication(token)
  end

  # while Plural has cut off this cloud console's ai usage, tell nexus which providers spend Plural's tokens, so it can
  # answer requests they'd serve with a 402, while requests using the customer's own credentials keep working
  defp billing_cutoff(%Plrl.ProxyAuthenticationResponse{authenticated: true} = resp) do
    case Console.AI.Billing.cutoff() do
      {:error, reason, providers} -> %{resp | paymentRequired: reason, paymentRequiredProviders: providers}
      :ok -> resp
    end
  end
  defp billing_cutoff(resp), do: resp

  defp user_authentication(token) do
    case Console.authed_user(token) do
      %User{} ->
        %Plrl.ProxyAuthenticationResponse{authenticated: true}

      %Cluster{} = cluster ->
        %Plrl.ProxyAuthenticationResponse{authenticated: Agents.has_runtime?(cluster)}

      _ ->
        %Plrl.ProxyAuthenticationResponse{authenticated: false}
    end
  end

  def verify_cluster(%Plrl.VerifyClusterRequest{token: "deploy-" <> _ = token}, _) do
    case Clusters.get_by_deploy_token(token) do
      %Cluster{} = cluster ->
        my_cluster_pb(cluster)

      _ ->
        raise GRPC.RPCError, status: :unauthenticated, message: "invalid cluster access token"
    end
  end

  def verify_cluster(_, _),
    do: raise(GRPC.RPCError, status: :unauthenticated, message: "invalid cluster access token")

  # lets KAS validate the `plrl.salt` claim of jwts it accepts locally, this relies on network security for protection
  def get_jwt_salt(_req, _), do: %Plrl.JwtSaltResponse{salt: Console.JWT.Salt.salt()}

  def get_jwks(_req, _), do: %Plrl.JwksResponse{jwks: Jason.encode!(Console.JWT.Keys.jwks())}

  # lets KAS drop the groups a distribution binds itself from the users it impersonates there
  def get_cluster_distro(%Plrl.ClusterDistroRequest{id: id}, _) do
    with {:ok, _} <- Uniq.UUID.parse(id),
         %Cluster{} = cluster <- Clusters.get_cluster(id) do
      %Plrl.ClusterDistroResponse{distro: distro(cluster)}
    else
      _ -> raise GRPC.RPCError, status: :not_found, message: "cluster does not exist"
    end
  end

  # operators used to report a guessed distro if they couldn't read openshift's version, one read before still means openshift
  defp distro(%Cluster{openshift_version: vsn}) when is_binary(vsn), do: "openshift"
  defp distro(%Cluster{pinged_at: nil}), do: nil
  defp distro(%Cluster{distro: distro}) when not is_nil(distro), do: to_string(distro)
  defp distro(_), do: nil

  defp add_prometheus_configs(%Plrl.ObservabilityConfig{} = pb, inst) when is_binary(inst),
    do: add_prometheus_configs(pb, inst, Console.plural_o11y?())
  defp add_prometheus_configs(%Plrl.ObservabilityConfig{} = pb, _), do: pb

  defp add_prometheus_configs(%Plrl.ObservabilityConfig{} = pb, _inst, true) do
    with {:ok, _, pass} <- Console.es_creds(),
         {:ok, url} <- Console.telemetry_url(:metrics, :read) do
      %Plrl.ObservabilityConfig{pb | prometheusUsername: Console.telemetry_user(), prometheusPassword: pass, prometheusHost: url}
    else
      _ -> pb
    end
  end

  defp add_prometheus_configs(%Plrl.ObservabilityConfig{} = pb, inst, _) do
    with {:ok, _, pass} <- Console.es_creds(),
         {:ok, url, vtenant} <- Console.vmetrics_creds() do
      %Plrl.ObservabilityConfig{pb | prometheusUsername: "plrl-#{inst}", prometheusPassword: pass, prometheusHost: "#{url}/select/#{vtenant}/prometheus"}
    else
      _ -> pb
    end
  end

  defp add_elastic_configs(%Plrl.ObservabilityConfig{} = pb, inst) when is_binary(inst),
    do: add_elastic_configs(pb, inst, Console.plural_o11y?())
  defp add_elastic_configs(%Plrl.ObservabilityConfig{} = pb, _), do: pb

  defp add_elastic_configs(%Plrl.ObservabilityConfig{} = pb, _inst, true), do: pb
  defp add_elastic_configs(%Plrl.ObservabilityConfig{} = pb, inst, _) do
    case Console.es_creds() do
      {:ok, url, pass} ->
        %Plrl.ObservabilityConfig{pb | elasticUsername: "plrl-#{inst}", elasticPassword: pass, elasticIndex: "plrl-#{inst}-logs-*", elasticHost: url}
      _ ->
        pb
    end
  end

  defp add_loki_configs(%Plrl.ObservabilityConfig{} = pb) do
    case Console.telemetry_url(:logs, :write) do
      {:ok, url} -> %Plrl.ObservabilityConfig{pb | lokiHost: url}
      _ -> pb
    end
  end

  defp to_pb(%DeploymentSettings{ai: %{enabled: true} = ai}) do
    %Plrl.AiConfig{
      enabled: true,
      openai: to_openai_pb(Map.get(ai, :openai)),
      openaiCompatible: to_openai_pb(Map.get(ai, :openai_compatible)),
      xai: to_openai_pb(Map.get(ai, :xai), :xai),
      anthropic: to_anthropic_pb(Map.get(ai, :anthropic)),
      vertexAi: to_vertex_pb(Map.get(ai, :vertex)),
      bedrock: to_bedrock_pb(Map.get(ai, :bedrock)),
      azure: to_azure_pb(Map.get(ai, :azure)),
      provider: provider_name(Map.get(ai, :provider)),
      decisionProvider: provider_name(Map.get(ai, :decision_provider))
    }
  end
  defp to_pb(_), do: %Plrl.AiConfig{enabled: false}

  defp provider_name(nil), do: nil
  defp provider_name(provider), do: to_string(provider)

  defp to_openai_pb(openai, defaults_provider \\ :openai)
  defp to_openai_pb(%{} = openai, defaults_provider) do
    defaults = Provider.defaults(defaults_provider)

    %Plrl.OpenAiConfig{
      apiKey: openai_api_key(openai),
      model: Map.get(openai, :model) || defaults[:model],
      embeddingModel: Map.get(openai, :embedding_model) || defaults[:embedding_model],
      toolModel: Map.get(openai, :tool_model) || defaults[:tool_model],
      decisionModel: Map.get(openai, :decision_model) || defaults[:decision_model],
      baseUrl: Map.get(openai, :base_url),
      proxyModels: proxy_models(openai, defaults),
      tokenExchange: to_openai_token_exchange_pb(Map.get(openai, :token_exchange)),
      method: openai_method_to_pb(Map.get(openai, :method)),
      proxy: to_proxy_pb(Map.get(openai, :proxy))
    }
  end
  defp to_openai_pb(_, _), do: nil

  defp openai_api_key(%{} = openai), do: Map.get(openai, :access_token) || @dummy_key

  defp to_openai_token_exchange_pb(%{} = token_exchange) do
    case {Map.get(token_exchange, :enabled), Map.get(token_exchange, :token_url),
          Map.get(token_exchange, :client_id), Map.get(token_exchange, :client_secret)} do
      {true, url, cid, secret} when is_binary(url) and is_binary(cid) and is_binary(secret) ->
        %Plrl.OpenAiTokenExchange{
          enabled: true,
          tokenUrl: url,
          clientId: cid,
          clientSecret: secret
        }

      _ ->
        nil
    end
  end
  defp to_openai_token_exchange_pb(_), do: nil

  defp to_anthropic_pb(%{} = anthropic) do
    defaults = Provider.defaults(:anthropic)

    %Plrl.AnthropicConfig{
      apiKey: Map.get(anthropic, :access_token),
      model: Map.get(anthropic, :model) || defaults[:model],
      toolModel: Map.get(anthropic, :tool_model) || defaults[:tool_model],
      decisionModel: Map.get(anthropic, :decision_model) || defaults[:decision_model],
      baseUrl: Map.get(anthropic, :base_url),
      proxyModels: proxy_models(anthropic, defaults),
      proxy: to_proxy_pb(Map.get(anthropic, :proxy))
    }
  end
  defp to_anthropic_pb(_), do: nil

  defp to_vertex_pb(%{} = vertex_ai) do
    defaults = Provider.defaults(:vertex)

    %Plrl.VertexAiConfig{
      serviceAccountJson: Map.get(vertex_ai, :service_account_json),
      model: Map.get(vertex_ai, :model) || defaults[:model],
      toolModel: Map.get(vertex_ai, :tool_model) || defaults[:tool_model],
      endpoint: Map.get(vertex_ai, :endpoint),
      embeddingModel: Map.get(vertex_ai, :embedding_model) || defaults[:embedding_model],
      decisionModel: Map.get(vertex_ai, :decision_model) || defaults[:decision_model],
      project: Map.get(vertex_ai, :project),
      location: Map.get(vertex_ai, :location),
      proxyModels: proxy_models(vertex_ai, defaults),
      proxy: to_proxy_pb(Map.get(vertex_ai, :proxy))
    }
  end
  defp to_vertex_pb(_), do: nil

  defp to_bedrock_pb(%{} = bedrock) do
    defaults = Provider.defaults(:bedrock)

    %Plrl.BedrockConfig{
      modelId: Map.get(bedrock, :model_id) || defaults[:model],
      toolModelId: Map.get(bedrock, :tool_model_id) || defaults[:tool_model],
      embeddingModelId: Map.get(bedrock, :embedding_model) || defaults[:embedding_model],
      decisionModelId: Map.get(bedrock, :decision_model) || defaults[:decision_model],
      accessToken: Map.get(bedrock, :access_token),
      region: Map.get(bedrock, :region),
      awsAccessKeyId: Map.get(bedrock, :aws_access_key_id),
      awsSecretAccessKey: Map.get(bedrock, :aws_secret_access_key),
      proxyModels: proxy_models(bedrock, defaults),
      deployments: to_string_map(Map.get(bedrock, :deployments)),
      endpoint: bedrock_endpoint_to_pb(Map.get(bedrock, :endpoint)),
      modelSettings: bedrock_model_settings(Map.get(bedrock, :model_settings)),
      proxy: to_proxy_pb(Map.get(bedrock, :proxy))
    }
  end
  defp to_bedrock_pb(_), do: nil

  defp to_azure_pb(%{} = azure) do
    defaults = Provider.defaults(:azure)

    %Plrl.AzureOpenAiConfig{
      model: Map.get(azure, :model) || defaults[:model],
      endpoint: Map.get(azure, :endpoint),
      embeddingModel: Map.get(azure, :embedding_model) || defaults[:embedding_model],
      toolModel: Map.get(azure, :tool_model) || defaults[:tool_model],
      decisionModel: Map.get(azure, :decision_model) || defaults[:decision_model],
      accessToken: Map.get(azure, :access_token),
      deployments: to_string_map(Map.get(azure, :deployments)),
      proxyModels: proxy_models(azure, defaults),
      proxy: to_proxy_pb(Map.get(azure, :proxy))
    }
  end
  defp to_azure_pb(_), do: nil

  defp openai_method_to_pb(:chat), do: :CHAT
  defp openai_method_to_pb(:responses), do: :RESPONSES
  defp openai_method_to_pb(:auto), do: :AUTO
  defp openai_method_to_pb(nil), do: :AUTO
  defp openai_method_to_pb(_), do: :AUTO

  defp bedrock_endpoint_to_pb(:mantle), do: :MANTLE
  defp bedrock_endpoint_to_pb(_), do: :RUNTIME

  defp proxy_models(config, defaults)
  defp proxy_models(%{proxy_models: [_ | _] = models}, _), do: models
  defp proxy_models(_, %{proxy_models: models}) when is_list(models), do: models
  defp proxy_models(_, _), do: []

  defp to_proxy_pb(%{url: url} = proxy) when is_binary(url) do
    %Plrl.HttpProxyConfig{
      url: url,
      noProxy: Map.get(proxy, :noproxy),
      enabled: Map.get(proxy, :enabled, true)
    }
  end
  defp to_proxy_pb(_), do: nil

  defp to_string_map(%{} = map) do
    Enum.filter(map, fn {k, v} -> is_binary(k) and is_binary(v) end)
    |> Map.new()
  end
  defp to_string_map(_), do: %{}

  defp bedrock_model_settings(settings) when is_list(settings) do
    Enum.flat_map(settings, fn
      %{model_id: model_id, inference_profile_arn: arn}
      when is_binary(model_id) and is_binary(arn) ->
        [%Plrl.BedrockModelSettings{modelId: model_id, inferenceProfileArn: arn}]

      _ ->
        []
    end)
  end
  defp bedrock_model_settings(_), do: []

  defp my_cluster_pb(%Cluster{} = cluster) do
    %Plrl.VerifyClusterResponse{
      id: cluster.id,
      name: cluster.name
    }
  end
end
