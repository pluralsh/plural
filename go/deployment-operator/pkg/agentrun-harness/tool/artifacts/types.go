package artifacts

import (
	"context"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/artifacts/session"
)

const (
	uploadsDirName  = "uploads"
	SessionTarName  = session.SessionTarName
	SessionJSONName = session.SessionJSONName
	PatchFileName   = "changes.patch"
)

type UploadArtifacts struct {
	SessionPath string
	PatchPath   string
}

// The session archive lives in its own package, which devbox-daemon imports without the rest of the harness.
type (
	SessionSource           = session.SessionSource
	SessionManifest         = session.SessionManifest
	SessionMetadata         = session.SessionMetadata
	RestoredSession         = session.RestoredSession
	TarSessionArchiveWriter = session.TarSessionArchiveWriter
)

var (
	DownloadSessionArchive    = session.DownloadSessionArchive
	ExtractSessionArchive     = session.ExtractSessionArchive
	DownloadAndExtractSession = session.DownloadAndExtractSession
	ReadSessionManifest       = session.ReadSessionManifest
	RestoreArchiveTree        = session.RestoreArchiveTree
	StageSessionDirectory     = session.StageSessionDirectory
)

type BuildArtifactsOptions struct {
	Provider string
	Source   SessionSource
	// SessionID is the provider-native session identifier captured during the
	// run. The same value must be passed to provider resume flags on follow-up.
	SessionID string
}

type UploadArtifactBuilder interface {
	Build(ctx context.Context, opts BuildArtifactsOptions) (*UploadArtifacts, error)
}

type SessionArchiveWriter interface {
	Write(path string, manifest *SessionManifest, source *SessionSource) error
}

type PatchGenerator interface {
	Write(path string) (bool, error)
}
