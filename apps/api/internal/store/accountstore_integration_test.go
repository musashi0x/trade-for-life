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

// TestAccountStore_EnsureUserSettings proves the lazy-seed path: a fresh
// user with no row in user_settings gets one with default values on the
// first call, and the call is idempotent on the second.
func TestAccountStore_EnsureUserSettings(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = defaultTestDatabaseURL
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unreachable: %v", err)
	}
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before the user_settings cleanup could delete the row.
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("postgres ping failed: %v", err)
	}
	db := &DB{Pool: pool}
	store := NewAccountStore(db)
	queries := dbgen.New(pool)
	ctx := context.Background()

	userID := "test-ensure-" + time.Now().Format("20060102T150405.000")

	// Cleanup before and after so the test is re-runnable.
	_, _ = pool.Exec(ctx, `DELETE FROM user_settings WHERE clerk_user_id = $1`, userID)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM user_settings WHERE clerk_user_id = $1`, userID)
	})

	// Sanity: no row yet.
	exists, err := queries.HasUserSettings(ctx, userID)
	if err != nil {
		t.Fatalf("has user settings: %v", err)
	}
	if exists {
		t.Fatal("expected no user_settings row at start")
	}

	// First call: row is created with defaults.
	if err := store.EnsureUserSettings(ctx, userID); err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	exists, err = queries.HasUserSettings(ctx, userID)
	if err != nil {
		t.Fatalf("has after first: %v", err)
	}
	if !exists {
		t.Fatal("expected user_settings row after first call")
	}

	// Second call: idempotent, no error, no duplicate.
	if err := store.EnsureUserSettings(ctx, userID); err != nil {
		t.Fatalf("second ensure: %v", err)
	}

	var count int
	row := pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_settings WHERE clerk_user_id = $1`, userID)
	if err := row.Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Errorf("expected exactly 1 row, got %d", count)
	}
}

// TestAccountStore_EnsureUserSettings_AllowsLinkInsert is the
// regression test for the original failure: a Telegram link insert
// without a prior user_settings row used to fail with a FK violation.
// After EnsureUserSettings runs first, the link insert succeeds.
func TestAccountStore_EnsureUserSettings_AllowsLinkInsert(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = defaultTestDatabaseURL
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unreachable: %v", err)
	}
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before the user_settings cleanup could delete the row.
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("postgres ping failed: %v", err)
	}
	db := &DB{Pool: pool}
	account := NewAccountStore(db)
	tgStore := NewTelegramStore(dbgen.New(pool))
	ctx := context.Background()

	userID := "test-ensure-link-" + time.Now().Format("20060102T150405.000")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM user_settings WHERE clerk_user_id = $1`, userID)
	})

	// Without EnsureUserSettings, this insert would fail with
	// "violates foreign key constraint telegram_link_clerk_user_id_fkey".
	if err := account.EnsureUserSettings(ctx, userID); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := tgStore.MintLinkToken(ctx, userID, "tok"); err != nil {
		t.Fatalf("mint link: %v", err)
	}

	// Verify the link row exists.
	link, err := tgStore.GetLink(ctx, userID)
	if err != nil {
		t.Fatalf("get link: %v", err)
	}
	if link == nil {
		t.Error("expected link row to be present")
	}
}
