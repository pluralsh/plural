package egress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/gitremote"
)

// AgentRunGitPath serves one repository using its registered SCM connection.
const AgentRunGitPath = devboxv1.AgentRunGitPath

func managedRemote(info *InstanceInfo) (*url.URL, error) {
	if !info.AgentRun || len(info.AllowedRepositories) != 1 {
		return nil, errors.New("instance has no managed repository")
	}
	return gitremote.ManagedURL(info.AllowedRepositories[0])
}

// The cache key includes the effective HTTPS port. Console returns its independently
// configured SCM origin with the credential. Missing or older metadata fails closed.
func (m *mcpServer) managedSCM(ctx context.Context, info *InstanceInfo, repo *url.URL) (*credEntry, *url.URL, error) {
	expected := (&url.URL{Scheme: SchemeHTTPS, Host: repo.Host}).String()
	cred, err := m.creds.get(ctx, credKey{instanceID: info.InstanceID, kind: KindSCM, selector: expected})
	if err != nil {
		return nil, nil, err
	}
	configured := scmCredentialOrigin(cred.cred)
	if configured != expected {
		return nil, nil, errors.New("SCM credential is not authorized for this HTTPS origin")
	}
	upstream, err := url.Parse(configured)
	return cred, upstream, err
}

// Only proxy the fixed discovery, upload-pack and receive-pack endpoints. No client
// headers or redirects can change the upstream host, RPC or credentials.
func (m *mcpServer) serveAgentRunGit(w http.ResponseWriter, r *http.Request) {
	caller, ok := CallerFromContext(r.Context())
	if !ok {
		http.Error(w, "missing instance", http.StatusForbidden)
		return
	}
	repo, err := managedRemote(caller.Instance)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	var body io.Reader
	path := strings.TrimPrefix(r.URL.Path, AgentRunGitPath)
	switch {
	case r.Method == http.MethodGet && path == "/info/refs" && (r.URL.RawQuery == "service=git-receive-pack" || r.URL.RawQuery == "service=git-upload-pack"):
		repo.RawQuery = r.URL.RawQuery
	case r.Method == http.MethodPost && path == "/git-upload-pack" && r.URL.RawQuery == "" && r.Header.Get("Content-Type") == "application/x-git-upload-pack-request":
		body = r.Body
	case r.Method == http.MethodPost && path == "/git-receive-pack" && r.URL.RawQuery == "" &&
		r.Header.Get("Content-Type") == "application/x-git-receive-pack-request" && r.Header.Get("Content-Encoding") == "":
		branch, stream, err := pushCommand(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, err = m.ingest.AuthorizeAgentRunPush(r.Context(), &devboxv1.AuthorizeAgentRunPushRequest{
			InstanceId: caller.Instance.InstanceID, Repository: caller.Instance.AllowedRepositories[0], Branch: branch,
		})
		if err != nil {
			http.Error(w, "agent run did not authorize this push: "+err.Error(), http.StatusForbidden)
			return
		}
		body = stream
	default:
		http.Error(w, "unsupported managed git operation", http.StatusBadRequest)
		return
	}
	cred, target, err := m.managedSCM(r.Context(), caller.Instance, repo)
	if err != nil {
		http.Error(w, "repository credentials unavailable for this origin", http.StatusForbidden)
		return
	}
	target.Path = strings.TrimSuffix(repo.Path, "/") + path
	target.RawPath = strings.TrimSuffix(repo.EscapedPath(), "/") + path
	target.RawQuery = repo.RawQuery
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), body)
	if err != nil {
		http.Error(w, "invalid upstream", http.StatusBadGateway)
		return
	}
	upstream.Header.Set("Authorization", string(cred.value))
	if r.Method == http.MethodPost {
		upstream.Header.Set("Content-Type", r.Header.Get("Content-Type"))
		if path == "/git-upload-pack" && r.Header.Get("Content-Encoding") == "gzip" {
			upstream.Header.Set("Content-Encoding", "gzip")
		}
		upstream.ContentLength = r.ContentLength
	}
	resp, err := m.gitClient.Do(upstream)
	if err != nil {
		http.Error(w, "repository unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// Receive-pack v0/v1 begins with pkt-line ref updates followed by a flush, then
// the pack. Check the whole command list before forwarding even its first byte.
// A single non-deleting branch update is sufficient. Push options, push certs,
// tags, multiple updates and auxiliary protocol commands cannot reach the SCM.
func pushCommand(body io.Reader) (string, io.Reader, error) {
	reader := bufio.NewReader(body)
	var prefix bytes.Buffer
	input := io.TeeReader(reader, &prefix)
	var header [4]byte
	if _, err := io.ReadFull(input, header[:]); err != nil {
		return "", nil, err
	}
	n, err := strconv.ParseUint(string(header[:]), 16, 16)
	if err != nil || n <= 4 || n > 65520 {
		return "", nil, errors.New("invalid git command length")
	}
	pkt := make([]byte, n-4)
	if _, err = io.ReadFull(input, pkt); err != nil {
		return "", nil, err
	}
	command, caps, _ := strings.Cut(strings.TrimSuffix(string(pkt), "\n"), "\x00")
	if strings.ContainsFunc(caps, func(c rune) bool { return c < ' ' || c == 127 }) {
		return "", nil, errors.New("invalid git capability")
	}
	for _, cap := range strings.Fields(caps) {
		switch {
		case cap == "report-status", cap == "report-status-v2", cap == "side-band-64k", cap == "quiet", cap == "atomic",
			cap == "ofs-delta", cap == "object-format=sha1", cap == "object-format=sha256", strings.HasPrefix(cap, "agent="):
		default:
			return "", nil, fmt.Errorf("unsupported git push capability %q", cap)
		}
	}
	fields := strings.Split(command, " ")
	if len(fields) != 3 || (len(fields[0]) != 40 && len(fields[0]) != 64) || len(fields[1]) != len(fields[0]) || strings.Trim(fields[1], "0") == "" {
		return "", nil, errors.New("expected a non-deleting git ref update")
	}
	for _, oid := range fields[:2] {
		if _, err := hex.DecodeString(oid); err != nil {
			return "", nil, errors.New("invalid git object ID")
		}
	}
	branch, ok := strings.CutPrefix(fields[2], "refs/heads/")
	if !ok || branch == "" || strings.ContainsAny(branch, "\x00\r\n") {
		return "", nil, errors.New("only a branch can be pushed")
	}
	if _, err = io.ReadFull(input, header[:]); err != nil || string(header[:]) != "0000" {
		return "", nil, errors.New("only one branch update is allowed")
	}
	return branch, io.MultiReader(&prefix, reader), nil
}
