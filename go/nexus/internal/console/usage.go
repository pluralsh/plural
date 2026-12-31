package console

import (
	"context"
	"slices"

	pb "github.com/pluralsh/plural/go/nexus/internal/proto"
)

// UsageReporter reports llm token usage to Console, which bills it when this is a Plural Cloud
// instance still routed through Plural's ai proxy.  The id identifies the report: resending a
// report with the same id is safe, as Console ignores ids it has already recorded.
type UsageReporter interface {
	MeterAiUsage(ctx context.Context, id string, usages []*pb.AiUsage) error
}

// PaymentRequiredError is returned by ProxyAuthentication when the token is valid but Console has
// blocked ai usage until billing is enabled, eg a Plural Cloud trial that exhausted its usage.
//
// When Providers is set, only requests those providers would serve (the ones spending Plural's
// tokens) are refused, so requests using the customer's own credentials keep working.  Otherwise
// the token is refused outright.
type PaymentRequiredError struct {
	Reason    string
	Providers []string
}

func (e *PaymentRequiredError) Error() string {
	return e.Reason
}

// PerProvider reports whether the cutoff only applies to some providers, rather than the whole token
func (e *PaymentRequiredError) PerProvider() bool {
	return len(e.Providers) > 0
}

// Blocks reports whether a request served by the given (bifrost-named) provider must be refused
func (e *PaymentRequiredError) Blocks(provider string) bool {
	return !e.PerProvider() || slices.Contains(e.Providers, provider)
}

type paymentRequiredKey struct{}

// WithPaymentRequired records a per-provider cutoff on a request's context, for enforcement once
// the provider serving the request is known
func WithPaymentRequired(ctx context.Context, err *PaymentRequiredError) context.Context {
	return context.WithValue(ctx, paymentRequiredKey{}, err)
}

// PaymentRequiredFrom returns the cutoff recorded on a request's context, if any
func PaymentRequiredFrom(ctx context.Context) *PaymentRequiredError {
	err, _ := ctx.Value(paymentRequiredKey{}).(*PaymentRequiredError)
	return err
}
