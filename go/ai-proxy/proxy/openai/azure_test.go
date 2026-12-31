package openai

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
)

func TestOpenAIProxyRoutesMatchingModelsToAzure(t *testing.T) {
	proxy := newAzureProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:        "azure-key",
			Endpoint:      "https://example.openai.azure.com/openai/deployments",
			ModelPrefixes: []string{"gpt-5.6", "gpt-6"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", bytes.NewBufferString(`{"model":"gpt-5.6-terra","input":"test"}`))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.String(), "https://example.openai.azure.com/openai/v1/responses"; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
	if got, want := got.Request.Header.Get("api-key"), "azure-key"; got != want {
		t.Errorf("api-key: got %q, want %q", got, want)
	}
	if got := got.Request.Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization: got %q, want removed", got)
	}
	assertRequestModel(t, readUpstreamBody(t, got.Request), "gpt-5.6-terra")
}

func TestOpenAIProxyRoutesAzureChatCompletions(t *testing.T) {
	proxy := newAzureProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:        "azure-key",
			Endpoint:      "https://example.openai.azure.com",
			ModelPrefixes: []string{"gpt-5.6"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/chat/completions", bytes.NewBufferString(`{"model":"gpt-5.6-terra","messages":[]}`))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.String(), "https://example.openai.azure.com/openai/v1/chat/completions"; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
}

func TestOpenAIProxyKeepsOpenAIIsolatedAfterAzureRequest(t *testing.T) {
	proxy := newAzureProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:        "azure-key",
			Endpoint:      "https://example.openai.azure.com",
			ModelPrefixes: []string{"gpt-5.6"},
		},
	})

	var requests []upstreamRequest
	proxy.(*OpenAIProxy).proxy.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		requests = append(requests, upstreamRequest{
			url:           r.URL.String(),
			authorization: r.Header.Get("Authorization"),
			apiKey:        r.Header.Get("api-key"),
			body:          string(body),
		})
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewBufferString(`{}`)),
		}, nil
	})

	for _, body := range []string{
		`{"model":"gpt-5.6-terra","input":"azure"}`,
		`{"model":"gpt-4.1","input":"openai"}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", bytes.NewBufferString(body))
		proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)
	}

	if got, want := len(requests), 2; got != want {
		t.Fatalf("upstream request count: got %d, want %d", got, want)
	}
	if got, want := requests[0].url, "https://example.openai.azure.com/openai/v1/responses"; got != want {
		t.Errorf("Azure URL: got %q, want %q", got, want)
	}
	if got, want := requests[0].apiKey, "azure-key"; got != want {
		t.Errorf("Azure api-key: got %q, want %q", got, want)
	}
	if got := requests[0].authorization; got != "" {
		t.Errorf("Azure Authorization: got %q, want removed", got)
	}
	assertRequestModel(t, requests[0].body, "gpt-5.6-terra")

	if got, want := requests[1].url, "https://api.openai.com/v1/responses"; got != want {
		t.Errorf("OpenAI URL: got %q, want %q", got, want)
	}
	if got, want := requests[1].authorization, "Bearer openai-key"; got != want {
		t.Errorf("OpenAI Authorization: got %q, want %q", got, want)
	}
	if got := requests[1].apiKey; got != "" {
		t.Errorf("OpenAI api-key: got %q, want removed", got)
	}
	assertRequestModel(t, requests[1].body, "gpt-4.1")
}

func TestOpenAIProxyPrefersMantleOverAzure(t *testing.T) {
	proxy := newAzureProxy(t, api.Overlays{
		Mantle: api.MantleConfig{
			APIKey:        "mantle-key",
			AWSRegion:     "us-east-1",
			ModelPrefixes: []string{"gpt-5.6"},
		},
		Azure: api.AzureConfig{
			APIKey:        "azure-key",
			Endpoint:      "https://example.openai.azure.com",
			ModelPrefixes: []string{"gpt-5.6", "gpt-6"},
		},
	})

	var requests []upstreamRequest
	proxy.(*OpenAIProxy).proxy.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		requests = append(requests, upstreamRequest{url: r.URL.String(), body: string(body)})
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewBufferString(`{}`)),
		}, nil
	})

	for _, body := range []string{
		`{"model":"gpt-5.6-terra","input":"mantle"}`,
		`{"model":"gpt-6-terra","input":"azure"}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", bytes.NewBufferString(body))
		proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)
	}

	if got, want := len(requests), 2; got != want {
		t.Fatalf("upstream request count: got %d, want %d", got, want)
	}
	if got, want := requests[0].url, "https://bedrock-mantle.us-east-1.api.aws/openai/v1/responses"; got != want {
		t.Errorf("Mantle URL: got %q, want %q", got, want)
	}
	assertRequestModel(t, requests[0].body, "openai.gpt-5.6-terra")
	if got, want := requests[1].url, "https://example.openai.azure.com/openai/v1/responses"; got != want {
		t.Errorf("Azure URL: got %q, want %q", got, want)
	}
	assertRequestModel(t, requests[1].body, "gpt-6-terra")
}

func TestOpenAIProxyLeavesAzureDisabledWithoutCredentials(t *testing.T) {
	proxy := newAzureProxy(t, api.Overlays{
		Azure: api.AzureConfig{ModelPrefixes: []string{"gpt-5.6"}},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", bytes.NewBufferString(`{"model":"gpt-5.6-terra","input":"test"}`))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.String(), "https://api.openai.com/v1/responses"; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
	if got, want := got.Request.Header.Get("Authorization"), "Bearer openai-key"; got != want {
		t.Errorf("Authorization: got %q, want %q", got, want)
	}
}

func TestNewOpenAIProxyRejectsInvalidAzureEndpoint(t *testing.T) {
	tokenRotator := helpers.NewRoundRobinTokenRotator([]string{"openai-key"})
	_, err := NewOpenAIProxy("https://api.openai.com", tokenRotator, api.Overlays{
		Azure: api.AzureConfig{APIKey: "azure-key", Endpoint: "not-a-url"},
	})
	if err == nil {
		t.Fatal("expected invalid azure endpoint to return an error")
	}
}

func TestOpenAIEmbeddingsProxyRoutesMatchingModelsToAzure(t *testing.T) {
	proxy := newAzureEmbeddingsProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:            "azure-key",
			Endpoint:          "https://example.openai.azure.com",
			EmbeddingPrefixes: []string{"text-embedding-3"},
		},
	})

	var requests []upstreamRequest
	proxy.(*OpenAIProxy).proxy.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		requests = append(requests, upstreamRequest{
			url:           r.URL.String(),
			authorization: r.Header.Get("Authorization"),
			apiKey:        r.Header.Get("api-key"),
			body:          string(body),
		})
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewBufferString(`{}`)),
		}, nil
	})

	for _, body := range []string{
		`{"model":"text-embedding-3-large","input":"azure"}`,
		`{"model":"text-embedding-ada-002","input":"openai"}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/openai/v1/embeddings", bytes.NewBufferString(body))
		proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)
	}

	if got, want := len(requests), 2; got != want {
		t.Fatalf("upstream request count: got %d, want %d", got, want)
	}
	if got, want := requests[0].url, "https://example.openai.azure.com/openai/v1/embeddings"; got != want {
		t.Errorf("Azure URL: got %q, want %q", got, want)
	}
	if got, want := requests[0].apiKey, "azure-key"; got != want {
		t.Errorf("Azure api-key: got %q, want %q", got, want)
	}
	if got := requests[0].authorization; got != "" {
		t.Errorf("Azure Authorization: got %q, want removed", got)
	}
	assertRequestModel(t, requests[0].body, "text-embedding-3-large")

	if got, want := requests[1].url, "https://api.openai.com/v1/embeddings"; got != want {
		t.Errorf("OpenAI URL: got %q, want %q", got, want)
	}
	if got, want := requests[1].authorization, "Bearer openai-key"; got != want {
		t.Errorf("OpenAI Authorization: got %q, want %q", got, want)
	}
	if got := requests[1].apiKey; got != "" {
		t.Errorf("OpenAI api-key: got %q, want removed", got)
	}
}

func TestOpenAIEmbeddingsProxyIgnoresChatPrefixes(t *testing.T) {
	proxy := newAzureEmbeddingsProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:            "azure-key",
			Endpoint:          "https://example.openai.azure.com",
			ModelPrefixes:     []string{"gpt-5.6"},
			EmbeddingPrefixes: []string{"text-embedding-3"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/embeddings", bytes.NewBufferString(`{"model":"gpt-5.6-terra","input":"test"}`))
	proxy.Proxy().ServeHTTP(httptest.NewRecorder(), request)

	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.String(), "https://api.openai.com/v1/embeddings"; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
}

type upstreamRequest struct {
	url           string
	authorization string
	apiKey        string
	body          string
}

type capturedRequest struct {
	Request *http.Request
}

func newAzureProxy(t *testing.T, overlays api.Overlays) api.OpenAIProxy {
	t.Helper()
	tokenRotator := helpers.NewRoundRobinTokenRotator([]string{"openai-key"})
	proxy, err := NewOpenAIProxy("https://api.openai.com", tokenRotator, overlays)
	if err != nil {
		t.Fatal(err)
	}
	return proxy
}

func newAzureEmbeddingsProxy(t *testing.T, overlays api.Overlays) api.OpenAIProxy {
	t.Helper()
	tokenRotator := helpers.NewRoundRobinTokenRotator([]string{"openai-key"})
	proxy, err := NewOpenAIEmbeddingsProxy("https://api.openai.com", tokenRotator, overlays)
	if err != nil {
		t.Fatal(err)
	}
	return proxy
}

func captureUpstream(t *testing.T, proxy api.OpenAIProxy) *capturedRequest {
	t.Helper()
	got := &capturedRequest{}
	proxy.(*OpenAIProxy).proxy.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		got.Request = r
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewBufferString(`{}`)),
		}, nil
	})
	return got
}

func readUpstreamBody(t *testing.T, r *http.Request) string {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
