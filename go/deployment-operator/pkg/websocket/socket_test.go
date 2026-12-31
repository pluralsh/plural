package websocket

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
)

func TestNewClosedStartsWithoutClientConnection(t *testing.T) {
	ws, err := NewClosed("cluster-id", "https://console.example.com", "token")
	if err != nil {
		t.Fatalf("expected NewClosed to succeed, got error: %v", err)
	}

	s, ok := ws.(*socket)
	if !ok {
		t.Fatalf("expected concrete socket type")
	}

	if !s.closed.Load() {
		t.Fatalf("expected socket to start closed")
	}
	if s.clientHandle.Load() != nil {
		t.Fatalf("expected socket to start without an active client")
	}
	if s.endpoint == nil {
		t.Fatalf("expected websocket endpoint to be initialized")
	}
	if s.endpoint.Scheme != "wss" {
		t.Fatalf("expected wss URI, got %q", s.endpoint.Scheme)
	}
	if s.endpoint.Path != graphqlWebsocketPath {
		t.Fatalf("expected graphql websocket path, got %q", s.endpoint.Path)
	}
}

func TestNewClosedRejectsInvalidURL(t *testing.T) {
	_, err := NewClosed("cluster-id", "://invalid-url", "token")
	if err == nil {
		t.Fatalf("expected invalid URL error")
	}
}

func TestClosePreventsCallbackReopen(t *testing.T) {
	s := &socket{}
	s.clientGen.Store(1)
	s.joining.Store(true)
	s.closed.Store(false)

	if err := s.Close(); err != nil {
		t.Fatalf("expected close to succeed, got error: %v", err)
	}

	if !s.closed.Load() {
		t.Fatalf("expected socket to stay closed")
	}
	if s.joining.Load() {
		t.Fatalf("expected joining=false after close")
	}
}

func TestHandleNotificationDispatchesToPublisher(t *testing.T) {
	pub := &recordingPublisher{}
	s := &socket{publishers: newPublisherMapWith("service", pub)}
	s.clientGen.Store(2)
	s.closed.Store(false)

	s.handleNotification(2, notification{
		Resource:   "service",
		ResourceID: "svc-123",
		Kick:       new(true),
	})

	if pub.id != "svc-123" {
		t.Fatalf("expected id svc-123, got %q", pub.id)
	}
	if !pub.kick {
		t.Fatalf("expected kick=true")
	}
}

func TestHandleNotificationDispatchesUppercaseResourceToPublisher(t *testing.T) {
	pub := &recordingPublisher{}
	s := &socket{publishers: newPublisherMapWith("service", pub)}
	s.clientGen.Store(2)
	s.closed.Store(false)

	s.handleNotification(2, notification{
		Resource:   "SERVICE",
		ResourceID: "svc-456",
		Kick:       new(false),
	})

	if pub.id != "svc-456" {
		t.Fatalf("expected id svc-456, got %q", pub.id)
	}
	if pub.kick {
		t.Fatalf("expected kick=false")
	}
}

func TestHandleNotificationIgnoresStaleGeneration(t *testing.T) {
	pub := &recordingPublisher{}
	s := &socket{publishers: newPublisherMapWith("service", pub)}
	s.clientGen.Store(3)
	s.closed.Store(false)

	s.handleNotification(2, notification{
		Resource:   "service",
		ResourceID: "svc-123",
	})

	if pub.calls != 0 {
		t.Fatalf("expected stale generation to be ignored")
	}
}

func TestHandleNotificationIgnoresUnsupportedResource(t *testing.T) {
	pub := &recordingPublisher{}
	s := &socket{publishers: newPublisherMapWith("service", pub)}
	s.clientGen.Store(1)
	s.closed.Store(false)

	s.handleNotification(1, notification{
		Resource:   "unknown",
		ResourceID: "id-1",
	})

	if pub.calls != 0 {
		t.Fatalf("expected unsupported resource to be ignored")
	}
}

func TestAddPublisherRejectsNilPublisher(t *testing.T) {
	s := newSocket("cluster-id", mustWebsocketURL(t), federation.StaticToken("token"), true)

	s.AddPublisher("service", nil)

	if s.publishers.Has("service") {
		t.Fatalf("expected nil publisher to be ignored")
	}
}

func TestNotificationSubscriptionUsesResourceIdFieldName(t *testing.T) {
	subscription := &notificationSubscription{}
	query, _, err := graphql.ConstructSubscription(subscription, nil)
	if err != nil {
		t.Fatalf("expected subscription query to build, got error: %v", err)
	}

	if !strings.Contains(query, "resourceId") {
		t.Fatalf("expected subscription query to contain resourceId field, got query: %s", query)
	}
	if strings.Contains(query, "resourceID") {
		t.Fatalf("expected subscription query not to contain resourceID field, got query: %s", query)
	}
	requireRegisteredSubscription(t, "deployAgentNotification", query)
}

func TestConcurrentJoinCloseLeavesNoClientWhenClosed(t *testing.T) {
	s := newSocket("cluster-id", mustWebsocketURL(t), federation.StaticToken("token"), false)

	const iterations = 40
	var wg sync.WaitGroup
	wg.Add(iterations * 2)

	for i := 0; i < iterations; i++ {
		go func() {
			defer wg.Done()
			_ = s.Join()
		}()

		go func() {
			defer wg.Done()
			_ = s.Close()
		}()
	}

	wg.Wait()

	if err := s.Close(); err != nil {
		t.Fatalf("expected final close to succeed, got error: %v", err)
	}

	if !s.closed.Load() {
		t.Fatalf("expected socket to remain closed")
	}
	if s.joining.Load() {
		t.Fatalf("expected joining=false after close")
	}
	if s.clientHandle.Load() != nil {
		t.Fatalf("expected no active client after close")
	}
}

type recordingPublisher struct {
	id    string
	kick  bool
	calls int
}

func (r *recordingPublisher) Publish(id string, kick bool) {
	r.id = id
	r.kick = kick
	r.calls++
}

func newPublisherMapWith(event string, publisher Publisher) cmap.ConcurrentMap[string, Publisher] {
	m := cmap.New[Publisher]()
	m.Set(event, publisher)
	return m
}

func mustWebsocketURL(t *testing.T) *url.URL {
	t.Helper()

	endpoint, err := gqlWSUri("https://console.example.com")
	if err != nil {
		t.Fatalf("expected websocket URL, got error: %v", err)
	}

	return endpoint
}

// a connection which drops is reopened by the socket itself, not left for the manager's next poll to notice
func TestDroppedConnectionIsReopenedWithoutWaitingForAPoll(t *testing.T) {
	// nothing listens here, so a client which is started has nothing to talk to
	s := newSocket("cluster-id", &url.URL{Scheme: "ws", Host: "127.0.0.1:1", Path: graphqlWebsocketPath}, federation.StaticToken("token"), false)
	s.backoff = func(int) time.Duration { return 5 * time.Millisecond }

	var attempts atomic.Int64
	s.subscribe = func(*graphql.SubscriptionClient, uint64) error {
		attempts.Add(1)
		return nil
	}

	// a connection which was up, and ended without being closed
	handle := &subscriptionHandle{cancel: func() {}}
	s.clientGen.Store(1)
	s.clientHandle.Store(handle)
	s.connected.Store(true)

	s.clientEnded(1, handle, nil)

	deadline := time.Now().Add(5 * time.Second)
	for attempts.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := attempts.Load(); got < 1 {
		t.Fatalf("expected the socket to reopen the connection, it never tried")
	}
	_ = s.Close()
}

func TestConnectionClosedOnPurposeStaysClosed(t *testing.T) {
	s := newSocket("cluster-id", &url.URL{Scheme: "ws", Host: "127.0.0.1:1", Path: graphqlWebsocketPath}, federation.StaticToken("token"), false)
	s.backoff = func(int) time.Duration { return 5 * time.Millisecond }

	var attempts atomic.Int64
	s.subscribe = func(*graphql.SubscriptionClient, uint64) error {
		attempts.Add(1)
		return nil
	}

	handle := &subscriptionHandle{cancel: func() {}}
	s.clientGen.Store(1)
	s.clientHandle.Store(handle)

	_ = s.Close()
	// the client's run ends with the cancelled context, or without one, either way it was closed
	s.clientEnded(1, handle, nil)
	s.clientEnded(1, handle, context.Canceled)

	time.Sleep(200 * time.Millisecond)
	if got := attempts.Load(); got != 0 {
		t.Fatalf("expected a socket closed on purpose to stay closed, it tried %d times", got)
	}
}

func TestReconnectBackoffGrowsToALimit(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for attempt, expected := range want {
		if got := reconnectBackoff(attempt); got != expected {
			t.Fatalf("attempt %d: expected %v, got %v", attempt, expected, got)
		}
	}
}

func TestConnectionParamsReadsTheTokenOnEveryDial(t *testing.T) {
	n := 0
	fail := false
	tokens := federation.TokenFunc(func(context.Context) (string, error) {
		if fail {
			return "", errors.New("boom")
		}
		n++
		return fmt.Sprintf("token-%d", n), nil
	})
	s := newSocket("cluster", &url.URL{Scheme: "wss", Host: "console.example", Path: graphqlWebsocketPath}, tokens, true)

	params := s.connectionParams("initial")
	if got := params()["token"]; got != "token-1" {
		t.Fatalf("expected a fresh token on the first dial, got %v", got)
	}
	if got := params()["token"]; got != "token-2" {
		t.Fatalf("expected a fresh token on a re-dial, got %v", got)
	}

	fail = true
	if got := params()["token"]; got != "token-2" {
		t.Fatalf("expected the last good token when the source fails, got %v", got)
	}
}
