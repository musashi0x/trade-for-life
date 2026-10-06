//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
)

// These tests run against the real Postgres on :55432 (the docker-compose service), migrated
// with cmd/migrate. See telegramstore_integration_test.go for the harness.
//
// Each test uses its own symbols and event ids and asserts on those rows only, because the
// development database is shared and the retention sweep is global.

// testSymbol returns a symbol no real market row will ever use.
func testSymbol(t *testing.T, tag string) string {
	t.Helper()
	return fmt.Sprintf("ZZ%s%dUSDT", tag, time.Now().UnixNano()%1_000_000_000)
}

func testEvent(symbol, timeframe, direction string, confirm time.Time) *crossover.Event {
	return &crossover.Event{
		EventID:               crossover.EventID(symbol, timeframe, confirm.UnixMilli()),
		Symbol:                symbol,
		Timeframe:             timeframe,
		Direction:             direction,
		ConfirmClose:          101.25,
		ConfirmCandleOpenTime: confirm.UTC().Format(time.RFC3339),
		CrossCandleOpenTime:   confirm.Add(-time.Hour).UTC().Format(time.RFC3339),
		Ema7AtConfirm:         100.5,
		Ema25AtConfirm:        100,
		DetectedAt:            confirm.Add(time.Hour + time.Second).UTC().Format(time.RFC3339Nano),
	}
}

func cleanupSymbols(t *testing.T, db *DB, symbols ...string) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(),
			`DELETE FROM market_signals WHERE symbol = ANY($1::TEXT[])`, symbols)
	})
}

func TestSignalStore_RecordIsIdempotent_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before cleanupSymbols could delete the rows.
	t.Cleanup(db.Close)
	s := NewSignalStore(db)
	ctx := context.Background()

	symbol := testSymbol(t, "IDEM")
	cleanupSymbols(t, db, symbol)
	event := testEvent(symbol, "4h", "UP", time.Date(2026, 8, 20, 8, 0, 0, 0, time.UTC))

	for i := range 2 {
		if err := s.Record(ctx, event); err != nil {
			t.Fatalf("record #%d: %v", i+1, err)
		}
	}

	signals, _, err := s.ListSignals(ctx, SignalFilter{Symbols: []string{symbol}, Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(signals) != 1 {
		t.Fatalf("stored %d rows for one event, want 1", len(signals))
	}
	got := signals[0]
	if got.EventID != event.EventID || got.Kind != SignalKindCrossoverConfirmed {
		t.Errorf("row = %+v, want event %s of kind %s", got, event.EventID, SignalKindCrossoverConfirmed)
	}
	if got.Price.String() != "101.25" || got.EmaFast.String() != "100.5" || got.EmaSlow.String() != "100" {
		t.Errorf("prices = %s/%s/%s, want 101.25/100.5/100", got.Price, got.EmaFast, got.EmaSlow)
	}
	if !got.CandleOpenTime.Equal(time.Date(2026, 8, 20, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("candle open time = %v", got.CandleOpenTime)
	}
}

func TestSignalStore_PagingHasNoOverlap_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before cleanupSymbols could delete the rows.
	t.Cleanup(db.Close)
	s := NewSignalStore(db)
	ctx := context.Background()

	symbol := testSymbol(t, "PAGE")
	cleanupSymbols(t, db, symbol)
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		if err := s.Record(ctx, testEvent(symbol, "1h", "UP", base.Add(time.Duration(i)*time.Hour))); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	var seen []int64
	before := int64(0)
	for page := 1; ; page++ {
		signals, next, err := s.ListSignals(ctx, SignalFilter{Symbols: []string{symbol}, Before: before, Limit: 2})
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, sig := range signals {
			seen = append(seen, sig.Seq)
		}
		if next == 0 {
			if page != 3 {
				t.Errorf("last page was page %d, want 3", page)
			}
			break
		}
		if page > 3 {
			t.Fatal("paging did not terminate")
		}
		before = next
	}

	if len(seen) != 5 {
		t.Fatalf("paged through %d rows, want 5", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] >= seen[i-1] {
			t.Fatalf("seqs not strictly descending across pages: %v", seen)
		}
	}
}

func TestSignalStore_FiltersCombine_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before cleanupSymbols could delete the rows.
	t.Cleanup(db.Close)
	s := NewSignalStore(db)
	ctx := context.Background()

	a, b, other := testSymbol(t, "FA"), testSymbol(t, "FB"), testSymbol(t, "FC")
	cleanupSymbols(t, db, a, b, other)
	at := time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC)
	want := testEvent(a, "4h", "DOWN", at)
	for _, event := range []*crossover.Event{
		want,
		testEvent(a, "1h", "DOWN", at),
		testEvent(b, "4h", "UP", at),
		testEvent(other, "4h", "DOWN", at),
	} {
		if err := s.Record(ctx, event); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	signals, next, err := s.ListSignals(ctx, SignalFilter{
		Timeframe: "4h", Direction: "DOWN", Symbols: []string{a, b}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(signals) != 1 || signals[0].EventID != want.EventID {
		t.Fatalf("got %+v, want only %s", signals, want.EventID)
	}
	if next != 0 {
		t.Errorf("nextBefore = %d, want 0 on the only page", next)
	}
}

func TestSignalStore_PruneDeletesOnlyExpired_Integration(t *testing.T) {
	db := openTestDB(t)
	// A cleanup rather than a defer: cleanups run after the test function returns, so a
	// deferred Close would shut the pool before cleanupSymbols could delete the rows.
	t.Cleanup(db.Close)
	s := NewSignalStore(db)
	ctx := context.Background()

	symbol := testSymbol(t, "PRUNE")
	cleanupSymbols(t, db, symbol)
	old := testEvent(symbol, "1d", "UP", time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	recent := testEvent(symbol, "1d", "DOWN", time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC))
	for _, event := range []*crossover.Event{old, recent} {
		if err := s.Record(ctx, event); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	age := func(event *crossover.Event, by time.Duration) {
		if _, err := db.Pool.Exec(ctx,
			`UPDATE market_signals SET created_at = NOW() - $2::INTERVAL WHERE event_id = $1`,
			event.EventID, by.String()); err != nil {
			t.Fatalf("age row: %v", err)
		}
	}
	age(old, 31*24*time.Hour)
	age(recent, 24*time.Hour)

	deleted, swept, err := s.PruneSignals(ctx, time.Now().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if !swept {
		t.Fatal("prune reported it did not hold the lock")
	}
	if deleted < 1 {
		t.Errorf("deleted = %d, want at least the expired test row", deleted)
	}

	signals, _, err := s.ListSignals(ctx, SignalFilter{Symbols: []string{symbol}, Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(signals) != 1 || signals[0].EventID != recent.EventID {
		t.Fatalf("after prune got %+v, want only the recent row", signals)
	}
}
