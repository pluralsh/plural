package proxy

import (
	"fmt"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
	"github.com/pluralsh/plural/go/ai-proxy/proxy/bedrock"
	"github.com/pluralsh/plural/go/ai-proxy/proxy/ollama"
	"github.com/pluralsh/plural/go/ai-proxy/proxy/openai"
	"github.com/pluralsh/plural/go/ai-proxy/proxy/provider"
)

func NewOllamaTranslationProxy(p api.Provider, host, serviceAccount string, tokenRotator *helpers.RoundRobinTokenRotator) (api.TranslationProxy, error) {
	switch p {
	case api.ProviderOllama:
		return provider.NewOllamaProxy(host)
	case api.ProviderOpenAI:
		return provider.NewOpenAIProxy(host, tokenRotator)
	case api.ProviderVertex:
		return provider.NewVertexProxy(host, serviceAccount)
	case api.ProviderAnthropic:
		return nil, fmt.Errorf("unsupported provider: %s", p)
	}

	return nil, fmt.Errorf("invalid provider: %s", p)
}

func NewOpenAIProxy(p api.Provider, host, region string, tokenRotator *helpers.RoundRobinTokenRotator, overlays api.Overlays) (api.OpenAIProxy, error) {
	switch p {
	case api.ProviderOpenAI:
		return openai.NewOpenAIProxy(host, tokenRotator, overlays)
	case api.ProviderBedrock:
		return bedrock.NewBedrockProxy(region)
	case api.ProviderOllama:
		return ollama.NewOllamaProxy(host)
	}
	return nil, fmt.Errorf("invalid provider: %s", p)
}

func NewOpenAIEmbeddingsProxy(p api.Provider, host, region string, tokenRotator *helpers.RoundRobinTokenRotator, overlays api.Overlays) (api.OpenAIProxy, error) {
	switch p {
	case api.ProviderOpenAI:
		return openai.NewOpenAIEmbeddingsProxy(host, tokenRotator, overlays)
	case api.ProviderBedrock:
		return bedrock.NewBedrockEmbeddingsProxy(region)
	case api.ProviderOllama:
		return ollama.NewOllamaEmbeddingsProxy(host)
	}
	return nil, fmt.Errorf("invalid provider: %s", p)
}

// NewOpenAIAudioProxy returns a reverse proxy for OpenAI Audio (Whisper) endpoints.
// Only api.ProviderOpenAI is supported; other providers return an error.
func NewOpenAIAudioProxy(p api.Provider, host, _ string, tokenRotator *helpers.RoundRobinTokenRotator) (api.OpenAIProxy, error) {
	switch p {
	case api.ProviderOpenAI:
		return openai.NewOpenAIAudioProxy(host, tokenRotator)
	default:
		return nil, fmt.Errorf("audio endpoints are only supported for provider %s", api.ProviderOpenAI)
	}
}
