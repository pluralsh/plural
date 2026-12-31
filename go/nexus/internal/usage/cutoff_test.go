package usage

import (
	"context"
	"net/http"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural/go/nexus/internal/console"
)

func chatRequest(provider schemas.ModelProvider) *schemas.BifrostRequest {
	return &schemas.BifrostRequest{
		RequestType: schemas.ChatCompletionRequest,
		ChatRequest: &schemas.BifrostChatRequest{Provider: provider, Model: "some-model"},
	}
}

func cutoffContext(providers ...string) *schemas.BifrostContext {
	ctx := console.WithPaymentRequired(context.Background(), &console.PaymentRequiredError{
		Reason:    "enable billing to continue using ai",
		Providers: providers,
	})
	return schemas.NewBifrostContext(ctx, schemas.NoDeadline)
}

func TestCutoffPlugin_RefusesCutOffProviders(t *testing.T) {
	plugin := NewCutoffPlugin()

	_, shortCircuit, err := plugin.PreLLMHook(cutoffContext("openai"), chatRequest(schemas.OpenAI))
	require.NoError(t, err)
	require.NotNil(t, shortCircuit)
	require.NotNil(t, shortCircuit.Error)
	assert.Equal(t, http.StatusPaymentRequired, *shortCircuit.Error.StatusCode)
	assert.Equal(t, "enable billing to continue using ai", shortCircuit.Error.Error.Message)
	assert.True(t, *shortCircuit.Error.AllowFallbacks, "fallbacks to the customer's own providers may still serve it")
}

func TestCutoffPlugin_AllowsOwnKeyProviders(t *testing.T) {
	plugin := NewCutoffPlugin()

	_, shortCircuit, err := plugin.PreLLMHook(cutoffContext("openai"), chatRequest(schemas.Anthropic))
	require.NoError(t, err)
	assert.Nil(t, shortCircuit)
}

func TestCutoffPlugin_AllowsWithoutCutoff(t *testing.T) {
	plugin := NewCutoffPlugin()
	ctx := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)

	_, shortCircuit, err := plugin.PreLLMHook(ctx, chatRequest(schemas.OpenAI))
	require.NoError(t, err)
	assert.Nil(t, shortCircuit)
}
