package router

import (
	"context"
	"fmt"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	pb "github.com/pluralsh/plural/go/nexus/internal/proto"
	"github.com/samber/lo"
	"go.uber.org/zap"
)

// GetKeysForProvider returns the API keys for a specific provider
func (in *Account) GetKeysForProvider(ctx context.Context, provider schemas.ModelProvider) ([]schemas.Key, error) {
	aiConfig, err := in.consoleClient.GetAiConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get AI config: %w", err)
	}

	if !aiConfig.GetEnabled() {
		return nil, fmt.Errorf("AI is disabled in Console")
	}

	switch provider {
	case schemas.OpenAI:
		return in.handleOpenAIKeys(ctx, aiConfig.GetOpenai())
	case openAICompatibleProvider:
		return in.handleOpenAIKeys(ctx, aiConfig.GetOpenaiCompatible())
	case schemas.XAI:
		return in.handleOpenAIKeys(ctx, aiConfig.GetXai())
	case schemas.Anthropic:
		return in.handleAnthropicKeys(aiConfig.GetAnthropic())
	case schemas.Vertex:
		return in.handleVertexKeys(aiConfig.GetVertexAi())
	case schemas.Bedrock:
		return in.handleBedrockKeys(aiConfig.GetBedrock(), schemas.Bedrock)
	case schemas.BedrockMantle:
		return in.handleBedrockKeys(aiConfig.GetBedrock(), schemas.BedrockMantle)
	case schemas.Azure:
		return in.handleAzureKeys(aiConfig.GetAzure())
	default:
		return nil, fmt.Errorf("unsupported provider: %s", provider)
	}
}

func (in *Account) handleOpenAIKeys(ctx context.Context, config *pb.OpenAiConfig) ([]schemas.Key, error) {
	if config == nil {
		return nil, fmt.Errorf("openai not configured")
	}

	in.logger.Debug("OpenAI configuration",
		zap.String("model", config.GetModel()),
		zap.String("tool_model", config.GetToolModel()),
		zap.String("embedding_model", config.GetEmbeddingModel()),
	)

	apiKey, err := in.openAIAPIKey(ctx, config)
	if err != nil {
		return nil, err
	}

	return []schemas.Key{
		{
			Value: schemas.SecretVar{
				Val: apiKey,
			},
			Models: in.filterModels(append(
				[]string{config.GetModel(), config.GetToolModel(), config.GetEmbeddingModel(), config.GetDecisionModel()},
				config.GetProxyModels()...,
			)),
			UseForBatchAPI: lo.ToPtr(true),
			Weight:         1.0,
		},
	}, nil
}

// openAIAPIKey returns the bearer credential for OpenAI: either a cached OAuth2 client-credentials
// token (when tokenExchange is enabled in the Console gRPC schema), the static apiKey, or empty when
// requests are authenticated by an upstream internal proxy (e.g. Plural Cloud) instead.
func (in *Account) openAIAPIKey(ctx context.Context, config *pb.OpenAiConfig) (string, error) {
	tx := config.GetTokenExchange()
	if tx != nil && tx.GetEnabled() {
		tokenURL := tx.GetTokenUrl()
		clientID := tx.GetClientId()
		clientSecret := tx.GetClientSecret()
		if tokenURL == "" || clientID == "" || clientSecret == "" {
			return "", fmt.Errorf("openai tokenExchange enabled but tokenUrl, clientId, and clientSecret must all be set")
		}
		return in.tokenCache.AccessToken(ctx, tokenURL, clientID, clientSecret)
	}
	return config.GetApiKey(), nil
}

func (in *Account) handleAnthropicKeys(config *pb.AnthropicConfig) ([]schemas.Key, error) {
	if config == nil {
		return nil, fmt.Errorf("anthropic not configured")
	}

	in.logger.Debug("Anthropic configuration",
		zap.String("model", config.GetModel()),
		zap.String("tool_model", config.GetToolModel()),
	)

	return []schemas.Key{
		{
			Value: schemas.SecretVar{
				Val: config.GetApiKey(),
			},
			Models: in.filterModels(append(
				[]string{config.GetModel(), config.GetToolModel(), config.GetDecisionModel()},
				config.GetProxyModels()...,
			)),
			UseForBatchAPI: lo.ToPtr(true),
			Weight:         1.0,
		},
	}, nil
}

func (in *Account) handleVertexKeys(config *pb.VertexAiConfig) ([]schemas.Key, error) {
	if config == nil {
		return nil, fmt.Errorf("vertex not configured")
	}

	in.logger.Debug("Vertex AI configuration",
		zap.String("model", config.GetModel()),
		zap.String("tool_model", config.GetToolModel()),
		zap.String("embedding_model", config.GetEmbeddingModel()),
	)

	return []schemas.Key{
		{
			Models: in.filterModels(append([]string{
				config.GetModel(),
				config.GetToolModel(),
				config.GetEmbeddingModel(),
				config.GetDecisionModel(),
			}, config.GetProxyModels()...)),
			VertexKeyConfig: &schemas.VertexKeyConfig{
				ProjectID: schemas.SecretVar{
					Val: config.GetProject(),
				},
				Region: schemas.SecretVar{
					Val: config.GetLocation(),
				},
				AuthCredentials: schemas.SecretVar{
					Val: config.GetServiceAccountJson(),
				},
			},
			UseForBatchAPI: lo.ToPtr(true),
			Weight:         1.0,
		},
	}, nil
}

func (in *Account) handleBedrockKeys(config *pb.BedrockConfig, provider schemas.ModelProvider) ([]schemas.Key, error) {
	if config == nil {
		return nil, fmt.Errorf("bedrock not configured")
	}
	if provider == schemas.BedrockMantle && bedrockProvider(config) != schemas.BedrockMantle {
		return nil, fmt.Errorf("bedrock mantle not configured")
	}

	in.logger.Debug("Bedrock configuration",
		zap.String("endpoint", string(provider)),
		zap.String("model", config.GetModelId()),
		zap.String("tool_model", config.GetToolModelId()),
		zap.String("embedding_model", config.GetEmbeddingModelId()),
	)

	key := schemas.Key{
		Value:          schemas.SecretVar{Val: config.GetAccessToken()},
		Models:         in.bedrockModels(config, provider),
		UseForBatchAPI: lo.ToPtr(provider == schemas.Bedrock),
		Weight:         1.0,
	}

	accessKey := schemas.SecretVar{Val: config.GetAwsAccessKeyId()}
	secretKey := schemas.SecretVar{Val: config.GetAwsSecretAccessKey()}
	region := &schemas.SecretVar{Val: config.GetRegion()}

	if provider == schemas.BedrockMantle {
		key.BedrockMantleKeyConfig = &schemas.BedrockMantleKeyConfig{
			AccessKey: accessKey,
			SecretKey: secretKey,
			Region:    region,
		}
	} else {
		if bedrockProvider(config) == schemas.BedrockMantle {
			key.Aliases = in.bedrockEmbeddingDeployments(config)
		} else {
			key.Aliases = in.bedrockDeployments(config)
		}
		key.BedrockKeyConfig = &schemas.BedrockKeyConfig{
			AccessKey: accessKey,
			SecretKey: secretKey,
			Region:    region,
		}
	}

	return []schemas.Key{
		key,
	}, nil
}

func (in *Account) bedrockModels(config *pb.BedrockConfig, provider schemas.ModelProvider) []string {
	if provider == schemas.BedrockMantle {
		return in.filterModels(append(config.GetProxyModels(), config.GetModelId(), config.GetToolModelId(), config.GetDecisionModelId()))
	}

	if bedrockProvider(config) == schemas.BedrockMantle {
		return in.filterModels([]string{config.GetEmbeddingModelId()})
	}

	return in.toBedrockModels(config)
}

func (in *Account) bedrockEmbeddingDeployments(config *pb.BedrockConfig) schemas.KeyAliases {
	aliases := make(schemas.KeyAliases)
	if modelID := config.GetEmbeddingModelId(); modelID != "" {
		inferenceProfileID, model := in.parseModelID(modelID)
		aliases[model] = schemas.AliasConfig{ModelID: inferenceProfileID}
	}
	in.applyBedrockModelSettings(aliases, config.GetModelSettings())
	return aliases
}

// toBedrockModels returns client-facing model IDs registered on the Bifrost key.
// Configured values may be foundation model IDs (e.g. anthropic.claude-3-5-sonnet-20241022-v2:0)
// or cross-region inference profile IDs prefixed by a geography (e.g.
// us.anthropic.claude-3-5-sonnet-20241022-v2:0, global.anthropic.claude-haiku-4-5-20251001-v1:0).
// For profile IDs, both the profile ID and the bare model ID (provider.model) are registered for clients:
//
// Inference Profile ID: global.anthropic.claude-haiku-4-5-20251001-v1:0
// Model ID: anthropic.claude-haiku-4-5-20251001-v1:0
func (in *Account) toBedrockModels(config *pb.BedrockConfig) []string {
	result := make([]string, 0)
	models := append(config.GetProxyModels(), config.GetModelId(), config.GetToolModelId(), config.GetEmbeddingModelId(), config.GetDecisionModelId())
	for _, modelID := range models {
		if len(modelID) == 0 {
			continue
		}

		// clients may name a profile by its full ID too, which Bedrock takes as-is
		profileID, model := in.parseModelID(modelID)
		result = append(result, model, profileID)
	}

	return lo.Uniq(result)
}

// toBedrockDeployments returns Bifrost aliases (client model ID -> inference profile ID).
// Prefer regional-prefixed profile IDs in modelId/proxyModels; explicit deployments in Console
// config are only needed for overrides (logical names, application profile resource suffixes, etc.).
// 3-part profile IDs in modelId/proxyModels are auto-mapped, e.g.:
//
// Inference Profile ID: global.anthropic.claude-haiku-4-5-20251001-v1:0
// Model ID: anthropic.claude-haiku-4-5-20251001-v1:0
func (in *Account) bedrockDeployments(config *pb.BedrockConfig) schemas.KeyAliases {
	deployments := in.toKeyAliases(config.GetDeployments())
	models := append(config.GetProxyModels(), config.GetModelId(), config.GetToolModelId(), config.GetEmbeddingModelId(), config.GetDecisionModelId())

	// Augment configured deployments with provided profiles ids.
	for _, modelID := range models {
		if len(modelID) == 0 {
			continue
		}

		inferenceProfileID, model := in.parseModelID(modelID)
		deployments[model] = schemas.AliasConfig{ModelID: inferenceProfileID}
	}

	in.applyBedrockModelSettings(deployments, config.GetModelSettings())
	return deployments
}

func (in *Account) applyBedrockModelSettings(aliases schemas.KeyAliases, settings []*pb.BedrockModelSettings) {
	for _, modelSettings := range settings {
		modelID := modelSettings.GetModelId()
		inferenceProfileARN := modelSettings.GetInferenceProfileArn()
		if modelID == "" || inferenceProfileARN == "" {
			continue
		}

		// Bifrost builds the Bedrock model identifier by joining
		// InferenceProfileARN and ModelID before URL-encoding it. Console stores
		// the full application inference profile ARN, so split off its resource
		// ID to avoid appending the foundation model ID to an already-complete
		// ARN (for example, .../profile-id/anthropic.claude-*).
		profileARN, profileID, ok := splitBedrockInferenceProfileARN(inferenceProfileARN)
		if !ok {
			profileARN, profileID = inferenceProfileARN, modelID
		}
		arn := schemas.SecretVar{Val: profileARN}
		aliases[modelID] = schemas.AliasConfig{
			ModelID:   profileID,
			ModelName: lo.ToPtr(modelID),
			BedrockAliasCfg: &schemas.BedrockAliasCfg{
				InferenceProfileARN: &arn,
			},
		}
	}
}

func splitBedrockInferenceProfileARN(arn string) (prefix, resourceID string, ok bool) {
	if separator := strings.LastIndexByte(arn, '/'); strings.HasPrefix(arn, "arn:") && separator > 0 && separator < len(arn)-1 {
		return arn[:separator], arn[separator+1:], true
	}

	// Preserve the previous shape for malformed or prefix-only values. The
	// Console schema validates presence, while Bedrock remains responsible for
	// validating the identifier itself.
	return "", "", false
}

func (in *Account) parseModelID(modelID string) (inferenceProfileID string, model string) {
	if len(modelID) == 0 {
		return "", ""
	}

	return modelID, bedrockModelName(modelID)
}

func (in *Account) handleAzureKeys(config *pb.AzureOpenAiConfig) ([]schemas.Key, error) {
	if config == nil {
		return nil, fmt.Errorf("azure not configured")
	}

	in.logger.Debug("Azure configuration",
		zap.String("model", config.GetModel()),
		zap.String("tool_model", config.GetToolModel()),
		zap.String("embedding_model", config.GetEmbeddingModel()),
	)

	return []schemas.Key{
		{
			Models: in.filterModels(append([]string{
				config.GetModel(),
				config.GetToolModel(),
				config.GetEmbeddingModel(),
				config.GetDecisionModel(),
			}, config.GetProxyModels()...)),
			Aliases: in.toKeyAliases(config.GetDeployments()),
			Value: schemas.SecretVar{
				Val: config.GetAccessToken(),
			},
			AzureKeyConfig: &schemas.AzureKeyConfig{
				Endpoint: schemas.SecretVar{
					// We need to remove the suffix since console deployment settings enforce it currently.
					Val: strings.TrimSuffix(config.GetEndpoint(), "/openai/deployments"),
				},
			},
			UseForBatchAPI: lo.ToPtr(true),
			Weight:         1.0,
		},
	}, nil
}

func (in *Account) filterModels(models []string) []string {
	return lo.Filter(models, func(model string, _ int) bool {
		return model != ""
	})
}

func (in *Account) toKeyAliases(deployments map[string]string) schemas.KeyAliases {
	result := make(schemas.KeyAliases)

	for model, deployment := range deployments {
		if len(model) > 0 && len(deployment) > 0 {
			result[model] = schemas.AliasConfig{ModelID: deployment}
		}
	}

	return result
}
