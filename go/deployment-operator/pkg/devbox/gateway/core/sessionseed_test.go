package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

func TestSeedAgentSessionDownloadsAndForwardsArchive(t *testing.T) {
	archive := []byte("gzipped-session-archive")
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write(archive)
	}))
	defer server.Close()

	h := newHarness(t, nil)
	h.running("inst-1")

	resp, err := h.g.SeedAgentSession(context.Background(), &devboxv1.SeedAgentSessionRequest{
		InstanceId: "inst-1",
		Agent:      devboxv1.AgentType_AGENT_TYPE_CLAUDE,
		SessionUrl: server.URL,
		Cwd:        "/home/plural/repo",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetSessionId() != "seeded-1" || resp.GetProvider() != "claude" {
		t.Fatalf("response = %#v", resp)
	}
	if hits != 1 {
		t.Fatalf("download hits = %d", hits)
	}

	h.daemon.mu.Lock()
	defer h.daemon.mu.Unlock()
	if len(h.daemon.seeds) != 1 {
		t.Fatalf("daemon seeds = %d", len(h.daemon.seeds))
	}
	got := h.daemon.seeds[0]
	if got.GetSessionUrl() != "" {
		t.Fatalf("daemon must not receive session_url, got %q", got.GetSessionUrl())
	}
	if !bytes.Equal(got.GetSessionArchive(), archive) {
		t.Fatalf("daemon archive = %q", got.GetSessionArchive())
	}
	if got.GetCwd() != "/home/plural/repo" || got.GetAgent() != devboxv1.AgentType_AGENT_TYPE_CLAUDE {
		t.Fatalf("daemon request = %#v", got)
	}
}

func TestSeedAgentSessionForwardsExistingArchiveWithoutDownload(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = io.WriteString(w, "should-not-download")
	}))
	defer server.Close()

	h := newHarness(t, nil)
	h.running("inst-1")

	archive := []byte("already-downloaded")
	_, err := h.g.SeedAgentSession(context.Background(), &devboxv1.SeedAgentSessionRequest{
		InstanceId:     "inst-1",
		Agent:          devboxv1.AgentType_AGENT_TYPE_CLAUDE,
		SessionUrl:     server.URL,
		SessionArchive: archive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if hits != 0 {
		t.Fatalf("download hits = %d", hits)
	}
	h.daemon.mu.Lock()
	defer h.daemon.mu.Unlock()
	if !bytes.Equal(h.daemon.seeds[0].GetSessionArchive(), archive) {
		t.Fatalf("daemon archive = %q", h.daemon.seeds[0].GetSessionArchive())
	}
}

func TestSeedAgentSessionFailsWhenDownloadFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer server.Close()

	h := newHarness(t, nil)
	h.running("inst-1")

	_, err := h.g.SeedAgentSession(context.Background(), &devboxv1.SeedAgentSessionRequest{
		InstanceId: "inst-1",
		Agent:      devboxv1.AgentType_AGENT_TYPE_CLAUDE,
		SessionUrl: server.URL,
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("error = %v", err)
	}
	h.daemon.mu.Lock()
	defer h.daemon.mu.Unlock()
	if len(h.daemon.seeds) != 0 {
		t.Fatalf("daemon should not be called, got %d seeds", len(h.daemon.seeds))
	}
}
