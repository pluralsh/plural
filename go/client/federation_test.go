package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testJWT(exp time.Time, n int32) string {
	payload, _ := json.Marshal(map[string]any{"exp": exp.Unix(), "n": n})
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func staticSubject(context.Context) (string, error) { return "subject", nil }

type fakeConsole struct {
	*httptest.Server
	exchanges atomic.Int32
	fail      atomic.Bool
	auth      atomic.Value
	path      atomic.Value
}

func newFakeConsole(t *testing.T) *fakeConsole {
	t.Helper()
	f := &fakeConsole{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/token/exchange" {
			f.auth.Store(r.Header.Get("Authorization"))
			f.path.Store(r.URL.Path)
			_, _ = fmt.Fprint(w, `{"data":{}}`)
			return
		}

		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if f.fail.Load() || body["email"] != "bot@example.com" || body["jwt"] != "subject" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"error":"no federated credentials match"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": testJWT(time.Now().Add(time.Hour), f.exchanges.Add(1))})
	}))
	t.Cleanup(f.Close)
	return f
}

func newTestSource(t *testing.T, url, email string, subject SubjectTokenFunc) *FederatedTokenSource {
	t.Helper()
	source, err := NewFederatedTokenSource(url, email, subject)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func TestFederatedTokenSourceCachesAndRenews(t *testing.T) {
	console := newFakeConsole(t)
	source := newTestSource(t, console.URL+"/gql", "bot@example.com", staticSubject)
	now := time.Now()
	source.now = func() time.Time { return now }

	first, err := source.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := source.Token(t.Context()); again != first {
		t.Fatal("expected the token to be reused")
	}

	now = now.Add(49 * time.Minute)
	renewed, err := source.Token(t.Context())
	if err != nil || renewed == first {
		t.Fatalf("expected a renewed token, err: %v", err)
	}
	if n := console.exchanges.Load(); n != 2 {
		t.Fatalf("expected 2 exchanges, got %d", n)
	}
}

func TestFederatedTokenSourceSurvivesFailedRenewalUntilExpiry(t *testing.T) {
	console := newFakeConsole(t)
	source := newTestSource(t, console.URL, "bot@example.com", staticSubject)
	now := time.Now()
	source.now = func() time.Time { return now }

	first, err := source.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	console.fail.Store(true)
	now = now.Add(50 * time.Minute)
	if token, err := source.Token(t.Context()); err != nil || token != first {
		t.Fatalf("expected the still valid token, err: %v", err)
	}

	now = now.Add(11 * time.Minute)
	if _, err := source.Token(t.Context()); err == nil {
		t.Fatal("expected an error once the token expired")
	}
}

func TestFederatedTokenSourceReportsRefusals(t *testing.T) {
	console := newFakeConsole(t)
	_, err := newTestSource(t, console.URL, "other@example.com", staticSubject).Token(t.Context())
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "no federated credentials match") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFederatedTokenSourceNeverFollowsExchangeRedirects(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Store(true) }))
	defer other.Close()
	console := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer console.Close()

	if _, err := newTestSource(t, console.URL, "bot@example.com", staticSubject).Token(t.Context()); err == nil {
		t.Fatal("expected an error")
	}
	if leaked.Load() {
		t.Fatal("the subject token was sent to a redirect's target")
	}
}

func TestFederatedHTTPClientOnlyAuthenticatesToTheConsole(t *testing.T) {
	console, other := newFakeConsole(t), newFakeConsole(t)
	client := newTestSource(t, console.URL, "bot@example.com", staticSubject).HTTPClient()

	for _, url := range []string{console.URL + "/v1/api", other.URL + "/v1/api"} {
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}

	if auth, _ := console.auth.Load().(string); !strings.HasPrefix(auth, "Bearer e30.") {
		t.Fatalf("unexpected authorization for the console: %q", auth)
	}
	if auth, _ := other.auth.Load().(string); auth != "" {
		t.Fatalf("the token was sent to another host: %q", auth)
	}
}

func TestNewFederatedClient(t *testing.T) {
	console := newFakeConsole(t)
	cli, err := NewFederatedClient(console.URL, "bot@example.com", staticSubject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.MyCluster(t.Context()); err != nil {
		t.Fatal(err)
	}
	if path, _ := console.path.Load().(string); path != "/gql" {
		t.Fatalf("unexpected path %q", path)
	}
	if auth, _ := console.auth.Load().(string); !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("unexpected authorization %q", auth)
	}
}

func TestNewFederatedTokenSourceNeedsAnAbsoluteURL(t *testing.T) {
	if _, err := NewFederatedTokenSource("console.example.com", "bot@example.com", staticSubject); err == nil {
		t.Fatal("expected an error")
	}
}

func TestSubjectTokenFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	subject := SubjectTokenFile(file)
	if _, err := subject(t.Context()); err == nil {
		t.Fatal("expected an error for a missing file")
	}

	for _, want := range []string{"one", "two"} {
		if err := os.WriteFile(file, []byte(want+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := subject(t.Context()); err != nil || got != want {
			t.Fatalf("got %q, %v", got, err)
		}
	}
}
