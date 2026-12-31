package usage

import (
	"net/http"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/pluralsh/plural/go/nexus/internal/console"
)

const cutoffPluginName = "plural-billing-cutoff"

// CutoffPlugin refuses llm calls with a 402 while Console reports Plural has cut off this
// console's ai usage, but only for the providers spending Plural's tokens.  The auth middleware
// can't do this itself, since the provider serving a request is only known here, per attempt, so
// fallbacks to a provider using the customer's own credentials still go through.
type CutoffPlugin struct{}

var _ schemas.LLMPlugin = (*CutoffPlugin)(nil)

// NewCutoffPlugin creates the bifrost plugin enforcing per-provider billing cutoffs
func NewCutoffPlugin() *CutoffPlugin {
	return &CutoffPlugin{}
}

func (p *CutoffPlugin) GetName() string {
	return cutoffPluginName
}

func (p *CutoffPlugin) Cleanup() error {
	return nil
}

func (p *CutoffPlugin) PreRequestHook(_ *schemas.BifrostContext, _ *schemas.BifrostRequest) error {
	return nil
}

func (p *CutoffPlugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	if ctx == nil || req == nil {
		return req, nil, nil
	}

	paymentRequired := console.PaymentRequiredFrom(ctx)
	if paymentRequired == nil {
		return req, nil, nil
	}

	provider, _, _ := req.GetRequestFields()
	if !paymentRequired.Blocks(string(provider)) {
		return req, nil, nil
	}

	status := http.StatusPaymentRequired
	allowFallbacks := true
	return req, &schemas.LLMPluginShortCircuit{Error: &schemas.BifrostError{
		IsBifrostError: true,
		StatusCode:     &status,
		Error:          &schemas.ErrorField{Message: paymentRequired.Reason},
		AllowFallbacks: &allowFallbacks,
	}}, nil
}

func (p *CutoffPlugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}
