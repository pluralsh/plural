package openai

import (
	"fmt"
	"net/http/httputil"
	"net/url"

	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/api/openai"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
	"github.com/pluralsh/plural/go/ai-proxy/internal/log"
)

const (
	upstreamAudioTranscriptions = "/v1/audio/transcriptions"
	upstreamAudioTranslations   = "/v1/audio/translations"
)

// NewOpenAIAudioProxy forwards Whisper-style requests (multipart/form-data) to the
// OpenAI Audio API. See https://platform.openai.com/docs/api-reference/audio
func NewOpenAIAudioProxy(host string, tokenRotator *helpers.RoundRobinTokenRotator) (api.OpenAIProxy, error) {
	if len(tokenRotator.Tokens) == 0 {
		return nil, fmt.Errorf("at least one token is required")
	}

	parsedURL, err := helpers.ParseProviderBaseURL(host)
	if err != nil {
		return nil, err
	}

	reverse := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.Header.Set("Authorization", "Bearer "+tokenRotator.GetNextToken())

			r.SetXForwarded()

			targetPath := upstreamAudioTranscriptions
			if r.In.URL.Path == openai.EndpointAudioTranslations {
				targetPath = upstreamAudioTranslations
			}

			targetURL, err := url.Parse(targetPath)
			if err != nil {
				klog.ErrorS(err, "failed to parse target url")
				return
			}

			r.Out.URL.Scheme = parsedURL.Scheme
			r.Out.URL.Host = parsedURL.Host
			r.Out.Host = parsedURL.Host
			r.Out.URL.Path = targetURL.Path

			klog.V(log.LogLevelDebug).InfoS(
				"proxying request",
				"from", fmt.Sprintf("%s %s", r.In.Method, r.In.URL.Path),
				"to", r.Out.URL.String(),
			)
		},
	}

	return &OpenAIProxy{
		proxy:        reverse,
		tokenRotator: tokenRotator,
	}, nil
}
