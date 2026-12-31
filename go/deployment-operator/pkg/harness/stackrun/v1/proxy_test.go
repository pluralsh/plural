package v1

import (
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	gqlclient "github.com/pluralsh/plural/go/client"
)

type fakeProxy struct {
	intercept bool
	gotEnv    []string
	gotURLs   []string
}

func (f *fakeProxy) Rewrite(raw string) string {
	return strings.Replace(raw, "https://console.example.com", "http://127.0.0.1:41000", 1)
}

func (f *fakeProxy) Intercept(env []string, urls ...string) ([]string, bool) {
	f.gotEnv, f.gotURLs = env, urls
	if !f.intercept {
		return nil, false
	}
	return []string{"HTTPS_PROXY=http://127.0.0.1:41000", "SSL_CERT_FILE=/tmp/console-proxy/ca-bundle.pem"}, true
}

func run() *StackRun {
	return (&StackRun{}).FromStackRunBaseFragment(&gqlclient.StackRunBaseFragment{
		Environment: []*gqlclient.StackEnvironmentFragment{{Name: "HTTPS_PROXY", Value: "http://corp-proxy:3128"}},
		PluralCreds: &gqlclient.StackRunBaseFragment_PluralCreds{
			URL:   lo.ToPtr("https://console.example.com/gql"),
			Token: lo.ToPtr("actor-token"),
		},
		StateUrls: &gqlclient.StackRunBaseFragment_StateUrls{
			Terraform: &gqlclient.StackRunBaseFragment_StateUrls_Terraform{
				Address: lo.ToPtr("https://console.example.com/ext/v1/states/terraform/stack-id"),
			},
		},
	})
}

func TestUseProxyKeepsTheConsolesURLAndGivesTheToolsAPlaceholder(t *testing.T) {
	r, proxy := run(), &fakeProxy{intercept: true}

	r.UseProxy(proxy, "plural-federated")

	// the state backend points at the proxy
	require.Equal(t, "http://127.0.0.1:41000/ext/v1/states/terraform/stack-id", lo.FromPtr(r.StateUrls.Terraform.Address))
	// the tools are told the console's own url, which they may pass on, and a placeholder for the token
	env := r.Env()
	require.Contains(t, env, "PLURAL_CONSOLE_URL=https://console.example.com/gql")
	require.Contains(t, env, "PLURAL_ACCESS_TOKEN=plural-federated")
	require.Equal(t, "https://console.example.com/gql", r.ConsoleURL)
	require.Equal(t, "plural-federated", r.ConsoleToken)

	// the proxy is given the run's own proxy settings to chain to, and its environment comes after them, so it wins
	require.Contains(t, proxy.gotEnv, "HTTPS_PROXY=http://corp-proxy:3128")
	require.Contains(t, proxy.gotURLs, "https://console.example.com/gql")
	require.Less(t, indexOf(env, "HTTPS_PROXY=http://corp-proxy:3128"), indexOf(env, "HTTPS_PROXY=http://127.0.0.1:41000"))
}

func TestUseProxyGivesTheRealTokenIfItCantStandInForTheConsole(t *testing.T) {
	r := run()

	r.UseProxy(&fakeProxy{intercept: false}, "plural-federated")

	env := r.Env()
	require.Contains(t, env, "PLURAL_CONSOLE_URL=https://console.example.com/gql")
	require.Contains(t, env, "PLURAL_ACCESS_TOKEN=actor-token")
	require.Contains(t, env, "HTTPS_PROXY=http://corp-proxy:3128")
	require.Equal(t, -1, indexOf(env, "HTTPS_PROXY=http://127.0.0.1:41000"))
	// the state backend still goes through it, it only needs the plain proxy
	require.Equal(t, "http://127.0.0.1:41000/ext/v1/states/terraform/stack-id", lo.FromPtr(r.StateUrls.Terraform.Address))
}

func indexOf(env []string, entry string) int {
	for i, e := range env {
		if e == entry {
			return i
		}
	}
	return -1
}
