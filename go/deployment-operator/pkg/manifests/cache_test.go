package manifests

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/cache/persist"
	"github.com/stretchr/testify/require"
)

func TestBuildTarballURL(t *testing.T) {
	t.Run("valid URL, no SHA", func(t *testing.T) {
		u, err := buildTarballURL("https://example.com/foo/bar?serviceId=some-id", "")
		require.NoError(t, err)
		require.Equal(t, "https://example.com/foo/bar?serviceId=some-id", u.String())
	})

	t.Run("valid URL with SHA", func(t *testing.T) {
		u, err := buildTarballURL("https://example.com/foo/bar?serviceId=some-id", "abc123")
		require.NoError(t, err)
		require.Equal(t, "https://example.com/foo/bar?digest=abc123&serviceId=some-id", u.String())
	})

	t.Run("invalid URL", func(t *testing.T) {
		_, err := buildTarballURL(" http://a b c", "")
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid tarball URL")
	})
}

func TestExpiryWithJitterIsCenteredOnCacheTTL(t *testing.T) {
	cache := NewCache(time.Hour, "", "", "")

	expiry := cache.ExpiryWithJitter()

	require.GreaterOrEqual(t, expiry, 30*time.Minute)
	require.Less(t, expiry, 90*time.Minute)
}

func TestManifestCachePersistsAndReusesDir(t *testing.T) {
	cacheDir := t.TempDir()
	const sha = "abc123"
	tarGzData := createTestTarGz(t)

	var tarballHits atomic.Int32
	tarballServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tarballHits.Add(1)
		_, err := w.Write(tarGzData)
		require.NoError(t, err)
	}))
	t.Cleanup(tarballServer.Close)

	digestServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := w.Write([]byte(sha))
		require.NoError(t, err)
	}))
	t.Cleanup(digestServer.Close)

	tarball := tarballServer.URL
	svc := &console.ServiceDeploymentForAgent{ID: "svc-1", Tarball: &tarball}

	first := NewCache(time.Hour, "token", digestServer.URL, cacheDir)
	dir, err := first.Fetch(svc)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(cacheDir, persist.ManifestsDir, "svc-1", sha), dir)
	require.Equal(t, int32(1), tarballHits.Load())

	store, err := persist.Open(cacheDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.Save(persist.Snapshot{Manifests: first.Export()}))

	second := NewCache(time.Hour, "token", digestServer.URL, cacheDir)
	snap, err := store.Load()
	require.NoError(t, err)
	second.Import(snap.Manifests)

	reused, err := second.Fetch(svc)
	require.NoError(t, err)
	require.Equal(t, dir, reused)
	require.Equal(t, int32(1), tarballHits.Load())
}

func TestManifestCacheImportSkipsExpiredAndMissingDirs(t *testing.T) {
	cacheDir := t.TempDir()
	liveDir := filepath.Join(cacheDir, persist.ManifestsDir, "live", "sha")
	require.NoError(t, os.MkdirAll(liveDir, 0o755))

	c := NewCache(time.Hour, "", "", cacheDir)
	c.Import(map[string]persist.ManifestRecord{
		"live": {
			Dir:     liveDir,
			SHA:     "sha",
			Created: time.Now(),
			Expiry:  time.Hour,
		},
		"expired": {
			Dir:     liveDir,
			SHA:     "old",
			Created: time.Now().Add(-2 * time.Hour),
			Expiry:  time.Hour,
		},
		"missing": {
			Dir:     filepath.Join(cacheDir, "does-not-exist"),
			SHA:     "gone",
			Created: time.Now(),
			Expiry:  time.Hour,
		},
	})

	exported := c.Export()
	require.Contains(t, exported, "live")
	require.NotContains(t, exported, "expired")
	require.NotContains(t, exported, "missing")
}

func TestPrepareDirRejectsPathTraversal(t *testing.T) {
	cacheDir := t.TempDir()
	c := NewCache(time.Hour, "", "", cacheDir)

	_, err := c.prepareDir("../escape", "sha")
	require.Error(t, err)
	_, err = c.prepareDir("svc", "..")
	require.Error(t, err)
	_, err = c.prepareDir("svc/nested", "sha")
	require.Error(t, err)
	outside := filepath.Join(cacheDir, "..", "outside")
	require.NoDirExists(t, outside)
}

func TestManifestCacheImportRejectsPathsOutsideCache(t *testing.T) {
	cacheDir := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "marker"), []byte("keep"), 0o600))

	c := NewCache(time.Hour, "", "", cacheDir)
	c.Import(map[string]persist.ManifestRecord{
		"evil": {
			Dir:     outside,
			SHA:     "sha",
			Created: time.Now(),
			Expiry:  time.Hour,
		},
	})
	require.Empty(t, c.Export())

	c.Expire("evil")
	require.FileExists(t, filepath.Join(outside, "marker"))

	empty := NewCache(time.Hour, "", "", "")
	liveDir := filepath.Join(cacheDir, persist.ManifestsDir, "live", "sha")
	require.NoError(t, os.MkdirAll(liveDir, 0o755))
	empty.Import(map[string]persist.ManifestRecord{
		"live": {
			Dir:     liveDir,
			SHA:     "sha",
			Created: time.Now(),
			Expiry:  time.Hour,
		},
	})
	require.Empty(t, empty.Export())
}

// a federated token is short lived and renewed, so the cache has to present the current one on every request instead
// of the one it was made with
func TestManifestCacheAsksForTheTokenOnEveryRequest(t *testing.T) {
	var seen []string
	digestServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		_, err := w.Write([]byte("sha"))
		require.NoError(t, err)
	}))
	t.Cleanup(digestServer.Close)

	current := "first"
	cache := NewCacheWithTokens(time.Hour, func() string { return current }, digestServer.URL, "")
	svc := &console.ServiceDeploymentForAgent{ID: "svc-1"}

	// there's no tarball to fetch, which is fine, the digest request is what's asserted
	_, _ = cache.Fetch(svc)
	current = "second"
	_, _ = cache.Fetch(svc)

	require.Len(t, seen, 2)
	require.Contains(t, seen[0], "first")
	require.Contains(t, seen[1], "second")
	require.NotEqual(t, seen[0], seen[1])
}
