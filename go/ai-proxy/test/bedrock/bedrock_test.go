package bedrock

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/ollama/ollama/openai"
	"github.com/spf13/pflag"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/test/helpers"
)

func init() {
	_ = pflag.Set("provider", "bedrock")
	_ = pflag.Set("provider-aws-region", "test")
}

var (
	server         *httptest.Server
	providerServer *httptest.Server
	// TODO: for parallel runs concurrent map should be used
	handlers = make(map[string]http.HandlerFunc)
)

func TestMain(m *testing.M) {
	var err error
	// the provider server picks its port and publishes it as the provider host, which the proxy is then built with
	providerServer, err = helpers.SetupProviderServer(handlers)
	if err != nil {
		klog.Fatal(err)
	}

	server, err = helpers.SetupServer()
	if err != nil {
		klog.Fatal(err)
	}

	os.Exit(m.Run())
}

func TestBedrockProxy(t *testing.T) {
	cases := []helpers.TestStruct[any, any]{
		{
			Name:     "chat request should return correct openai response",
			Method:   "POST",
			Endpoint: "/openai/v1/chat/completions",
			Request: openai.ChatCompletionRequest{
				Model: "anthropic.claude-v2",
				Messages: []openai.Message{{
					Role:    "user",
					Content: "test prompt",
				}},
				Stream: false,
			},
			WantData: openai.ChatCompletion{
				Model: "anthropic.claude-v2",
				Choices: []openai.Choice{{
					Message: openai.Message{Role: "assistant", Content: "test response"},
				}},
			},
			WantErr:    nil,
			WantStatus: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			wantDataBytes, err := json.Marshal(tc.WantData)
			if err != nil {
				t.Fatal(err)
			}

			mockResponseFunc := helpers.MockResponse(tc.Endpoint, wantDataBytes, tc.WantErr, tc.WantStatus)
			err = mockResponseFunc(handlers)
			if err != nil {
				t.Fatal(err)
			}

			requestFunc := helpers.CreateRequest(tc.Method, tc.Endpoint, tc.Request)
			res, err := requestFunc(server, providerServer)
			if !errors.Is(err, tc.WantErr) {
				t.Fatalf("\nwant:\n%v\ngot:\n%v", tc.WantErr, err)
			}

			if !bytes.Equal(wantDataBytes, res) {
				t.Errorf("\nwant:\n%s\ngot:\n%s", tc.WantData, res)
			}
		})
	}
}

func TestBedrockProxy_Streaming(t *testing.T) {
	wantSSE := "data: test streaming response\n\n"

	streamTest := helpers.TestStruct[openai.ChatCompletionRequest, any]{
		Name:     "chat request with streaming should return SSE headers",
		Method:   "POST",
		Endpoint: "/openai/v1/chat/completions",
		Request: openai.ChatCompletionRequest{
			Model:  "testmodel",
			Stream: true,
			Messages: []openai.Message{
				{Role: "user", Content: "test streaming prompt"},
			},
		},
		WantStatus: http.StatusOK,
	}

	t.Run(streamTest.Name, func(t *testing.T) {
		mockResponse := func(h map[string]http.HandlerFunc) error {
			h[streamTest.Endpoint] = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(wantSSE))
			}
			return nil
		}

		if err := mockResponse(handlers); err != nil {
			t.Fatal(err)
		}

		requestFunc := helpers.CreateRequestWithResponse(streamTest.Method, streamTest.Endpoint, streamTest.Request)
		resBody, resp, err := requestFunc(server, providerServer)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if resp.StatusCode != streamTest.WantStatus {
			t.Fatalf("want status: %d, got: %d", streamTest.WantStatus, resp.StatusCode)
		}

		contentType := resp.Header.Get("Content-Type")
		if contentType != "text/event-stream; charset=utf-8" {
			t.Errorf("expected Content-Type = text/event-stream; charset=utf-8, got: %s", contentType)
		}

		if string(resBody) != wantSSE {
			t.Errorf("expected SSE body %q, got %q", wantSSE, string(resBody))
		}
	})
}

func TestBedrockEmbeddingsProxy(t *testing.T) {
	cases := []helpers.TestStruct[any, any]{
		{
			Name:     "embeddings request should return correct openai response",
			Method:   "POST",
			Endpoint: "/openai/v1/embeddings",
			Request: openai.EmbedRequest{
				Model: "amazon.titan-embed-text-v2:0",
				Input: "Hello from Titan embeddings test.",
			},
			WantData: openai.EmbeddingList{
				Model: "amazon.titan-embed-text-v2:0",
				Data: []openai.Embedding{
					{
						Embedding: make([]float32, 5)},
				},
			},
			WantErr:    nil,
			WantStatus: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			wantDataBytes, err := json.Marshal(tc.WantData)
			if err != nil {
				t.Fatal(err)
			}

			mockResponseFunc := helpers.MockResponse(tc.Endpoint, wantDataBytes, tc.WantErr, tc.WantStatus)
			err = mockResponseFunc(handlers)
			if err != nil {
				t.Fatal(err)
			}

			requestFunc := helpers.CreateRequest(tc.Method, tc.Endpoint, tc.Request)
			res, err := requestFunc(server, providerServer)
			if !errors.Is(err, tc.WantErr) {
				t.Fatalf("\nwant:\n%v\ngot:\n%v", tc.WantErr, err)
			}

			if !bytes.Equal(wantDataBytes, res) {
				t.Errorf("\nwant:\n%s\ngot:\n%s", tc.WantData, res)
			}
		})
	}
}

func TestBedrockResponsesEndpointUnsupported(t *testing.T) {
	requestBody := map[string]any{
		"model": "anthropic.claude-v2",
		"input": "test prompt",
		"response_format": map[string]any{
			"type": "json_object",
		},
	}

	requestBytes, err := json.Marshal(requestBody)
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodPost, server.URL+"/openai/v1/responses", bytes.NewReader(requestBytes))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("want status: %d, got: %d", http.StatusBadRequest, resp.StatusCode)
	}
}
