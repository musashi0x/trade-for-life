package binance_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// feedServer is an httptest WebSocket server standing in for Binance's raw stream endpoint.
// Each accepted connection is handed to serve, which owns it until it returns.
type feedServer struct {
	t           *testing.T
	server      *httptest.Server
	connections atomic.Int32
	// handlers tracks live server-side connection handlers, so a test can wait for them
	// to finish before counting goroutines.
	handlers sync.WaitGroup
}

func newFeedServer(t *testing.T, serve func(n int32, conn *websocket.Conn)) *feedServer {
	t.Helper()
	fs := &feedServer{t: t}
	upgrader := websocket.Upgrader{}

	fs.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != binance.MiniTickerStreamPath {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		fs.handlers.Add(1)
		defer fs.handlers.Done()
		defer conn.Close()
		serve(fs.connections.Add(1), conn)
	}))
	t.Cleanup(fs.server.Close)
	return fs
}

func (fs *feedServer) baseURL() string {
	return "ws" + strings.TrimPrefix(fs.server.URL, "http")
}

// drain reads until the client goes away, which is how a handler notices the feed closed
// its end. It also processes control frames, so pongs reach the pong handler.
func drain(conn *websocket.Conn) {
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// runFeed starts the feed and returns a function that cancels it and waits for Run to
// return, failing the test if it does not do so promptly.
func runFeed(t *testing.T, opts binance.PriceFeedOptions) (*binance.PriceFeed, func() error) {
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = quietLogger()
	}
	if opts.Backoff == nil {
		opts.Backoff = func(int) time.Duration { return 10 * time.Millisecond }
	}
	feed := binance.NewPriceFeed(opts)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- feed.Run(ctx) }()

	var once sync.Once
	var result error
	stop := func() error {
		once.Do(func() {
			cancel()
			select {
			case result = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("Run did not return within 2s of cancellation")
			}
		})
		return result
	}
	t.Cleanup(func() { _ = stop() })
	return feed, stop
}

func receiveSamples(t *testing.T, ch <-chan []binance.PriceSample) []binance.PriceSample {
	t.Helper()
	select {
	case samples := <-ch:
		return samples
	case <-time.After(2 * time.Second):
		t.Fatal("no samples arrived within 2s")
		return nil
	}
}

func TestPriceFeedDeliversSamples(t *testing.T) {
	server := newFeedServer(t, func(_ int32, conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(documentedMiniTickerArray))
		drain(conn)
	})

	received := make(chan []binance.PriceSample, 4)
	feed, _ := runFeed(t, binance.PriceFeedOptions{
		BaseURL:   server.baseURL(),
		OnSamples: func(_ context.Context, s []binance.PriceSample) { received <- s },
	})

	samples := receiveSamples(t, received)
	if len(samples) != 2 || samples[0].Symbol != "BTCUSDT" || samples[1].Symbol != "ETHUSDT" {
		t.Fatalf("samples = %+v, want BTCUSDT and ETHUSDT", samples)
	}
	if samples[0].EventTime != 1672515782136 {
		t.Errorf("event time = %d, want 1672515782136", samples[0].EventTime)
	}
	if feed.LastMessageAt().IsZero() {
		t.Error("LastMessageAt is zero after a frame arrived")
	}
	if !feed.Connected() {
		t.Error("Connected() = false while the connection is open")
	}
}

// A malformed entry costs only itself, and is counted so a format change is visible.
func TestPriceFeedCountsSkippedEntries(t *testing.T) {
	server := newFeedServer(t, func(_ int32, conn *websocket.Conn) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`[
			{"e":"24hrMiniTicker","E":1,"s":"BADUSDT","c":"nope"},
			{"e":"24hrMiniTicker","E":2,"s":"BTCUSDT","c":"1.5"}
		]`))
		drain(conn)
	})

	received := make(chan []binance.PriceSample, 4)
	feed, _ := runFeed(t, binance.PriceFeedOptions{
		BaseURL:   server.baseURL(),
		OnSamples: func(_ context.Context, s []binance.PriceSample) { received <- s },
	})

	samples := receiveSamples(t, received)
	if len(samples) != 1 || samples[0].Symbol != "BTCUSDT" {
		t.Fatalf("samples = %+v, want only BTCUSDT", samples)
	}
	if got := feed.SkippedEntries(); got != 1 {
		t.Errorf("SkippedEntries() = %d, want 1", got)
	}
}

// Binance closes every connection after 24 hours, and networks drop them sooner. The feed
// must come back on its own and keep delivering.
func TestPriceFeedReconnectsAfterTheServerCloses(t *testing.T) {
	server := newFeedServer(t, func(n int32, conn *websocket.Conn) {
		symbol := "FIRSTUSDT"
		if n > 1 {
			symbol = "SECONDUSDT"
		}
		_ = conn.WriteMessage(websocket.TextMessage,
			[]byte(`[{"e":"24hrMiniTicker","E":1,"s":"`+symbol+`","c":"1"}]`))
		if n == 1 {
			// Close the first connection from the server side, as Binance does.
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseGoingAway, "24h"), time.Now().Add(time.Second))
			return
		}
		drain(conn)
	})

	received := make(chan []binance.PriceSample, 4)
	runFeed(t, binance.PriceFeedOptions{
		BaseURL:   server.baseURL(),
		OnSamples: func(_ context.Context, s []binance.PriceSample) { received <- s },
	})

	if got := receiveSamples(t, received)[0].Symbol; got != "FIRSTUSDT" {
		t.Fatalf("first batch = %s, want FIRSTUSDT", got)
	}
	if got := receiveSamples(t, received)[0].Symbol; got != "SECONDUSDT" {
		t.Fatalf("second batch = %s, want SECONDUSDT — the feed did not reconnect", got)
	}
	if got := server.connections.Load(); got != 2 {
		t.Errorf("connections = %d, want 2", got)
	}
}

// A half-open connection delivers nothing and reports no error. The read deadline is the
// only thing that notices, and the feed must treat it as a drop.
func TestPriceFeedReconnectsWhenTheConnectionGoesSilent(t *testing.T) {
	server := newFeedServer(t, func(n int32, conn *websocket.Conn) {
		if n > 1 {
			_ = conn.WriteMessage(websocket.TextMessage,
				[]byte(`[{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1"}]`))
		}
		// The first connection never sends anything.
		drain(conn)
	})

	received := make(chan []binance.PriceSample, 4)
	runFeed(t, binance.PriceFeedOptions{
		BaseURL:     server.baseURL(),
		ReadTimeout: 100 * time.Millisecond,
		OnSamples:   func(_ context.Context, s []binance.PriceSample) { received <- s },
	})

	receiveSamples(t, received)
	if got := server.connections.Load(); got < 2 {
		t.Errorf("connections = %d, want a reconnect after the silent one", got)
	}
}

// Replacing gorilla's ping handler removes its automatic pong; Binance drops a connection
// whose pongs stop. The feed must answer itself.
func TestPriceFeedAnswersPingWithPong(t *testing.T) {
	pong := make(chan string, 1)
	server := newFeedServer(t, func(_ int32, conn *websocket.Conn) {
		conn.SetPongHandler(func(appData string) error {
			pong <- appData
			return nil
		})
		_ = conn.WriteControl(websocket.PingMessage, []byte("keepalive"), time.Now().Add(time.Second))
		drain(conn)
	})

	runFeed(t, binance.PriceFeedOptions{BaseURL: server.baseURL()})

	select {
	case got := <-pong:
		if got != "keepalive" {
			t.Errorf("pong payload = %q, want keepalive", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no pong within 2s")
	}
}

// Cancellation must end Run promptly even while a read is blocked on a quiet connection,
// and must leave nothing running behind it.
func TestPriceFeedStopsOnCancelWithoutLeaking(t *testing.T) {
	connected := make(chan struct{}, 1)
	server := newFeedServer(t, func(_ int32, conn *websocket.Conn) {
		connected <- struct{}{}
		drain(conn) // Returns when the feed closes its end.
	})

	baseline := runtime.NumGoroutine()

	feed, stop := runFeed(t, binance.PriceFeedOptions{BaseURL: server.baseURL()})

	select {
	case <-connected:
	case <-time.After(2 * time.Second):
		t.Fatal("the feed never connected")
	}

	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Errorf("Run returned %v, want context.Canceled", err)
	}
	if feed.Connected() {
		t.Error("Connected() = true after Run returned")
	}

	// The server's handler exits once the feed's close reaches it; only then is the count
	// comparable with the baseline.
	server.handlers.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			n := runtime.Stack(buf, true)
			t.Fatalf("goroutines = %d, want <= %d after Run returned\n%s",
				runtime.NumGoroutine(), baseline, buf[:n])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A cancelled feed that is waiting out a backoff must not wait the delay out.
func TestPriceFeedStopsDuringBackoff(t *testing.T) {
	dials := atomic.Int32{}
	_, stop := runFeed(t, binance.PriceFeedOptions{
		Dial: func(context.Context, string) (binance.WSConn, error) {
			dials.Add(1)
			return nil, errors.New("unreachable")
		},
		Backoff: func(int) time.Duration { return time.Hour },
	})

	deadline := time.Now().Add(2 * time.Second)
	for dials.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the feed never dialled")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Errorf("Run returned %v, want context.Canceled", err)
	}
	if got := dials.Load(); got != 1 {
		t.Errorf("dials = %d, want 1 — the backoff should still be pending", got)
	}
}

// The backoff resets only after a connection proved healthy. A server that accepts and
// immediately drops must see the delay keep growing, not a reconnect every second.
func TestPriceFeedBackoffGrowsAcrossShortLivedConnections(t *testing.T) {
	server := newFeedServer(t, func(int32, *websocket.Conn) {
		// Accept and close at once.
	})

	var mu sync.Mutex
	var attempts []int
	enough := make(chan struct{})
	runFeed(t, binance.PriceFeedOptions{
		BaseURL:      server.baseURL(),
		HealthyAfter: time.Hour,
		Backoff: func(attempt int) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			attempts = append(attempts, attempt)
			if len(attempts) == 4 {
				close(enough)
			}
			return time.Millisecond
		},
	})

	select {
	case <-enough:
	case <-time.After(2 * time.Second):
		t.Fatal("the feed did not retry four times within 2s")
	}

	mu.Lock()
	defer mu.Unlock()
	for i, attempt := range attempts[:4] {
		if attempt != i {
			t.Fatalf("attempts = %v, want 0,1,2,3 — the backoff reset on a short-lived connection", attempts)
		}
	}
}
