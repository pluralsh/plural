package agents

import (
	"context"
	"testing"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

func TestBackgroundCreateKeepsTheRequestedModel(t *testing.T) {
	for _, billing := range []devboxv1.BillingMode{devboxv1.BillingMode_BILLING_MODE_PROXY, devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION} {
		t.Run(billing.String(), func(t *testing.T) {
			h := newManagerWith(t, 4, billing, func(*Options) {})
			req := backgroundCreate("t1", "p1", "hello")
			req.Model = "smart"
			if _, err := h.m.CreateThread(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			eventually(t, "started", func() bool { return h.thread("t1").GetSessionId() != "" && h.idle("t1") })
			for _, o := range h.thread("t1").GetConfigOptions() {
				if o.GetCategory() == "model" && o.GetCurrentValue() != "smart" {
					t.Fatalf("reported model %q, want smart", o.GetCurrentValue())
				}
			}
		})
	}
}
