package browser

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/clock"
)

func quietBrowser(t *testing.T, opts Options) (*Browser, *clock.Fake) {
	t.Helper()
	fc := clock.NewFake(time.Unix(1_700_000_000, 0))
	opts.Clock = fc
	opts.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	b := New(opts)
	fc.Advance(time.Hour)
	return b, fc
}

// A busy page sends CDP events to a connected agent with nobody using the browser: that mustn't count as activity,
// while the agent's own commands do.
func TestPipeCountsOnlyTheClientsBytes(t *testing.T) {
	b, fc := quietBrowser(t, Options{})
	started := b.LastActivity()
	agent, agentEnd := net.Pipe()
	chromium, chromiumEnd := net.Pipe()
	done := make(chan struct{})
	go func() {
		b.Pipe(agentEnd, chromiumEnd)
		close(done)
	}()

	buf := make([]byte, 64)
	for range 3 {
		if _, err := chromium.Write([]byte(`{"method":"Network.requestWillBeSent"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := agent.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	if !b.LastActivity().Equal(started) {
		t.Fatalf("browser events counted as activity: %v, want %v", b.LastActivity(), started)
	}
	if b.Streams() != 1 {
		t.Fatalf("streams %d, want 1", b.Streams())
	}

	if _, err := agent.Write([]byte(`{"id":1,"method":"Page.navigate"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := chromium.Read(buf); err != nil {
		t.Fatal(err)
	}
	if !b.LastActivity().Equal(fc.Now()) {
		t.Fatalf("an agent command didn't count: %v, want %v", b.LastActivity(), fc.Now())
	}
	_ = agent.Close()
	<-done
	_ = chromium.Close()
}

// The screen stream plays (frames from voxl, acks and pongs from the viewer) whenever the page repaints; only the
// viewer's input counts.
func TestServeStreamCountsOnlyViewerInput(t *testing.T) {
	b, fc := quietBrowser(t, Options{Voxl: "sh"})
	if !b.voxl {
		t.Skip("needs sh on PATH")
	}
	started := b.LastActivity()
	got := make(chan string, 8)
	b.opts.VoxlPort = upstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_ = c.Write(r.Context(), websocket.MessageBinary, []byte("frame"))
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"t":"ping","s":1}`))
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			got <- string(data)
		}
	}))
	b.running = true
	srv := httptest.NewServer(http.HandlerFunc(b.ServeStream))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+StreamPath,
		&websocket.DialOptions{Subprotocols: []string{"voxl"}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.CloseNow()
	for range 2 {
		if _, _, err := c.Read(ctx); err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	for _, m := range []string{"a,1", "po,1", "kf"} {
		if err := c.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
		if r := <-got; r != m {
			t.Fatalf("voxl got %q, want %q", r, m)
		}
	}
	if !b.LastActivity().Equal(started) {
		t.Fatalf("the playing stream counted as activity: %v, want %v", b.LastActivity(), started)
	}

	if err := c.Write(ctx, websocket.MessageText, []byte("m,10,20")); err != nil {
		t.Fatal(err)
	}
	<-got
	if !b.LastActivity().Equal(fc.Now()) {
		t.Fatalf("viewer input didn't count: %v, want %v", b.LastActivity(), fc.Now())
	}
}
