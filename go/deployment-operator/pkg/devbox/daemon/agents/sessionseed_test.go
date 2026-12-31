package agents

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sessionarchive "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/artifacts/session"
	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

func TestPlantSessionRestoresClaudeProjects(t *testing.T) {
	extract := t.TempDir()
	project := filepath.Join(extract, "projects", "demo")
	if err := os.MkdirAll(project, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "session.jsonl"), []byte("state"), 0644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()

	id, err := PlantSession(context.Background(), home, home, devboxv1.AgentType_AGENT_TYPE_CLAUDE, &sessionarchive.RestoredSession{
		ExtractDir: extract,
		Manifest: &sessionarchive.SessionManifest{
			Provider: "claude",
			Session:  sessionarchive.SessionMetadata{ID: "session-1", ArchivePath: "projects"},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id != "session-1" {
		t.Fatalf("session id = %q", id)
	}
	got, err := os.ReadFile(filepath.Join(home, ".claude", "projects", "demo", "session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "state" {
		t.Fatalf("session contents = %q", got)
	}
}

func TestPlantSessionImportsOpenCodeInsteadOfCopying(t *testing.T) {
	extract := t.TempDir()
	dir := filepath.Join(extract, "opencode")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	exportPath := filepath.Join(dir, sessionarchive.SessionJSONName)
	if err := os.WriteFile(exportPath, []byte(`{"id":"oc-1"}`), 0644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}

	var name string
	var args []string
	var dirRan string
	_, err := PlantSession(context.Background(), home, cwd, devboxv1.AgentType_AGENT_TYPE_OPENCODE, &sessionarchive.RestoredSession{
		ExtractDir: extract,
		Manifest: &sessionarchive.SessionManifest{
			Provider: "opencode",
			Session:  sessionarchive.SessionMetadata{ID: "oc-1", ArchivePath: "opencode"},
		},
	}, func(_ context.Context, command string, commandArgs []string, workDir string, _ []string) error {
		name, args, dirRan = command, append([]string(nil), commandArgs...), workDir
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if name != "opencode" || len(args) != 2 || args[0] != "import" || args[1] != exportPath {
		t.Fatalf("command = %s %v", name, args)
	}
	if dirRan != cwd {
		t.Fatalf("cwd = %s", dirRan)
	}
	if _, err := os.Stat(filepath.Join(home, ".opencode")); !os.IsNotExist(err) {
		t.Fatalf("opencode session was copied into the home: %v", err)
	}
}

func TestPlantSessionRejectsADifferentProvider(t *testing.T) {
	_, err := PlantSession(context.Background(), t.TempDir(), "", devboxv1.AgentType_AGENT_TYPE_CLAUDE, &sessionarchive.RestoredSession{
		ExtractDir: t.TempDir(),
		Manifest: &sessionarchive.SessionManifest{
			Provider: "codex",
			Session:  sessionarchive.SessionMetadata{ID: "session-1"},
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "codex") {
		t.Fatalf("error = %v", err)
	}
}

func TestSeedAgentSessionRejectsEmptyArchive(t *testing.T) {
	m := &Manager{opts: Options{Home: t.TempDir()}}
	_, _, err := m.SeedAgentSession(context.Background(), &devboxv1.SeedAgentSessionRequest{
		Agent: devboxv1.AgentType_AGENT_TYPE_CLAUDE,
	})
	if err == nil || !strings.Contains(err.Error(), "session archive is empty") {
		t.Fatalf("error = %v", err)
	}
}

func TestSeedAgentSessionPlantsFromArchiveBytes(t *testing.T) {
	archive, err := gzipSessionArchive(sessionarchive.SessionManifest{
		Version:    1,
		AgentRunID: "run-1",
		Provider:   "claude",
		Session:    sessionarchive.SessionMetadata{ID: "session-bytes", ArchivePath: "projects"},
	}, "projects/demo/session.jsonl", []byte("planted"))
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	m := &Manager{opts: Options{Home: home}}
	sessionID, provider, err := m.SeedAgentSession(context.Background(), &devboxv1.SeedAgentSessionRequest{
		Agent:          devboxv1.AgentType_AGENT_TYPE_CLAUDE,
		SessionArchive: archive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sessionID != "session-bytes" || provider != "claude" {
		t.Fatalf("got %q %q", sessionID, provider)
	}
	got, err := os.ReadFile(filepath.Join(home, ".claude", "projects", "demo", "session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "planted" {
		t.Fatalf("session contents = %q", got)
	}
}

func gzipSessionArchive(manifest sessionarchive.SessionManifest, path string, body []byte) ([]byte, error) {
	var buf bytes.Buffer
	gzipWriter := gzip.NewWriter(&buf)
	tarWriter := tar.NewWriter(gzipWriter)

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{"manifest.json", manifestBytes},
		{path, body},
	} {
		if err := tarWriter.WriteHeader(&tar.Header{Name: entry.name, Mode: 0644, Size: int64(len(entry.data))}); err != nil {
			return nil, err
		}
		if _, err := tarWriter.Write(entry.data); err != nil {
			return nil, err
		}
	}
	if err := tarWriter.Close(); err != nil {
		return nil, err
	}
	if err := gzipWriter.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
