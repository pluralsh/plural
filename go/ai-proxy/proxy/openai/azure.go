package openai

import (
	"fmt"
	"net/http/httputil"
	"net/url"
	"strings"

	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	oai "github.com/pluralsh/plural/go/ai-proxy/api/openai"
)

func validateAzure(cfg api.AzureConfig) error {
	if !cfg.Enabled() {
		return nil
	}
	if _, err := parseAzureEndpoint(cfg.Endpoint); err != nil {
		return err
	}
	return nil
}

func parseAzureEndpoint(endpoint string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, fmt.Errorf("invalid azure openai endpoint %q", endpoint)
	}
	return parsed, nil
}

func azureUpstreamPath(requestPath string) string {
	switch requestPath {
	case oai.EndpointResponses:
		return "/openai/v1/responses"
	case oai.EndpointEmbeddings:
		return "/openai/v1/embeddings"
	default:
		return "/openai/v1/chat/completions"
	}
}

func applyAzure(r *httputil.ProxyRequest, endpoint, path, apiKey string) {
	parsed, err := parseAzureEndpoint(endpoint)
	if err != nil {
		klog.ErrorS(err, "invalid azure openai endpoint")
		return
	}

	r.Out.URL.Scheme = parsed.Scheme
	r.Out.URL.Host = parsed.Host
	r.Out.Host = parsed.Host
	r.Out.URL.Path = path
	r.Out.URL.RawQuery = ""
	r.Out.Header.Del("Authorization")
	r.Out.Header.Set("api-key", strings.TrimSpace(apiKey))
}
