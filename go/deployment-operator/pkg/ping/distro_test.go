package ping

import (
	"testing"

	"github.com/stretchr/testify/assert"

	console "github.com/pluralsh/console/go/client"
)

func TestClusterDistro(t *testing.T) {
	tests := []struct {
		name      string
		openShift bool
		names     []string
		want      console.ClusterDistro
	}{
		{name: "openshift isn't mistaken for the cloud it runs on", openShift: true, names: []string{"eks-pod", "v1.32.13"}, want: console.ClusterDistroOpenshift},
		{name: "openshift without any names", openShift: true, want: console.ClusterDistroOpenshift},
		{name: "guessed from the version", names: []string{"v1.35.11-eks-abc"}, want: console.ClusterDistroEks},
		{name: "generic", names: []string{"coredns", "v1.35.0"}, want: console.ClusterDistroGeneric},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, clusterDistro(tc.openShift, tc.names))
		})
	}
}
