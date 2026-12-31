package egress

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestManagedSCMRefusesDirectAccess(t *testing.T) {
	info := testInstance()
	info.AgentRun = true
	info.AllowedRepositories = []string{"https://github.com/pluralsh/console.git"}
	f := newAuthzFixture(t, info)
	f.srv.allowDirectPRs = true
	for _, c := range []struct {
		method, host, path string
		allow              bool
	}{
		{"GET", "github.com", "/pluralsh/console.git/info/refs?service=git-upload-pack", false},
		{"POST", "github.com", "/pluralsh/console.git/git-upload-pack", false},
		{"POST", "api.github.com", "/repos/pluralsh/console/pulls", false},
		{"POST", "api.github.com", "/graphql", false},
		{"POST", "github.com", "/pluralsh/console.git/git-receive-pack", false},
		{"POST", "github.com", "/pluralsh/other.git/git-upload-pack", false},
	} {
		resp := f.process(t, requestHeaders(devboxWorker, c.method, c.host, c.path))[0]
		code, _ := verdict(resp)
		if (code == 0) != c.allow {
			t.Errorf("%s %s: got %d", c.method, c.path, code)
		}
	}
}

func TestManagedGitRejectsExtraCommands(t *testing.T) {
	cmd := strings.Repeat("0", 40) + " " + strings.Repeat("5", 40) + " refs/heads/task"
	packet := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	for _, wire := range []string{
		packet(cmd+"\x00agent=git/2.0\x00push-options") + "0000",
		packet(cmd+"\x00push-options") + "0000",
		packet(cmd+"\x00report-status") + packet(cmd) + "0000",
		packet(strings.Replace(cmd, strings.Repeat("5", 40), strings.Repeat("0", 40), 1)) + "0000",
		packet(strings.Replace(cmd, "refs/heads/", "refs/tags/", 1)) + "0000",
	} {
		if _, _, err := pushCommand(strings.NewReader(wire)); err == nil {
			t.Error("accepted unsupported push")
		}
	}
	wire := packet(cmd+"\x00report-status side-band-64k agent=git/2.50") + "0000PACKpayload"
	br, stream, err := pushCommand(strings.NewReader(wire))
	if err != nil || br != "task" {
		t.Fatalf("valid command: %s %v", br, err)
	}
	b, err := io.ReadAll(stream)
	if err != nil || string(b) != wire {
		t.Fatal("git bytes changed in transit")
	}
}

type pushAuthorizer struct {
	devboxv1.IngestClient
	repo string
}

func (a pushAuthorizer) AuthorizeAgentRunPush(_ context.Context, req *devboxv1.AuthorizeAgentRunPushRequest, _ ...grpc.CallOption) (*devboxv1.AuthorizeAgentRunPushResponse, error) {
	if req.GetInstanceId() != "managed-instance" || req.GetRepository() != a.repo || req.GetBranch() != "devbox/run-owner" {
		return nil, status.Error(codes.PermissionDenied, "branch is not approved")
	}
	return &devboxv1.AuthorizeAgentRunPushResponse{}, nil
}

// Exercise stock git against a real bare repository to verify both protocol
// parsing and the authorization boundary before a rejected pack reaches SCM.
func TestManagedGitPush(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("requires git")
	}
	dir := t.TempDir()
	run := func(args ...string) (string, error) {
		c := exec.Command(git, args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Test", "GIT_COMMITTER_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.org", "GIT_COMMITTER_EMAIL=test@example.org")
		out, err := c.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	must("init", "--bare", "remote.git")
	must("--git-dir=remote.git", "config", "http.receivepack", "true")
	backend := cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			http.Error(w, "missing SCM credential", 403)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	repository := upstream.URL + "/remote.git"
	info := &InstanceInfo{AgentRun: true, InstanceID: "managed-instance", AllowedRepositories: []string{repository}}
	cache := newCredentialCache(&fakeIngest{creds: func(req *devboxv1.GetInstanceCredentialsRequest) (*devboxv1.GetInstanceCredentialsResponse, error) {
		if req.GetCredentials()[0].GetHost() != upstream.URL {
			return nil, fmt.Errorf("expected full configured origin %s", upstream.URL)
		}
		return &devboxv1.GetInstanceCredentialsResponse{Credentials: []*devboxv1.InstanceCredential{scopedGitCredential(upstream.URL)}}, nil
	}}, logr.Discard())
	m := mcpServer{creds: cache, ingest: pushAuthorizer{repo: repository}, gitClient: upstream.Client()}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.serveAgentRunGit(w, r.WithContext(WithCaller(r.Context(), &Caller{Instance: info})))
	}))
	defer gateway.Close()
	must("init", "local")
	if err := os.WriteFile(filepath.Join(dir, "local", "file"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	must("-C", "local", "add", "file")
	must("-C", "local", "commit", "-m", "test")
	remote := gateway.URL + AgentRunGitPath
	must("-C", "local", "push", remote, "HEAD:refs/heads/devbox/run-owner")
	must("clone", "--branch", "devbox/run-owner", remote, "clone")
	if b, err := os.ReadFile(filepath.Join(dir, "clone", "file")); err != nil || string(b) != "test" {
		t.Fatalf("clone did not fetch file: %q %v", b, err)
	}
	must("-C", "local", "commit", "--allow-empty", "-m", "next")
	must("-C", "local", "push", remote, "HEAD:refs/heads/devbox/run-owner")
	must("-C", "clone", "fetch", "origin")
	got, _ := run("-C", "clone", "rev-parse", "origin/devbox/run-owner")
	want, _ := run("-C", "local", "rev-parse", "HEAD")
	if got != want {
		t.Fatalf("fetched %s, expected %s", got, want)
	}
	if _, err := run("-C", "local", "push", remote, "HEAD:refs/heads/unapproved"); err == nil {
		t.Fatal("unauthorized push succeeded")
	}
	if _, err := run("--git-dir=remote.git", "show-ref", "--verify", "refs/heads/unapproved"); err == nil {
		t.Fatal("unauthorized ref exists upstream")
	}
}

func TestManagedRemoteSSH(t *testing.T) {
	for _, raw := range []string{"ssh://git@git.example:7999/acme/task.git", "git@git.example:acme/task.git"} {
		u, err := managedRemote(&InstanceInfo{AgentRun: true, AllowedRepositories: []string{raw}})
		if err != nil || u.String() != "https://git.example/acme/task.git" {
			t.Errorf("%s -> %v, %v", raw, u, err)
		}
	}
}

func scopedGitCredential(origin string) *devboxv1.InstanceCredential {
	metadata, _ := structpb.NewStruct(map[string]any{"https_origin": origin})
	return &devboxv1.InstanceCredential{Kind: devboxv1.CredentialKind_CREDENTIAL_KIND_SCM, Host: "git.example", Token: "test", Metadata: metadata}
}

func TestManagedCredentialsRequireTheRegisteredHTTPSOrigin(t *testing.T) {
	key := credKey{instanceID: "managed", kind: KindSCM, selector: "https://git.example:8443"}
	for _, origin := range []string{"", "https://git.example", "https://git.example:9443", "https://different.example:8443", "http://git.example:8443"} {
		if got := pickCredential([]*devboxv1.InstanceCredential{scopedGitCredential(origin)}, key); got != nil {
			t.Errorf("accepted origin %q", origin)
		}
	}
	correct := scopedGitCredential(key.selector)
	if got := pickCredential([]*devboxv1.InstanceCredential{scopedGitCredential("https://git.example"), correct}, key); got != correct {
		t.Fatal("did not select the credential for the configured port")
	}

	info := &InstanceInfo{InstanceID: "managed", AgentRun: true, AllowedRepositories: []string{"https://git.example:8443/acme/repo.git"}, SCMHosts: []string{"git.example"}}
	ingest := &fakeIngest{creds: func(*devboxv1.GetInstanceCredentialsRequest) (*devboxv1.GetInstanceCredentialsResponse, error) {
		return &devboxv1.GetInstanceCredentialsResponse{Credentials: []*devboxv1.InstanceCredential{scopedGitCredential("https://git.example")}}, nil
	}}
	m := mcpServer{creds: newCredentialCache(ingest, logr.Discard())}
	req := httptest.NewRequest(http.MethodGet, AgentRunGitPath+"/info/refs?service=git-upload-pack", nil)
	w := httptest.NewRecorder()
	m.serveAgentRunGit(w, req.WithContext(WithCaller(req.Context(), &Caller{Instance: info})))
	if w.Code != http.StatusForbidden {
		t.Fatalf("mismatched credential returned HTTP %d", w.Code)
	}
	if _, err := authorizeRepository(info, "https://git.example/acme/repo.git"); err == nil {
		t.Fatal("allowed another HTTPS origin")
	}
	if _, err := authorizeRepository(info, "https://git.example:8443/acme/repo"); err != nil {
		t.Fatal(err)
	}
}
