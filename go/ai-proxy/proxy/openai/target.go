package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"

	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	oai "github.com/pluralsh/plural/go/ai-proxy/api/openai"
	"github.com/pluralsh/plural/go/ai-proxy/internal/log"
)

type targetKind int

const (
	targetOpenAI targetKind = iota
	targetMantle
	targetAzure
	targetVertex
)

type mantleMatch int

const (
	mantleMiss mantleMatch = iota
	mantleHit
	mantleRewriteFailed
)

var errVertexResponses = errors.New("Vertex AI does not serve the responses endpoint")
var errBodyTooLarge = errors.New("request body exceeds the configured limit")

type targetContextKey struct{}
type vertexTokenContextKey struct{}

func (o *OpenAIProxy) Proxy() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if o.needsClassification() {
			var ok bool
			r, ok = o.prepare(w, r)
			if !ok {
				return
			}
		}
		o.proxy.ServeHTTP(w, r)
	}
}

func (o *OpenAIProxy) needsClassification() bool {
	if o.embeddings {
		return o.overlays.Azure.Enabled()
	}
	return o.overlays.Mantle.Enabled() || o.overlays.Azure.Enabled() || o.overlays.Vertex.Enabled()
}

func (o *OpenAIProxy) prepare(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	body, err := readBody(r, o.overlays.RequestBodyLimit())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return nil, false
		}
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return nil, false
	}

	var (
		kind targetKind
		out  []byte
	)
	if o.embeddings {
		kind, out = decideEmbeddings(body, o.overlays)
	} else {
		var err error
		kind, out, err = decideChat(r.URL.Path, body, o.overlays)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return nil, false
		}
	}

	ctx := context.WithValue(r.Context(), targetContextKey{}, kind)
	if kind == targetVertex {
		token, tokenErr := o.vertexAccessToken()
		if tokenErr != nil {
			klog.ErrorS(tokenErr, "failed to fetch vertex access token")
			http.Error(w, "failed to authenticate to Vertex AI", http.StatusBadGateway)
			return nil, false
		}
		ctx = context.WithValue(ctx, vertexTokenContextKey{}, token)
	}

	r = r.WithContext(ctx)
	replaceBody(r, out)
	return r, true
}

func decideChat(path string, body []byte, overlays api.Overlays) (targetKind, []byte, error) {
	if overlays.Mantle.Enabled() {
		switch match, out := classifyMantle(body, overlays.Mantle.ModelPrefixes); match {
		case mantleHit:
			return targetMantle, out, nil
		case mantleRewriteFailed:
			return targetOpenAI, body, nil
		}
	}

	model, ok := requestModel(body)
	if !ok {
		return targetOpenAI, body, nil
	}
	if overlays.Azure.Enabled() && hasModelPrefix(model, overlays.Azure.ModelPrefixes) {
		return targetAzure, body, nil
	}
	if overlays.Vertex.Enabled() && hasModelPrefix(model, overlays.Vertex.ModelPrefixes) {
		if path == oai.EndpointResponses {
			return targetOpenAI, body, errVertexResponses
		}
		return targetVertex, body, nil
	}
	return targetOpenAI, body, nil
}

func decideEmbeddings(body []byte, overlays api.Overlays) (targetKind, []byte) {
	if !overlays.Azure.Enabled() {
		return targetOpenAI, body
	}
	model, ok := requestModel(body)
	if !ok || !hasModelPrefix(model, overlays.Azure.EmbeddingPrefixes) {
		return targetOpenAI, body
	}
	return targetAzure, body
}

func classifyMantle(body []byte, prefixes []string) (mantleMatch, []byte) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return mantleMiss, body
	}

	model, ok := payload["model"].(string)
	if !ok || !hasModelPrefix(model, prefixes) {
		return mantleMiss, body
	}
	if strings.HasPrefix(model, "openai.") {
		return mantleHit, body
	}

	payload["model"] = "openai." + model
	rewritten, err := json.Marshal(payload)
	if err != nil {
		klog.ErrorS(err, "failed to rewrite OpenAI model for Amazon Bedrock Mantle")
		return mantleRewriteFailed, body
	}
	return mantleHit, rewritten
}

func requestModel(body []byte) (string, bool) {
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Model == "" {
		return "", false
	}
	return payload.Model, true
}

func hasModelPrefix(model string, prefixes []string) bool {
	for _, prefix := range prefixes {
		prefix = strings.TrimSpace(prefix)
		if prefix != "" && strings.HasPrefix(strings.TrimPrefix(model, "openai."), strings.TrimPrefix(prefix, "openai.")) {
			return true
		}
	}
	return false
}

func targetFrom(ctx context.Context) targetKind {
	kind, _ := ctx.Value(targetContextKey{}).(targetKind)
	return kind
}

func vertexTokenFrom(ctx context.Context) string {
	token, _ := ctx.Value(vertexTokenContextKey{}).(string)
	return token
}

func readBody(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer func() { _ = r.Body.Close() }()

	// A declared length over the limit is rejected before the body is read.
	if limit > 0 && r.ContentLength > limit {
		return nil, errBodyTooLarge
	}

	reader := io.Reader(r.Body)
	if limit > 0 {
		// Read one extra byte so an undeclared body that exceeds the limit is
		// rejected without buffering the rest of it.
		reader = io.LimitReader(r.Body, limit+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		klog.ErrorS(err, "failed to read OpenAI request body")
		return nil, err
	}
	if limit > 0 && int64(len(body)) > limit {
		return nil, errBodyTooLarge
	}
	return body, nil
}

func replaceBody(r *http.Request, body []byte) {
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
}

func routeToMantle(r *httputil.ProxyRequest, modelPrefixes []string) bool {
	if r.Out.Body == nil {
		return false
	}

	body, err := io.ReadAll(r.Out.Body)
	if err != nil {
		klog.ErrorS(err, "failed to read OpenAI request body")
		return false
	}
	defer func() { _ = r.Out.Body.Close() }()

	match, out := classifyMantle(body, modelPrefixes)
	r.Out.Body = io.NopCloser(bytes.NewReader(out))
	if match != mantleHit {
		return false
	}
	if !bytes.Equal(out, body) {
		r.Out.ContentLength = int64(len(out))
		if r.Out.Header == nil {
			r.Out.Header = make(http.Header)
		}
		r.Out.Header.Set("Content-Length", fmt.Sprint(len(out)))
	}
	return true
}

func logProxy(r *httputil.ProxyRequest) {
	klog.V(log.LogLevelDebug).InfoS(
		"proxying request",
		"from", fmt.Sprintf("%s %s", r.In.Method, r.In.URL.Path),
		"to", r.Out.URL.String(),
	)
}
