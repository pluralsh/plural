package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testPollInterval = 5 * time.Millisecond

// fakeCredentials serves the temporary credential operations, answering each poll with the next of `polls`, then its last.
type fakeCredentials struct {
	mu        sync.Mutex
	sudo      bool
	failFetch bool
	polls     []string
	polled    int
	calls     []string
	variables map[string]map[string]any
}

const testExpiry = "2026-12-31T12:00:00.123456Z"

func testRequest(status string, expired bool) string {
	return fmt.Sprintf(`{"id":"req-1","externalId":"ext/1","status":%q,"groupName":"plrl:jit:ci","duration":"15m","approvalsRequired":1,"clusterId":"cluster-1","expired":%t}`, status, expired)
}

func pollStatus(status string) string {
	return `{"data":{"temporaryCredentialRequest":` + testRequest(status, false) + `}}`
}

func (f *fakeCredentials) client(t *testing.T) ConsoleClient {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return New(server.Client(), server.URL, nil)
}

func (f *fakeCredentials) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OperationName string         `json:"operationName"`
		Variables     map[string]any `json:"variables"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, body.OperationName)
	if f.variables == nil {
		f.variables = map[string]map[string]any{}
	}
	f.variables[body.OperationName] = body.Variables

	res := ""
	switch body.OperationName {
	case "GetTemporaryCredentialTinyByName":
		res = fmt.Sprintf(`{"data":{"temporaryCredential":{"id":"cred-1","name":"ci","sudoRequired":%t}}}`, f.sudo)
	case "GetClusterIdForTemporaryCredential":
		res = `{"data":{"cluster":{"id":"cluster-1"}}}`
	case "CreateTemporaryCredentialRequest":
		res = `{"data":{"createTemporaryCredentialRequest":` + testRequest("PENDING", false) + `}}`
	case "CancelTemporaryCredentialRequest":
		res = `{"data":{"cancelTemporaryCredentialRequest":` + testRequest("CANCELLED", false) + `}}`
	case "FetchTemporaryCredential":
		if f.failFetch {
			break
		}
		res = `{"data":{"fetchTemporaryCredential":{"token":"jit-token","expiresAt":"` + testExpiry + `","request":` + testRequest("FULFILLED", false) + `}}}`
	case "GetTemporaryCredentialRequest":
		res = f.polls[min(f.polled, len(f.polls)-1)]
		f.polled++
	}
	if res == "" {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, res)
}

func (f *fakeCredentials) called(operation string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, operation)
}

func TestRequestTemporaryCredentialWaitsForApproval(t *testing.T) {
	// a failed check in between isn't fatal
	fake := &fakeCredentials{polls: []string{pollStatus("PENDING"), "", pollStatus("PENDING"), pollStatus("APPROVED")}}
	requests := 0
	token, err := RequestTemporaryCredential(t.Context(), fake.client(t), "ci", "prod",
		WithPollInterval(testPollInterval),
		WithReason("migrate"),
		WithOnRequest(func(request *TemporaryCredentialRequestFragment) {
			requests++
			if fake.called("GetTemporaryCredentialRequest") {
				t.Error("polled before the caller was told of the request")
			}
			if got := TemporaryCredentialApprovalURL("https://console.example.com/gql", request); got != "https://console.example.com/temporary-credentials/ext%2F1" {
				t.Errorf("approval url = %s", got)
			}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}

	expires, _ := time.Parse(time.RFC3339, testExpiry)
	if want := (ActivatedTemporaryCredential{Token: "jit-token", ExpiresAt: expires, ClusterID: "cluster-1", RequestID: "req-1"}); *token != want {
		t.Errorf("token = %+v, want %+v", *token, want)
	}
	if requests != 1 || fake.polled != 4 {
		t.Errorf("told of %d requests, polled %d times", requests, fake.polled)
	}
	if fake.called("CancelTemporaryCredentialRequest") {
		t.Error("cancelled an approved request")
	}

	if got := fake.variables["GetClusterIdForTemporaryCredential"]["handle"]; got != "prod" {
		t.Errorf("looked up cluster %v", got)
	}
	attributes := fake.variables["CreateTemporaryCredentialRequest"]["attributes"].(map[string]any)
	if attributes["credentialId"] != "cred-1" || attributes["clusterId"] != "cluster-1" || attributes["reason"] != "migrate" {
		t.Errorf("requested with %v", attributes)
	}
}

func TestRequestTemporaryCredentialStopsWhenItsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		poll string
		want error
	}{
		"denied":           {pollStatus("DENIED"), ErrTemporaryCredentialDenied},
		"cancelled":        {pollStatus("CANCELLED"), ErrTemporaryCredentialCancelled},
		"expired":          {`{"data":{"temporaryCredentialRequest":` + testRequest("PENDING", true) + `}}`, ErrTemporaryCredentialExpired},
		"approval expired": {`{"data":{"temporaryCredentialRequest":` + testRequest("APPROVED", true) + `}}`, ErrTemporaryCredentialExpired},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeCredentials{polls: []string{tc.poll}}
			_, err := RequestTemporaryCredential(t.Context(), fake.client(t), "ci", "prod", WithPollInterval(testPollInterval))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if fake.called("FetchTemporaryCredential") || fake.called("CancelTemporaryCredentialRequest") {
				t.Errorf("acted on a closed request: %v", fake.calls)
			}
		})
	}
}

func TestRequestTemporaryCredentialCancelsWhenItStopsWaiting(t *testing.T) {
	t.Run("the context ends", func(t *testing.T) {
		fake := &fakeCredentials{polls: []string{pollStatus("PENDING")}}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := RequestTemporaryCredential(ctx, fake.client(t), "ci", "prod", WithPollInterval(testPollInterval))
		if !errors.Is(err, context.DeadlineExceeded) || !fake.called("CancelTemporaryCredentialRequest") {
			t.Fatalf("err = %v, calls = %v", err, fake.calls)
		}
	})

	t.Run("console keeps failing", func(t *testing.T) {
		fake := &fakeCredentials{polls: []string{""}}
		_, err := RequestTemporaryCredential(t.Context(), fake.client(t), "ci", "prod", WithPollInterval(testPollInterval))
		if err == nil || fake.polled != maxTemporaryCredentialPollFailures || !fake.called("CancelTemporaryCredentialRequest") {
			t.Fatalf("err = %v after %d polls, calls = %v", err, fake.polled, fake.calls)
		}
	})

	t.Run("activating fails", func(t *testing.T) {
		fake := &fakeCredentials{polls: []string{pollStatus("APPROVED")}, failFetch: true}
		_, err := RequestTemporaryCredential(t.Context(), fake.client(t), "ci", "prod", WithPollInterval(testPollInterval))
		if err == nil || !fake.called("CancelTemporaryCredentialRequest") {
			t.Fatalf("err = %v, calls = %v", err, fake.calls)
		}
	})

	t.Run("console refuses", func(t *testing.T) {
		fake := &fakeCredentials{polls: []string{`{"data":{"temporaryCredentialRequest":null},"errors":[{"message":"forbidden"}]}`}}
		_, err := RequestTemporaryCredential(t.Context(), fake.client(t), "ci", "prod", WithPollInterval(testPollInterval))
		if err == nil || !strings.Contains(err.Error(), "forbidden") || fake.polled != 1 {
			t.Fatalf("err = %v after %d polls", err, fake.polled)
		}
	})
}

func TestRequestTemporaryCredentialRefusesSudo(t *testing.T) {
	fake := &fakeCredentials{sudo: true}
	_, err := RequestTemporaryCredential(t.Context(), fake.client(t), "ci", "prod")
	if !errors.Is(err, ErrTemporaryCredentialNeedsSudo) || fake.called("CreateTemporaryCredentialRequest") {
		t.Fatalf("err = %v, calls = %v", err, fake.calls)
	}
}

func TestRequestTemporaryCredentialPollInterval(t *testing.T) {
	if DefaultTemporaryCredentialPollInterval != 2*time.Minute {
		t.Errorf("default poll interval = %s", DefaultTemporaryCredentialPollInterval)
	}
	for _, interval := range []time.Duration{0, -time.Second, time.Hour} {
		fake := &fakeCredentials{}
		if _, err := RequestTemporaryCredential(t.Context(), fake.client(t), "ci", "prod", WithPollInterval(interval)); err == nil || len(fake.calls) != 0 {
			t.Errorf("%s: err = %v, calls = %v", interval, err, fake.calls)
		}
	}
}
