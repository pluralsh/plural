package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
	"github.com/pluralsh/plural/go/polly/fs"
)

// RestoredSession is the result of downloading and unpacking a prior agent
// session archive.
type RestoredSession struct {
	Manifest   *SessionManifest
	ExtractDir string
}

// DownloadSessionArchive GETs a gzipped session tarball. The gateway uses this
// so the sandbox daemon never needs object-store egress.
func DownloadSessionArchive(ctx context.Context, sessionURL string) ([]byte, error) {
	sessionURL = strings.TrimSpace(sessionURL)
	if sessionURL == "" {
		return nil, fmt.Errorf("session url is empty")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sessionURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create session download request: %w", err)
	}

	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download session archive: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("download session archive: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20)) // 512 MiB
	if err != nil {
		return nil, fmt.Errorf("read session archive: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("session archive is empty")
	}
	return data, nil
}

// ExtractSessionArchive unpacks a gzipped session tarball into a temporary
// directory under workDir. The caller owns ExtractDir and should remove it when
// finished.
func ExtractSessionArchive(workDir string, archive []byte) (*RestoredSession, error) {
	if len(archive) == 0 {
		return nil, fmt.Errorf("session archive is empty")
	}
	if workDir == "" {
		return nil, fmt.Errorf("work directory is empty")
	}
	if err := os.MkdirAll(workDir, 0755); err != nil {
		return nil, fmt.Errorf("create work directory: %w", err)
	}

	extractDir, err := os.MkdirTemp(workDir, "agent-session-restore-*")
	if err != nil {
		return nil, fmt.Errorf("create session restore directory: %w", err)
	}

	if err := fs.Untar(extractDir, bytes.NewReader(archive)); err != nil {
		_ = os.RemoveAll(extractDir)
		return nil, fmt.Errorf("unpack session archive: %w", err)
	}

	manifest, err := ReadSessionManifest(extractDir)
	if err != nil {
		_ = os.RemoveAll(extractDir)
		return nil, err
	}

	klog.V(log.LogLevelInfo).InfoS(
		"restored agent session archive",
		"agentRunID", manifest.AgentRunID,
		"provider", manifest.Provider,
		"sessionID", manifest.Session.ID,
		"archivePath", manifest.Session.ArchivePath,
		"extractDir", extractDir,
	)

	return &RestoredSession{Manifest: manifest, ExtractDir: extractDir}, nil
}

// DownloadAndExtractSession downloads a gzipped session tarball from sessionURL
// and unpacks it into a temporary directory under workDir. The caller owns
// ExtractDir and should remove it when finished.
func DownloadAndExtractSession(ctx context.Context, sessionURL, workDir string) (*RestoredSession, error) {
	archive, err := DownloadSessionArchive(ctx, sessionURL)
	if err != nil {
		return nil, err
	}
	return ExtractSessionArchive(workDir, archive)
}

// ReadSessionManifest loads manifest.json from an extracted session archive.
func ReadSessionManifest(extractDir string) (*SessionManifest, error) {
	path := filepath.Join(extractDir, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read session manifest: %w", err)
	}

	var manifest SessionManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parse session manifest: %w", err)
	}
	return &manifest, nil
}

// RestoreArchiveTree copies the archived session tree from extractDir into
// destination. Archive entries are stored under ArchivePath; destination should
// be the provider-native directory that ArchivePath maps to (for example
// workDir/.claude/projects when ArchivePath is "projects").
func RestoreArchiveTree(ctx context.Context, extractDir, archivePath, destination string) error {
	archivePath = filepath.ToSlash(strings.TrimPrefix(filepath.Clean(archivePath), string(filepath.Separator)))
	if archivePath == "" || archivePath == "." {
		return fmt.Errorf("session archive path is empty")
	}
	if destination == "" {
		return fmt.Errorf("session restore destination is empty")
	}

	source := filepath.Join(extractDir, filepath.FromSlash(archivePath))
	found, err := StageSessionDirectory(ctx, source, destination)
	if err != nil {
		return fmt.Errorf("restore session archive %q: %w", archivePath, err)
	}
	if !found {
		return fmt.Errorf("session archive path %q not found in extract dir", archivePath)
	}
	return nil
}
