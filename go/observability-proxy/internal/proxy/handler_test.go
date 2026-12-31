package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pluralsh/plural/go/observability-proxy/internal/console"
)

type staticProvider struct {
	cfg console.ObservabilityConfig
}

func (s staticProvider) GetConfig(context.Context) (console.ObservabilityConfig, error) {
	return s.cfg, nil
}

func (s staticProvider) Ready() bool { return true }

func TestElasticRouteValidation(t *testing.T) {
	provider := staticProvider{cfg: console.ObservabilityConfig{PrometheusHost: "http://example.com/select/t/prometheus", ElasticHost: "http://example.com"}}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	req := httptest.NewRequest(http.MethodDelete, "/ext/v1/ingest/elastic/_bulk", nil)
	rec := httptest.NewRecorder()

	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusNotFound)
	}
}

func TestElasticBulkUsesLokiHostWhenConfigured(t *testing.T) {
	var gotPath string
	var gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			ElasticHost: "http://unused.example.com",
			LokiHost:    upstream.URL + "/logs/write/ns/tenant-a",
		},
	}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	req := httptest.NewRequest(http.MethodPost, "/ext/v1/ingest/elastic/_bulk", strings.NewReader("{}\n"))
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusOK)
	}
	if gotPath != "/logs/write/ns/tenant-a/elasticsearch/_bulk" {
		t.Fatalf("unexpected upstream path: got %q", gotPath)
	}
	if gotAuth != "Bearer test-token" {
		t.Fatalf("unexpected authorization header: got %q", gotAuth)
	}
}

func TestElasticCompatibilityEndpointsWhenOnlyLokiIsConfigured(t *testing.T) {
	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			LokiHost: "http://logs.example.com/write/ns/tenant-a",
		},
	}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	tests := []struct {
		path         string
		bodyContains string
	}{
		{path: "/ext/v1/ingest/elastic/", bodyContains: `"number":"8.11.0"`},
		{path: "/ext/v1/ingest/elastic/_license", bodyContains: `"type":"basic"`},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get("X-Elastic-Product"); got != "Elasticsearch" {
				t.Fatalf("unexpected product header: got %q", got)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("unexpected content type: got %q", got)
			}
			if body := rec.Body.String(); !strings.Contains(body, test.bodyContains) {
				t.Fatalf("unexpected response body: got %q", body)
			}
		})
	}
}

func TestElasticCompatibilityEndpointsPreferLokiOverElasticHost(t *testing.T) {
	var elasticCalls atomic.Int64
	elastic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elasticCalls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer elastic.Close()

	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			ElasticHost: elastic.URL,
			LokiHost:    "http://logs.example.com/write/ns/tenant-a",
		},
	}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	for _, path := range []string{"/ext/v1/ingest/elastic/", "/ext/v1/ingest/elastic/_license"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status for %s: got %d want %d", path, rec.Code, http.StatusOK)
		}
		if got := rec.Header().Get("X-Elastic-Product"); got != "Elasticsearch" {
			t.Fatalf("unexpected product header for %s: got %q", path, got)
		}
	}

	if elasticCalls.Load() != 0 {
		t.Fatalf("elastic host should not be called when loki is configured, got %d calls", elasticCalls.Load())
	}
}

func TestElasticIngestUnavailableWithoutHosts(t *testing.T) {
	provider := staticProvider{cfg: console.ObservabilityConfig{PrometheusHost: "http://example.com/select/t/prometheus"}}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	req := httptest.NewRequest(http.MethodPost, "/ext/v1/ingest/elastic/_bulk", strings.NewReader("{}\n"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestLokiPushForwardsExpectedUpstreamPath(t *testing.T) {
	var gotPath string
	var gotContentType string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			LokiHost: upstream.URL + "/logs/write/ns/tenant-a",
		},
	}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	req := httptest.NewRequest(http.MethodPost, "/ext/v1/ingest/loki/api/v1/push", strings.NewReader(`{"streams":[]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusNoContent)
	}
	if gotPath != "/logs/write/ns/tenant-a/loki/api/v1/push" {
		t.Fatalf("unexpected upstream path: got %q", gotPath)
	}
	if gotContentType != "application/json" {
		t.Fatalf("unexpected content type: got %q", gotContentType)
	}
}

func TestPrometheusIngestForwardsExpectedUpstreamPath(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			PrometheusHost: upstream.URL + "/select/t/prometheus",
			ElasticHost:    "http://example.com",
		},
	}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	req := httptest.NewRequest(http.MethodPost, "/ext/v1/ingest/prometheus", strings.NewReader(""))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusNoContent)
	}
	if gotPath != "/insert/t/prometheus/api/v1/write" {
		t.Fatalf("unexpected upstream path: got %q", gotPath)
	}
}

func TestPrometheusQueryForwardsMappedPathAndQuery(t *testing.T) {
	var gotPath string
	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			PrometheusHost: upstream.URL + "/select/t/prometheus",
			ElasticHost:    "http://example.com",
		},
	}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/ext/v1/query/prometheus/api/v1/query?query=up", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusOK)
	}
	if gotPath != "/select/t/prometheus/api/v1/query" {
		t.Fatalf("unexpected upstream path: got %q", gotPath)
	}
	if gotQuery != "query=up" {
		t.Fatalf("unexpected upstream query: got %q", gotQuery)
	}
}

func TestPrometheusIngestCountsRequestBytes(t *testing.T) {
	var counted atomic.Int64
	var addCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			PrometheusHost: upstream.URL + "/select/t/prometheus",
			ElasticHost:    "http://example.com",
		},
	}
	handler := NewHandler(provider, 5*time.Second, func(n int64) {
		addCalls.Add(1)
		counted.Add(n)
	})

	mux := http.NewServeMux()
	handler.Register(mux)

	body := "abc123"
	req := httptest.NewRequest(http.MethodPost, "/ext/v1/ingest/prometheus", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusNoContent)
	}
	if counted.Load() != int64(len(body)) {
		t.Fatalf("unexpected counted bytes: got %d want %d", counted.Load(), len(body))
	}
	if addCalls.Load() != 1 {
		t.Fatalf("unexpected meter call count: got %d want 1", addCalls.Load())
	}
}

func TestPrometheusIngestDoesNotCountRequestBytesWhenUpstreamUnavailable(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to allocate listener: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	var counted atomic.Int64
	var addCalls atomic.Int64
	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			PrometheusHost: "http://" + addr + "/select/t/prometheus",
			ElasticHost:    "http://example.com",
		},
	}
	handler := NewHandler(provider, 5*time.Second, func(n int64) {
		addCalls.Add(1)
		counted.Add(n)
	})

	mux := http.NewServeMux()
	handler.Register(mux)

	body := "abc123"
	req := httptest.NewRequest(http.MethodPost, "/ext/v1/ingest/prometheus", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusBadGateway)
	}
	if counted.Load() != 0 {
		t.Fatalf("unexpected counted bytes: got %d want 0", counted.Load())
	}
	if addCalls.Load() != 0 {
		t.Fatalf("unexpected meter call count: got %d want 0", addCalls.Load())
	}
}

func TestPrometheusQueryMethodValidation(t *testing.T) {
	provider := staticProvider{
		cfg: console.ObservabilityConfig{
			PrometheusHost: "http://example.com/select/t/prometheus",
			ElasticHost:    "http://example.com",
		},
	}
	handler := NewHandler(provider, 5*time.Second, nil)

	mux := http.NewServeMux()
	handler.Register(mux)

	req := httptest.NewRequest(http.MethodDelete, "/ext/v1/query/prometheus/api/v1/query?query=up", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("unexpected status: got %d want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}
