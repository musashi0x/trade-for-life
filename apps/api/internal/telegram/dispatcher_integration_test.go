//go:build integration

package telegram

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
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
	// testRedisURL is a URL, and redis.Options.Addr is a host:port. Passing
	// the URL straight through produced a client that could never connect,
	// so every test in this file skipped instead of running. Parse it.
	rOpts, err := redis.ParseURL(testRedisURL)
	if err != nil {
		t.Fatalf("parse redis url %q: %v", testRedisURL, err)
	}
	rdb := redis.NewClient(rOpts)
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		t.Skipf("redis ping failed: %v", err)
	}
	// Close through t.Cleanup rather than the returned func: cleanups run
	// LIFO and after the test's deferred calls, so a `defer cleanup()` that
	// closed the pool here would run before seedUser's row deletion and
	// leave test rows behind for the next run to trip over.
	t.Cleanup(func() {
		pool.Close()
		_ = rdb.Close()
	})
	return pool, rdb, func() {}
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

// seedWatchlist puts symbol on the user's watchlist. watchlists has no FK
// to user_settings, so the row gets its own cleanup.
func seedWatchlist(t *testing.T, pool *pgxpool.Pool, userID, symbol string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO watchlists (clerk_user_id, symbol) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		userID, symbol); err != nil {
		t.Fatalf("seed watchlist: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM watchlists WHERE clerk_user_id = $1 AND symbol = $2`, userID, symbol)
	})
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

	// Alerts are watchlist-only: a linked user without BTCUSDT on the
	// watchlist must not be a target.
	targets, err := tgStore.ListDeliveryTargets(context.Background(), "BTCUSDT", "UP")
	if err != nil {
		t.Fatalf("list targets before watchlist: %v", err)
	}
	for _, tg := range targets {
		if tg.UserID == userID {
			t.Fatal("a user without the symbol on the watchlist must not be a delivery target")
		}
	}

	seedWatchlist(t, pool, userID, "BTCUSDT")

	// Verify the delivery-targets join returns this user.
	targets, err = tgStore.ListDeliveryTargets(context.Background(), "BTCUSDT", "UP")
	if err != nil {
		t.Fatalf("list targets: %v", err)
	}
	// Scope the assertion to this test's user: the join is global, so any
	// other linked account in the local database is also a valid target.
	var mine *store.DeliveryTarget
	for i := range targets {
		if targets[i].UserID == userID {
			mine = &targets[i]
		}
	}
	if mine == nil {
		t.Fatalf("expected %s to be a delivery target, got %d other targets", userID, len(targets))
	}
	if mine.ChatID != chatID {
		t.Errorf("chat id: got %d want %d", mine.ChatID, chatID)
	}
	if mine.Kind != "WATCHLIST" {
		t.Errorf("kind: got %q want WATCHLIST", mine.Kind)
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

	ctx := context.Background()

	// Call handleEvent directly rather than publishing to the shared
	// channel. tfl.alerts.cross is a real channel on the developer's local
	// Redis: a telegram-dispatcher running on this machine subscribes to
	// it, wins the per-user SETNX before this test's dispatcher sees the
	// event, and delivers a real Telegram message to whatever accounts are
	// linked in the local database. handleEvent is the whole delivery path
	// minus the pub/sub decode, which dispatcher_test.go already covers
	// against miniredis.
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

	outcome := d.handleEvent(ctx, ev)
	if outcome.Sent == 0 {
		t.Fatalf("expected at least one send, got %+v", outcome)
	}
	if exists, _ := rdb.Exists(ctx, "tfl:tg:sent:"+userID+":"+ev.EventID).Result(); exists == 0 {
		t.Error("expected the per-user dedupe key to be set")
	}
	if fc.count() == 0 {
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

func (a *integrationStoreAdapter) RevokeLinkForChat(ctx context.Context, userID string, chatID int64) error {
	return a.store.RevokeLinkForChat(ctx, userID, chatID)
}

func (a *integrationStoreAdapter) LinkedChat(ctx context.Context, userID string) (int64, bool, error) {
	link, err := a.store.GetLink(ctx, userID)
	if err != nil || link == nil || link.ChatID == nil || link.RevokedAt != nil {
		return 0, false, err
	}
	return *link.ChatID, true, nil
}

// captureClient records SendMessage invocations. Defined here for the
// captureTransport below. The dispatcher sends from its own goroutines,
// so the fields are mutex-guarded rather than read directly.
type captureClient struct {
	mu      sync.Mutex
	calls   int
	chatIDs []int64
}

func (c *captureClient) record(chatID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	c.chatIDs = append(c.chatIDs, chatID)
}

func (c *captureClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *captureClient) chats() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]int64, len(c.chatIDs))
	copy(out, c.chatIDs)
	return out
}

// captureTransport is an http.RoundTripper that records the call and
// returns a fake 200 response. The dispatcher's Client uses this in
// place of a real HTTP round trip. The chat_id is pulled off the form
// body so a test can assert which chat a message went to.
type captureTransport struct{ c *captureClient }

func (t captureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var chatID int64
	if req.Body != nil {
		if raw, err := io.ReadAll(req.Body); err == nil {
			if form, err := url.ParseQuery(string(raw)); err == nil {
				chatID, _ = strconv.ParseInt(form.Get("chat_id"), 10, 64)
			}
		}
		_ = req.Body.Close()
	}
	t.c.record(chatID)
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

// TestDispatcher_DeliversAfterRelink_Integration is the regression guard
// for the revoke → re-link defect. Two things had to be true for a
// re-linked user to hear from us again, and neither was: the consume had
// to match a row whose chat_id was already populated by the first link,
// and it had to clear revoked_at, which the dispatcher's target join
// filters on. A unit test cannot cover this — the join and the UPDATE
// predicate are both SQL.
func TestDispatcher_DeliversAfterRelink_Integration(t *testing.T) {
	pool, rdb, cleanup := openTestStack(t)
	defer cleanup()
	db := &store.DB{Pool: pool}
	userID := seedUser(t, pool)

	tgStore := store.NewTelegramStore(dbgen.New(pool))
	marketStore := store.NewMarketStore(db)
	ctxBG := context.Background()

	if _, err := pool.Exec(ctxBG, `
		INSERT INTO symbols (symbol, base_asset, quote_asset, quote_volume_24h,
		                    last_price, price_change_percent_24h, eligible, updated_at)
		VALUES ('BTCUSDT', 'BTC', 'USDT', 1000000, 67000, 2.5, true, NOW())
		ON CONFLICT (symbol) DO NOTHING
	`); err != nil {
		t.Fatalf("seed symbol: %v", err)
	}
	seedWatchlist(t, pool, userID, "BTCUSDT")

	// 1. First link.
	firstChat := int64(111222333)
	if err := tgStore.MintLinkToken(ctxBG, userID, "tok_first"); err != nil {
		t.Fatalf("mint first: %v", err)
	}
	if ok, err := tgStore.ConsumeLinkToken(ctxBG, userID, "tok_first", firstChat); err != nil || !ok {
		t.Fatalf("consume first: ok=%v err=%v", ok, err)
	}

	// 2. Revoke. The user must drop out of the delivery join.
	if err := tgStore.RevokeLink(ctxBG, userID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	targets, err := tgStore.ListDeliveryTargets(ctxBG, "BTCUSDT", "UP")
	if err != nil {
		t.Fatalf("list targets after revoke: %v", err)
	}
	for _, tg := range targets {
		if tg.UserID == userID {
			t.Fatal("a revoked user must not be a delivery target")
		}
	}

	// 3. Re-link to a different chat.
	secondChat := int64(444555666)
	if err := tgStore.MintLinkToken(ctxBG, userID, "tok_second"); err != nil {
		t.Fatalf("mint second: %v", err)
	}
	ok, err := tgStore.ConsumeLinkToken(ctxBG, userID, "tok_second", secondChat)
	if err != nil {
		t.Fatalf("consume second: %v", err)
	}
	if !ok {
		t.Fatal("expected the re-link to succeed after a revoke")
	}

	targets, err = tgStore.ListDeliveryTargets(ctxBG, "BTCUSDT", "UP")
	if err != nil {
		t.Fatalf("list targets after re-link: %v", err)
	}
	var found bool
	for _, tg := range targets {
		if tg.UserID == userID {
			found = true
			if tg.ChatID != secondChat {
				t.Errorf("chat id: got %d want %d", tg.ChatID, secondChat)
			}
		}
	}
	if !found {
		t.Fatal("expected the re-linked user to be a delivery target")
	}

	// 4. Run the dispatcher and confirm a real event reaches the new chat.
	fc := &captureClient{}
	d := NewDispatcher(DispatcherOptions{
		Redis:            rdb,
		Store:            &integrationStoreAdapter{store: tgStore},
		Prices:           marketStore,
		Logger:           slog.New(slog.NewTextHandler(testWriter{t}, nil)),
		GlobalRatePerSec: 1000,
	})
	d.client = &Client{
		token: "fake",
		api:   "http://127.0.0.1:1",
		http:  &http.Client{Transport: captureTransport{c: fc}},
	}

	// Direct handleEvent call: see the note in the test above — publishing
	// to tfl.alerts.cross reaches any dispatcher running on this machine.
	ev := &crossover.Event{
		EventID:               "itest-relink-" + userID,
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
	dedupeKey := "tfl:tg:sent:" + userID + ":" + ev.EventID
	t.Cleanup(func() { _ = rdb.Del(ctxBG, dedupeKey).Err() })

	if outcome := d.handleEvent(ctxBG, ev); outcome.Sent == 0 {
		t.Fatalf("expected the re-linked user to be delivered to, got %+v", outcome)
	}
	if exists, _ := rdb.Exists(ctxBG, dedupeKey).Result(); exists == 0 {
		t.Error("expected the per-user dedupe key to be set")
	}

	var delivered bool
	for _, c := range fc.chats() {
		if c == secondChat {
			delivered = true
		}
	}
	if !delivered {
		t.Fatalf("expected a message to the re-linked chat %d, got %v", secondChat, fc.chats())
	}
	for _, c := range fc.chats() {
		if c == firstChat {
			t.Errorf("message went to the pre-revoke chat %d", firstChat)
		}
	}
}
