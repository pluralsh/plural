package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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

// testClock is a clock tests can move while a renewal reads it in the background.
type testClock struct{ offset atomic.Int64 }

func (c *testClock) now() time.Time          { return time.Now().Add(time.Duration(c.offset.Load())) }
func (c *testClock) advance(d time.Duration) { c.offset.Add(int64(d)) }

// waitRenewal waits for the renewal in progress, if there is one.
func waitRenewal(t *testing.T, source *FederatedTokenSource) {
	t.Helper()
	source.mu.Lock()
	pending := source.pending
	source.mu.Unlock()
	if pending == nil {
		return
	}
	select {
	case <-pending.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the renewal never finished")
	}
}

func mustToken(t *testing.T, source *FederatedTokenSource) string {
	t.Helper()
	token, err := source.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestFederatedTokenSourceCachesAndRenews(t *testing.T) {
	console, clock := newFakeConsole(t), &testClock{}
	source := newTestSource(t, console.URL+"/gql", "bot@example.com", staticSubject)
	source.now = clock.now

	first := mustToken(t, source)
	if mustToken(t, source) != first {
		t.Fatal("expected the token to be reused")
	}

	clock.advance(49 * time.Minute)
	if mustToken(t, source) != first {
		t.Fatal("expected the still valid token during its renewal")
	}
	waitRenewal(t, source)
	if mustToken(t, source) == first {
		t.Fatal("expected a renewed token")
	}
	if n := console.exchanges.Load(); n != 2 {
		t.Fatalf("expected 2 exchanges, got %d", n)
	}
}

func TestFederatedTokenSourceSurvivesFailedRenewalUntilExpiry(t *testing.T) {
	console, clock := newFakeConsole(t), &testClock{}
	var attempts atomic.Int32
	source := newTestSource(t, console.URL, "bot@example.com", func(context.Context) (string, error) {
		attempts.Add(1)
		return "subject", nil
	})
	source.now = clock.now
	first := mustToken(t, source)

	console.fail.Store(true)
	clock.advance(50 * time.Minute)
	for range 5 {
		if mustToken(t, source) != first {
			t.Fatal("expected the still valid token")
		}
		waitRenewal(t, source)
	}
	if n := attempts.Load(); n != 2 {
		t.Fatalf("expected a single renewal attempt before the retry delay, got %d", n-1)
	}

	clock.advance(renewalRetryDelay + time.Second)
	mustToken(t, source)
	waitRenewal(t, source)
	if n := attempts.Load(); n != 3 {
		t.Fatalf("expected a retry after the delay, got %d", n-1)
	}

	clock.advance(11 * time.Minute)
	if _, err := source.Token(t.Context()); err == nil {
		t.Fatal("expected an error once the token expired")
	}
}

func TestFederatedTokenSourceDoesNotStallCallers(t *testing.T) {
	console, clock := newFakeConsole(t), &testClock{}
	var slow atomic.Bool
	var attempts atomic.Int32
	release := make(chan struct{})
	source := newTestSource(t, console.URL, "bot@example.com", func(context.Context) (string, error) {
		attempts.Add(1)
		if slow.Load() {
			<-release
		}
		return "subject", nil
	})
	source.now = clock.now
	first := mustToken(t, source)
	slow.Store(true)

	// a renewal which hangs doesn't hold up anyone while the token works
	clock.advance(50 * time.Minute)
	for range 5 {
		if mustToken(t, source) != first {
			t.Fatal("expected the still valid token")
		}
	}

	// once it has expired callers wait, but no longer than their context
	clock.advance(11 * time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := source.Token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the caller's deadline, got %v", err)
	}

	// and they all share the exchange already in progress
	tokens := make(chan string, 5)
	for range cap(tokens) {
		go func() {
			token, _ := source.Token(t.Context())
			tokens <- token
		}()
	}
	close(release)
	for range cap(tokens) {
		if token := <-tokens; token == "" {
			t.Fatal("expected a renewed token")
		}
	}
	if n := attempts.Load(); n > 3 {
		t.Fatalf("expected callers to share an exchange, got %d", n)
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

func TestNewFederatedTokenSourceValidatesTheURL(t *testing.T) {
	for url, valid := range map[string]bool{
		"https://console.example.com":     true,
		"https://console.example.com/gql": true,
		"http://localhost:4000":           true,
		"http://127.0.0.1:4000":           true,
		"http://[::1]:4000":               true,
		"http://console.example.com":      false,
		"http://localhost.example.com":    false,
		"ftp://localhost":                 false,
		"console.example.com":             false,
	} {
		if _, err := NewFederatedTokenSource(url, "bot@example.com", staticSubject); (err == nil) != valid {
			t.Errorf("%s: unexpected result: %v", url, err)
		}
	}

	if _, err := NewFederatedTokenSource("http://console.plrl-console:4000", "bot@example.com", staticSubject, WithInsecureHTTP()); err != nil {
		t.Errorf("expected WithInsecureHTTP to allow http: %v", err)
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
