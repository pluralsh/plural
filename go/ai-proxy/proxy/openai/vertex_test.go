package openai

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
)

func TestOpenAIProxyRoutesMatchingModelsToVertex(t *testing.T) {
	stubVertexToken(t, "vertex-token")
	proxy := newAzureProxy(t, api.Overlays{
		Vertex: api.VertexConfig{
			ServiceAccountJSON: "{}",
			Project:            "my-proj",
			Location:           "us-central1",
			ModelPrefixes:      []string{"gemini-3"},
		},
	})

	got := captureUpstream(t, proxy)
	body := `{"model":"gemini-3.1-pro-preview","messages":[]}`
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/chat/completions", bytes.NewBufferString(body))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.String(), "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/endpoints/openapi/chat/completions"; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
	if got, want := got.Request.Header.Get("Authorization"), "Bearer vertex-token"; got != want {
		t.Errorf("Authorization: got %q, want %q", got, want)
	}
	if got := got.Request.Header.Get("api-key"); got != "" {
		t.Errorf("api-key: got %q, want removed", got)
	}
	if got, want := readUpstreamBody(t, got.Request), body; got != want {
		t.Errorf("body: got %q, want %q", got, want)
	}
}

func TestOpenAIProxyRoutesGlobalVertexLocation(t *testing.T) {
	stubVertexToken(t, "vertex-token")
	proxy := newAzureProxy(t, api.Overlays{
		Vertex: api.VertexConfig{
			ServiceAccountJSON: "{}",
			Project:            "my-proj",
			Location:           "global",
			ModelPrefixes:      []string{"gemini-3"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/chat/completions", bytes.NewBufferString(`{"model":"gemini-3.5-flash","messages":[]}`))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.Host, "aiplatform.googleapis.com"; got != want {
		t.Errorf("host: got %q, want %q", got, want)
	}
	if got, want := got.Request.URL.Path, "/v1/projects/my-proj/locations/global/endpoints/openapi/chat/completions"; got != want {
		t.Errorf("path: got %q, want %q", got, want)
	}
}

func TestOpenAIProxyRejectsVertexResponses(t *testing.T) {
	stubVertexToken(t, "vertex-token")
	proxy := newAzureProxy(t, api.Overlays{
		Vertex: api.VertexConfig{
			ServiceAccountJSON: "{}",
			Project:            "my-proj",
			Location:           "us-central1",
			ModelPrefixes:      []string{"gemini-3"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", bytes.NewBufferString(`{"model":"gemini-3.1-pro-preview","input":"test"}`))
	response := httptest.NewRecorder()
	proxy.Proxy().ServeHTTP(response, request)

	if got.Request != nil {
		t.Fatal("expected Vertex responses request to be rejected before an upstream call")
	}
	if got, want := response.Code, http.StatusBadRequest; got != want {
		t.Errorf("status: got %d, want %d", got, want)
	}
	if !strings.Contains(response.Body.String(), errVertexResponses.Error()) {
		t.Errorf("body: got %q, want the Vertex responses error", response.Body.String())
	}
}

func TestOpenAIProxyLeavesOlderGeminiModelsOnOpenAI(t *testing.T) {
	stubVertexToken(t, "vertex-token")
	proxy := newAzureProxy(t, api.Overlays{
		Vertex: api.VertexConfig{
			ServiceAccountJSON: "{}",
			Project:            "my-proj",
			Location:           "us-central1",
			ModelPrefixes:      []string{"gemini-3"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/chat/completions", bytes.NewBufferString(`{"model":"gemini-2.5-pro","messages":[]}`))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.String(), "https://api.openai.com/v1/chat/completions"; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
	if got, want := got.Request.Header.Get("Authorization"), "Bearer openai-key"; got != want {
		t.Errorf("Authorization: got %q, want %q", got, want)
	}
}

func TestOpenAIProxyLeavesVertexDisabledWithoutProject(t *testing.T) {
	proxy := newAzureProxy(t, api.Overlays{
		Vertex: api.VertexConfig{
			ServiceAccountJSON: "{}",
			ModelPrefixes:      []string{"gemini-3"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/chat/completions", bytes.NewBufferString(`{"model":"gemini-3.5-flash","messages":[]}`))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.Host, "api.openai.com"; got != want {
		t.Errorf("host: got %q, want %q", got, want)
	}
}

func TestNewOpenAIProxyRejectsInvalidVertexServiceAccount(t *testing.T) {
	tokenRotator := helpers.NewRoundRobinTokenRotator([]string{"openai-key"})
	_, err := NewOpenAIProxy("https://api.openai.com", tokenRotator, api.Overlays{
		Vertex: api.VertexConfig{
			ServiceAccountJSON: "{}",
			Project:            "my-proj",
			Location:           "us-central1",
		},
	})
	if err == nil {
		t.Fatal("expected invalid vertex service account to return an error")
	}
}

func TestOpenAIProxyRoutesAzureAndVertexByPrefix(t *testing.T) {
	stubVertexToken(t, "vertex-token")
	proxy := newAzureProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:        "azure-key",
			Endpoint:      "https://example.openai.azure.com",
			ModelPrefixes: []string{"gpt-5.6"},
		},
		Vertex: api.VertexConfig{
			ServiceAccountJSON: "{}",
			Project:            "my-proj",
			Location:           "us-central1",
			ModelPrefixes:      []string{"gemini-3"},
		},
	})

	var requests []upstreamRequest
	proxy.(*OpenAIProxy).proxy.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, upstreamRequest{
			url:           r.URL.String(),
			authorization: r.Header.Get("Authorization"),
			apiKey:        r.Header.Get("api-key"),
		})
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewBufferString(`{}`)),
		}, nil
	})

	for _, body := range []string{
		`{"model":"gpt-5.6-terra","messages":[]}`,
		`{"model":"gemini-3-flash-preview","messages":[]}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/openai/v1/chat/completions", bytes.NewBufferString(body))
		proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)
	}

	if got, want := len(requests), 2; got != want {
		t.Fatalf("upstream request count: got %d, want %d", got, want)
	}
	if got, want := requests[0].url, "https://example.openai.azure.com/openai/v1/chat/completions"; got != want {
		t.Errorf("Azure URL: got %q, want %q", got, want)
	}
	if got, want := requests[0].apiKey, "azure-key"; got != want {
		t.Errorf("Azure api-key: got %q, want %q", got, want)
	}
	if got, want := requests[1].url, "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/endpoints/openapi/chat/completions"; got != want {
		t.Errorf("Vertex URL: got %q, want %q", got, want)
	}
	if got, want := requests[1].authorization, "Bearer vertex-token"; got != want {
		t.Errorf("Vertex Authorization: got %q, want %q", got, want)
	}
	if got := requests[1].apiKey; got != "" {
		t.Errorf("Vertex api-key: got %q, want removed", got)
	}
}

type staticTokenSource string

func (s staticTokenSource) Token() (*oauth2.Token, error) {
	return &oauth2.Token{AccessToken: string(s), TokenType: "Bearer"}, nil
}

func stubVertexToken(t *testing.T, token string) {
	t.Helper()
	original := newVertexTokenSource
	newVertexTokenSource = func(context.Context, string) (oauth2.TokenSource, error) {
		return staticTokenSource(token), nil
	}
	t.Cleanup(func() { newVertexTokenSource = original })
}
