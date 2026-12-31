package openai

import (
	"fmt"
	"net/http/httputil"
	"net/url"

	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
)

const (
	embeddingsEndpoint = "/v1/embeddings"
)

func NewOpenAIEmbeddingsProxy(host string, tokenRotator *helpers.RoundRobinTokenRotator, overlays api.Overlays) (api.OpenAIProxy, error) {
	if len(tokenRotator.Tokens) == 0 {
		return nil, fmt.Errorf("at least one token is required")
	}
	if err := validateAzure(overlays.Azure); err != nil {
		return nil, err
	}

	parsedURL, err := helpers.ParseProviderBaseURL(host)
	if err != nil {
		return nil, err
	}

	proxy := &OpenAIProxy{
		tokenRotator: tokenRotator,
		overlays:     overlays,
		embeddings:   true,
	}
	proxy.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetXForwarded()

			if targetFrom(r.In.Context()) == targetAzure {
				applyAzure(r, overlays.Azure.Endpoint, azureUpstreamPath(r.In.URL.Path), overlays.Azure.APIKey)
				logProxy(r)
				return
			}

			r.Out.Header.Del("api-key")
			r.Out.Header.Set("Authorization", "Bearer "+tokenRotator.GetNextToken())

			targetURL, err := url.Parse(embeddingsEndpoint)
			if err != nil {
				klog.ErrorS(err, "failed to parse target url")
				return
			}

			r.Out.URL.Scheme = parsedURL.Scheme
			r.Out.URL.Host = parsedURL.Host
			r.Out.Host = parsedURL.Host
			r.Out.URL.Path = targetURL.Path

			logProxy(r)
		},
	}

	return proxy, nil
}
