package openai

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pluralsh/plural/go/ai-proxy/api"
)

func TestEmbeddingsProxyRejectsDeclaredOversizedBodyBeforeReading(t *testing.T) {
	proxy := newAzureEmbeddingsProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:            "azure-key",
			Endpoint:          "https://example.openai.azure.com",
			EmbeddingPrefixes: []string{"text-embedding-3"},
		},
		MaxRequestBodyBytes: 32,
	})

	body := &unreadBody{t: t}
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/embeddings", body)
	request.ContentLength = 33
	response := httptest.NewRecorder()
	proxy.Proxy().ServeHTTP(response, request)

	if got, want := response.Code, http.StatusRequestEntityTooLarge; got != want {
		t.Errorf("status: got %d, want %d", got, want)
	}
	if body.read {
		t.Fatal("oversized request body was read")
	}
}

func TestEmbeddingsProxyRejectsChunkedBodyOverLimit(t *testing.T) {
	proxy := newAzureEmbeddingsProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:            "azure-key",
			Endpoint:          "https://example.openai.azure.com",
			EmbeddingPrefixes: []string{"text-embedding-3"},
		},
		MaxRequestBodyBytes: 32,
	})

	payload := bytes.Repeat([]byte("a"), 128)
	reader := &countingReader{data: payload}
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/embeddings", reader)
	request.ContentLength = -1
	response := httptest.NewRecorder()
	proxy.Proxy().ServeHTTP(response, request)

	if got, want := response.Code, http.StatusRequestEntityTooLarge; got != want {
		t.Errorf("status: got %d, want %d", got, want)
	}
	if reader.n > 33 {
		t.Fatalf("bytes read: got %d, want at most 33", reader.n)
	}
}

func TestEmbeddingsProxyStopsWhenBodyReadFails(t *testing.T) {
	proxy := newAzureEmbeddingsProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:            "azure-key",
			Endpoint:          "https://example.openai.azure.com",
			EmbeddingPrefixes: []string{"text-embedding-3"},
		},
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/embeddings", &partialReader{})
	request.ContentLength = -1
	response := httptest.NewRecorder()
	proxy.Proxy().ServeHTTP(response, request)

	if got, want := response.Code, http.StatusBadRequest; got != want {
		t.Errorf("status: got %d, want %d", got, want)
	}
	if got.Request != nil {
		t.Fatal("partial request body was forwarded upstream")
	}
}

func TestEmbeddingsProxyAllowsBodyWithinLimit(t *testing.T) {
	proxy := newAzureEmbeddingsProxy(t, api.Overlays{
		Azure: api.AzureConfig{
			APIKey:            "azure-key",
			Endpoint:          "https://example.openai.azure.com",
			EmbeddingPrefixes: []string{"text-embedding-3"},
		},
		MaxRequestBodyBytes: 1024,
	})

	got := captureUpstream(t, proxy)
	request := httptest.NewRequest(http.MethodPost, "/openai/v1/embeddings", bytes.NewBufferString(`{"model":"text-embedding-3-large","input":"ok"}`))
	response := httptest.NewRecorder()
	proxy.Proxy().ServeHTTP(response, request)

	if got, want := response.Code, http.StatusOK; got != want {
		t.Errorf("status: got %d, want %d", got, want)
	}
	if got.Request == nil {
		t.Fatal("expected proxy to make an upstream request")
	}
	if got, want := got.Request.URL.String(), "https://example.openai.azure.com/openai/v1/embeddings"; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
}

type unreadBody struct {
	t    *testing.T
	read bool
}

func (u *unreadBody) Read([]byte) (int, error) {
	u.read = true
	u.t.Errorf("oversized request body was read")
	return 0, io.EOF
}

func (u *unreadBody) Close() error { return nil }

type partialReader struct {
	sent bool
}

func (p *partialReader) Read(b []byte) (int, error) {
	if !p.sent {
		p.sent = true
		return copy(b, []byte(`{"model":`)), nil
	}
	return 0, errors.New("connection reset")
}

func (p *partialReader) Close() error { return nil }

type countingReader struct {
	data []byte
	n    int
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.n >= len(c.data) {
		return 0, io.EOF
	}
	n := copy(p, c.data[c.n:])
	c.n += n
	return n, nil
}

func (c *countingReader) Close() error { return nil }
