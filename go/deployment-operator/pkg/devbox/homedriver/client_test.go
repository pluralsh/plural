package homedriver

import (
	"testing"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/block"
)

// The client doesn't import the driver, so this pins the parameter it reads.
func TestClaimSeedParamIsTheDrivers(t *testing.T) {
	if block.ParamClaimSeed != claimSeedParam {
		t.Errorf("%s claims seeds with %q, the client sends %q", block.DriverName, block.ParamClaimSeed, claimSeedParam)
	}
}
