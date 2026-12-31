package ollama_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	ollamaapi "github.com/ollama/ollama/api"
	"github.com/ollama/ollama/openai"
	"github.com/spf13/pflag"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/test/helpers"
)

func init() {
	_ = pflag.Set("provider", "ollama")
	_ = pflag.Set("provider-tokens", "test")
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
func TestOllamaEmbeddings(t *testing.T) {
	cases := []helpers.TestStruct[any, any]{
		{
			Name:     "embeddings request should return correct response",
			Method:   "POST",
			Endpoint: "/openai/v1/embeddings",
			Request: openai.EmbedRequest{
				Model: "testmodel",
				Input: []string{"test input"},
			},
			WantData: openai.EmbeddingList{
				Object: "list",
				Data: []openai.Embedding{
					{
						Object:    "embedding",
						Embedding: []float32{0.1, 0.2, 0.3},
						Index:     0,
					},
				},
				Model: "testmodel",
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
			gotBytes, err := requestFunc(server, providerServer)

			if tc.WantErr != nil {
				if err == nil {
					t.Fatalf("expected error %v, got nil", tc.WantErr)
				}
				return
			}

			if err != nil {
				t.Fatal(err)
			}

			var got openai.EmbeddingList
			err = json.Unmarshal(gotBytes, &got)
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(gotBytes, wantDataBytes) {
				t.Errorf("got %s, want %s", gotBytes, wantDataBytes)
			}
		})
	}
}

func TestOllamaToolCalling(t *testing.T) {
	cases := []helpers.TestStruct[any, any]{
		{
			Name:     "chat request with tool calls should return correct openai response",
			Method:   "POST",
			Endpoint: "/openai/v1/chat/completions",
			Request: openai.ChatCompletionRequest{
				Model: "testmodel",
				Messages: []openai.Message{{
					Role:    "user",
					Content: "test prompt with tool call",
				}},
				Stream: false,
			},
			WantData: openai.ChatCompletion{
				Model: "testmodel",
				Choices: []openai.Choice{{
					Message: openai.Message{
						Role:    "assistant",
						Content: "test response",
						ToolCalls: []openai.ToolCall{{
							Function: struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							}{
								Name:      "test_function",
								Arguments: `{"arg1": "value1", "arg2": "value2"}`,
							},
						}},
					},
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
				t.Errorf("\nwant:\n%s\ngot:\n%s", wantDataBytes, res)
			}
		})
	}
}

func TestOllamaAIProxy(t *testing.T) {
	cases := []helpers.TestStruct[any, any]{
		{
			Name:     "chat request should return correct ollama response",
			Method:   "POST",
			Endpoint: "/api/chat",
			Request: ollamaapi.ChatRequest{
				Model: "testmodel",
				Messages: []ollamaapi.Message{{
					Role:    "user",
					Content: "test prompt",
				}},
			},
			WantData: ollamaapi.ChatResponse{
				Model: "testmodel",
				Message: ollamaapi.Message{
					Role:    "user",
					Content: "test response",
				},
			},
			WantErr:    nil,
			WantStatus: http.StatusOK,
		},
		{
			Name:     "chat request should return correct openai response",
			Method:   "POST",
			Endpoint: "/openai/v1/chat/completions",
			Request: openai.ChatCompletionRequest{
				Model: "testmodel",
				Messages: []openai.Message{{
					Role:    "user",
					Content: "test prompt",
				}},
				Stream: false,
			},
			WantData: openai.ChatCompletion{
				Model: "testmodel",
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

func TestOllamaResponsesEndpointUnsupported(t *testing.T) {
	requestBody := map[string]any{
		"model": "testmodel",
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
