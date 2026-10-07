//go:build integration

package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// These tests run against a real Postgres on :55432 (the docker-compose
// service). They are tagged with the "integration" build tag so
// `go test ./...` in CI does not require the local stack.
//
// Run with:
//
//	cd apps/api
//	go test -tags=integration -run TestTelegramStore ./internal/store/...
//
// or, from the repo root:
//
//	go test -tags=integration ./apps/api/internal/store/...

const defaultTestDatabaseURL = "postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable"

func openTestDB(t *testing.T) *DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = defaultTestDatabaseURL
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unreachable at %s: %v", dsn, err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("postgres ping failed: %v", err)
	}
	return &DB{Pool: pool}
}

func TestTelegramStore_Roundtrip_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before the user_settings cleanup could delete the row.
	t.Cleanup(db.Close)

	queries := dbgen.New(db.Pool)
	s := NewTelegramStore(queries)
	ctx := context.Background()

	userID := "test-user-" + time.Now().Format("20060102T150405.000")

	// Insert the FK target row in user_settings. The migration's
	// telegram_link_clerk_user_id_fkey points at user_settings, so a
	// link row cannot exist without one. In production the user
	// settings row is created by the first-sign-in migration; the
	// test skips that machinery and inserts the minimum row directly.
	_, err := db.Pool.Exec(ctx, `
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
		t.Fatalf("seed user_settings: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(),
			`DELETE FROM user_settings WHERE clerk_user_id = $1`, userID)
	})

	// 1. Mint a link token. The Postgres write is the persistent half;
	//    the Redis half is set by the API handler in production.
	if err := s.MintLinkToken(ctx, userID, "tok_abc"); err != nil {
		t.Fatalf("mint: %v", err)
	}

	// 2. Consume the token with a chat_id. The atomic claim-and-update
	//    returns true; chat_id and linked_at are set on the link row.
	ok, err := s.ConsumeLinkToken(ctx, userID, "tok_abc", 123456)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	if !ok {
		t.Fatal("expected consume to succeed")
	}

	// 3. Read the link back.
	link, err := s.GetLink(ctx, userID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if link == nil || link.ChatID == nil || *link.ChatID != 123456 {
		t.Errorf("link: got %+v", link)
	}
	if link.RevokedAt != nil {
		t.Errorf("expected revoked_at nil, got %v", link.RevokedAt)
	}

	// 4. Replace the opt-out list.
	if err := s.ReplaceOptOut(ctx, userID, []string{"BTCUSDT", "ETHUSDT"}); err != nil {
		t.Fatalf("replace opt-out: %v", err)
	}
	out, err := s.ListOptOut(ctx, userID)
	if err != nil {
		t.Fatalf("list opt-out: %v", err)
	}
	if len(out) != 2 || out[0] != "BTCUSDT" || out[1] != "ETHUSDT" {
		t.Errorf("opt-out: got %v", out)
	}

	// 5. Set and read a watchlist direction.
	if err := s.SetWatchlistDirection(ctx, userID, "BTCUSDT", "UP_ONLY"); err != nil {
		t.Fatalf("set direction: %v", err)
	}
	d, err := s.GetWatchlistDirection(ctx, userID, "BTCUSDT")
	if err != nil {
		t.Fatalf("get direction: %v", err)
	}
	if d != "UP_ONLY" {
		t.Errorf("direction: got %q want UP_ONLY", d)
	}

	// 6. Revoke the link.
	if err := s.RevokeLink(ctx, userID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	link, err = s.GetLink(ctx, userID)
	if err != nil {
		t.Fatalf("get after revoke: %v", err)
	}
	if link == nil || link.RevokedAt == nil {
		t.Errorf("expected revoked_at set, got %+v", link)
	}

	// 7. Re-link after the revoke. This is the regression guard for the
	// defect where a revoke left chat_id populated (so the consume's
	// old `chat_id IS NULL` predicate matched nothing) and the consume
	// never cleared revoked_at (so the dispatcher's join filtered the
	// user out even once the row said linked). Both halves have to hold
	// for a re-linked user to receive alerts again.
	revokedAt := link.RevokedAt
	if err := s.MintLinkToken(ctx, userID, "tok-relink"); err != nil {
		t.Fatalf("mint after revoke: %v", err)
	}
	ok, err = s.ConsumeLinkToken(ctx, userID, "tok-relink", 654321)
	if err != nil {
		t.Fatalf("consume after revoke: %v", err)
	}
	if !ok {
		t.Fatal("expected the re-link to succeed after a revoke")
	}
	link, err = s.GetLink(ctx, userID)
	if err != nil {
		t.Fatalf("get after re-link: %v", err)
	}
	if link == nil {
		t.Fatal("expected a link row after re-link")
	}
	if link.ChatID == nil || *link.ChatID != 654321 {
		t.Errorf("chat_id after re-link: got %+v want 654321", link.ChatID)
	}
	if link.RevokedAt != nil {
		t.Errorf("expected revoked_at cleared by the re-link, got %v", link.RevokedAt)
	}
	if link.LinkedAt == nil || (revokedAt != nil && !link.LinkedAt.After(*revokedAt)) {
		t.Errorf("expected linked_at to move past the revoke, got %v (revoked at %v)", link.LinkedAt, revokedAt)
	}

	// A consumed token cannot be replayed: the row's link_token is NULL.
	ok, err = s.ConsumeLinkToken(ctx, userID, "tok-relink", 999999)
	if err != nil {
		t.Fatalf("replay consume: %v", err)
	}
	if ok {
		t.Error("expected a consumed token to be unusable a second time")
	}

	// 8. RevokeLinkForChat only revokes while the link still points at the
	// chat that failed. A stale failure for the pre-re-link chat is a
	// no-op; a failure for the current chat revokes.
	if err := s.RevokeLinkForChat(ctx, userID, 123456); err != nil {
		t.Fatalf("revoke for stale chat: %v", err)
	}
	link, err = s.GetLink(ctx, userID)
	if err != nil {
		t.Fatalf("get after stale-chat revoke: %v", err)
	}
	if link == nil || link.RevokedAt != nil {
		t.Errorf("expected a stale-chat revoke to leave the link active, got %+v", link)
	}
	if err := s.RevokeLinkForChat(ctx, userID, 654321); err != nil {
		t.Fatalf("revoke for current chat: %v", err)
	}
	link, err = s.GetLink(ctx, userID)
	if err != nil {
		t.Fatalf("get after current-chat revoke: %v", err)
	}
	if link == nil || link.RevokedAt == nil {
		t.Errorf("expected a current-chat revoke to set revoked_at, got %+v", link)
	}

	// 9. OptOutCap enforces the 500-symbol ceiling.
	big := make([]string, OptOutCap+1)
	for i := range big {
		big[i] = "SYM" + string(rune('A'+(i%26)))
	}
	if err := s.ReplaceOptOut(ctx, userID, big); err == nil {
		t.Error("expected error on opt-out overflow")
	}
}
