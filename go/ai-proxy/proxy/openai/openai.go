package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/prometheus/sigv4"
	"golang.org/x/oauth2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/api/openai"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
)

type OpenAIProxy struct {
	proxy        *httputil.ReverseProxy
	tokenRotator helpers.TokenRotator
	overlays     api.Overlays
	embeddings   bool
	vertexTokens oauth2.TokenSource
}

type mantleSigV4RoundTripper struct {
	mantleHost string
	signer     http.RoundTripper
	next       http.RoundTripper
}

func (in mantleSigV4RoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Host == in.mantleHost {
		removeMantleSigV4ProxyHeaders(request.Header)
		return in.signer.RoundTrip(request)
	}

	return in.next.RoundTrip(request)
}

func removeMantleSigV4ProxyHeaders(header http.Header) {
	for _, connection := range header.Values("Connection") {
		for _, name := range strings.Split(connection, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}

	for _, name := range []string{
		"Connection",
		"Forwarded",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Proxy-Connection",
		"Te",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
		"Via",
		"X-Forwarded-For",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"X-Real-IP",
	} {
		header.Del(name)
	}
}

func NewOpenAIProxy(host string, tokenRotator *helpers.RoundRobinTokenRotator, overlays api.Overlays) (api.OpenAIProxy, error) {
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

	vertexTokens, err := newVertexTokens(overlays.Vertex)
	if err != nil {
		return nil, err
	}

	var transport http.RoundTripper
	if overlays.Mantle.SigV4 {
		transport, err = newMantleSigV4RoundTripper(context.Background(), overlays.Mantle)
		if err != nil {
			return nil, err
		}
	}

	proxy := &OpenAIProxy{
		tokenRotator: tokenRotator,
		overlays:     overlays,
		vertexTokens: vertexTokens,
	}
	proxy.proxy = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetXForwarded()

			targetPath := openai.EndpointChatCompletions
			if r.In.URL.Path == openai.EndpointResponses {
				targetPath = "/v1/responses"
			}

			switch targetFrom(r.In.Context()) {
			case targetMantle:
				proxy.rewriteMantle(r, targetPath)
			case targetAzure:
				applyAzure(r, overlays.Azure.Endpoint, azureUpstreamPath(r.In.URL.Path), overlays.Azure.APIKey)
			case targetVertex:
				applyVertex(r, overlays.Vertex.Project, overlays.Vertex.Location, vertexTokenFrom(r.In.Context()))
			default:
				proxy.rewriteOpenAI(r, parsedURL, targetPath)
			}

			logProxy(r)
		},
	}

	return proxy, nil
}

func (o *OpenAIProxy) rewriteOpenAI(r *httputil.ProxyRequest, base *url.URL, path string) {
	r.Out.Header.Del("api-key")
	r.Out.Header.Set("Authorization", "Bearer "+o.tokenRotator.GetNextToken())
	r.Out.URL.Scheme = base.Scheme
	r.Out.URL.Host = base.Host
	r.Out.Host = base.Host
	r.Out.URL.Path = path
}

func (o *OpenAIProxy) rewriteMantle(r *httputil.ProxyRequest, targetPath string) {
	r.Out.URL.Scheme = "https"
	r.Out.URL.Host = fmt.Sprintf("bedrock-mantle.%s.api.aws", strings.TrimSpace(o.overlays.Mantle.AWSRegion))
	r.Out.Host = r.Out.URL.Host
	r.Out.URL.Path = "/openai/v1" + strings.TrimPrefix(targetPath, "/v1")
	r.Out.Header.Del("api-key")
	if o.overlays.Mantle.SigV4 {
		r.Out.Header.Del("Authorization")
		return
	}
	r.Out.Header.Set("Authorization", "Bearer "+o.overlays.Mantle.APIKey)
}

func newMantleSigV4RoundTripper(ctx context.Context, mantleConfig api.MantleConfig) (http.RoundTripper, error) {
	return newMantleSigV4RoundTripperWithBase(ctx, mantleConfig, http.DefaultTransport)
}

func newMantleSigV4RoundTripperWithBase(ctx context.Context, mantleConfig api.MantleConfig, base http.RoundTripper) (http.RoundTripper, error) {
	region := strings.TrimSpace(mantleConfig.AWSRegion)
	if region == "" {
		return nil, fmt.Errorf("AWS region is required for Bedrock Mantle SigV4 authentication")
	}

	awsConfig, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("loading default AWS configuration for Bedrock Mantle SigV4 authentication: %w", err)
	}
	if _, err := awsConfig.Credentials.Retrieve(ctx); err != nil {
		return nil, fmt.Errorf("retrieving default AWS credentials for Bedrock Mantle SigV4 authentication: %w", err)
	}

	if base == nil {
		base = http.DefaultTransport
	}
	signer, err := sigv4.NewSigV4RoundTripper(&sigv4.SigV4Config{
		Region:      region,
		ServiceName: "bedrock-mantle",
	}, base)
	if err != nil {
		return nil, fmt.Errorf("configuring Bedrock Mantle SigV4 signing: %w", err)
	}

	return mantleSigV4RoundTripper{
		mantleHost: fmt.Sprintf("bedrock-mantle.%s.api.aws", region),
		signer:     signer,
		next:       base,
	}, nil
}
