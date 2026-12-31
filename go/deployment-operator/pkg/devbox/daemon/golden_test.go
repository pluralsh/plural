package daemon

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/gittest"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/guest"
)

func readyz(t *testing.T, addr string) int {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestGoldenBoot(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	root := t.TempDir()
	cfg := testConfig(t, root)
	src := gittest.Repo(t, filepath.Join(root, "src", "acme", "api"), map[string]string{"main.go": "package main\n"})
	cfg.Guest = &guest.Config{
		Repositories:    []guest.Repository{{URL: src, Description: "The API"}},
		BootstrapScript: "sleep 1\necho built > \"$HOME/api/built.txt\"\necho bootstrapped\n",
	}
	r := start(t, cfg)
	ctx := ctxT(t)

	if code := readyz(t, r.addr); code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz during the golden boot = %d, want 503", code)
	}
	eventually(t, "golden boot", func() bool { return readyz(t, r.addr) == http.StatusOK })
	h, err := r.client.Health(ctx, &devboxv1.HealthRequest{})
	if err != nil || h.GetStatus() != StatusBooting || h.GetWorkspaceHydrated() {
		t.Fatalf("health after the golden boot: %v %v", h, err)
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Home, "api", "built.txt")); err != nil || string(b) != "built\n" {
		t.Fatalf("the bootstrap script didn't run after the clone: %q %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(cfg.StateDir, "golden.log")); !strings.Contains(string(b), "bootstrapped") {
		t.Errorf("golden.log = %q", b)
	}
	r.stop()

	// a daemon booting from the golden home (a cold-booted instance) doesn't redo the work
	if err := os.Remove(filepath.Join(cfg.Home, "api", "built.txt")); err != nil {
		t.Fatal(err)
	}
	r = start(t, cfg)
	if code := readyz(t, r.addr); code != http.StatusOK {
		t.Fatalf("/readyz after a finished golden boot = %d", code)
	}
	if _, err := os.Stat(filepath.Join(cfg.Home, "api", "built.txt")); !os.IsNotExist(err) {
		t.Fatal("the golden boot ran again")
	}
}

func TestGoldenAntigravityBYOD(t *testing.T) {
	cfg := testConfig(t, t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+filepath.Join(cfg.Home, ".local/bin")+":"+os.Getenv("PATH"))
	cli := filepath.Join(bin, "agy")
	if err := os.WriteFile(cli, []byte(`#!/bin/sh
case "$*" in
    --version) echo 1.2.3 ;;
    "acp --help") echo checked >> "$HOME/checks" ;;
    *) exit 1 ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Guest = &guest.Config{
		Agents:          []guest.Agent{{Type: "agy", AdapterVersion: "1.2.3"}},
		BootstrapScript: "command -v agy-devbox-login && test -s checks",
	}
	r := start(t, cfg)
	eventually(t, "golden boot", func() bool { return readyz(t, r.addr) == http.StatusOK })
	r.stop()
	r = start(t, cfg)
	if readyz(t, r.addr) != http.StatusOK {
		t.Fatal("restored home was not ready")
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Home, "checks")); err != nil || string(b) != "checked\n" {
		t.Fatalf("expected a single CLI check before bootstrap, got %q: %v", b, err)
	}
}

func TestGoldenAntigravityImageCommand(t *testing.T) {
	cfg := testConfig(t, t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+filepath.Join(cfg.Home, ".local/bin")+":"+os.Getenv("PATH"))
	t.Setenv("DEVBOX_AGENT_AUTH_DIR", cfg.AgentAuthDir)
	cli := filepath.Join(t.TempDir(), "vendor's cli")
	if err := os.WriteFile(cli, []byte(`#!/bin/sh
case "$*" in
    --version) echo 1.2.3 ;;
    "acp --help") exit 0 ;;
    "login --status") echo "image login" ;;
    *) exit 1 ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	// A stale entry on PATH must not override image.json for either the probe or login.
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	image := fmt.Sprintf(`{"agents":{"agy":{"acp":{"command":%q,"args":["acp"]}}}}`, cli)
	if err := os.WriteFile(cfg.ImageInfo, []byte(image), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.Guest = &guest.Config{Agents: []guest.Agent{{Type: "agy"}}}
	r := start(t, cfg)
	eventually(t, "image CLI", func() bool { return readyz(t, r.addr) == http.StatusOK })
	out, err := exec.CommandContext(t.Context(), "agy-devbox-login", "--status").CombinedOutput()
	if err != nil || string(out) != "image login\n" {
		t.Fatalf("image login: %q, %v", out, err)
	}
}

func TestGoldenAntigravityRequiresReachableHelper(t *testing.T) {
	cfg := testConfig(t, t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\necho 1.5.30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Guest = &guest.Config{Agents: []guest.Agent{{Type: "agy"}}}
	r := start(t, cfg)
	ctx := ctxT(t)
	eventually(t, "unreachable login helper", func() bool {
		h, err := r.client.Health(ctx, &devboxv1.HealthRequest{})
		return err == nil && h.GetStatus() == StatusBootstrapFailed
	})
	if _, err := os.Stat(filepath.Join(cfg.Home, ".local/bin/agy-devbox-login")); err != nil {
		t.Fatalf("expected the helper to be installed but absent from PATH: %v", err)
	}
}

func TestGoldenAntigravityRejectsInvalidArchive(t *testing.T) {
	cfg := testConfig(t, t.TempDir())
	// Isolate PATH from any developer-installed CLI. Never use a real network in this test.
	bin := t.TempDir()
	for _, name := range []string{"uname", "mkdir", "mktemp", "sha512sum", "rm"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte("#!/bin/sh\nfor dest do :; done\necho corrupt > \"$dest\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	cfg.Guest = &guest.Config{Agents: []guest.Agent{{Type: "agy"}}}
	r := start(t, cfg)
	ctx := ctxT(t)
	eventually(t, "invalid archive rejected", func() bool {
		h, err := r.client.Health(ctx, &devboxv1.HealthRequest{})
		return err == nil && h.GetStatus() == StatusBootstrapFailed
	})
	if b, err := os.ReadFile(filepath.Join(cfg.StateDir, "golden.log")); err != nil || !strings.Contains(string(b), "FAILED") {
		t.Fatalf("expected checksum failure, got %q: %v", b, err)
	}
	if files, err := os.ReadDir(filepath.Join(cfg.Home, ".local/bin")); err != nil || len(files) != 0 {
		t.Fatalf("left installation files behind: %v, %v", files, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "golden.json")); !os.IsNotExist(err) || readyz(t, r.addr) != http.StatusServiceUnavailable {
		t.Fatal("failed download must block the snapshot")
	}
}

func TestGoldenBootFailure(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(t, root)
	cfg.Guest = &guest.Config{BootstrapScript: "echo broken >&2\nexit 3\necho unreachable\n"}
	r := start(t, cfg)
	ctx := ctxT(t)

	eventually(t, "golden boot failure", func() bool {
		h, err := r.client.Health(ctx, &devboxv1.HealthRequest{})
		return err == nil && h.GetStatus() == StatusBootstrapFailed
	})
	if code := readyz(t, r.addr); code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz after a failed golden boot = %d, want 503 so the revision fails", code)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "golden.json")); !os.IsNotExist(err) {
		t.Fatal("a failed golden boot was recorded as finished")
	}
}
