package args

import (
	"flag"
	"fmt"
	"net"

	"github.com/samber/lo"
	"github.com/spf13/pflag"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
	"github.com/pluralsh/plural/go/ai-proxy/internal/log"
)

const (
	envProviderToken          = "PROVIDER_TOKENS"
	envProviderServiceAccount = "PROVIDER_SERVICE_ACCOUNT"
	envProviderAWSRegion      = "PROVIDER_AWS_REGION"
	envBedrockMantleKey       = "BEDROCK_MANTLE_KEY"
	envBedrockMantleAWSRegion = "BEDROCK_MANTLE_AWS_REGION"
	envBedrockMantlePrefixes  = "BEDROCK_MANTLE_MODEL_PREFIXES"
	envMantleSigV4            = "MANTLE_SIGV4"
	envAzureOpenAIKey         = "AZURE_OPENAI_KEY"
	envAzureOpenAIEndpoint    = "AZURE_OPENAI_ENDPOINT"
	envAzureOpenAIPrefixes    = "AZURE_OPENAI_MODEL_PREFIXES"
	envAzureEmbeddingPrefixes = "AZURE_OPENAI_EMBEDDING_PREFIXES"
	envVertexServiceAccount   = "VERTEX_SERVICE_ACCOUNT"
	envVertexProject          = "VERTEX_PROJECT"
	envVertexLocation         = "VERTEX_LOCATION"
	envVertexPrefixes         = "VERTEX_MODEL_PREFIXES"
	envMaxRequestBodyBytes    = "MAX_REQUEST_BODY_BYTES"

	defaultPort                   = 8000
	defaultProvider               = api.ProviderOllama
	defaultAddress                = "0.0.0.0"
	defaultBedrockMantleAWSRegion = "us-east-1"
)

var (
	argProvider               = pflag.String("provider", defaultProvider.String(), "Provider name. Must be one of: ollama, openai, vertex. Defaults to 'ollama' type API.")
	argProviderHost           = pflag.String("provider-host", "", "Provider host address to access the API i.e. https://api.openai.com")
	argProviderTokens         = pflag.StringSlice("provider-tokens", helpers.GetPluralEnvSlice(envProviderToken, []string{}), "Provider tokens used to connect to the API if needed. Can be overridden via PLRL_PROVIDER_TOKEN env var.")
	argProviderServiceAccount = pflag.String("provider-service-account", helpers.GetPluralEnv(envProviderServiceAccount, ""), "Provider service account file used to connect to the API if needed. Can be overridden via PLRL_PROVIDER_SERVICE_ACCOUNT env var.")
	argsProviderAWSRegion     = pflag.String("provider-aws-region", helpers.GetPluralEnv(envProviderAWSRegion, ""), "Provider AWS region used to connect to BedRock API.")
	argBedrockMantleKey       = pflag.String("bedrock-mantle-key", helpers.GetPluralEnv(envBedrockMantleKey, ""), "Amazon Bedrock Mantle API key. Can be overridden via PLRL_BEDROCK_MANTLE_KEY env var.")
	argBedrockMantleAWSRegion = pflag.String("bedrock-mantle-aws-region", helpers.GetPluralEnv(envBedrockMantleAWSRegion, defaultBedrockMantleAWSRegion), "AWS region for Amazon Bedrock Mantle. Defaults to us-east-1.")
	argBedrockMantlePrefixes  = pflag.StringSlice("bedrock-mantle-model-prefixes", helpers.GetPluralEnvSlice(envBedrockMantlePrefixes, []string{"gpt-5.6", "gpt-6"}), "OpenAI model prefixes routed to Amazon Bedrock Mantle.")
	argMantleSigV4            = pflag.Bool("mantle-sigv4", helpers.GetPluralEnvBool(envMantleSigV4, false), "Use AWS SigV4 authentication from the default credentials chain for Amazon Bedrock Mantle. Can be overridden via PLRL_MANTLE_SIGV4 env var.")
	argAzureOpenAIKey         = pflag.String("azure-openai-key", helpers.GetPluralEnv(envAzureOpenAIKey, ""), "Azure OpenAI API key. Can be overridden via PLRL_AZURE_OPENAI_KEY env var.")
	argAzureOpenAIEndpoint    = pflag.String("azure-openai-endpoint", helpers.GetPluralEnv(envAzureOpenAIEndpoint, ""), "Azure OpenAI resource endpoint, for example https://example.openai.azure.com. Can be overridden via PLRL_AZURE_OPENAI_ENDPOINT env var.")
	argAzureOpenAIPrefixes    = pflag.StringSlice("azure-openai-model-prefixes", helpers.GetPluralEnvSlice(envAzureOpenAIPrefixes, []string{"gpt-5.6", "gpt-6"}), "OpenAI model prefixes routed to Azure OpenAI for chat and responses.")
	argAzureEmbeddingPrefixes = pflag.StringSlice("azure-openai-embedding-prefixes", helpers.GetPluralEnvSlice(envAzureEmbeddingPrefixes, []string{"text-embedding-3"}), "Embedding model prefixes routed to Azure OpenAI.")
	argVertexServiceAccount   = pflag.String("vertex-service-account", helpers.GetPluralEnv(envVertexServiceAccount, ""), "GCP service account JSON used to authenticate to Vertex AI. Can be overridden via PLRL_VERTEX_SERVICE_ACCOUNT env var.")
	argVertexProject          = pflag.String("vertex-project", helpers.GetPluralEnv(envVertexProject, ""), "GCP project id for Vertex AI. Can be overridden via PLRL_VERTEX_PROJECT env var.")
	argVertexLocation         = pflag.String("vertex-location", helpers.GetPluralEnv(envVertexLocation, ""), "Vertex AI location. Use global for the global endpoint. Can be overridden via PLRL_VERTEX_LOCATION env var.")
	argVertexPrefixes         = pflag.StringSlice("vertex-model-prefixes", helpers.GetPluralEnvSlice(envVertexPrefixes, []string{"gemini-3"}), "Model prefixes routed to Vertex AI chat completions.")
	argMaxRequestBodyBytes    = pflag.Int64("max-request-body-bytes", helpers.GetPluralEnvInt64(envMaxRequestBodyBytes, api.DefaultMaxRequestBodyBytes), "Maximum request body size, in bytes, buffered to choose an upstream. Larger requests are rejected. Can be overridden via PLRL_MAX_REQUEST_BODY_BYTES.")
	argPort                   = pflag.Int("port", defaultPort, "The port to listen on. Defaults to port 8000.")
	argAddress                = pflag.IP("address", net.ParseIP(defaultAddress), "The IP address to serve on. Defaults to 0.0.0.0 (all interfaces).")
)

func init() {
	// Init klog
	fs := flag.NewFlagSet("", flag.PanicOnError)
	klog.InitFlags(fs)

	// Default log level to 1
	_ = fs.Set("v", lo.ToPtr(log.LogLevelDefault).String())

	pflag.CommandLine.AddGoFlagSet(fs)
	pflag.Parse()
}

func Provider() api.Provider {
	provider, err := api.ToProvider(*argProvider)
	if err != nil {
		klog.ErrorS(
			err,
			"Failed to parse '--provider' argument. Using default provider.",
			"provider",
			*argProvider,
			"default",
			defaultProvider,
		)

		return defaultProvider
	}

	return provider
}

func ProviderHost() string {
	if Provider() == api.ProviderBedrock {
		return ""
	}

	if len(*argProviderHost) == 0 {
		panic(fmt.Errorf("provider host is required"))
	}

	return *argProviderHost
}

func ProviderServiceAccount() string {
	if argProviderServiceAccount != nil && len(*argProviderServiceAccount) > 0 && Provider() == api.ProviderVertex {
		return *argProviderServiceAccount
	}
	return ""
}

func ProviderAwsRegion() string {
	if argsProviderAWSRegion != nil && len(*argsProviderAWSRegion) > 0 && Provider() == api.ProviderBedrock {
		return *argsProviderAWSRegion
	}
	return ""
}

func ProviderTokens() []string {
	if argProviderTokens != nil && len(*argProviderTokens) > 0 && Provider() == api.ProviderOpenAI {
		return *argProviderTokens
	}

	return []string{}
}

func BedrockMantleKey() string {
	if argBedrockMantleKey == nil {
		return ""
	}

	return *argBedrockMantleKey
}

func BedrockMantleAWSRegion() string {
	if argBedrockMantleAWSRegion == nil {
		return defaultBedrockMantleAWSRegion
	}

	return *argBedrockMantleAWSRegion
}

func BedrockMantleModelPrefixes() []string {
	if argBedrockMantlePrefixes == nil {
		return nil
	}

	return *argBedrockMantlePrefixes
}

func MantleSigV4() bool {
	return argMantleSigV4 != nil && *argMantleSigV4
}

func AzureOpenAIKey() string {
	if argAzureOpenAIKey == nil {
		return ""
	}
	return *argAzureOpenAIKey
}

func AzureOpenAIEndpoint() string {
	if argAzureOpenAIEndpoint == nil {
		return ""
	}
	return *argAzureOpenAIEndpoint
}

func AzureOpenAIModelPrefixes() []string {
	if argAzureOpenAIPrefixes == nil {
		return nil
	}
	return *argAzureOpenAIPrefixes
}

func AzureOpenAIEmbeddingPrefixes() []string {
	if argAzureEmbeddingPrefixes == nil {
		return nil
	}
	return *argAzureEmbeddingPrefixes
}

func VertexServiceAccount() string {
	if argVertexServiceAccount == nil {
		return ""
	}
	return *argVertexServiceAccount
}

func VertexProject() string {
	if argVertexProject == nil {
		return ""
	}
	return *argVertexProject
}

func VertexLocation() string {
	if argVertexLocation == nil {
		return ""
	}
	return *argVertexLocation
}

func VertexModelPrefixes() []string {
	if argVertexPrefixes == nil {
		return nil
	}
	return *argVertexPrefixes
}

func Overlays() api.Overlays {
	return api.Overlays{
		Mantle: api.MantleConfig{
			APIKey:        BedrockMantleKey(),
			AWSRegion:     BedrockMantleAWSRegion(),
			ModelPrefixes: BedrockMantleModelPrefixes(),
			SigV4:         MantleSigV4(),
		},
		Azure: api.AzureConfig{
			APIKey:            AzureOpenAIKey(),
			Endpoint:          AzureOpenAIEndpoint(),
			ModelPrefixes:     AzureOpenAIModelPrefixes(),
			EmbeddingPrefixes: AzureOpenAIEmbeddingPrefixes(),
		},
		Vertex: api.VertexConfig{
			ServiceAccountJSON: VertexServiceAccount(),
			Project:            VertexProject(),
			Location:           VertexLocation(),
			ModelPrefixes:      VertexModelPrefixes(),
		},
		MaxRequestBodyBytes: MaxRequestBodyBytes(),
	}
}

func MaxRequestBodyBytes() int64 {
	if argMaxRequestBodyBytes == nil || *argMaxRequestBodyBytes <= 0 {
		return api.DefaultMaxRequestBodyBytes
	}
	return *argMaxRequestBodyBytes
}

func Address() string {
	if argAddress == nil {
		klog.ErrorS(
			fmt.Errorf("could not parse address"),
			"Failed to parse '--address' argument. Using default address.",
			"address",
			*argAddress,
			"default",
			defaultAddress,
		)

		return fmt.Sprintf("%s:%d", defaultAddress, *argPort)
	}

	return fmt.Sprintf("%s:%d", *argAddress, *argPort)
}

func OpenAICompatible() bool {
	return Provider() == api.ProviderOpenAI || Provider() == api.ProviderBedrock || Provider() == api.ProviderOllama
}
