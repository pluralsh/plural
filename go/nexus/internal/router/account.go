package router

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/pluralsh/plural/go/nexus/internal/console"
	"github.com/pluralsh/plural/go/nexus/internal/log"
	pb "github.com/pluralsh/plural/go/nexus/internal/proto"
	"github.com/pluralsh/plural/go/nexus/internal/tokenexchange"
	"go.uber.org/zap"
)

type NexusAccount interface {
	schemas.Account

	// EmbeddingsModelGetter provides the functionality
	// to retrieve embedding models by provider.
	EmbeddingsModelGetter
}

type EmbeddingsModelGetter interface {
	EmbeddingModelByProvider(ctx context.Context, provider schemas.ModelProvider) (string, error)
}

// Account implements the Bifrost account interface using Console configuration
type Account struct {
	consoleClient console.Client
	tokenCache    *tokenexchange.Cache
	logger        *zap.Logger
}

// NewAccount creates a new account store that bridges Console and Bifrost.
// tokenCache performs OAuth2 client-credentials exchanges for OpenAI (see tokenexchange package);
// if nil, a process-wide cache backed by http.DefaultClient is used.
func NewAccount(consoleClient console.Client, tokenCache *tokenexchange.Cache) NexusAccount {
	if tokenCache == nil {
		tokenCache = tokenexchange.NewCache()
	}
	return &Account{
		consoleClient: consoleClient,
		tokenCache:    tokenCache,
		logger:        log.Logger().With(zap.String("component", "account")),
	}
}

func (in *Account) EmbeddingModelByProvider(ctx context.Context, provider schemas.ModelProvider) (string, error) {
	aiConfig, err := in.consoleClient.GetAiConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to get AI config: %w", err)
	}

	if !aiConfig.GetEnabled() {
		return "", fmt.Errorf("AI is disabled in Console")
	}

	switch provider {
	case schemas.OpenAI:
		if cfg := aiConfig.GetOpenai(); cfg != nil && cfg.GetEmbeddingModel() != "" {
			return cfg.GetEmbeddingModel(), nil
		}
	case openAICompatibleProvider:
		if cfg := aiConfig.GetOpenaiCompatible(); cfg != nil && cfg.GetEmbeddingModel() != "" {
			return cfg.GetEmbeddingModel(), nil
		}
	case schemas.Vertex:
		if cfg := aiConfig.GetVertexAi(); cfg != nil && cfg.GetEmbeddingModel() != "" {
			return cfg.GetEmbeddingModel(), nil
		}
	case schemas.Bedrock:
		if cfg := aiConfig.GetBedrock(); cfg != nil && cfg.GetEmbeddingModelId() != "" {
			return cfg.GetEmbeddingModelId(), nil
		}
	case schemas.Azure:
		if cfg := aiConfig.GetAzure(); cfg != nil && cfg.GetEmbeddingModel() != "" {
			return cfg.GetEmbeddingModel(), nil
		}
	}

	return "", nil
}

// GetConfiguredProviders returns the list of configured providers from Console
func (in *Account) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	aiConfig, err := in.consoleClient.GetAiConfig(context.Background())
	if err != nil {
		return nil, fmt.Errorf("failed to get AI config: %w", err)
	}

	// Bifrost calls this once at startup and creates provider queues lazily per request, so an error here would
	// crash Nexus until AI is configured. Requests made while AI is disabled still fail in GetKeysForProvider.
	if !aiConfig.GetEnabled() {
		return nil, nil
	}

	var providers []schemas.ModelProvider

	if cfg := aiConfig.GetOpenai(); cfg != nil {
		providers = append(providers, schemas.OpenAI)
	}

	if cfg := aiConfig.GetOpenaiCompatible(); cfg != nil {
		providers = append(providers, openAICompatibleProvider)
	}

	if cfg := aiConfig.GetXai(); cfg != nil {
		providers = append(providers, schemas.XAI)
	}

	if cfg := aiConfig.GetAnthropic(); cfg != nil {
		providers = append(providers, schemas.Anthropic)
	}

	if cfg := aiConfig.GetVertexAi(); cfg != nil {
		providers = append(providers, schemas.Vertex)
	}

	if cfg := aiConfig.GetBedrock(); cfg != nil {
		provider := bedrockProvider(cfg)
		providers = append(providers, provider)

		// Bedrock Mantle does not expose embeddings. Keep the runtime provider configured
		// for the embedding model, matching ReqLLM's runtime-only embedding behavior.
		if provider == schemas.BedrockMantle && cfg.GetEmbeddingModelId() != "" {
			providers = append(providers, schemas.Bedrock)
		}
	}

	if cfg := aiConfig.GetAzure(); cfg != nil {
		providers = append(providers, schemas.Azure)
	}

	if len(providers) == 0 {
		return nil, fmt.Errorf("no AI providers configured")
	}

	in.logger.Debug("configured providers retrieved", zap.Int("count", len(providers)))
	return providers, nil
}

// GetConfigForProvider returns the configuration for a specific provider
func (in *Account) GetConfigForProvider(provider schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	aiConfig, err := in.consoleClient.GetAiConfig(context.Background())
	if err != nil {
		return nil, fmt.Errorf("failed to get AI config: %w", err)
	}

	config := &schemas.ProviderConfig{
		NetworkConfig:            schemas.DefaultNetworkConfig,
		ConcurrencyAndBufferSize: schemas.DefaultConcurrencyAndBufferSize,
	}
	config.NetworkConfig.DefaultRequestTimeoutInSeconds = 300 // 5 minutes
	config.NetworkConfig.AllowPrivateNetwork = true

	switch provider {
	case schemas.OpenAI:
		if cfg := aiConfig.GetOpenai(); cfg != nil {
			if cfg.GetBaseUrl() != "" {
				config.NetworkConfig.BaseURL = bifrostNetworkBaseURL(cfg.GetBaseUrl())
			}
			if allowed := openAIAllowedRequests(cfg); allowed != nil {
				config.CustomProviderConfig = &schemas.CustomProviderConfig{
					BaseProviderType: schemas.OpenAI,
					AllowedRequests:  allowed,
				}
			}
		}

	case openAICompatibleProvider:
		if cfg := aiConfig.GetOpenaiCompatible(); cfg != nil {
			if cfg.GetBaseUrl() != "" {
				config.NetworkConfig.BaseURL = bifrostNetworkBaseURL(cfg.GetBaseUrl())
			}
			config.CustomProviderConfig = &schemas.CustomProviderConfig{
				BaseProviderType: schemas.OpenAI,
				AllowedRequests:  openAIAllowedRequests(cfg),
			}
		}

	case schemas.XAI:
		if cfg := aiConfig.GetXai(); cfg != nil && cfg.GetBaseUrl() != "" {
			config.NetworkConfig.BaseURL = bifrostNetworkBaseURL(cfg.GetBaseUrl())
		}

	case schemas.Anthropic:
		if cfg := aiConfig.GetAnthropic(); cfg != nil && cfg.GetBaseUrl() != "" {
			config.NetworkConfig.BaseURL = bifrostNetworkBaseURL(cfg.GetBaseUrl())
		}

	case schemas.Vertex:
		// Vertex uses project/location + auth in keys; no base URL override required.

	case schemas.Bedrock, schemas.BedrockMantle:
		// Bedrock uses AWS region + credentials in keys; no base URL override required.

	case schemas.Azure:
		// Azure uses endpoint + token in keys; no base URL override required.
	}

	// Bifrost calls GetConfigForProvider when it initializes each provider.
	// Its provider constructors consume ProxyConfig to install the proxy dialer
	// on the model API client, so this is the Nexus-to-Bifrost wiring point.
	if proxy := proxyForProvider(aiConfig, provider); proxy != nil &&
		proxy.GetUrl() != "" &&
		proxyEnabled(proxy) &&
		!proxyBypassed(config.NetworkConfig.BaseURL, proxy.GetNoProxy()) {
		config.ProxyConfig = &schemas.ProxyConfig{
			Type: schemas.HTTPProxy,
			URL:  schemas.NewSecretVar(proxy.GetUrl()),
		}
	}

	return config, nil
}

func proxyForProvider(aiConfig *pb.AiConfig, provider schemas.ModelProvider) *pb.HttpProxyConfig {
	switch provider {
	case schemas.OpenAI:
		return aiConfig.GetOpenai().GetProxy()
	case openAICompatibleProvider:
		return aiConfig.GetOpenaiCompatible().GetProxy()
	case schemas.XAI:
		return aiConfig.GetXai().GetProxy()
	case schemas.Anthropic:
		return aiConfig.GetAnthropic().GetProxy()
	case schemas.Vertex:
		return aiConfig.GetVertexAi().GetProxy()
	case schemas.Bedrock, schemas.BedrockMantle:
		return aiConfig.GetBedrock().GetProxy()
	case schemas.Azure:
		return aiConfig.GetAzure().GetProxy()
	default:
		return nil
	}
}

func proxyEnabled(proxy *pb.HttpProxyConfig) bool {
	return proxy != nil && (proxy.Enabled == nil || proxy.GetEnabled())
}

func proxyBypassed(target, noProxy string) bool {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	for entry := range strings.SplitSeq(noProxy, ",") {
		entry = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entry)), ".")
		if entry != "" && (host == entry || strings.HasSuffix(host, "."+entry)) {
			return true
		}
	}
	return false
}

func bedrockProvider(config *pb.BedrockConfig) schemas.ModelProvider {
	if config != nil && config.GetEndpoint() == pb.BedrockEndpoint_MANTLE {
		return schemas.BedrockMantle
	}

	return schemas.Bedrock
}
