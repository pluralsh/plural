defmodule Console.GRPC.ServerTest do
  use Console.DataCase, async: true
  use Mimic

  alias Console.AI.Provider
  alias Console.GRPC.Server

  describe "proxy_authentication/2" do
    test "it accepts the ai proxy and console tokens of live devbox instances" do
      inst = insert(:devbox_instance)
      {:ok, proxy, _} = Console.Devboxes.Credentials.mint_ai_proxy_token(inst)
      {:ok, console, _} = Console.Devboxes.Credentials.console_token(inst)

      for token <- [proxy, console] do
        assert Server.proxy_authentication(%Plrl.ProxyAuthenticationRequest{token: token}, nil).authenticated
      end
    end

    test "it rejects tokens of revoked devbox instances" do
      inst = insert(:devbox_instance)
      {:ok, token, _} = Console.Devboxes.Credentials.mint_ai_proxy_token(inst)
      {:ok, _} = Console.Devboxes.Credentials.revoke(inst)

      refute Server.proxy_authentication(%Plrl.ProxyAuthenticationRequest{token: token}, nil).authenticated
    end

    test "it lists the cut off providers for valid tokens while plural has cut off ai usage" do
      expect(Console.AI.Billing, :cutoff, fn -> {:error, "enable billing", ["openai"]} end)
      inst = insert(:devbox_instance)
      {:ok, token, _} = Console.Devboxes.Credentials.mint_ai_proxy_token(inst)

      resp = Server.proxy_authentication(%Plrl.ProxyAuthenticationRequest{token: token}, nil)

      # the token still authenticates: nexus refuses only requests the cut off providers would serve
      assert resp.authenticated
      assert resp.paymentRequired == "enable billing"
      assert resp.paymentRequiredProviders == ["openai"]
    end

    test "it doesn't report cutoffs for invalid tokens" do
      reject(Console.AI.Billing, :cutoff, 0)

      resp = Server.proxy_authentication(%Plrl.ProxyAuthenticationRequest{token: "bogus"}, nil)

      refute resp.authenticated
      refute resp.paymentRequired
    end
  end

  describe "meter_ai_usage/2" do
    test "it records each model's usage for billing" do
      expect(Console.AI.Billing, :record_report, fn "report-id", usages ->
        assert [
          {%{input_tokens: 10, output_tokens: 5, cached_tokens: 2, reasoning_tokens: 1}, "openai", "gpt-5.6-terra"},
          {%{input_tokens: 3, output_tokens: 1}, "anthropic", "claude-sonnet-5-5"}
        ] = usages
        :ok
      end)

      %Plrl.MeterAiUsageResponse{success: true} = Server.meter_ai_usage(%Plrl.MeterAiUsageRequest{id: "report-id", usages: [
        %Plrl.AiUsage{provider: "openai", model: "gpt-5.6-terra", inputTokens: 10, outputTokens: 5, cachedTokens: 2, reasoningTokens: 1},
        %Plrl.AiUsage{provider: "anthropic", model: "claude-sonnet-5-5", inputTokens: 3, outputTokens: 1}
      ]}, nil)
    end
  end

  describe "get_ai_config/2" do
    test "uses a dummy OpenAI-compatible api key when no token is configured" do
      deployment_settings(
        ai: %{
          enabled: true,
          openai_compatible: %{
            base_url: "https://openai-compatible.example.com",
            model: "custom-model"
          }
        }
      )

      config = Server.get_ai_config(%Plrl.AiConfigRequest{}, nil)

      assert config.enabled
      assert config.openaiCompatible.apiKey == "ignore"
      assert config.openaiCompatible.baseUrl == "https://openai-compatible.example.com"
      assert config.openaiCompatible.model == "custom-model"
    end

    test "uses default OpenAI proxy models when none are configured" do
      deployment_settings(
        ai: %{
          enabled: true,
          openai: %{access_token: "openai-token"}
        }
      )

      config = Server.get_ai_config(%Plrl.AiConfigRequest{}, nil)

      assert config.openai.proxyModels == Provider.defaults(:openai)[:proxy_models]
    end

    test "forwards provider-scoped HTTP proxy configuration to Nexus" do
      deployment_settings(
        ai: %{
          enabled: true,
          openai: %{
            access_token: "openai-token",
            proxy: %{
              url: "http://proxy.example.com:8080",
              noproxy: "models.internal"
            }
          },
          anthropic: %{
            access_token: "anthropic-token",
            proxy: %{
              enabled: false,
              url: "http://disabled-proxy.example.com:8080"
            }
          }
        }
      )

      config = Server.get_ai_config(%Plrl.AiConfigRequest{}, nil)

      assert config.openai.proxy.url == "http://proxy.example.com:8080"
      assert config.openai.proxy.noProxy == "models.internal"
      assert config.openai.proxy.enabled
      refute config.anthropic.proxy.enabled
      assert config.anthropic.proxy.url == "http://disabled-proxy.example.com:8080"
    end

    test "preserves configured OpenAI-compatible api keys" do
      deployment_settings(
        ai: %{
          enabled: true,
          openai_compatible: %{
            access_token: "configured-token",
            base_url: "https://openai-compatible.example.com"
          }
        }
      )

      config = Server.get_ai_config(%Plrl.AiConfigRequest{}, nil)

      assert config.openaiCompatible.apiKey == "configured-token"
    end

    test "forwards configured Bedrock bearer tokens" do
      model_id = "anthropic.claude-sonnet-4-6"
      inference_profile_arn =
        "arn:aws:bedrock:us-east-2:123456789012:inference-profile/us.openai.gpt-5.6-luna"

      deployment_settings(
        ai: %{
          enabled: true,
          bedrock: %{
            access_token: "bedrock-token",
            endpoint: :mantle,
            model_settings: [
              %{model_id: model_id, inference_profile_arn: inference_profile_arn}
            ]
          }
        }
      )

      config = Server.get_ai_config(%Plrl.AiConfigRequest{}, nil)

      assert config.bedrock.accessToken == "bedrock-token"
      assert config.bedrock.endpoint == :MANTLE
      assert config.bedrock.modelSettings == [
               %Plrl.BedrockModelSettings{
                 modelId: model_id,
                 inferenceProfileArn: inference_profile_arn
               }
             ]
    end

    test "returns xAI configuration" do
      deployment_settings(
        ai: %{
          enabled: true,
          xai: %{
            access_token: "xai-token",
            base_url: "https://api.x.ai/v1",
            model: "grok-4.5"
          }
        }
      )

      config = Server.get_ai_config(%Plrl.AiConfigRequest{}, nil)

      assert config.enabled
      assert config.xai.apiKey == "xai-token"
      assert config.xai.baseUrl == "https://api.x.ai/v1"
      assert config.xai.model == "grok-4.5"
      assert config.xai.toolModel == "grok-4.5"
    end
  end

  describe "verify_cluster/2" do
    test "returns the KAS cluster identity for a cluster access token" do
      cluster = insert(:cluster)

      result = Server.verify_cluster(%Plrl.VerifyClusterRequest{token: cluster.deploy_token}, nil)

      assert result.id == cluster.id
      assert result.name == cluster.name
    end

    test "requires a valid cluster access token" do
      error =
        assert_raise GRPC.RPCError, fn ->
          Server.verify_cluster(%Plrl.VerifyClusterRequest{token: "console-not-a-cluster-token"}, nil)
        end

      assert error.status == GRPC.Status.unauthenticated()
    end

    test "it accepts a freshly minted, hashed deploy token" do
      {:ok, cluster} = Console.Repo.insert(Console.Schema.Cluster.changeset(%Console.Schema.Cluster{}, %{
        name: "hashed",
        handle: "hashed",
        project_id: insert(:project).id
      }))

      assert Console.Schema.TokenHash.hashed?(cluster.deploy_token)
      result = Server.verify_cluster(%Plrl.VerifyClusterRequest{token: cluster.plain_deploy_token}, nil)
      assert result.id == cluster.id

      assert_raise GRPC.RPCError, fn ->
        Server.verify_cluster(%Plrl.VerifyClusterRequest{token: cluster.deploy_token}, nil)
      end
    end
  end

  describe "get_cluster_distro/2" do
    test "it returns the distro a cluster reported" do
      cluster = insert(:cluster, distro: :eks, pinged_at: Timex.now())
      assert Server.get_cluster_distro(%Plrl.ClusterDistroRequest{id: cluster.id}, nil).distro == "eks"
    end

    test "a cluster with an openshift version is openshift, whatever its distro was guessed to be" do
      cluster = insert(:cluster, distro: :rke, openshift_version: "4.19.1", pinged_at: Timex.now())
      assert Server.get_cluster_distro(%Plrl.ClusterDistroRequest{id: cluster.id}, nil).distro == "openshift"
    end

    test "it's unset for a cluster which never reported one" do
      cluster = insert(:cluster, pinged_at: nil)
      refute Server.get_cluster_distro(%Plrl.ClusterDistroRequest{id: cluster.id}, nil).distro
    end

    test "it refuses unknown clusters" do
      for id <- [Ecto.UUID.generate(), "not-an-id"] do
        error = assert_raise GRPC.RPCError, fn -> Server.get_cluster_distro(%Plrl.ClusterDistroRequest{id: id}, nil) end
        assert error.status == GRPC.Status.not_found()
      end
    end
  end

  describe "get_jwt_salt/2" do
    test "it returns the jwt salt" do
      %Plrl.JwtSaltResponse{salt: salt} = Server.get_jwt_salt(%Plrl.JwtSaltRequest{}, nil)
      assert salt == Console.JWT.Salt.salt()
      assert byte_size(salt) > 0
    end
  end

  describe "get_observability_config/2" do
    test "it uses elastic and victoria metrics for legacy cloud o11y" do
      stub_o11y_conf(false)

      config = Server.get_observability_config(%Plrl.ObservabilityConfigRequest{}, nil)

      assert config.elasticHost == "http://test.es.com"
      assert config.elasticUsername == "plrl-test"
      assert config.prometheusHost == "http://vmetrics.example.com/select/tenant/prometheus"
      refute config.lokiHost
    end

    test "it omits elastic config when plural telemetry is enabled" do
      stub_o11y_conf(true)

      config = Server.get_observability_config(%Plrl.ObservabilityConfigRequest{}, nil)

      refute config.elasticHost
      refute config.elasticPassword
      assert config.lokiHost == "https://telemetry.example.com/logs/write/ns/test"
      assert config.prometheusHost == "https://telemetry.example.com/metrics/read/ns/test"
      assert config.prometheusUsername == "plrl"
    end
  end

  defp stub_o11y_conf(plural) do
    stub(Console, :conf, fn
      :cloud_instance -> "test"
      :plural_o11y -> plural
      :telemetry_url -> "https://telemetry.example.com"
      :es_url -> "http://test.es.com"
      :es_password -> "secret"
      :vmetrics_url -> "http://vmetrics.example.com"
      :vmetrics_tenant -> "tenant"
      key -> Application.get_env(:console, key, nil)
    end)
  end
end
