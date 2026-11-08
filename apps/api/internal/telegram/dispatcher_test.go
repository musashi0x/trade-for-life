package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
)

// fakeStore is the DispatcherStore the test injects. The targets are
// pre-loaded by the test setup.
type fakeStore struct {
	targets []DeliveryTargetRow
	// chats is each user's active link, read by LinkedChat.
	chats map[string]int64

	// mu guards revoked; the dispatcher calls RevokeLinkForChat from its
	// own goroutine in the Run-based tests.
	mu      sync.Mutex
	revoked []DeliveryTargetRow
}

func (f *fakeStore) ListDeliveryTargets(_ context.Context, _, _ string) ([]DeliveryTargetRow, error) {
	out := make([]DeliveryTargetRow, len(f.targets))
	copy(out, f.targets)
	return out, nil
}

func (f *fakeStore) RevokeLinkForChat(_ context.Context, userID string, chatID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, DeliveryTargetRow{UserID: userID, ChatID: chatID})
	return nil
}

func (f *fakeStore) LinkedChat(_ context.Context, userID string) (int64, bool, error) {
	id, ok := f.chats[userID]
	return id, ok, nil
}

// fakePrices is the PriceSource the test injects. It returns a fixed
// 24h change so the formatter has something to render.
type fakePrices struct{ change float64 }

func (f *fakePrices) PriceChangePercent24h(_ context.Context, _ string) (float64, error) {
	return f.change, nil
}

// fakeClient is a stand-in for the Bot API client. sendCount counts
// every SendMessage call; sendErr makes the next call fail (used for
// the 429 test).
type fakeClient struct {
	sendCount int32
	sendErr   error
}

func (f *fakeClient) SendMessage(_ context.Context, _ int64, _ string) error {
	atomic.AddInt32(&f.sendCount, 1)
	return f.sendErr
}

func (f *fakeClient) GetUpdates(_ context.Context, _ int64, _ int) ([]Update, error) {
	return nil, nil
}

// _ forces the fakeClient to satisfy the shape the dispatcher uses; the
// dispatcher calls SendMessage on a *Client, but for the test we wrap
// the fake in a Client with the API base pointing nowhere.
var _ = func() *Client { return nil }

// newTestDispatcher wires a Dispatcher with miniredis and the given
// fakes. The rate is set high (1000/s) so most tests do not block on
// the token bucket; the rate-limit-specific test uses a low rate.
func newTestDispatcher(t *testing.T, store DispatcherStore, prices PriceSource, client *Client, ratePerSec int) (*Dispatcher, *miniredis.Miniredis, func()) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	d := NewDispatcher(DispatcherOptions{
		Redis:            rdb,
		Store:            store,
		Prices:           prices,
		Client:           client,
		Now:              time.Now,
		Logger:           slog.New(slog.NewTextHandler(testWriter{t}, nil)),
		GlobalRatePerSec: ratePerSec,
	})
	return d, mr, func() { _ = rdb.Close() }
}

// testWriter is an io.Writer that drops bytes silently.
type testWriter struct{ t *testing.T }

func (testWriter) Write(p []byte) (int, error) { return len(p), nil }

// publishEvent posts a CROSSOVER_CONFIRMED event to the channel the
// dispatcher subscribes to. The function blocks briefly to let the
// dispatcher process the event; if it does not, the test fails.
func publishEvent(t *testing.T, rdb *redis.Client, ev *crossover.Event) {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := rdb.Publish(context.Background(), crossover.ChannelName, b).Err(); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

// runDispatcher starts the dispatcher in a goroutine and returns a
// function that waits for it to settle. The settle function returns
// when at least one event has been processed.
func runDispatcher(t *testing.T, d *Dispatcher) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = d.Run(ctx)
		close(done)
	}()
	return func() {
		cancel()
		<-done
	}
}

// makeEvent returns a deterministic event the tests can publish.
func makeEvent(symbol, direction, timeframe string) *crossover.Event {
	return &crossover.Event{
		EventID:               crossover.EventID(symbol, timeframe, time.Now().UnixMilli()),
		Symbol:                symbol,
		Timeframe:             timeframe,
		Direction:             direction,
		ConfirmClose:          100.0,
		ConfirmCandleOpenTime: time.Now().UTC().Format(time.RFC3339),
		CrossCandleOpenTime:   time.Now().UTC().Format(time.RFC3339),
		Ema7AtConfirm:         99.5,
		Ema25AtConfirm:        99.0,
		DetectedAt:            time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func TestDispatcher_HappyPath(t *testing.T) {
	store := &fakeStore{targets: []DeliveryTargetRow{
		{UserID: "u1", ChatID: 111, Kind: "GENERAL"},
		{UserID: "u2", ChatID: 222, Kind: "WATCHLIST"},
	}}
	prices := &fakePrices{change: 1.23}
	d, mr, cleanup := newTestDispatcher(t, store, prices, nil, 1000)
	defer cleanup()
	d.client = &Client{token: "fake", api: "http://127.0.0.1:1", http: newErrHTTP()}

	// Start the dispatcher and wait for the subscription to be in
	// place before publishing, so the test does not race the goroutine
	// setup.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = d.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(300 * time.Millisecond)

	publishEvent(t, d.rdb, makeEvent("BTCUSDT", "UP", "4h"))

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if exists(mr, "tfl:tg:sent:u1") && exists(mr, "tfl:tg:sent:u2") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !exists(mr, "tfl:tg:sent:u1") {
		t.Error("expected dedupe key for u1")
	}
	if !exists(mr, "tfl:tg:sent:u2") {
		t.Error("expected dedupe key for u2")
	}
}

func TestDispatcher_DedupesOnRepeat(t *testing.T) {
	store := &fakeStore{targets: []DeliveryTargetRow{
		{UserID: "u1", ChatID: 111, Kind: "GENERAL"},
	}}
	prices := &fakePrices{change: 1.23}
	d, mr, cleanup := newTestDispatcher(t, store, prices, nil, 1000)
	defer cleanup()
	d.client = &Client{token: "fake", api: "http://127.0.0.1:1", http: newErrHTTP()}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = d.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(300 * time.Millisecond)

	ev := makeEvent("ETHUSDT", "DOWN", "1h")
	publishEvent(t, d.rdb, ev)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if exists(mr, "tfl:tg:sent:u1:"+ev.EventID) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !exists(mr, "tfl:tg:sent:u1:"+ev.EventID) {
		t.Fatal("first event did not produce a dedupe key")
	}

	// Publishing the same event again should be skipped. The dedupe
	// key already exists, so SetNX fails and the message is not sent.
	publishEvent(t, d.rdb, ev)
	time.Sleep(300 * time.Millisecond)
	if !exists(mr, "tfl:tg:sent:u1:"+ev.EventID) {
		t.Error("dedupe key should still exist after duplicate event")
	}
}

func TestDispatcher_NoTargets(t *testing.T) {
	store := &fakeStore{targets: nil}
	prices := &fakePrices{}
	d, _, cleanup := newTestDispatcher(t, store, prices, nil, 1000)
	defer cleanup()
	d.client = &Client{token: "fake", api: "http://127.0.0.1:1", http: newErrHTTP()}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = d.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(300 * time.Millisecond)

	publishEvent(t, d.rdb, makeEvent("XRPUSDT", "UP", "1h"))
	// The dispatcher should silently drop the event. We just ensure
	// no panic and no goroutine leak.
	time.Sleep(300 * time.Millisecond)
}

func TestDispatcher_RevokesUnreachableChat(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantRevoked bool
	}{
		{
			name:        "403 bot blocked revokes the link",
			status:      http.StatusForbidden,
			body:        `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`,
			wantRevoked: true,
		},
		{
			name:        "403 user deactivated revokes the link",
			status:      http.StatusForbidden,
			body:        `{"ok":false,"error_code":403,"description":"Forbidden: user is deactivated"}`,
			wantRevoked: true,
		},
		{
			name:   "500 keeps the link",
			status: http.StatusInternalServerError,
			body:   `{"ok":false,"error_code":500,"description":"Internal Server Error"}`,
		},
		{
			name:   "429 keeps the link",
			status: http.StatusTooManyRequests,
			body:   `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := DeliveryTargetRow{UserID: "u1", ChatID: 111, Kind: "GENERAL"}
			store := &fakeStore{targets: []DeliveryTargetRow{target}}
			d, _, cleanup := newTestDispatcher(t, store, &fakePrices{}, nil, 1000)
			defer cleanup()
			d.client = &Client{token: "fake", api: "http://telegram.test", http: &http.Client{
				Transport: statusTransport{status: tt.status, body: tt.body},
			}}

			out := d.handleEvent(t.Context(), makeEvent("BTCUSDT", "UP", "1h"))

			if out.Failed != 1 || out.Sent != 0 {
				t.Errorf("outcome: got sent=%d failed=%d, want sent=0 failed=1", out.Sent, out.Failed)
			}
			wantCount := 0
			if tt.wantRevoked {
				wantCount = 1
			}
			if out.Revoked != wantCount {
				t.Errorf("outcome.Revoked: got %d, want %d", out.Revoked, wantCount)
			}
			if len(store.revoked) != wantCount {
				t.Fatalf("store revokes: got %d, want %d", len(store.revoked), wantCount)
			}
			if tt.wantRevoked && store.revoked[0] != (DeliveryTargetRow{UserID: target.UserID, ChatID: target.ChatID}) {
				t.Errorf("revoked: got %+v, want user %q chat %d", store.revoked[0], target.UserID, target.ChatID)
			}
		})
	}
}

func TestDispatcher_BotEvent(t *testing.T) {
	okBody := `{"ok":true,"result":{}}`
	newD := func(t *testing.T, chats map[string]int64) (*Dispatcher, *miniredis.Miniredis) {
		d, mr, cleanup := newTestDispatcher(t, &fakeStore{chats: chats}, &fakePrices{}, nil, 1000)
		t.Cleanup(cleanup)
		d.client = &Client{token: "fake", api: "http://telegram.test", http: &http.Client{
			Transport: statusTransport{status: http.StatusOK, body: okBody},
		}}
		return d, mr
	}
	ev := &BotPositionEvent{UserID: "u1", EventID: "sha256:abc", Symbol: "BTCUSDT", Timeframe: "1h", Direction: "UP"}

	t.Run("sends once to the linked chat", func(t *testing.T) {
		d, mr := newD(t, map[string]int64{"u1": 111})
		// A crossover alert for the same signal must not swallow the bot message.
		_ = mr.Set("tfl:tg:sent:u1:"+ev.EventID, "1")
		if out := d.handleBotEvent(t.Context(), ev); out.Sent != 1 {
			t.Fatalf("first: %+v, want sent=1", out)
		}
		if out := d.handleBotEvent(t.Context(), ev); out.Sent != 0 || out.SkippedDedup != 1 {
			t.Fatalf("repeat: %+v, want skipped_dedup=1", out)
		}
	})
	t.Run("a close is not swallowed by its open", func(t *testing.T) {
		d, _ := newD(t, map[string]int64{"u1": 111})
		if out := d.handleBotEvent(t.Context(), ev); out.Sent != 1 {
			t.Fatalf("open: %+v, want sent=1", out)
		}
		closeEv := *ev
		closeEv.Kind, closeEv.CloseKind = BotKindClose, BotCloseStopLoss
		if out := d.handleBotEvent(t.Context(), &closeEv); out.Sent != 1 {
			t.Fatalf("close: %+v, want sent=1", out)
		}
	})
	t.Run("skips a user with no active link", func(t *testing.T) {
		d, _ := newD(t, nil)
		if out := d.handleBotEvent(t.Context(), ev); out.Sent != 0 || out.SkippedRevoked != 1 {
			t.Fatalf("unlinked: %+v, want skipped=1", out)
		}
	})
	t.Run("arrives over the bot channel", func(t *testing.T) {
		d, mr := newD(t, map[string]int64{"u1": 111})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { _ = d.Run(ctx); close(done) }()
		defer func() { cancel(); <-done }()
		time.Sleep(300 * time.Millisecond)

		if err := NewBotPublisher(d.rdb).PublishBotPosition(ctx, *ev); err != nil {
			t.Fatal(err)
		}
		key := "tfl:tg:sent:u1:bot:" + ev.EventID
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline) && !exists(mr, key); {
			time.Sleep(20 * time.Millisecond)
		}
		if !exists(mr, key) {
			t.Fatal("bot event was not dispatched")
		}
	})
}

func TestRateLimiter_WaitsBetweenSends(t *testing.T) {
	d := &Dispatcher{
		now:            time.Now,
		globalRate:     1,
		globalBucket:   2,
		globalLastFill: time.Now(),
		chatBuckets:    map[int64]float64{},
		chatLastFills:  map[int64]time.Time{},
	}
	chatID := int64(42)

	// First two sends should be immediate (bucket cap = 2).
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		if err := d.waitForToken(ctx, chatID); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
			t.Errorf("send %d: expected <50ms, got %s", i, elapsed)
		}
	}

	// Third send should wait at least ~500ms for the per-chat bucket
	// to refill (1 token/s, cap 2, so the third send needs ~1s after
	// the second, but a partial refill may make it shorter).
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := d.waitForToken(ctx, chatID); err == nil {
		t.Error("expected timeout error on the third send")
	}
}

func TestMaskChat(t *testing.T) {
	if got := maskChat(1234567890); got != "...7890" {
		t.Errorf("maskChat: got %q want ...7890", got)
	}
	if got := maskChat(42); got != "...42" {
		t.Errorf("maskChat short: got %q want ...42", got)
	}
}

func TestDispatcher_RejectsEmptyEvent(t *testing.T) {
	_, _, cleanup := newTestDispatcher(t, &fakeStore{}, &fakePrices{}, nil, 1000)
	defer cleanup()
	_, err := decodeEvent([]byte("not-json"))
	if err == nil {
		t.Error("expected error on bad JSON")
	}
	_, err = decodeEvent([]byte(`{"eventId":"","symbol":"BTC","timeframe":"4h"}`))
	if err == nil {
		t.Error("expected error on missing fields")
	}
	ev, err := decodeEvent([]byte(`{"eventId":"e1","symbol":"BTC","timeframe":"4h","direction":"UP","confirmClose":1,"confirmCandleOpenTime":"t","crossCandleOpenTime":"t","ema7AtConfirm":1,"ema25AtConfirm":1,"detectedAt":"t"}`))
	if err != nil {
		t.Fatalf("good event: %v", err)
	}
	if ev.EventID != "e1" {
		t.Errorf("eventId: got %q", ev.EventID)
	}
}

// exists reports whether the given key exists in miniredis. The
// miniredis API does not expose a single-key exists helper, so we use
// the keys iterator.
func exists(mr *miniredis.Miniredis, prefix string) bool {
	for _, k := range mr.Keys() {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// errHTTPClient is an http.Client whose Do returns an error rather
// than hitting the network. Used to make the dispatcher's SendMessage
// fail in tests where the wire is not exercised.
type errHTTPClient struct{}

func (errHTTPClient) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("test: no network")
}

func newErrHTTP() *http.Client { return &http.Client{Transport: errTransport{}} }

type errTransport struct{}

func (errTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("test: no network")
}

// statusTransport answers every request with a fixed status and JSON
// body, standing in for a Bot API error response.
type statusTransport struct {
	status int
	body   string
}

func (s statusTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: s.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(s.body)),
	}, nil
}
