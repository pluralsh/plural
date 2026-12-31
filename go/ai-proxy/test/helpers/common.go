package helpers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"

	"github.com/gorilla/mux"
	"github.com/spf13/pflag"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/api/ollama"
	"github.com/pluralsh/plural/go/ai-proxy/api/openai"
	"github.com/pluralsh/plural/go/ai-proxy/args"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
	"github.com/pluralsh/plural/go/ai-proxy/proxy"
)

func SetupServer() (*httptest.Server, error) {
	router := mux.NewRouter()
	tokenRotator := helpers.NewRoundRobinTokenRotator(args.ProviderTokens())
	p, err := proxy.NewOllamaTranslationProxy(args.Provider(), args.ProviderHost(), args.ProviderServiceAccount(), tokenRotator)
	if err != nil {
		if args.Provider() == api.ProviderBedrock {

		} else {
			klog.ErrorS(err, "Could not create proxy")
			os.Exit(1)
		}
	} else {
		router.HandleFunc(ollama.EndpointChat, p.Proxy())
	}

	if args.OpenAICompatible() {
		overlays := args.Overlays()
		op, err := proxy.NewOpenAIProxy(args.Provider(), args.ProviderHost(), args.ProviderAwsRegion(), tokenRotator, overlays)
		if err != nil {
			klog.ErrorS(err, "Could not create proxy")
			os.Exit(1)
		}
		ep, err := proxy.NewOpenAIEmbeddingsProxy(args.Provider(), args.ProviderHost(), args.ProviderAwsRegion(), tokenRotator, overlays)
		if err != nil {
			klog.ErrorS(err, "Could not create embedding proxy")
			os.Exit(1)
		}
		router.HandleFunc(openai.EndpointChat, op.Proxy())
		router.HandleFunc(openai.EndpointResponses, op.Proxy())
		router.HandleFunc(openai.EndpointEmbeddings, ep.Proxy())

		if args.Provider() == api.ProviderOpenAI {
			aud, err := proxy.NewOpenAIAudioProxy(args.Provider(), args.ProviderHost(), args.ProviderAwsRegion(), tokenRotator)
			if err != nil {
				klog.ErrorS(err, "Could not create OpenAI audio proxy")
				os.Exit(1)
			}
			router.HandleFunc(openai.EndpointAudioTranscriptions, aud.Proxy())
			router.HandleFunc(openai.EndpointAudioTranslations, aud.Proxy())
		}
	}

	return httptest.NewServer(router), nil
}
func SetupProviderServer(handlers map[string]http.HandlerFunc) (*httptest.Server, error) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if handler, exists := handlers[request.URL.Path]; exists {
			handler(response, request)
			delete(handlers, request.URL.Path)
		}
	}))

	// Wherever it lands, so test packages running in parallel never fight over a port.  The proxies under test are
	// pointed at it through the provider host, which is why this has to run before SetupServer.
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		return nil, err
	}
	// spelled as the hosts these tests have always used, which is the form the proxies take a local provider in
	if err := pflag.Set("provider-host", fmt.Sprintf("localhost:%d", l.Addr().(*net.TCPAddr).Port)); err != nil {
		_ = l.Close()
		return nil, err
	}

	if err := server.Listener.Close(); err != nil {
		klog.Warningf("failed to close test server listener: %v", err)
	}
	server.Listener = l
	server.Start()

	return server, nil
}

func CreateRequest[T any](method string, endpoint string, body T) func(requestServer *httptest.Server, externalServer *httptest.Server) ([]byte, error) {
	return func(requestServer *httptest.Server, externalServer *httptest.Server) ([]byte, error) {
		bodyBytes, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}

		req, err := http.NewRequest(
			method,
			fmt.Sprintf("%s/%s", externalServer.URL, strings.TrimLeft(endpoint, "/")),
			io.NopCloser(bytes.NewReader(bodyBytes)),
		)
		if err != nil {
			return nil, err
		}

		res, err := requestServer.Client().Do(req)
		if err != nil {
			return nil, err
		}

		return io.ReadAll(res.Body)
	}
}

func CreateRequestWithResponse[T any](method string, endpoint string, body T) func(requestServer *httptest.Server, externalServer *httptest.Server) ([]byte, *http.Response, error) {
	return func(requestServer *httptest.Server, externalServer *httptest.Server) ([]byte, *http.Response, error) {
		bodyBytes, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}

		url := fmt.Sprintf("%s/%s", externalServer.URL, strings.TrimLeft(endpoint, "/"))
		req, err := http.NewRequest(method, url, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", "application/json")

		res, err := requestServer.Client().Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer func() {
			if cerr := res.Body.Close(); cerr != nil && err == nil {
				err = cerr
			}
		}()

		responseBytes, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, nil, err
		}

		return responseBytes, res, nil
	}
}

func MockResponse(endpoint string, response []byte, err error, status int) func(handlers map[string]http.HandlerFunc) error {
	return func(handlers map[string]http.HandlerFunc) error {
		if _, exists := handlers[endpoint]; exists {
			return fmt.Errorf("handler for endpoint %s already exists", endpoint)
		}

		handlers[endpoint] = func(writer http.ResponseWriter, _ *http.Request) {
			writer.WriteHeader(status)

			if err != nil {
				_, _ = writer.Write([]byte(err.Error()))
				return
			}

			_, _ = writer.Write(response)
		}

		return nil
	}
}
