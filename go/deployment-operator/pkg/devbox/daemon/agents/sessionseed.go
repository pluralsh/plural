package agents

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sessionarchive "github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/artifacts/session"
	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/harness"
)

// SeedAgentSession plants a session archive the gateway already downloaded into this instance's agent home.
// The sandbox must not fetch session_url: object-store hosts are outside egress DNS.
func (m *Manager) SeedAgentSession(ctx context.Context, req *devboxv1.SeedAgentSessionRequest) (string, string, error) {
	if len(req.GetSessionArchive()) == 0 {
		return "", "", fmt.Errorf("session archive is empty")
	}
	restored, err := sessionarchive.ExtractSessionArchive(m.opts.Home, req.GetSessionArchive())
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(restored.ExtractDir)

	sessionID, err := PlantSession(ctx, m.opts.Home, m.resolveCwd(req.GetCwd()), req.GetAgent(), restored, nil)
	if err != nil {
		return "", "", err
	}
	provider := ""
	if restored.Manifest != nil {
		provider = restored.Manifest.Provider
	}
	return sessionID, provider, nil
}

// commandFunc runs a provider CLI. Tests replace it; production uses the process environment.
type commandFunc func(ctx context.Context, name string, args []string, dir string, extraEnv []string) error

// PlantSession restores a downloaded agent-run archive into the devbox agent's home.
// OpenCode is imported with its CLI, because copying the export JSON does not update its SQLite store.
// The caller owns restored.ExtractDir.
func PlantSession(ctx context.Context, home, cwd string, agent devboxv1.AgentType, restored *sessionarchive.RestoredSession, run commandFunc) (string, error) {
	if restored == nil || restored.Manifest == nil {
		return "", fmt.Errorf("session manifest is not set")
	}
	if home == "" {
		return "", fmt.Errorf("devbox home is not set")
	}
	sessionID := restored.Manifest.Session.ID
	if sessionID == "" {
		return "", fmt.Errorf("restored session id is empty")
	}
	provider := strings.ToLower(strings.TrimSpace(restored.Manifest.Provider))
	if provider == "" {
		return "", fmt.Errorf("session archive has no provider")
	}
	if provider != harness.AgentName(agent) {
		return "", fmt.Errorf("session was recorded by %s, this devbox agent is %s", provider, harness.AgentName(agent))
	}
	if cwd == "" {
		cwd = home
	}

	if agent == devboxv1.AgentType_AGENT_TYPE_OPENCODE {
		if run == nil {
			run = runCommand
		}
		if err := importOpenCode(ctx, home, cwd, restored, run); err != nil {
			return "", err
		}
		return sessionID, nil
	}

	destination, archivePath, err := sessionDestination(home, agent, restored.Manifest.Session.ArchivePath)
	if err != nil {
		return "", err
	}
	if err := sessionarchive.RestoreArchiveTree(ctx, restored.ExtractDir, archivePath, destination); err != nil {
		return "", err
	}
	return sessionID, nil
}

func sessionDestination(home string, agent devboxv1.AgentType, archivePath string) (string, string, error) {
	switch agent {
	case devboxv1.AgentType_AGENT_TYPE_CLAUDE:
		return filepath.Join(home, ".claude", "projects"), defaultArchivePath(archivePath, "projects"), nil
	case devboxv1.AgentType_AGENT_TYPE_CODEX:
		return filepath.Join(home, ".codex", "sessions"), defaultArchivePath(archivePath, "sessions"), nil
	case devboxv1.AgentType_AGENT_TYPE_PI:
		return filepath.Join(home, ".pi", "agent", "sessions"), defaultArchivePath(archivePath, "sessions"), nil
	case devboxv1.AgentType_AGENT_TYPE_GEMINI:
		return filepath.Join(home, ".gemini", "tmp", "plural", "chats"), defaultArchivePath(archivePath, "chats"), nil
	default:
		return "", "", fmt.Errorf("agent %s cannot restore a session archive", harness.AgentName(agent))
	}
}

func defaultArchivePath(archivePath, fallback string) string {
	if strings.TrimSpace(archivePath) == "" {
		return fallback
	}
	return archivePath
}

func importOpenCode(ctx context.Context, home, cwd string, restored *sessionarchive.RestoredSession, run commandFunc) error {
	archivePath := restored.Manifest.Session.ArchivePath
	if archivePath == "" {
		archivePath = "opencode"
	}
	sessionJSON := filepath.Join(restored.ExtractDir, filepath.FromSlash(archivePath), sessionarchive.SessionJSONName)
	if _, err := os.Stat(sessionJSON); err != nil {
		return fmt.Errorf("stat opencode session export %q: %w", sessionJSON, err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".local", "share"), 0755); err != nil {
		return fmt.Errorf("create opencode data home: %w", err)
	}
	env := []string{
		"HOME=" + home,
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
	}
	if err := run(ctx, "opencode", []string{"import", sessionJSON}, cwd, env); err != nil {
		return fmt.Errorf("opencode import session: %w", err)
	}
	return nil
}

func runCommand(ctx context.Context, name string, args []string, dir string, extraEnv []string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
