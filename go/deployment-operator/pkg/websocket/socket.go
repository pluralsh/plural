package websocket

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/hasura/go-graphql-client/pkg/jsonutil"
	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/samber/lo"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
)

const graphqlWebsocketPath = "/ext/socket/gql-ws"

type Publisher interface {
	Publish(id string, kick bool)
}

type socket struct {
	clusterID    string
	endpoint     *url.URL
	tokens       federation.TokenSource
	publishers   cmap.ConcurrentMap[string, Publisher]
	clientHandle atomic.Pointer[subscriptionHandle]
	clientGen    atomic.Uint64
	joining      atomic.Bool
	closed       atomic.Bool
	// stopped is a Close, on purpose, as opposed to a connection which dropped, which the socket reopens by itself.
	stopped   atomic.Bool
	connected atomic.Bool

	// backoff is how long to wait before reopening a connection which dropped, the attempt being how many have failed since.
	backoff func(attempt int) time.Duration

	// subscribe registers the socket's subscription on a fresh client.
	subscribe func(client *graphql.SubscriptionClient, gen uint64) error
}

type subscriptionHandle struct {
	client *graphql.SubscriptionClient
	cancel context.CancelFunc
}

type Socket interface {
	AddPublisher(event string, publisher Publisher)
	Join() error
	Close() error
}

func New(clusterID, consoleURL, deployToken string) (Socket, error) {
	s, err := newSocketFromConsoleURL(clusterID, consoleURL, federation.StaticToken(deployToken), false)
	if err != nil {
		return nil, err
	}

	if err := s.Join(); err != nil {
		return s, fmt.Errorf("failed to start graphql websocket subscription: %w", err)
	}

	return s, nil
}

// NewClosed creates a socket that starts in closed state and does not open
// a websocket connection until Join() is called.
func NewClosed(clusterID, consoleURL, deployToken string) (Socket, error) {
	return NewClosedWithSource(clusterID, consoleURL, federation.StaticToken(deployToken))
}

// NewClosedWithSource is NewClosed for credentials which are renewed, the current token is read on every (re)connect.
func NewClosedWithSource(clusterID, consoleURL string, tokens federation.TokenSource) (Socket, error) {
	s, err := newSocketFromConsoleURL(clusterID, consoleURL, tokens, true)
	if err != nil {
		return nil, err
	}

	return s, nil
}

func newSocketFromConsoleURL(clusterID, consoleURL string, tokens federation.TokenSource, closed bool) (*socket, error) {
	endpoint, err := gqlWSUri(consoleURL)
	if err != nil {
		return nil, fmt.Errorf("failed to build graphql websocket URI: %w", err)
	}

	return newSocket(clusterID, endpoint, tokens, closed), nil
}

func newSocket(clusterID string, endpoint *url.URL, tokens federation.TokenSource, closed bool) *socket {
	s := &socket{
		clusterID:  clusterID,
		endpoint:   endpoint,
		tokens:     tokens,
		publishers: cmap.New[Publisher](),
	}
	s.subscribe = s.subscribeNotifications
	s.backoff = reconnectBackoff
	s.closed.Store(closed)
	return s
}

func (s *socket) subscribeNotifications(client *graphql.SubscriptionClient, gen uint64) error {
	if _, err := client.Subscribe(&notificationSubscription{}, nil, s.subscriptionHandler(gen)); err != nil {
		return fmt.Errorf("failed to subscribe to deploy agent notifications: %w", err)
	}
	return nil
}

// Connected reports whether the websocket connection is currently established.
func (s *socket) Connected() bool {
	return s.connected.Load()
}

func (s *socket) AddPublisher(event string, publisher Publisher) {
	if event == "" {
		klog.V(log.LogLevelDefault).Info("cannot register publisher without event type")
		return
	}
	if publisher == nil {
		klog.V(log.LogLevelDefault).InfoS("cannot register nil publisher", "event", event)
		return
	}

	if !s.publishers.SetIfAbsent(event, publisher) {
		klog.V(log.LogLevelDefault).InfoS("publisher for this event type is already registered", "event", event)
		return
	}
}

func (s *socket) Join() error {
	if !s.joining.CompareAndSwap(false, true) {
		return nil
	}
	s.stopped.Store(false)

	defer func() {
		if s.closed.Load() {
			s.joining.Store(false)
		}
	}()

	// If a client is already active, rely on the subscription client reconnect loop.
	if !s.closed.Load() && s.clientHandle.Load() != nil {
		s.joining.Store(false)
		return nil
	}

	gen := s.clientGen.Add(1)
	s.closed.Store(false)

	token, err := s.tokens.Token(context.Background())
	if err != nil {
		s.joining.Store(false)
		s.closed.Store(true)
		return fmt.Errorf("could not get a console token: %w", err)
	}

	client := s.newSubscriptionClient(gen, token)

	if err := s.subscribe(client, gen); err != nil {
		s.joining.Store(false)
		s.closed.Store(true)
		return err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	handle := &subscriptionHandle{
		client: client,
		cancel: cancel,
	}

	if !s.publishClient(handle) {
		cancel()
		_ = client.Close()
		return nil
	}

	go s.runSubscriptionClient(runCtx, gen, handle)
	return nil
}

func (s *socket) publishClient(handle *subscriptionHandle) bool {
	// If the socket was closed while Join() was preparing the client, do not publish this client.
	if s.closed.Load() {
		s.joining.Store(false)
		return false
	}

	s.clientHandle.Store(handle)

	// Close can race after the closed check and before the store above.
	// Roll back publication if closed was set in that window.
	if s.closed.Load() && s.clientHandle.CompareAndSwap(handle, nil) {
		s.joining.Store(false)
		return false
	}

	return true
}

func (s *socket) runSubscriptionClient(ctx context.Context, gen uint64, handle *subscriptionHandle) {
	err := handle.client.RunWithContext(ctx)
	ctxErr := ctx.Err()
	klog.V(log.LogLevelDefault).InfoS(
		"graphql websocket connection closed",
		"clusterID", s.clusterID,
		"generation", gen,
		"error", err,
		"ctxErr", ctxErr,
	)

	s.clientEnded(gen, handle, ctxErr)
}

// clientEnded is what follows a client's run ending, which is the connection dropping unless it was closed on purpose.
func (s *socket) clientEnded(gen uint64, handle *subscriptionHandle, ctxErr error) {
	if gen != s.clientGen.Load() {
		return
	}

	s.joining.Store(false)
	s.connected.Store(false)
	s.clientHandle.CompareAndSwap(handle, nil)

	if !s.closed.Load() {
		// Mark as closed so manager poll can trigger a clean recreate.
		s.closed.Store(true)
	}

	// The connection dropped, it wasn't closed.  Notifications of new work, a stack run for one, only arrive over it, so
	// waiting for the manager's next poll to open another leaves the operator to find out by polling for itself, which
	// takes minutes.
	if ctxErr == nil && !s.stopped.Load() {
		go s.rejoin(gen)
	}
}

// rejoin reopens a connection which dropped, with a growing wait between attempts, until it has, or the socket was closed
// on purpose.  A client which already reopened it, the manager's poll for one, ends it too.
func (s *socket) rejoin(gen uint64) {
	for attempt := 0; ; attempt++ {
		time.Sleep(s.backoff(attempt))

		if s.stopped.Load() || s.clientGen.Load() != gen {
			return
		}

		err := s.Join()
		if err == nil {
			return
		}
		klog.V(log.LogLevelDefault).InfoS("could not reopen the graphql websocket, will try again", "clusterID", s.clusterID, "error", err)
	}
}

// reconnectBackoff waits a second, then doubles up to half a minute.
func reconnectBackoff(attempt int) time.Duration {
	const (
		first = time.Second
		limit = 30 * time.Second
	)
	if attempt >= 5 {
		return limit
	}
	return min(first<<attempt, limit)
}

func (s *socket) newSubscriptionClient(gen uint64, token string) *graphql.SubscriptionClient {
	return graphql.NewSubscriptionClient(s.endpoint.String()).
		WithProtocol(graphql.GraphQLWS).
		// The library re-dials on its own when the connection drops, and it never gives up (see WithRetryTimeout), so the
		// token has to be read on every dial.  One captured here would be replayed after it expired, and every re-dial
		// would be refused for good.
		WithConnectionParamsFn(s.connectionParams(token)).
		WithRetryTimeout(0).
		WithExitWhenNoSubscription(false).
		WithSyncMode(true).
		WithWebSocketKeepAlive(5 * time.Second).
		// Surface the library's internal reconnect events (keepalive failures,
		// session restarts, connection init timeouts) which bypass OnError entirely.
		WithLog(func(args ...any) {
			if len(args) >= 1 {
				klog.V(log.LogLevelVerbose).InfoS("graphql websocket library",
					"clusterID", s.clusterID,
					"generation", gen,
					"msg", args[0],
					"detail", args[1:],
				)
			}
		}).
		OnConnected(func() {
			if s.isStaleOrClosed(gen) {
				return
			}
			klog.V(log.LogLevelDefault).InfoS(
				"graphql websocket connection established",
				"clusterID", s.clusterID,
				"endpoint", s.endpoint.String(),
			)
			s.joining.Store(false)
			s.connected.Store(true)
		}).
		OnDisconnected(func() {
			if gen == s.clientGen.Load() {
				s.connected.Store(false)
			}
		}).
		OnError(func(_ *graphql.SubscriptionClient, err error) error {
			if err == nil {
				return nil
			}
			if s.closed.Load() {
				// Intentional close should terminate run loop.
				return err
			}
			klog.V(log.LogLevelDefault).InfoS("graphql websocket client error", "error", err)
			return nil
		})
}

// connectionParams yields the connection init payload for each dial, with a fresh token from the source.  If the source
// can't produce one the last good token is used, which at worst is refused and retried, instead of dialing without one.
func (s *socket) connectionParams(initial string) func() map[string]any {
	var last atomic.Value
	last.Store(initial)

	return func() map[string]any {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		token, err := s.tokens.Token(ctx)
		if err != nil || token == "" {
			klog.V(log.LogLevelDefault).InfoS("could not refresh the console token for the graphql websocket, reusing the last one", "clusterID", s.clusterID, "error", err)
			token = last.Load().(string)
		} else {
			last.Store(token)
		}
		return map[string]any{"token": token}
	}
}

func (s *socket) subscriptionHandler(gen uint64) func([]byte, error) error {
	return func(message []byte, subscribeErr error) error {
		if subscribeErr != nil {
			klog.V(log.LogLevelDefault).InfoS("graphql subscription callback error", "error", subscribeErr)
			return nil
		}

		if len(message) == 0 {
			return nil
		}

		payload, ok := parseNotificationPayload(message)
		if !ok {
			return nil
		}

		s.handleNotification(gen, payload.Notification)
		return nil
	}
}

func (s *socket) handleNotification(gen uint64, payload notification) {
	if s.isStaleOrClosed(gen) {
		return
	}

	resource := normalizeResource(payload.Resource)
	klog.V(log.LogLevelDefault).InfoS(
		"received graphql websocket notification",
		"resource", resource,
		"resourceID", payload.ResourceID,
		"kick", lo.FromPtr(payload.Kick),
	)

	publisher, ok := s.publishers.Get(resource)
	if !ok {
		klog.V(log.LogLevelDebug).InfoS("could not find publisher for resource", "resource", resource)
		return
	}

	publisher.Publish(payload.ResourceID, lo.FromPtr(payload.Kick))
}

func (s *socket) isStaleOrClosed(gen uint64) bool {
	return gen != s.clientGen.Load() || s.closed.Load()
}

func (s *socket) Close() error {
	s.stopped.Store(true)
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}

	s.joining.Store(false)
	s.connected.Store(false)
	handle := s.clientHandle.Swap(nil)

	klog.V(log.LogLevelDefault).Info("closing graphql websocket subscription client")
	if handle != nil && handle.cancel != nil {
		handle.cancel()
	}

	return nil
}

func gqlWSUri(consoleUrl string) (*url.URL, error) {
	baseURL, err := url.Parse(consoleUrl)
	if err != nil {
		return nil, err
	}

	return &url.URL{
		Scheme: "wss",
		Host:   baseURL.Host,
		Path:   graphqlWebsocketPath,
	}, nil
}

func parseNotificationPayload(message []byte) (*notificationSubscription, bool) {
	var payload notificationSubscription
	if err := jsonutil.UnmarshalGraphQL(message, &payload); err != nil {
		klog.V(log.LogLevelDefault).InfoS("failed to parse graphql subscription payload", "error", err)
		return nil, false
	}

	return &payload, true
}

func normalizeResource(resource string) string {
	return strings.ToLower(strings.TrimSpace(resource))
}

type notificationSubscription struct {
	Notification notification `graphql:"deployAgentNotification"`
}

type notification struct {
	Resource   string `graphql:"resource" json:"resource"`
	ResourceID string `graphql:"resourceId" json:"resourceId"`
	Kick       *bool  `graphql:"kick" json:"kick"`
}
