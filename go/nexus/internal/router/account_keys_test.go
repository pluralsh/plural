package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	pb "github.com/pluralsh/plural/go/nexus/internal/proto"
	"github.com/pluralsh/plural/go/nexus/internal/tokenexchange"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type mockConsoleClient struct {
	cfg *pb.AiConfig
}

func (m *mockConsoleClient) GetAiConfig(_ context.Context) (*pb.AiConfig, error) {
	return m.cfg, nil
}

func (m *mockConsoleClient) ProxyAuthentication(_ context.Context, _ string) (bool, error) {
	return true, nil
}

func (m *mockConsoleClient) IsConnected() bool { return true }

func (m *mockConsoleClient) Close() error { return nil }

func TestHandleOpenAIKeys_noAPIKey(t *testing.T) {
	cfg := &pb.AiConfig{
		Enabled: true,
		Openai: &pb.OpenAiConfig{
			Model: lo.ToPtr("gpt-4"),
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	keys, err := acct.GetKeysForProvider(context.Background(), schemas.OpenAI)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.Empty(t, keys[0].Value.Val)
}

func TestAccountProviderProxy(t *testing.T) {
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: &pb.AiConfig{
			Enabled: true,
			Openai: &pb.OpenAiConfig{
				Proxy: &pb.HttpProxyConfig{Url: "http://proxy.example.com:8080"},
			},
		}},
		tokenCache: tokenexchange.NewCache(),
		logger:     zap.NewNop(),
	}

	providerConfig, err := acct.GetConfigForProvider(schemas.OpenAI)
	require.NoError(t, err)
	require.NotNil(t, providerConfig.ProxyConfig)
	require.Equal(t, schemas.HTTPProxy, providerConfig.ProxyConfig.Type)
	require.Equal(t, "http://proxy.example.com:8080", providerConfig.ProxyConfig.URL.GetValue())
}

func TestAccountWiresProxyToEveryConfiguredBifrostProvider(t *testing.T) {
	proxy := func() *pb.HttpProxyConfig {
		return &pb.HttpProxyConfig{Url: "http://proxy.example.com:8080"}
	}
	tests := []struct {
		name     string
		provider schemas.ModelProvider
		config   *pb.AiConfig
	}{
		{name: "openai", provider: schemas.OpenAI, config: &pb.AiConfig{Openai: &pb.OpenAiConfig{Proxy: proxy()}}},
		{name: "openai compatible", provider: openAICompatibleProvider, config: &pb.AiConfig{OpenaiCompatible: &pb.OpenAiConfig{Proxy: proxy()}}},
		{name: "xai", provider: schemas.XAI, config: &pb.AiConfig{Xai: &pb.OpenAiConfig{Proxy: proxy()}}},
		{name: "anthropic", provider: schemas.Anthropic, config: &pb.AiConfig{Anthropic: &pb.AnthropicConfig{Proxy: proxy()}}},
		{name: "vertex", provider: schemas.Vertex, config: &pb.AiConfig{VertexAi: &pb.VertexAiConfig{Proxy: proxy()}}},
		{name: "bedrock", provider: schemas.Bedrock, config: &pb.AiConfig{Bedrock: &pb.BedrockConfig{Proxy: proxy()}}},
		{name: "azure", provider: schemas.Azure, config: &pb.AiConfig{Azure: &pb.AzureOpenAiConfig{Proxy: proxy()}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.config.Enabled = true
			acct := &Account{
				consoleClient: &mockConsoleClient{cfg: test.config},
				tokenCache:    tokenexchange.NewCache(),
				logger:        zap.NewNop(),
			}

			providerConfig, err := acct.GetConfigForProvider(test.provider)
			require.NoError(t, err)
			require.NotNil(t, providerConfig.ProxyConfig)
			require.Equal(t, schemas.HTTPProxy, providerConfig.ProxyConfig.Type)
			require.Equal(t, "http://proxy.example.com:8080", providerConfig.ProxyConfig.URL.GetValue())
		})
	}
}

func TestAccountProviderProxyHonorsNoProxy(t *testing.T) {
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: &pb.AiConfig{
			Enabled: true,
			Openai: &pb.OpenAiConfig{
				BaseUrl: lo.ToPtr("https://models.internal/v1"),
				Proxy: &pb.HttpProxyConfig{
					Url:     "http://proxy.example.com:8080",
					NoProxy: lo.ToPtr(".internal"),
				},
			},
		}},
		tokenCache: tokenexchange.NewCache(),
		logger:     zap.NewNop(),
	}

	providerConfig, err := acct.GetConfigForProvider(schemas.OpenAI)
	require.NoError(t, err)
	require.Nil(t, providerConfig.ProxyConfig)
}

func TestAccountProviderProxyCanBeDisabled(t *testing.T) {
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: &pb.AiConfig{
			Enabled: true,
			Openai: &pb.OpenAiConfig{
				Proxy: &pb.HttpProxyConfig{
					Url:     "http://proxy.example.com:8080",
					Enabled: lo.ToPtr(false),
				},
			},
		}},
		tokenCache: tokenexchange.NewCache(),
		logger:     zap.NewNop(),
	}

	providerConfig, err := acct.GetConfigForProvider(schemas.OpenAI)
	require.NoError(t, err)
	require.Nil(t, providerConfig.ProxyConfig)
}

func TestHandleOpenAIKeys_tokenExchangeUsesCache(t *testing.T) {
	var tokenCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenCalls.Add(1)
		_ = r.ParseForm()
		if r.FormValue("grant_type") != "client_credentials" {
			http.Error(w, "bad grant", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"oauth-at","expires_in":3600}`))
	}))
	t.Cleanup(srv.Close)

	tokenURL := srv.URL + "/oauth/token"
	cfg := &pb.AiConfig{
		Enabled: true,
		Openai: &pb.OpenAiConfig{
			Model: lo.ToPtr("gpt-4"),
			TokenExchange: &pb.OpenAiTokenExchange{
				Enabled:      lo.ToPtr(true),
				TokenUrl:     lo.ToPtr(tokenURL),
				ClientId:     lo.ToPtr("id"),
				ClientSecret: lo.ToPtr("secret"),
			},
		},
	}

	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCacheWithHTTPClient(srv.Client()),
		logger:        zap.NewNop(),
	}
	ctx := context.Background()

	keys1, err := acct.GetKeysForProvider(ctx, schemas.OpenAI)
	require.NoError(t, err)
	require.Len(t, keys1, 1)
	require.Equal(t, "oauth-at", keys1[0].Value.Val)
	c1 := tokenCalls.Load()
	require.GreaterOrEqual(t, c1, int32(1))

	keys2, err := acct.GetKeysForProvider(ctx, schemas.OpenAI)
	require.NoError(t, err)
	require.Equal(t, "oauth-at", keys2[0].Value.Val)
	require.Equal(t, c1, tokenCalls.Load(), "second GetKeysForProvider should use cached OAuth token")
}

func TestHandleOpenAIKeys_tokenExchangeEnabledIncomplete(t *testing.T) {
	cfg := &pb.AiConfig{
		Enabled: true,
		Openai: &pb.OpenAiConfig{
			Model: lo.ToPtr("gpt-4"),
			TokenExchange: &pb.OpenAiTokenExchange{
				Enabled:  lo.ToPtr(true),
				ClientId: lo.ToPtr("only-id"),
			},
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}
	_, err := acct.GetKeysForProvider(context.Background(), schemas.OpenAI)
	require.Error(t, err)
}

func TestAccountBedrockRuntimeEndpointIsDefault(t *testing.T) {
	cfg := &pb.AiConfig{
		Enabled: true,
		Bedrock: &pb.BedrockConfig{
			ModelId: lo.ToPtr("anthropic.claude-sonnet-4-6"),
			Region:  lo.ToPtr("us-east-1"),
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	providers, err := acct.GetConfiguredProviders()
	require.NoError(t, err)
	require.Contains(t, providers, schemas.Bedrock)
	require.NotContains(t, providers, schemas.BedrockMantle)

	provider, model, _, err := (&OpenAIRouter{consoleClient: acct.consoleClient}).resolveModel(
		context.Background(),
		"bedrock/anthropic.claude-sonnet-4-6",
	)
	require.NoError(t, err)
	require.Equal(t, schemas.Bedrock, provider)
	require.Equal(t, "anthropic.claude-sonnet-4-6", model)

	keys, err := acct.GetKeysForProvider(context.Background(), schemas.Bedrock)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.NotNil(t, keys[0].BedrockKeyConfig)
	require.Nil(t, keys[0].BedrockMantleKeyConfig)
	require.Nil(t, keys[0].UseOpenAIEndpoints)
	require.Empty(t, keys[0].BedrockKeyConfig.AccessKey.GetValue())
	require.Empty(t, keys[0].BedrockKeyConfig.SecretKey.GetValue())
}

func TestAccountBedrockModelsKeepDottedModelIDs(t *testing.T) {
	cfg := &pb.AiConfig{
		Enabled: true,
		Bedrock: &pb.BedrockConfig{
			ModelId:     lo.ToPtr("openai.gpt-5.6-terra"),
			ProxyModels: []string{"us.anthropic.claude-sonnet-4-6", "global.anthropic.claude-haiku-4-5-20251001-v1:0"},
			Region:      lo.ToPtr("us-east-1"),
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	keys, err := acct.GetKeysForProvider(context.Background(), schemas.Bedrock)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.ElementsMatch(t, []string{
		"openai.gpt-5.6-terra",
		"anthropic.claude-sonnet-4-6",
		"us.anthropic.claude-sonnet-4-6",
		"anthropic.claude-haiku-4-5-20251001-v1:0",
		"global.anthropic.claude-haiku-4-5-20251001-v1:0",
	}, keys[0].Models)
	require.Equal(t, "us.anthropic.claude-sonnet-4-6", keys[0].Aliases["anthropic.claude-sonnet-4-6"].ModelID)
	require.Equal(t, "openai.gpt-5.6-terra", keys[0].Aliases["openai.gpt-5.6-terra"].ModelID)
}

func TestBedrockModelName(t *testing.T) {
	require.Equal(t, "openai.gpt-5.6-terra", bedrockModelName("openai.gpt-5.6-terra"))
	require.Equal(t, "anthropic.claude-sonnet-4-6", bedrockModelName("us.anthropic.claude-sonnet-4-6"))
	require.Equal(t, "anthropic.claude-haiku-4-5-20251001-v1:0", bedrockModelName("global.anthropic.claude-haiku-4-5-20251001-v1:0"))
	require.Equal(t, "openai.gpt-5.6", bedrockModelName("eu.openai.gpt-5.6"))
}

func TestAccountBedrockModelSettingsUseApplicationInferenceProfile(t *testing.T) {
	modelID := "anthropic.claude-sonnet-4-6"
	inferenceProfileARN := "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abcdef123456"
	inferenceProfilePrefix := "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile"
	inferenceProfileID := "abcdef123456"
	cfg := &pb.AiConfig{
		Enabled: true,
		Bedrock: &pb.BedrockConfig{
			ModelId: lo.ToPtr(modelID),
			Region:  lo.ToPtr("us-east-1"),
			ModelSettings: []*pb.BedrockModelSettings{
				{
					ModelId:             modelID,
					InferenceProfileArn: inferenceProfileARN,
				},
			},
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	keys, err := acct.GetKeysForProvider(context.Background(), schemas.Bedrock)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.Contains(t, keys[0].Models, modelID)

	alias, ok := keys[0].Aliases[modelID]
	require.True(t, ok)
	require.Equal(t, inferenceProfileID, alias.ModelID)
	require.NotNil(t, alias.ModelName)
	require.Equal(t, modelID, *alias.ModelName)
	require.NotNil(t, alias.BedrockAliasCfg)
	require.NotNil(t, alias.InferenceProfileARN)
	require.Equal(t, inferenceProfilePrefix, alias.InferenceProfileARN.GetValue())
	require.Equal(t,
		inferenceProfileARN,
		alias.InferenceProfileARN.GetValue()+"/"+alias.ModelID,
		"Bifrost should reconstruct the exact application inference profile ARN",
	)
}

func TestSplitBedrockInferenceProfileARN(t *testing.T) {
	t.Run("splits a full application inference profile ARN", func(t *testing.T) {
		prefix, resourceID, ok := splitBedrockInferenceProfileARN(
			"arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abcdef123456",
		)

		require.True(t, ok)
		require.Equal(t, "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile", prefix)
		require.Equal(t, "abcdef123456", resourceID)
	})

	t.Run("rejects a prefix-only ARN", func(t *testing.T) {
		prefix, resourceID, ok := splitBedrockInferenceProfileARN(
			"arn:aws:bedrock:us-east-1:123456789012:application-inference-profile",
		)

		require.False(t, ok)
		require.Empty(t, prefix)
		require.Empty(t, resourceID)
	})
}

func TestAccountBedrockMantleEndpointUsesMantleAndRuntimeEmbeddings(t *testing.T) {
	endpoint := pb.BedrockEndpoint_MANTLE
	cfg := &pb.AiConfig{
		Enabled: true,
		Bedrock: &pb.BedrockConfig{
			ModelId:          lo.ToPtr("anthropic.claude-sonnet-4-6"),
			ToolModelId:      lo.ToPtr("openai.gpt-5.4"),
			EmbeddingModelId: lo.ToPtr("cohere.embed-english-v3"),
			ProxyModels:      []string{"google.gemma-4-27b"},
			AccessToken:      lo.ToPtr("bedrock-token"),
			Region:           lo.ToPtr("us-west-2"),
			Endpoint:         &endpoint,
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	providers, err := acct.GetConfiguredProviders()
	require.NoError(t, err)
	require.ElementsMatch(t, []schemas.ModelProvider{schemas.BedrockMantle, schemas.Bedrock}, providers)

	provider, model, _, err := (&OpenAIRouter{consoleClient: acct.consoleClient}).resolveModel(
		context.Background(),
		"bedrock/anthropic.claude-sonnet-4-6",
	)
	require.NoError(t, err)
	require.Equal(t, schemas.BedrockMantle, provider)
	require.Equal(t, "anthropic.claude-sonnet-4-6", model)

	mantleKeys, err := acct.GetKeysForProvider(context.Background(), schemas.BedrockMantle)
	require.NoError(t, err)
	require.Len(t, mantleKeys, 1)
	require.Nil(t, mantleKeys[0].BedrockKeyConfig)
	require.NotNil(t, mantleKeys[0].BedrockMantleKeyConfig)
	require.Equal(t, "bedrock-token", mantleKeys[0].Value.GetValue())
	require.ElementsMatch(t,
		[]string{"anthropic.claude-sonnet-4-6", "openai.gpt-5.4", "google.gemma-4-27b"},
		mantleKeys[0].Models,
	)

	runtimeKeys, err := acct.GetKeysForProvider(context.Background(), schemas.Bedrock)
	require.NoError(t, err)
	require.Len(t, runtimeKeys, 1)
	require.NotNil(t, runtimeKeys[0].BedrockKeyConfig)
	require.Equal(t, []string{"cohere.embed-english-v3"}, []string(runtimeKeys[0].Models))
}

func TestAccountOpenAICompatibleProvider(t *testing.T) {
	chat := pb.OpenAiMethod_CHAT
	cfg := &pb.AiConfig{
		Enabled: true,
		Openai: &pb.OpenAiConfig{
			Model:  lo.ToPtr("gpt-4o"),
			ApiKey: lo.ToPtr("openai-key"),
		},
		OpenaiCompatible: &pb.OpenAiConfig{
			Model:       lo.ToPtr("llama"),
			ToolModel:   lo.ToPtr("llama-tools"),
			BaseUrl:     lo.ToPtr("https://litellm.example/v1"),
			ApiKey:      lo.ToPtr("compat-key"),
			ProxyModels: []string{"deepseek"},
			Method:      &chat,
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	providers, err := acct.GetConfiguredProviders()
	require.NoError(t, err)
	require.Contains(t, providers, schemas.OpenAI)
	require.Contains(t, providers, openAICompatibleProvider)

	keys, err := acct.GetKeysForProvider(context.Background(), openAICompatibleProvider)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.Equal(t, "compat-key", keys[0].Value.Val)
	require.ElementsMatch(t, []string{"llama", "llama-tools", "deepseek"}, keys[0].Models)

	providerConfig, err := acct.GetConfigForProvider(openAICompatibleProvider)
	require.NoError(t, err)
	require.Equal(t, "https://litellm.example", providerConfig.NetworkConfig.BaseURL)
	require.True(t, providerConfig.NetworkConfig.AllowPrivateNetwork)
	require.NotNil(t, providerConfig.CustomProviderConfig)
	require.Equal(t, schemas.OpenAI, providerConfig.CustomProviderConfig.BaseProviderType)
	require.True(t, providerConfig.CustomProviderConfig.AllowedRequests.ChatCompletion)
	require.False(t, providerConfig.CustomProviderConfig.AllowedRequests.Responses)
}

func TestAccountXAIProvider(t *testing.T) {
	cfg := &pb.AiConfig{
		Enabled: true,
		Xai: &pb.OpenAiConfig{
			Model:       lo.ToPtr("grok-4.5"),
			ToolModel:   lo.ToPtr("grok-4.5"),
			BaseUrl:     lo.ToPtr("https://api.x.ai/v1"),
			ApiKey:      lo.ToPtr("xai-key"),
			ProxyModels: []string{"grok-4"},
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	providers, err := acct.GetConfiguredProviders()
	require.NoError(t, err)
	require.Contains(t, providers, schemas.XAI)

	keys, err := acct.GetKeysForProvider(context.Background(), schemas.XAI)
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.Equal(t, "xai-key", keys[0].Value.Val)
	require.ElementsMatch(t, []string{"grok-4.5", "grok-4.5", "grok-4"}, keys[0].Models)

	providerConfig, err := acct.GetConfigForProvider(schemas.XAI)
	require.NoError(t, err)
	require.Equal(t, "https://api.x.ai", providerConfig.NetworkConfig.BaseURL)
	require.Nil(t, providerConfig.CustomProviderConfig)
}

func TestAccountAnthropicBaseURL(t *testing.T) {
	cfg := &pb.AiConfig{
		Enabled: true,
		Anthropic: &pb.AnthropicConfig{
			Model:   lo.ToPtr("claude-sonnet-4-5"),
			BaseUrl: lo.ToPtr("https://anthropic-gateway.example/v1/"),
			ApiKey:  lo.ToPtr("anthropic-key"),
		},
	}
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: cfg},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	providerConfig, err := acct.GetConfigForProvider(schemas.Anthropic)
	require.NoError(t, err)
	require.Equal(t, "https://anthropic-gateway.example", providerConfig.NetworkConfig.BaseURL)
}

// Bifrost reads the provider list once at startup, so AI being disabled must not fail it and crash Nexus.
func TestGetConfiguredProviders_AIDisabled(t *testing.T) {
	acct := &Account{
		consoleClient: &mockConsoleClient{cfg: &pb.AiConfig{Enabled: false}},
		tokenCache:    tokenexchange.NewCache(),
		logger:        zap.NewNop(),
	}

	providers, err := acct.GetConfiguredProviders()
	require.NoError(t, err)
	require.Empty(t, providers)

	_, err = acct.GetKeysForProvider(context.Background(), schemas.OpenAI)
	require.ErrorContains(t, err, "AI is disabled")
}
