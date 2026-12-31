package egress

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocfilterv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

// fakeProcStream feeds Process a fixed sequence of messages and records its responses.
type fakeProcStream struct {
	grpc.ServerStream
	ctx  context.Context
	in   []*extprocv3.ProcessingRequest
	out  []*extprocv3.ProcessingResponse
	next int
}

func (s *fakeProcStream) Context() context.Context { return s.ctx }

func (s *fakeProcStream) Recv() (*extprocv3.ProcessingRequest, error) {
	if s.next >= len(s.in) {
		return nil, io.EOF
	}
	s.next++
	return s.in[s.next-1], nil
}

func (s *fakeProcStream) Send(r *extprocv3.ProcessingResponse) error {
	s.out = append(s.out, r)
	return nil
}

const devboxWorker = "spiffe://substrate-actor.local/worker-for-actor/devboxes/box-1-i1"

func requestHeaders(identity, method, authority, path string) *extprocv3.ProcessingRequest {
	req := &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{
		RequestHeaders: &extprocv3.HttpHeaders{Headers: headerMap(":method", method, ":authority", authority, ":path", path)},
	}}
	if identity != "" {
		req.Attributes = map[string]*structpb.Struct{
			"envoy.filters.http.ext_proc": {Fields: map[string]*structpb.Value{ActorIdentityAttribute: structpb.NewStringValue(identity)}},
		}
	}
	return req
}

func responseHeaders(kv ...string) *extprocv3.ProcessingRequest {
	return &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{
		ResponseHeaders: &extprocv3.HttpHeaders{Headers: headerMap(kv...)},
	}}
}

func headerMap(kv ...string) *corev3.HeaderMap {
	m := &corev3.HeaderMap{}
	for i := 0; i+1 < len(kv); i += 2 {
		m.Headers = append(m.Headers, &corev3.HeaderValue{Key: kv[i], RawValue: []byte(kv[i+1])})
	}
	return m
}

type authzFixture struct {
	srv      *authzServer
	ingest   *fakeIngest
	resolver *fakeResolver
	reported chan *devboxv1.ReportPullRequestRequest
}

func newAuthzFixture(t *testing.T, info *InstanceInfo) *authzFixture {
	t.Helper()
	ingest := &fakeIngest{creds: tokenCreds(time.Now, time.Hour)}
	resolver := &fakeResolver{actors: map[string]*InstanceInfo{}}
	if info != nil {
		resolver.actors["devboxes/box-1-i1"] = info
	}
	reported := make(chan *devboxv1.ReportPullRequestRequest, 4)
	creds := newCredentialCache(ingest, logr.Discard())
	srv := &authzServer{
		actors:   newActorCache(resolver, time.Minute),
		creds:    creds,
		gitlab:   newGitLabResolver(creds),
		ingest:   ingest,
		log:      logr.Discard(),
		now:      time.Now,
		reported: func(r *devboxv1.ReportPullRequestRequest, _ error) { reported <- r },
	}
	return &authzFixture{srv: srv, ingest: ingest, resolver: resolver, reported: reported}
}

func (f *authzFixture) process(t *testing.T, msgs ...*extprocv3.ProcessingRequest) []*extprocv3.ProcessingResponse {
	t.Helper()
	s := &fakeProcStream{ctx: context.Background(), in: msgs}
	if err := f.srv.Process(s); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(s.out) != len(msgs) {
		t.Fatalf("got %d responses for %d messages", len(s.out), len(msgs))
	}
	return s.out
}

func testInstance() *InstanceInfo {
	return &InstanceInfo{
		InstanceID:          "i1",
		BoxID:               "box-1",
		SCMHosts:            []string{"github.com", "gitlab.example.com"},
		SCMProviders:        map[string]string{"gitlab.example.com": "gitlab"},
		AllowedRepositories: []string{"https://github.com/pluralsh/console.git", "git@gitlab.example.com:team/svc.git"},
	}
}

// verdict is "continue" or the immediate response's status code and body.
func verdict(r *extprocv3.ProcessingResponse) (int, string) {
	if ir := r.GetImmediateResponse(); ir != nil {
		return int(ir.GetStatus().GetCode()), string(ir.GetBody())
	}
	if r.GetRequestHeaders() == nil {
		return -1, "unexpected response type"
	}
	return 0, ""
}

func TestAuthzRequestVerdicts(t *testing.T) {
	cases := []struct {
		name      string
		identity  string
		method    string
		authority string
		path      string
		status    int
		body      string
	}{
		{name: "allowed git fetch", identity: devboxWorker, method: "GET", authority: "github.com", path: "/pluralsh/console.git/info/refs?service=git-upload-pack"},
		{name: "allowed api with port", identity: devboxWorker, method: "GET", authority: "api.github.com:443", path: "/repos/pluralsh/console/commits"},
		{name: "repo off allowlist", identity: devboxWorker, method: "POST", authority: "github.com", path: "/pluralsh/secret/git-receive-pack",
			status: 403, body: "repository github.com/pluralsh/secret is not on this devbox's allowlist (allowed: https://github.com/pluralsh/console.git"},
		{name: "graphql", identity: devboxWorker, method: "POST", authority: "api.github.com", path: "/graphql", status: 403, body: "GraphQL"},
		{name: "search", identity: devboxWorker, method: "GET", authority: "api.github.com", path: "/search/code?q=x", status: 403, body: "search spans repositories"},
		{name: "org wide", identity: devboxWorker, method: "GET", authority: "api.github.com", path: "/orgs/pluralsh/repos", status: 403, body: "can't be tied to a repository"},
		{name: "safe endpoint", identity: devboxWorker, method: "GET", authority: "api.github.com", path: "/rate_limit"},
		{name: "signed storage host", identity: devboxWorker, method: "GET", authority: "objects.githubusercontent.com", path: "/github-production-lfs/abc?X-Amz-Signature=x"},
		{name: "actions log storage host", identity: devboxWorker, method: "GET", authority: "productionresultssa16.blob.core.windows.net", path: "/actions-results/log?sig=x"},
		{name: "non-SCM host", identity: devboxWorker, method: "POST", authority: "pypi.org", path: "/simple/requests/"},
		{name: "gitlab path allowed", identity: devboxWorker, method: "GET", authority: "gitlab.example.com", path: "/team/svc.git/info/refs"},
		{name: "gitlab path denied", identity: devboxWorker, method: "GET", authority: "gitlab.example.com", path: "/team/other.git/info/refs", status: 403},
		{name: "gitlab graphql", identity: devboxWorker, method: "POST", authority: "gitlab.example.com", path: "/api/graphql", status: 403},
		{name: "non-devbox actor", identity: "spiffe://substrate-actor.local/worker-for-actor/other/agent", method: "POST", authority: "api.github.com", path: "/graphql"},
		{name: "no actor identity", method: "POST", authority: "api.github.com", path: "/graphql"},
		{name: "malformed identity", identity: "spiffe://substrate-actor.local/something", method: "POST", authority: "api.github.com", path: "/graphql"},
		{name: "path traversal", identity: devboxWorker, method: "GET", authority: "github.com", path: "/pluralsh/console/../../pluralsh/secret/info/refs", status: 403},
	}
	f := newAuthzFixture(t, testInstance())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := f.process(t, requestHeaders(tc.identity, tc.method, tc.authority, tc.path))
			status, body := verdict(out[0])
			if status != tc.status {
				t.Fatalf("status = %d (%q), want %d", status, body, tc.status)
			}
			if tc.body != "" && !strings.Contains(body, tc.body) {
				t.Fatalf("body %q doesn't contain %q", body, tc.body)
			}
			if status == 403 && !strings.HasPrefix(body, "devbox egress: ") {
				t.Fatalf("403 body should explain itself: %q", body)
			}
		})
	}
}

func TestAuthzEmptyAllowlistAllowsEverything(t *testing.T) {
	info := testInstance()
	info.AllowedRepositories = nil
	f := newAuthzFixture(t, info)
	out := f.process(t, requestHeaders(devboxWorker, "POST", "api.github.com", "/graphql"))
	if status, body := verdict(out[0]); status != 0 {
		t.Fatalf("want continue, got %d %q", status, body)
	}
}

func TestAuthzResolverErrorFailsClosedOnSCMOnly(t *testing.T) {
	f := newAuthzFixture(t, testInstance())
	f.resolver.err = errors.New("core unavailable")
	out := f.process(t,
		requestHeaders(devboxWorker, "GET", "github.com", "/pluralsh/console/info/refs"),
		requestHeaders(devboxWorker, "GET", "pypi.org", "/simple/"),
	)
	if status, _ := verdict(out[0]); status != 503 {
		t.Fatalf("SCM request: want 503, got %d", status)
	}
	if status, _ := verdict(out[1]); status != 0 {
		t.Fatalf("non-SCM request: want continue, got %d", status)
	}
}

func TestAuthzGitLabProjectIDResolution(t *testing.T) {
	var lookups int
	gitlab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups++
		if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer tok-CREDENTIAL_KIND_SCM-") {
			t.Errorf("GitLab lookup sent Authorization %q", got)
		}
		switch r.URL.Path {
		case "/api/v4/projects/42":
			_, _ = io.WriteString(w, `{"id":42,"path_with_namespace":"team/svc"}`)
		case "/api/v4/projects/43":
			_, _ = io.WriteString(w, `{"id":43,"path_with_namespace":"team/other"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gitlab.Close()

	f := newAuthzFixture(t, testInstance())
	f.srv.gitlab.baseURL = func(string) string { return gitlab.URL }

	out := f.process(t,
		requestHeaders(devboxWorker, "GET", "gitlab.example.com", "/api/v4/projects/42/repository/tree"),
		requestHeaders(devboxWorker, "GET", "gitlab.example.com", "/api/v4/projects/42/repository/files/a"),
		requestHeaders(devboxWorker, "GET", "gitlab.example.com", "/api/v4/projects/43/repository/tree"),
		requestHeaders(devboxWorker, "GET", "gitlab.example.com", "/api/v4/projects/99/repository/tree"),
	)
	want := []int{0, 0, 403, 403}
	for i, w := range want {
		if status, body := verdict(out[i]); status != w {
			t.Errorf("request %d: status %d (%q), want %d", i, status, body, w)
		}
	}
	if lookups != 3 {
		t.Errorf("project 42 should be resolved once and cached; got %d lookups", lookups)
	}
}

func TestAuthzGitLabProjectIDResolutionWithBasicCredential(t *testing.T) {
	var auth string
	gitlab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"id":42,"path_with_namespace":"team/svc"}`)
	}))
	defer gitlab.Close()

	f := newAuthzFixture(t, testInstance())
	f.ingest.setCreds(basicSCMCreds("oauth2", tokenCreds(time.Now, time.Hour)))
	f.srv.gitlab.baseURL = func(string) string { return gitlab.URL }

	out := f.process(t, requestHeaders(devboxWorker, "GET", "gitlab.example.com", "/api/v4/projects/42/repository/tree"))
	if status, body := verdict(out[0]); status != 0 {
		t.Fatalf("status %d (%q), want continue", status, body)
	}
	if !strings.HasPrefix(auth, "Bearer tok-CREDENTIAL_KIND_SCM-") {
		t.Fatalf("GitLab REST needs the raw token as a bearer, got Authorization %q", auth)
	}
}

func TestAuthzObservesPullRequestCreation(t *testing.T) {
	f := newAuthzFixture(t, testInstance())
	f.srv.allowDirectPRs = true
	var observed string
	f.srv.onReport = func(_ *InstanceInfo, url string) { observed = url }

	out := f.process(t,
		requestHeaders(devboxWorker, "POST", "api.github.com", "/repos/pluralsh/console/pulls"),
		responseHeaders(":status", "201", "location", "https://api.github.com/repos/pluralsh/console/pulls/1347"),
	)
	if status, _ := verdict(out[0]); status != 0 {
		t.Fatalf("PR creation should be allowed, got %d", status)
	}
	if mo := out[0].GetModeOverride(); mo.GetResponseHeaderMode() != extprocfilterv3.ProcessingMode_SEND {
		t.Fatalf("PR creation should ask for response headers, got %+v", mo)
	}
	if out[1].GetResponseHeaders() == nil {
		t.Fatalf("response headers must be answered with a HeadersResponse, got %+v", out[1])
	}

	select {
	case r := <-f.reported:
		if r.GetInstanceId() != "i1" || r.GetUrl() != "https://github.com/pluralsh/console/pull/1347" || r.GetNumber() != 1347 ||
			r.GetProvider() != "github" || r.GetRepository() != "https://github.com/pluralsh/console" ||
			r.GetActorId() != "spiffe://substrate-actor.local/actor/devboxes/box-1-i1" || r.GetObservedAt() == nil {
			t.Fatalf("unexpected report %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PR creation was not reported")
	}
	if observed != "https://github.com/pluralsh/console/pull/1347" {
		t.Fatalf("onReport got %q", observed)
	}
}

func TestAuthzIgnoresFailedPullRequestCreation(t *testing.T) {
	f := newAuthzFixture(t, testInstance())
	f.srv.allowDirectPRs = true
	f.process(t,
		requestHeaders(devboxWorker, "POST", "api.github.com", "/repos/pluralsh/console/pulls"),
		responseHeaders(":status", "422"),
		// a later request on the same stream isn't a PR creation
		requestHeaders(devboxWorker, "GET", "api.github.com", "/repos/pluralsh/console"),
		responseHeaders(":status", "201", "location", "https://api.github.com/repos/pluralsh/console/pulls/9"),
	)
	select {
	case r := <-f.reported:
		t.Fatalf("unexpected report %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAuthzDeniedPullRequestIsNotObserved(t *testing.T) {
	f := newAuthzFixture(t, testInstance())
	out := f.process(t, requestHeaders(devboxWorker, "POST", "api.github.com", "/repos/pluralsh/secret/pulls"))
	if status, _ := verdict(out[0]); status != int(typev3.StatusCode_Forbidden) {
		t.Fatalf("want 403, got %d", status)
	}
}

func requestBody(body string) *extprocv3.ProcessingRequest {
	return &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestBody{
		RequestBody: &extprocv3.HttpBody{Body: []byte(body), EndOfStream: true},
	}}
}

// refusal checks a response is the 403 pointing at the devbox MCP, in the JSON CLIs print.
func refusal(t *testing.T, r *extprocv3.ProcessingResponse) {
	t.Helper()
	ir := r.GetImmediateResponse()
	if ir == nil || ir.GetStatus().GetCode() != typev3.StatusCode_Forbidden {
		t.Fatalf("want a 403, got %+v", r)
	}
	var body struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(ir.GetBody(), &body); err != nil {
		t.Fatalf("body isn't JSON: %v", err)
	}
	if !strings.Contains(body.Message, "create_pull_request") || len(body.Errors) != 1 || body.Errors[0].Message != body.Message {
		t.Fatalf("body doesn't point at the devbox MCP: %s", ir.GetBody())
	}
}

func TestAuthzRefusesPullRequestsThroughTheAPI(t *testing.T) {
	f := newAuthzFixture(t, testInstance())
	for _, path := range []string{"/repos/pluralsh/console/pulls"} {
		out := f.process(t, requestHeaders(devboxWorker, "POST", "api.github.com", path))
		refusal(t, out[0])
	}
	out := f.process(t, requestHeaders(devboxWorker, "POST", "gitlab.example.com", "/api/v4/projects/team%2Fsvc/merge_requests"))
	refusal(t, out[0])

	// reading PRs is fine
	out = f.process(t, requestHeaders(devboxWorker, "GET", "api.github.com", "/repos/pluralsh/console/pulls"))
	if status, body := verdict(out[0]); status != 0 {
		t.Fatalf("listing PRs: %d %q", status, body)
	}

	// the golden boot isn't an agent at work
	golden := testInstance()
	golden.Golden = true
	out = newAuthzFixture(t, golden).process(t, requestHeaders(devboxWorker, "POST", "api.github.com", "/repos/pluralsh/console/pulls"))
	if status, body := verdict(out[0]); status != 0 {
		t.Fatalf("golden boot: %d %q", status, body)
	}
}

func TestAuthzRefusesGraphQLPullRequestMutations(t *testing.T) {
	info := testInstance()
	// GraphQL is only reachable without an allowlist; with one it's refused outright
	info.AllowedRepositories = nil
	f := newAuthzFixture(t, info)

	ghCreate := `{"query":"mutation PullRequestCreate($input:CreatePullRequestInput!){createPullRequest(input: $input){pullRequest{id,url}}}","variables":{"input":{"title":"x"}}}`
	out := f.process(t, requestHeaders(devboxWorker, "POST", "api.github.com", "/graphql"), requestBody(ghCreate))
	if mo := out[0].GetModeOverride(); mo.GetRequestBodyMode() != extprocfilterv3.ProcessingMode_BUFFERED_PARTIAL {
		t.Fatalf("GraphQL should ask for its body, got %+v", mo)
	}
	refusal(t, out[1])

	glCreate := `[{"query":"mutation { mergeRequestCreate(input: {projectPath: \"team/svc\", title: \"x\", sourceBranch: \"a\", targetBranch: \"main\"}) { mergeRequest { webUrl } } }"}]`
	out = f.process(t, requestHeaders(devboxWorker, "POST", "gitlab.example.com", "/api/graphql"), requestBody(glCreate))
	refusal(t, out[1])

	// a body cut short at the buffer limit is matched as text
	out = f.process(t, requestHeaders(devboxWorker, "POST", "api.github.com", "/graphql"), requestBody(ghCreate[:120]))
	refusal(t, out[1])

	// queries, even ones naming the mutation, pass
	query := `{"query":"query { repository(owner:\"pluralsh\", name:\"console\") { pullRequests(first: 1) { nodes { title } } } }","variables":{"note":"createPullRequest("}}`
	out = f.process(t, requestHeaders(devboxWorker, "POST", "api.github.com", "/graphql"), requestBody(query))
	if out[1].GetRequestBody() == nil {
		t.Fatalf("a query should pass, got %+v", out[1])
	}

	// with direct PRs allowed, the body isn't asked for
	f.srv.allowDirectPRs = true
	out = f.process(t, requestHeaders(devboxWorker, "POST", "api.github.com", "/graphql"))
	if out[0].GetModeOverride() != nil {
		t.Fatalf("unexpected mode override %+v", out[0].GetModeOverride())
	}
}

func TestAntigravityDirectModelPolicy(t *testing.T) {
	info := testInstance()
	info.AgentBilling = map[string]string{"AGENT_TYPE_AGY": "BILLING_MODE_API_KEY"}
	info.GeminiModels = []string{"gemini-3.1-pro", "gemini-4-neon"}
	f := newAuthzFixture(t, info)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"POST", "/v1beta/models/gemini-3.1-pro-preview:streamGenerateContent?alt=sse", 0},
		{"POST", "/v1beta/models/gemini-4-neon:streamGenerateContent", 0},
		{"POST", "/v1beta/models/gemini-3.1-flash-lite:streamGenerateContent", 403},
		{"POST", "/v1beta/models/gemini-4-carbon:streamGenerateContent", 403},
		{"GET", "/v1beta/models/gemini-4-neon:streamGenerateContent", 403},
		{"POST", "/v1beta/files", 403},
	} {
		out := f.process(t, requestHeaders(devboxWorker, tc.method, geminiAPIHost, tc.path))
		if got, _ := verdict(out[0]); got != tc.status {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, got, tc.status)
		}
	}
}

func TestAntigravityLoginEndpoints(t *testing.T) {
	info := testInstance()
	info.AgentBilling = map[string]string{"agy": "subscription"}
	f := newAuthzFixture(t, info)
	for _, tc := range []struct {
		method, host, path string
		status             int
	}{
		{"GET", "www.googleapis.com:443", "/oauth2/v2/userinfo", 0},
		{"GET", "businessaicode.googleapis.com", "/v1beta:fetchLicenses", 0},
		{"GET", "www.googleapis.com", "/drive/v3/files", 403},
		{"POST", "www.googleapis.com", "/upload/storage/v1/b/bucket/o", 403},
		{"POST", "www.googleapis.com", "/oauth2/v2/userinfo", 403},
		{"GET", "www.googleapis.com", "/oauth2/v2/userinfo?alt=media", 403},
		{"GET", "www.googleapis.com", "/oauth2/v2/userinfo/../other", 403},
		{"GET", "businessaicode.googleapis.com", "/v1beta:other", 403},
		{"POST", "businessaicode.googleapis.com", "/v1beta:fetchLicenses", 403},
	} {
		req := requestHeaders(devboxWorker, tc.method, tc.host, tc.path)
		h := req.GetRequestHeaders().Headers
		h.Headers = append(h.Headers, headerMap(":scheme", "https").Headers...)
		out := f.process(t, req)
		if got, _ := verdict(out[0]); got != tc.status {
			t.Errorf("%s %s%s: got %d, want %d", tc.method, tc.host, tc.path, got, tc.status)
		}
	}
}

func TestAntigravityLoginRequiresHTTPS(t *testing.T) {
	info := testInstance()
	info.AgentBilling = map[string]string{"agy": "subscription"}
	f := newAuthzFixture(t, info)
	for _, extra := range [][]string{{":scheme", "http"}, {":scheme", "https", "x-http-method-override", "POST"}} {
		req := requestHeaders(devboxWorker, "GET", agyUserInfoHost, "/oauth2/v2/userinfo")
		h := req.GetRequestHeaders().Headers
		h.Headers = append(h.Headers, headerMap(extra...).Headers...)
		if status, _ := verdict(f.process(t, req)[0]); status != 403 {
			t.Fatalf("expected 403, got %d", status)
		}
	}
}

func TestAntigravityLoginResolutionFailure(t *testing.T) {
	f := newAuthzFixture(t, testInstance())
	f.resolver.err = errors.New("temporary error")
	out := f.process(t, requestHeaders(devboxWorker, "GET", "www.googleapis.com", "/drive/v3/files"))
	if status, _ := verdict(out[0]); status != 503 {
		t.Fatalf("expected 503, got %d", status)
	}
}

func TestAntigravityRetainsRunnerAccess(t *testing.T) {
	for _, tc := range []struct {
		entry AllowEntry
		want  int
	}{
		{AllowEntry{Host: "www.googleapis.com"}, 0},
		{AllowEntry{Host: "*.googleapis.com", Port: 443}, 0},
		{AllowEntry{Host: "*", Passthrough: true}, 0},
		{AllowEntry{Host: "www.googleapis.com", Passthrough: true}, 0},
		{AllowEntry{Host: "*.com"}, 403},
		{AllowEntry{Host: "www.googleapis.com", Port: 8443}, 403},
		{AllowEntry{Host: "www.googleapis.com", Cleartext: true}, 403},
	} {
		info := testInstance()
		info.AgentBilling = map[string]string{"AGENT_TYPE_AGY": "BILLING_MODE_SUBSCRIPTION"}
		info.HTTPAllowlist = []AllowEntry{tc.entry}
		f := newAuthzFixture(t, info)
		out := f.process(t, requestHeaders(devboxWorker, "GET", agyUserInfoHost, "/oauth2/v3/certs"))
		if status, _ := verdict(out[0]); status != tc.want {
			t.Errorf("%+v: got %d, want %d", tc.entry, status, tc.want)
		}
		if tc.entry.Passthrough {
			for _, r := range BuildPolicy(*info).Rules {
				if r.Host == agyUserInfoHost && r.Scheme != SchemeTLSPassthrough {
					t.Errorf("%+v: login rule shadowed passthrough", tc.entry)
				}
			}
		}
	}
}
