package controller

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gqlclient "github.com/pluralsh/plural/go/client"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
	harnesserrors "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/errors"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/stackrun/v1"
)

// Exercise Terraform's actual HTTP lock protocol without providers or cloud resources.
func TestOverlappingPlansUseManagedState(t *testing.T) {
	if _, err := exec.LookPath("terraform"); err != nil {
		t.Skip("requires Terraform CLI")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CHECKPOINT_DISABLE", "1")
	for _, key := range []string{"TF_CLI_CONFIG_FILE", "TF_CLI_ARGS", "TF_CLI_ARGS_init", "TF_CLI_ARGS_plan", "TF_CLI_ARGS_show", "TF_DATA_DIR", "TF_WORKSPACE"} {
		t.Setenv(key, "")
	}

	// Pause the first plan while it holds the lock, until the next plan has
	// actually encountered contention. The first unlock must use the renewed credential.
	reading, contended, unlocked := make(chan struct{}), make(chan struct{}), make(chan struct{})
	resume, release := context.WithCancel(t.Context())
	var renewed atomic.Bool
	var mu sync.Mutex
	var lock []byte
	var firstRead, conflict, firstUnlock sync.Once
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "harness" || (r.URL.Path == "/ext/v1/states/unlock" && password != "renewed") {
			t.Error("missing or stale managed state authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/ext/v1/states/lock":
			mu.Lock()
			defer mu.Unlock()
			if lock != nil {
				conflict.Do(func() { close(contended) })
				w.WriteHeader(http.StatusLocked)
				_, _ = w.Write(lock)
				return
			}
			lock, _ = io.ReadAll(r.Body)
		case "/ext/v1/states/unlock":
			mu.Lock()
			lock = nil
			mu.Unlock()
			firstUnlock.Do(func() { close(unlocked) })
		case "/ext/v1/states/state":
			mu.Lock()
			held := lock != nil
			mu.Unlock()
			if held {
				pause := false
				firstRead.Do(func() { pause = true; close(reading) })
				if pause {
					<-resume.Done()
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()
	defer release()
	source := federation.NewCachedSource(0, func(context.Context) (string, error) {
		if renewed.Load() {
			return "renewed", nil
		}
		return "initial", nil
	})
	proxy, err := federation.NewProxy(backend.URL, source, nil)
	require.NoError(t, err)
	require.NoError(t, proxy.Start(t.Context()))

	start := func(id string) (context.CancelCauseFunc, <-chan error) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.tf"), []byte(`output "example" { value = "example" }`), 0600))
		base := backend.URL + "/ext/v1/states/"
		run := &v1.StackRun{
			ID: id, Type: gqlclient.StackTypeTerraform, Status: gqlclient.StackStatusRunning, DryRun: true, ManageState: true,
			StateUrls: &gqlclient.StackRunBaseFragment_StateUrls{Terraform: &gqlclient.StackRunBaseFragment_StateUrls_Terraform{
				Address: lo.ToPtr(base + "state"), Lock: lo.ToPtr(base + "lock"), Unlock: lo.ToPtr(base + "unlock"),
			}},
			Steps: []*gqlclient.RunStepFragment{
				{ID: "init", Stage: gqlclient.StepStageInit, Cmd: "terraform", Args: []string{"init", "-input=false", "-no-color"}},
				{ID: "plan", Index: 1, Stage: gqlclient.StepStagePlan, Cmd: "terraform", Args: []string{"plan", "-input=false", "-no-color"}},
			},
		}
		_, cancel, done := startTestRun(t, dir, run, WithProxy(proxy), WithConsoleToken(federation.Placeholder))
		return cancel, done
	}

	cancel, first := start("first")
	select {
	case <-reading:
	case err := <-first:
		t.Fatalf("first run finished before locking: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("first run never read locked state")
	}
	_, second := start("second")
	select {
	case <-contended:
	case err := <-second:
		t.Fatalf("second run finished before contention: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("second run did not attempt to acquire the lock")
	}

	renewed.Store(true)
	cancel(harnesserrors.ErrRemoteCancel)
	select {
	case err := <-first:
		t.Fatalf("controller returned before unlock: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	release()
	require.ErrorIs(t, awaitResult(t, first), harnesserrors.ErrRemoteCancel)
	select {
	case <-unlocked:
	default:
		t.Fatal("Terraform did not unlock with refreshed credentials")
	}
	require.NoError(t, awaitResult(t, second))
}
