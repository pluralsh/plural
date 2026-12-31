package openai

import (
	"context"
	"fmt"
	"net/http/httputil"
	"net/url"
	"strings"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
)

const vertexCloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"

var newVertexTokenSource = func(ctx context.Context, serviceAccountJSON string) (oauth2.TokenSource, error) {
	credentials, err := google.CredentialsFromJSON(ctx, []byte(strings.TrimSpace(serviceAccountJSON)), vertexCloudPlatformScope)
	if err != nil {
		return nil, fmt.Errorf("parsing vertex service account: %w", err)
	}
	return credentials.TokenSource, nil
}

func newVertexTokens(cfg api.VertexConfig) (oauth2.TokenSource, error) {
	if !cfg.Enabled() {
		return nil, nil
	}
	return newVertexTokenSource(context.Background(), cfg.ServiceAccountJSON)
}

func (o *OpenAIProxy) vertexAccessToken() (string, error) {
	if o.vertexTokens == nil {
		return "", fmt.Errorf("vertex token source is not configured")
	}
	token, err := o.vertexTokens.Token()
	if err != nil {
		return "", err
	}
	if token.AccessToken == "" {
		return "", fmt.Errorf("vertex token source returned an empty access token")
	}
	return token.AccessToken, nil
}

func vertexHost(location string) string {
	location = strings.TrimSpace(location)
	if strings.EqualFold(location, "global") {
		return "aiplatform.googleapis.com"
	}
	return location + "-aiplatform.googleapis.com"
}

func vertexEndpoint(project, location string) *url.URL {
	project = strings.TrimSpace(project)
	location = strings.TrimSpace(location)
	return &url.URL{
		Scheme: "https",
		Host:   vertexHost(location),
		Path: fmt.Sprintf("/v1/projects/%s/locations/%s/endpoints/openapi/chat/completions",
			url.PathEscape(project), url.PathEscape(location)),
	}
}

func applyVertex(r *httputil.ProxyRequest, project, location, accessToken string) {
	endpoint := vertexEndpoint(project, location)
	if accessToken == "" {
		klog.ErrorS(fmt.Errorf("missing vertex access token"), "vertex request has no access token")
	}

	r.Out.URL.Scheme = endpoint.Scheme
	r.Out.URL.Host = endpoint.Host
	r.Out.Host = endpoint.Host
	r.Out.URL.Path = endpoint.Path
	r.Out.URL.RawQuery = ""
	r.Out.Header.Del("api-key")
	r.Out.Header.Set("Authorization", "Bearer "+accessToken)
}
