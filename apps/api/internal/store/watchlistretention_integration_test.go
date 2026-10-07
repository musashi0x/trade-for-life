//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

// These tests run against the real Postgres on :55432 (the docker-compose service). See
// telegramstore_integration_test.go for the harness and how to run them.
//
// They assert on named rows rather than on table counts: the sweep is global by design, so
// a count would depend on whatever else the shared development database happens to hold.

// seedAccount inserts the user_settings row that the Telegram tables point at, and registers
// the cleanup that removes it and everything cascading from it.
func seedAccount(t *testing.T, db *DB, userID string) {
	t.Helper()
	ctx := context.Background()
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
		ctx := context.Background()
		_, _ = db.Pool.Exec(ctx, `DELETE FROM watchlists WHERE clerk_user_id = $1`, userID)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM user_settings WHERE clerk_user_id = $1`, userID)
	})
}

// addWatchlistRowAged inserts a watchlist row with an explicit age.
func addWatchlistRowAged(t *testing.T, db *DB, userID, symbol string, age time.Duration) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO watchlists (clerk_user_id, symbol, created_at)
		VALUES ($1, $2, NOW() - $3::INTERVAL)
		ON CONFLICT (clerk_user_id, symbol) DO UPDATE SET created_at = EXCLUDED.created_at
	`, userID, symbol, age.String())
	if err != nil {
		t.Fatalf("seed watchlist row %s: %v", symbol, err)
	}
}

func watchlistHas(t *testing.T, db *DB, userID, symbol string) bool {
	t.Helper()
	var exists bool
	err := db.Pool.QueryRow(context.Background(), `
		SELECT EXISTS (
			SELECT 1 FROM watchlists WHERE clerk_user_id = $1 AND symbol = $2
		)
	`, userID, symbol).Scan(&exists)
	if err != nil {
		t.Fatalf("read watchlist row %s: %v", symbol, err)
	}
	return exists
}

func TestPruneWatchlists_DeletesOnlyExpiredRows_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before seedAccount's cleanup could delete the rows.
	t.Cleanup(db.Close)

	ctx := context.Background()
	userID := "test-retention-" + time.Now().Format("20060102T150405.000")
	seedAccount(t, db, userID)

	addWatchlistRowAged(t, db, userID, "OLDUSDT", 8*24*time.Hour)
	addWatchlistRowAged(t, db, userID, "NEWUSDT", 1*time.Hour)

	// The direction preference for the symbol that is about to expire. It must outlive the
	// sweep: a re-added symbol is specified to come back with the direction the user chose.
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO telegram_watchlist_direction (clerk_user_id, symbol, direction)
		VALUES ($1, 'OLDUSDT', 'UP_ONLY')
		ON CONFLICT (clerk_user_id, symbol) DO UPDATE SET direction = EXCLUDED.direction
	`, userID); err != nil {
		t.Fatalf("seed telegram direction: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(),
			`DELETE FROM telegram_watchlist_direction WHERE clerk_user_id = $1`, userID)
	})

	store := NewAccountStore(db)
	cutoff := time.Now().Add(-7 * 24 * time.Hour)

	deleted, swept, err := store.PruneWatchlists(ctx, cutoff)
	if err != nil {
		t.Fatalf("PruneWatchlists: %v", err)
	}
	if !swept {
		t.Fatal("swept = false, want true: nothing else holds the lock in this test")
	}
	if deleted < 1 {
		t.Errorf("deleted = %d, want at least the one expired row", deleted)
	}

	if watchlistHas(t, db, userID, "OLDUSDT") {
		t.Error("the eight-day-old row survived the sweep")
	}
	if !watchlistHas(t, db, userID, "NEWUSDT") {
		t.Error("the one-hour-old row was deleted; expiry is per row, not per account")
	}

	var direction string
	if err := db.Pool.QueryRow(ctx, `
		SELECT direction FROM telegram_watchlist_direction
		WHERE clerk_user_id = $1 AND symbol = 'OLDUSDT'
	`, userID).Scan(&direction); err != nil {
		t.Fatalf("the Telegram direction did not survive the sweep: %v", err)
	}
	if direction != "UP_ONLY" {
		t.Errorf("direction = %q, want the UP_ONLY the user chose", direction)
	}

	var settings int
	if err := db.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM user_settings WHERE clerk_user_id = $1
	`, userID).Scan(&settings); err != nil {
		t.Fatalf("read user_settings: %v", err)
	}
	if settings != 1 {
		t.Errorf("user_settings rows = %d, want the account untouched", settings)
	}
}

// Re-adding a symbol is how a user keeps it, so the add has to move created_at.
func TestAddWatchlistSymbol_RefreshesTheRetentionClock_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before seedAccount's cleanup could delete the rows.
	t.Cleanup(db.Close)

	ctx := context.Background()
	userID := "test-refresh-" + time.Now().Format("20060102T150405.000")
	seedAccount(t, db, userID)

	addWatchlistRowAged(t, db, userID, "KEEPUSDT", 8*24*time.Hour)

	store := NewAccountStore(db)
	added, atCap, err := store.AddWatchlistSymbol(ctx, userID, "KEEPUSDT", 50)
	if err != nil {
		t.Fatalf("AddWatchlistSymbol: %v", err)
	}
	if atCap {
		t.Fatal("atCap = true, want false: re-adding a watched symbol cannot exceed the cap")
	}
	if !added {
		t.Error("added = false, want true: the call succeeded")
	}

	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	if _, _, err := store.PruneWatchlists(ctx, cutoff); err != nil {
		t.Fatalf("PruneWatchlists: %v", err)
	}
	if !watchlistHas(t, db, userID, "KEEPUSDT") {
		t.Error("the re-added row expired anyway; the add did not refresh created_at")
	}
}

// Two replicas run this sweep on the same ticker. The one that does not get the lock must
// return rather than wait, and must say it did not sweep.
func TestPruneWatchlists_IsLockedOutByAConcurrentSweep_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before seedAccount's cleanup could delete the rows.
	t.Cleanup(db.Close)

	ctx := context.Background()
	userID := "test-lock-" + time.Now().Format("20060102T150405.000")
	seedAccount(t, db, userID)
	addWatchlistRowAged(t, db, userID, "LOCKUSDT", 8*24*time.Hour)

	// Stand in for the other replica: hold the same advisory lock in an open transaction.
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holding transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()

	var held bool
	if err := holder.QueryRow(ctx,
		`SELECT pg_try_advisory_xact_lock($1::BIGINT)`, watchlistRetentionLockKey,
	).Scan(&held); err != nil {
		t.Fatalf("take the lock: %v", err)
	}
	if !held {
		t.Fatal("could not take the retention lock; another sweep is running against this database")
	}

	store := NewAccountStore(db)
	deleted, swept, err := store.PruneWatchlists(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("PruneWatchlists: %v", err)
	}
	if swept {
		t.Error("swept = true while another transaction held the lock")
	}
	if deleted != 0 {
		t.Errorf("deleted = %d while locked out, want 0", deleted)
	}
	if !watchlistHas(t, db, userID, "LOCKUSDT") {
		t.Error("the expired row was deleted by an instance that did not hold the lock")
	}
}

func TestCountExpiredWatchlistRows_CountsWithoutDeleting_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before seedAccount's cleanup could delete the rows.
	t.Cleanup(db.Close)

	ctx := context.Background()
	userID := "test-dryrun-" + time.Now().Format("20060102T150405.000")
	seedAccount(t, db, userID)
	addWatchlistRowAged(t, db, userID, "DRYUSDT", 8*24*time.Hour)

	store := NewAccountStore(db)
	count, err := store.CountExpiredWatchlistRows(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("CountExpiredWatchlistRows: %v", err)
	}
	if count < 1 {
		t.Errorf("count = %d, want at least the one expired row", count)
	}
	if !watchlistHas(t, db, userID, "DRYUSDT") {
		t.Error("counting deleted the row it was asked only to count")
	}
}
