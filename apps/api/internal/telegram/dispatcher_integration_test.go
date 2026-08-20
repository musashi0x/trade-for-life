//go:build integration

package telegram

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// These tests run against the real docker-compose stack (Postgres on
// :55432, Redis on :56379) and verify the end-to-end path: a
// CROSSOVER_CONFIRMED event is published, the dispatcher reads the
// delivery targets from Postgres, applies the per-user SETNX
// dedupe, and would call SendMessage on the Telegram client (the
// fake client captures the call).
//
// They are tagged with the "integration" build tag so they do not
// run under `go test ./...` without the local stack.
//
// Run:
//
//	cd apps/api
//	docker compose up -d
//	go run ./cmd/migrate
//	go test -tags=integration -run TestDispatcher ./internal/telegram/...

const (
	testDatabaseURL = "postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable"
	testRedisURL    = "redis://localhost:56379"
)

func openTestStack(t *testing.T) (*pgxpool.Pool, *redis.Client, func()) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), testDatabaseURL)
	if err != nil {
		t.Skipf("postgres unreachable: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("postgres ping failed: %v", err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: testRedisURL})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		t.Skipf("redis ping failed: %v", err)
	}
	return pool, rdb, func() {
		pool.Close()
		_ = rdb.Close()
	}
}

// seedUser creates a user_settings row (the FK target of the
// telegram tables) and returns a fresh user id.
func seedUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	userID := "test-dispatcher-" + time.Now().Format("20060102T150405.000")
	_, err := pool.Exec(context.Background(), `
		INSERT INTO user_settings (
			clerk_user_id, ema_periods, formation_window, touch_threshold,
			enabled_timeframes, min_aligned_timeframes, anchor_timeframe,
			cross_alert_timeframes, min_quote_volume_24h, alerts_watchlist_only,
			alert_cooldown_ms, muted, notifications_enabled
		) VALUES (
			$1, ARRAY[7,25,50,100,200], 5, 0.0015,
			ARRAY['1h','4h','1d'], 1, '4h',
			ARRAY['1h','4h','1d'], 100000, false,
			300000, false, false
		)
		ON CONFLICT (clerk_user_id) DO NOTHING
	`, userID)
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM user_settings WHERE clerk_user_id = $1`, userID)
	})
	return userID
}

func TestDispatcher_DeliversToLinkedUser_Integration(t *testing.T) {
	pool, rdb, cleanup := openTestStack(t)
	defer cleanup()
	db := &store.DB{Pool: pool}
	userID := seedUser(t, pool)

	tgStore := store.NewTelegramStore(dbgen.New(pool))
	marketStore := store.NewMarketStore(db)

	// Insert a symbol into the universe so PriceChangePercent24h
	// returns a value. The dispatcher uses this for the "%" line.
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO symbols (symbol, base_asset, quote_asset, quote_volume_24h,
		                    last_price, price_change_percent_24h, eligible, updated_at)
		VALUES ('BTCUSDT', 'BTC', 'USDT', 1000000, 67000, 2.5, true, NOW())
		ON CONFLICT (symbol) DO NOTHING
	`); err != nil {
		t.Fatalf("seed symbol: %v", err)
	}

	// Link the user with a chat_id.
	chatID := int64(987654321)
	if err := tgStore.MintLinkToken(context.Background(), userID, "tok_test"); err != nil {
		t.Fatalf("mint: %v", err)
	}
	ok, err := tgStore.ConsumeLinkToken(context.Background(), userID, "tok_test", chatID)
	if err != nil || !ok {
		t.Fatalf("consume: ok=%v err=%v", ok, err)
	}

	// Verify the delivery-targets join returns this user.
	targets, err := tgStore.ListDeliveryTargets(context.Background(), "BTCUSDT", "UP")
	if err != nil {
		t.Fatalf("list targets: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("expected 1 target, got %d", len(targets))
	}
	if targets[0].ChatID != chatID {
		t.Errorf("chat id: got %d want %d", targets[0].ChatID, chatID)
	}
	if targets[0].Kind != "GENERAL" {
		t.Errorf("kind: got %q want GENERAL", targets[0].Kind)
	}

	// Now run a real Dispatcher with a fake Client and a fake Prices
	// source. The SendMessage call is captured; the dedupe key is
	// checked in Redis afterward.
	fc := &captureClient{}
	d := NewDispatcher(DispatcherOptions{
		Redis:            rdb,
		Store:            &integrationStoreAdapter{store: tgStore},
		Prices:           marketStore,
		Client:           nil, // replaced below
		Logger:           slog.New(slog.NewTextHandler(testWriter{t}, nil)),
		GlobalRatePerSec: 1000,
	})
	d.client = &Client{
		token: "fake",
		api:   "http://127.0.0.1:1",
		http:  &http.Client{Transport: noopTransport{}},
	}
	// Inject the fake client via a wrapper that calls our capture.
	d.client = &Client{
		token: "fake",
		api:   "http://127.0.0.1:1",
		http:  &http.Client{Transport: captureTransport{c: fc}},
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = d.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	// Publish an event. Use a fixed event_id so we can assert the
	// dedupe key.
	ev := &crossover.Event{
		EventID:               "itest-" + userID,
		Symbol:                "BTCUSDT",
		Timeframe:             "4h",
		Direction:             "UP",
		ConfirmClose:          67000,
		ConfirmCandleOpenTime: time.Now().UTC().Format(time.RFC3339),
		CrossCandleOpenTime:   time.Now().UTC().Format(time.RFC3339),
		Ema7AtConfirm:         66990,
		Ema25AtConfirm:        66900,
		DetectedAt:            time.Now().UTC().Format(time.RFC3339Nano),
	}
	b, _ := json.Marshal(ev)
	if err := rdb.Publish(ctx, crossover.ChannelName, b).Err(); err != nil {
		t.Fatalf("publish: %v", err)
	}

	// Wait for the dedupe key to land. 5s is generous.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		exists, _ := rdb.Exists(ctx, "tfl:tg:sent:"+userID+":"+ev.EventID).Result()
		if exists > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	exists, _ := rdb.Exists(ctx, "tfl:tg:sent:"+userID+":"+ev.EventID).Result()
	if exists == 0 {
		t.Fatal("dispatcher did not set dedupe key within deadline")
	}
	if fc.calls == 0 {
		t.Error("expected SendMessage to be called at least once")
	}

	// Clean up the dedupe key.
	_ = rdb.Del(ctx, "tfl:tg:sent:"+userID+":"+ev.EventID).Err()
}

// integrationStoreAdapter wraps *store.TelegramStore to satisfy the
// DispatcherStore interface. The same adapter is in
// cmd/telegram-dispatcher/main.go; it is duplicated here to avoid
// a test-only dependency on the cmd package.
type integrationStoreAdapter struct {
	store *store.TelegramStore
}

func (a *integrationStoreAdapter) ListDeliveryTargets(ctx context.Context, symbol, direction string) ([]DeliveryTargetRow, error) {
	targets, err := a.store.ListDeliveryTargets(ctx, symbol, direction)
	if err != nil {
		return nil, err
	}
	out := make([]DeliveryTargetRow, 0, len(targets))
	for _, t := range targets {
		out = append(out, DeliveryTargetRow{UserID: t.UserID, ChatID: t.ChatID, Kind: t.Kind})
	}
	return out, nil
}

// captureClient counts SendMessage invocations. Defined here for the
// captureTransport below.
type captureClient struct {
	calls int
}

// captureTransport is an http.RoundTripper that counts the call and
// returns a fake 200 response. The dispatcher's Client uses this in
// place of a real HTTP round trip.
type captureTransport struct{ c *captureClient }

func (t captureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.c.calls++
	return &http.Response{
		StatusCode: 200,
		Body:       http.NoBody,
		Header:     make(http.Header),
	}, nil
}

// noopTransport is the test default that returns 200 without doing
// anything. Kept for callers that do not need to count calls.
type noopTransport struct{}

func (noopTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Body:       http.NoBody,
		Header:     make(http.Header),
	}, nil
}
