package egress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocfilterv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/go-logr/logr"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/gateway/egress/rules"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/gateway/egress/scmpath"
)

// ActorIdentityAttribute is the CEL request attribute atenet-egress attaches to additional ext_proc calls: the
// verified actor's spiffe://<td>/worker-for-actor/<atespace>/<name>.
const ActorIdentityAttribute = "filter_state['dev.ate.actor.identity']"

const (
	gitlabResolveTimeout = 1500 * time.Millisecond
	reportTimeout        = 10 * time.Second
	maxListedRepos       = 10
)

// authzServer is devbox-egress-authz, the Envoy ext_proc atenet-egress runs after its own policy (section 4.7). For
// devbox actors it allows a request on an SCM host only when it can be tied to an allowlisted repository, and it
// reports PRs created outside the devbox MCP (section 4.10). It also restricts direct Gemini keys to model generation.
type authzServer struct {
	extprocv3.UnimplementedExternalProcessorServer

	actors *actorCache
	// creds mints the instance's console credential for console sign-in boxes (see consoleSignIn)
	creds  *credentialCache
	gitlab *gitlabResolver
	ingest devboxv1.IngestClient
	log    logr.Logger
	now    func() time.Time
	// reported receives every PR report after it is sent; tests use it to wait.
	reported func(*devboxv1.ReportPullRequestRequest, error)
	// onReport lets the MCP's PR registry learn about observed PRs.
	onReport func(info *InstanceInfo, url string)
	// allowDirectPRs lets PR creations through the SCM's API pass, observed; otherwise they're refused in favour
	// of the devbox MCP.
	allowDirectPRs bool
}

// followUp is what a request's later messages need from its headers.
type followUp struct {
	// pr is a PR-creation request waiting for its response headers.
	pr *pendingPR
	// graphQL is a GraphQL request whose body is checked for a PR-creating mutation.
	graphQL *InstanceInfo
}

// pendingPR is a PR-creation request waiting for its response headers.
type pendingPR struct {
	info  *InstanceInfo
	actor string
	pc    *scmpath.PullRequestCreate
}

func (s *authzServer) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	ctx := stream.Context()
	var pending followUp
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}

		var resp *extprocv3.ProcessingResponse
		switch r := req.GetRequest().(type) {
		case *extprocv3.ProcessingRequest_RequestHeaders:
			resp, pending = s.onRequestHeaders(ctx, req, r.RequestHeaders)
		case *extprocv3.ProcessingRequest_ResponseHeaders:
			if pending.pr != nil {
				s.onResponseHeaders(pending.pr, r.ResponseHeaders)
				pending.pr = nil
			}
			resp = &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseHeaders{
				ResponseHeaders: &extprocv3.HeadersResponse{},
			}}
		case *extprocv3.ProcessingRequest_RequestBody:
			resp = &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestBody{RequestBody: &extprocv3.BodyResponse{}}}
			if info := pending.graphQL; info != nil && createsPullRequest(r.RequestBody.GetBody()) {
				s.log.Info("refused a pull request opened through the SCM's GraphQL API", "instance", info.InstanceID)
				resp = directPullRequestRefused()
			}
			pending.graphQL = nil
		case *extprocv3.ProcessingRequest_ResponseBody:
			resp = &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseBody{ResponseBody: &extprocv3.BodyResponse{}}}
		case *extprocv3.ProcessingRequest_RequestTrailers:
			resp = &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestTrailers{RequestTrailers: &extprocv3.TrailersResponse{}}}
		case *extprocv3.ProcessingRequest_ResponseTrailers:
			resp = &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseTrailers{ResponseTrailers: &extprocv3.TrailersResponse{}}}
		default:
			continue
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}

// ConsoleInstanceHeader names the devbox instance a console-host request came from. Egress overwrites it on
// every console request from a box, so console can hold a user's own sign-in arriving from a box (in a header, a
// session or a websocket's params) to the instance's owner and its runner's setting; a client elsewhere sending it only
// restricts itself.
const ConsoleInstanceHeader = "x-plural-devbox-instance"

// consoleRequest tags a console-host request with its instance. Unless its runner allows console sign-in,
// Substrate has already replaced its Authorization with the instance's console credential. If it does, Substrate
// injects nothing for the host (see BuildPolicy), so here the box's own clients, which send the placeholder, get
// that credential, while any other Authorization (a sign-in made in the box's browser, say) passes through for
// console to check.
func (s *authzServer) consoleRequest(ctx context.Context, info *InstanceInfo, headers map[string]string) *extprocv3.ProcessingResponse {
	set := []*corev3.HeaderValueOption{overwriteHeader(ConsoleInstanceHeader, info.InstanceID)}
	if info.ConsoleSignIn && isPlaceholderAuthorization(headers["authorization"]) {
		if s.creds == nil {
			return immediate(typev3.StatusCode_ServiceUnavailable, "no console credential for this devbox")
		}
		cred, err := s.creds.get(ctx, credKey{instanceID: info.InstanceID, kind: KindConsole})
		if err != nil {
			s.log.V(1).Info("console credential unavailable", "instance", info.InstanceID, "error", err)
			return immediate(typev3.StatusCode_ServiceUnavailable, "can't get this devbox's console credential right now; retry shortly")
		}
		set = append(set, overwriteHeader("authorization", string(cred.value)))
	}
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestHeaders{
		RequestHeaders: &extprocv3.HeadersResponse{Response: &extprocv3.CommonResponse{
			HeaderMutation: &extprocv3.HeaderMutation{SetHeaders: set},
		}},
	}}
}

// the box's clients ask for the instance's credential with the placeholder (harness.PlaceholderKey), which
// Substrate would otherwise replace; anything else is someone's own credential
func isPlaceholderAuthorization(v string) bool {
	return v != "" && strings.Contains(v, devboxPlaceholder)
}

// devboxPlaceholder mirrors harness.PlaceholderKey, which the gateway can't import
const devboxPlaceholder = "plural-devbox-placeholder"

func overwriteHeader(key, value string) *corev3.HeaderValueOption {
	return &corev3.HeaderValueOption{
		Header:       &corev3.HeaderValue{Key: key, RawValue: []byte(value)},
		AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
	}
}

func continueRequest() *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestHeaders{
		RequestHeaders: &extprocv3.HeadersResponse{},
	}}
}

func immediate(code typev3.StatusCode, msg string) *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ImmediateResponse{
		ImmediateResponse: &extprocv3.ImmediateResponse{
			Status: &typev3.HttpStatus{Code: code},
			Headers: &extprocv3.HeaderMutation{SetHeaders: []*corev3.HeaderValueOption{{
				Header: &corev3.HeaderValue{Key: "content-type", RawValue: []byte("text/plain; charset=utf-8")},
			}}},
			Body:    []byte("devbox egress: " + msg + "\n"),
			Details: "devbox_egress_authz",
		},
	}}
}

func (s *authzServer) onRequestHeaders(ctx context.Context, req *extprocv3.ProcessingRequest, h *extprocv3.HttpHeaders) (*extprocv3.ProcessingResponse, followUp) {
	headers := flattenHeaders(h.GetHeaders())
	identity := attribute(req.GetAttributes(), ActorIdentityAttribute)
	if identity == "" {
		identity = attribute(h.GetAttributes(), ActorIdentityAttribute) //nolint:staticcheck // older Envoys only attach attributes to the headers message
	}
	if identity == "" {
		// Not an actor request (or not one Substrate attributed): not ours to judge.
		return continueRequest(), followUp{}
	}
	actor, err := ActorIDFromSPIFFEID(identity)
	if err != nil {
		return continueRequest(), followUp{}
	}
	info, err := s.actors.resolve(ctx, actor)
	if errors.Is(err, ErrUnknownActor) {
		return continueRequest(), followUp{}
	}
	host := normalizeHost(headers[":authority"])
	if host == "" {
		host = normalizeHost(headers["host"])
	}
	loginHost := host == agyUserInfoHost || host == agyLicenseHost
	if err == nil && !info.Golden && host != "" && host == normalizeHost(info.ConsoleHost) {
		return s.consoleRequest(ctx, info, headers), followUp{}
	}
	if err != nil {
		// Without the instance we cannot evaluate SCM or Google policy.
		if loginHost || host == geminiAPIHost || scmpath.ProviderForHost(host, nil) != scmpath.Unknown {
			return immediate(typev3.StatusCode_ServiceUnavailable, "can't resolve this devbox instance right now; retry shortly"), followUp{}
		}
		return continueRequest(), followUp{}
	}

	if loginHost && subscriptionBilling(info.AgentBilling, "agy") && !runnerAllowsHTTPS(info, host) {
		if !allowedAgyLoginRequest(host, headers) {
			return immediate(typev3.StatusCode_Forbidden, "only Antigravity account and license lookups are allowed on this host"), followUp{}
		}
		return continueRequest(), followUp{}
	}

	if host == geminiAPIHost && billsTo(info.AgentBilling, "agy", "api_key") {
		if !allowedGeminiRequest(info.GeminiModels, headers[":method"], headers[":path"]) {
			return immediate(typev3.StatusCode_Forbidden, "the runner does not allow this Gemini model or operation"), followUp{}
		}
		return continueRequest(), followUp{}
	}

	return s.authorizeSCM(ctx, info, identity, host, headers)
}

func (s *authzServer) authorizeSCM(ctx context.Context, info *InstanceInfo, identity, host string, headers map[string]string) (*extprocv3.ProcessingResponse, followUp) {
	provider, ok := scmProviderFor(info, host)
	if !ok {
		return continueRequest(), followUp{}
	}
	method, rawPath := headers[":method"], headers[":path"]
	res := scmpath.Parse(provider, host, method, rawPath)
	display := host + stripQuery(rawPath)

	if res.GitLabProjectID != "" {
		path, err := s.gitlab.resolve(ctx, info, host, res.GitLabProjectID)
		if errors.Is(err, errGitLabProjectNotFound) {
			return immediate(typev3.StatusCode_Forbidden, fmt.Sprintf("GitLab project %s isn't visible to this devbox", res.GitLabProjectID)), followUp{}
		}
		if err != nil {
			s.log.Info("couldn't resolve GitLab project ID", "instance", info.InstanceID, "host", host, "project", res.GitLabProjectID, "error", err.Error())
			return immediate(typev3.StatusCode_ServiceUnavailable, fmt.Sprintf("couldn't resolve GitLab project %s to check it against this devbox's allowlist; retry shortly", res.GitLabProjectID)), followUp{}
		}
		res.Repos = []string{strings.ToLower(host + "/" + path)}
		if res.PullRequest != nil {
			res.PullRequest.Repo = path
		}
	}

	allowed, all := allowlist(info)
	switch {
	case all:
	case res.Safe:
	case !res.Attributable():
		s.log.V(1).Info("denied unattributable SCM request", "instance", info.InstanceID, "method", method, "request", display, "reason", res.Reason)
		return immediate(typev3.StatusCode_Forbidden, fmt.Sprintf("%s %s can't be tied to a repository this devbox may use (%s)", method, display, res.Reason)), followUp{}
	case !anyAllowed(res.Repos, allowed):
		s.log.Info("denied request for a repository outside the allowlist", "instance", info.InstanceID, "method", method, "repository", res.Repos[0])
		return immediate(typev3.StatusCode_Forbidden, fmt.Sprintf("repository %s is not on this devbox's allowlist (allowed: %s)", res.Repos[0], listRepos(info.AllowedRepositories))), followUp{}
	}

	if info.Golden {
		return continueRequest(), followUp{}
	}
	// The instance has a single authenticated git remote at the gateway.
	if info.AgentRun {
		return immediate(typev3.StatusCode_Forbidden, "managed agent runs use the configured git remote and the Console pull request tools"), followUp{}
	}
	if !s.allowDirectPRs {
		switch {
		case res.PullRequest != nil:
			s.log.Info("refused a pull request opened through the SCM's API", "instance", info.InstanceID, "repository", res.PullRequest.RepositoryURL())
			return directPullRequestRefused(), followUp{}
		case res.GraphQL && method == http.MethodPost:
			// The operation is in the body: ask for it. Partially buffered, so a body past Envoy's buffer limit
			// arrives cut short instead of being refused with a 413. Honoured when the filter allows mode
			// overrides; otherwise the body never comes and the request passes.
			resp := continueRequest()
			resp.ModeOverride = &extprocfilterv3.ProcessingMode{
				RequestBodyMode:    extprocfilterv3.ProcessingMode_BUFFERED_PARTIAL,
				ResponseHeaderMode: extprocfilterv3.ProcessingMode_SKIP,
			}
			return resp, followUp{graphQL: info}
		}
	}
	if res.PullRequest == nil {
		return continueRequest(), followUp{}
	}
	resp := continueRequest()
	// Ask for this response's headers. Honoured when the filter allows mode overrides; installs that send every
	// response's headers need nothing.
	resp.ModeOverride = &extprocfilterv3.ProcessingMode{ResponseHeaderMode: extprocfilterv3.ProcessingMode_SEND}
	return resp, followUp{pr: &pendingPR{info: info, actor: identity, pc: res.PullRequest}}
}

// directPullRequestMessage corrects an agent that opened a PR through the SCM's API or CLI. Agents read it from
// the tool output, so it says what to do instead.
const directPullRequestMessage = "Pull requests from a devbox are opened with the devbox MCP server, not the SCM's API or CLI " +
	"(gh pr create, glab mr create, curl), so Plural can track them. Push your branch with git, then call the devbox " +
	"MCP tool create_pull_request, or create_linked_pull_requests for changes across several repositories."

// directPullRequestRefused is a 403 shaped like GitHub's and GitLab's REST and GraphQL errors, so CLIs print the
// message.
func directPullRequestRefused() *extprocv3.ProcessingResponse {
	body, _ := json.Marshal(map[string]any{
		"message": directPullRequestMessage,
		"errors":  []map[string]string{{"message": directPullRequestMessage}},
	})
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ImmediateResponse{
		ImmediateResponse: &extprocv3.ImmediateResponse{
			Status: &typev3.HttpStatus{Code: typev3.StatusCode_Forbidden},
			Headers: &extprocv3.HeaderMutation{SetHeaders: []*corev3.HeaderValueOption{{
				Header: &corev3.HeaderValue{Key: "content-type", RawValue: []byte("application/json; charset=utf-8")},
			}}},
			Body:    body,
			Details: "devbox_egress_direct_pull_request",
		},
	}}
}

// prMutations are the GraphQL fields that open a pull or merge request: GitHub's and GitLab's.
var prMutations = regexp.MustCompile(`\b(createPullRequest|mergeRequestCreate)\s*\(`)

// createsPullRequest reports whether a GraphQL request body (one operation or a batch) runs a mutation opening a
// pull request. A body cut short at Envoy's buffer limit isn't JSON, so its text is matched as it is.
func createsPullRequest(body []byte) bool {
	type op struct {
		Query string `json:"query"`
	}
	var ops []op
	if err := json.Unmarshal(body, &ops); err != nil {
		var one op
		if json.Unmarshal(body, &one) != nil {
			ops = []op{{Query: string(body)}}
		} else {
			ops = []op{one}
		}
	}
	for _, o := range ops {
		if strings.Contains(o.Query, "mutation") && prMutations.MatchString(o.Query) {
			return true
		}
	}
	return false
}

func (s *authzServer) onResponseHeaders(p *pendingPR, h *extprocv3.HttpHeaders) {
	headers := flattenHeaders(h.GetHeaders())
	if headers[":status"] != "201" {
		return
	}
	url, number, ok := p.pc.URL(headers["location"])
	if !ok {
		s.log.Info("observed a PR creation without a usable Location header; not reported", "instance", p.info.InstanceID, "repository", p.pc.RepositoryURL())
		return
	}
	report := &devboxv1.ReportPullRequestRequest{
		InstanceId: p.info.InstanceID,
		ActorId:    actorSPIFFEID(p.actor),
		Url:        url,
		Provider:   reportProvider(p.pc.Provider),
		Repository: p.pc.RepositoryURL(),
		Number:     number,
		ObservedAt: timestamppb.New(s.now()),
	}
	if s.onReport != nil {
		s.onReport(p.info, url)
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), reportTimeout)
		defer cancel()
		_, err := s.ingest.ReportPullRequest(ctx, report)
		if err != nil {
			s.log.Error(err, "reporting an observed PR failed", "instance", report.InstanceId, "url", report.Url)
		}
		if s.reported != nil {
			s.reported(report, err)
		}
	}()
}

// scmProviderFor reports whether host is one of the instance's SCM hosts (or a companion), and its provider.
func scmProviderFor(info *InstanceInfo, host string) (scmpath.Provider, bool) {
	canonical := canonicalSCMHost(host)
	for _, h := range info.SCMHosts {
		if canonicalSCMHost(h) != canonical {
			continue
		}
		overrides := map[string]string{}
		for k, v := range info.SCMProviders {
			overrides[normalizeHost(k)] = v
		}
		if p, ok := overrides[canonical]; ok {
			overrides[host] = p
		}
		return scmpath.ProviderForHost(host, overrides), true
	}
	return scmpath.Unknown, false
}

// allowlist returns the normalized allowlist, or all=true when the box doesn't restrict repositories.
func allowlist(info *InstanceInfo) (map[string]bool, bool) {
	if len(info.AllowedRepositories) == 0 {
		return nil, true
	}
	set := make(map[string]bool, len(info.AllowedRepositories))
	for _, r := range info.AllowedRepositories {
		set[canonicalRepo(scmpath.Normalize(r))] = true
	}
	return set, false
}

func canonicalRepo(id string) string { return rules.CanonicalRepo(id) }

func anyAllowed(repos []string, allowed map[string]bool) bool {
	for _, r := range repos {
		if allowed[canonicalRepo(r)] {
			return true
		}
	}
	return false
}

func listRepos(repos []string) string {
	if len(repos) > maxListedRepos {
		return strings.Join(repos[:maxListedRepos], ", ") + fmt.Sprintf(" and %d more", len(repos)-maxListedRepos)
	}
	return strings.Join(repos, ", ")
}

func reportProvider(p scmpath.Provider) string {
	if p == scmpath.BitbucketDataCenter {
		return string(scmpath.Bitbucket)
	}
	return string(p)
}

// actorSPIFFEID turns the worker-for-actor identity egress attaches into the actor's own SPIFFE ID.
func actorSPIFFEID(id string) string {
	return strings.Replace(id, "/worker-for-actor/", "/actor/", 1)
}

// The CLI sends no query or overrides. Never grant general Google API access
// (including Drive or Storage uploads) to complete account sign-in.
func allowedAgyLoginRequest(host string, headers map[string]string) bool {
	if headers[":scheme"] != SchemeHTTPS || headers[":method"] != http.MethodGet || headers["x-http-method-override"] != "" {
		return false
	}
	switch host {
	case agyUserInfoHost:
		return headers[":path"] == "/oauth2/v2/userinfo"
	case agyLicenseHost:
		return headers[":path"] == "/v1beta:fetchLicenses"
	}
	return false
}

func stripQuery(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		return p[:i]
	}
	return p
}

func flattenHeaders(m *corev3.HeaderMap) map[string]string {
	out := map[string]string{}
	for _, h := range m.GetHeaders() {
		k := strings.ToLower(h.GetKey())
		v := h.GetValue()
		if v == "" && len(h.GetRawValue()) > 0 {
			v = string(h.GetRawValue())
		}
		if existing, ok := out[k]; ok {
			out[k] = existing + "," + v
		} else {
			out[k] = v
		}
	}
	return out
}

func attribute(attrs map[string]*structpb.Struct, name string) string {
	for _, a := range attrs {
		if v, ok := a.GetFields()[name]; ok {
			return v.GetStringValue()
		}
	}
	return ""
}

// gitlabResolver maps GitLab numeric project IDs to paths with the instance's SCM token. IDs never change paths
// in a way that matters for authorization (a renamed project keeps its ID and gets its new path), so answers are
// cached for the life of the process, bounded in size.
type gitlabResolver struct {
	creds   *credentialCache
	client  *http.Client
	baseURL func(host string) string

	mu    sync.Mutex
	paths map[string]string
	group singleflight.Group
}

const maxGitLabPaths = 10000

// errGitLabProjectNotFound means the project doesn't exist or the instance's token can't see it.
var errGitLabProjectNotFound = errors.New("GitLab project not found")

func newGitLabResolver(creds *credentialCache) *gitlabResolver {
	return &gitlabResolver{
		creds:   creds,
		client:  &http.Client{Timeout: gitlabResolveTimeout},
		baseURL: func(host string) string { return "https://" + host },
		paths:   map[string]string{},
	}
}

func (g *gitlabResolver) resolve(ctx context.Context, info *InstanceInfo, host, id string) (string, error) {
	key := host + "/" + id
	g.mu.Lock()
	if p, ok := g.paths[key]; ok {
		g.mu.Unlock()
		return p, nil
	}
	g.mu.Unlock()

	v, err, _ := g.group.Do(key, func() (any, error) {
		ctx, cancel := context.WithTimeout(ctx, gitlabResolveTimeout)
		defer cancel()
		cred, err := g.creds.get(ctx, credKey{instanceID: info.InstanceID, kind: KindSCM, selector: canonicalSCMHost(host)})
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.baseURL(host)+"/api/v4/projects/"+id, nil)
		if err != nil {
			return "", err
		}
		// GitLab's REST API rejects Basic auth, which is what egress injects for basic credentials.
		token, err := RawSCMToken(cred.cred)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", bearerPrefix+token)
		resp, err := g.client.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusNotFound {
			return "", errGitLabProjectNotFound
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("GitLab returned %s", resp.Status)
		}
		var project struct {
			PathWithNamespace string `json:"path_with_namespace"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&project); err != nil {
			return "", err
		}
		if project.PathWithNamespace == "" {
			return "", errors.New("GitLab returned no project path")
		}
		g.mu.Lock()
		if len(g.paths) >= maxGitLabPaths {
			g.paths = map[string]string{}
		}
		g.paths[key] = project.PathWithNamespace
		g.mu.Unlock()
		return project.PathWithNamespace, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

// Match the ACP model selector to the observed Gemini API route. The CLI
// sends reasoning effort separately. Background calls follow the same policy.
func allowedGeminiRequest(models []string, method, rawPath string) bool {
	if method != http.MethodPost {
		return false
	}
	path, _, _ := strings.Cut(rawPath, "?")
	for _, name := range models {
		if name == "gemini-3.1-pro" {
			name = "gemini-3.1-pro-preview"
		}
		if strings.HasPrefix(name, "gemini-") && path == "/v1beta/models/"+name+":streamGenerateContent" {
			return true
		}
	}
	return false
}
