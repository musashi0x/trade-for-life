//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func newBotUser(t *testing.T, db *DB, watch ...string) string {
	t.Helper()
	ctx := context.Background()
	owner := fmt.Sprintf("test-bot-%d", time.Now().UnixNano())
	if err := NewAccountStore(db).EnsureUserSettings(ctx, owner); err != nil {
		t.Fatalf("EnsureUserSettings: %v", err)
	}
	for _, symbol := range watch {
		if _, err := db.Pool.Exec(ctx, `INSERT INTO watchlists (clerk_user_id, symbol) VALUES ($1, $2)`, owner, symbol); err != nil {
			t.Fatalf("insert watchlist: %v", err)
		}
	}
	t.Cleanup(func() {
		// Cascades to the bot config, decisions and watchlist rows.
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM watchlists WHERE clerk_user_id = $1`, owner)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM user_settings WHERE clerk_user_id = $1`, owner)
	})
	return owner
}

func TestSignalBotStore_ConfigAndTargets_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewSignalBotStore(db)
	ctx := context.Background()
	symbol := testSymbol(t, "BOT")
	watcher := newBotUser(t, db, symbol)
	other := newBotUser(t, db)

	if _, found, err := s.GetConfig(ctx, watcher); err != nil || found {
		t.Fatalf("GetConfig before save = found %v, err %v; want none", found, err)
	}
	for _, owner := range []string{watcher, other} {
		if _, err := s.PutConfig(ctx, SignalBotConfig{
			ClerkUserID: owner, Enabled: true, Timeframe: "4h", MarginUSDT: decimal.NewFromInt(100),
			Leverage: 3, MaxPositions: 5, StopLossPct: decimal.NewFromInt(2), TakeProfitPct: decimal.NewFromInt(4),
			Direction: "BOTH", SymbolScope: "WATCHLIST", OnOpposite: "REVERSE", TrailingStop: "OFF",
		}); err != nil {
			t.Fatalf("PutConfig: %v", err)
		}
	}
	got, found, err := s.GetConfig(ctx, watcher)
	if err != nil || !found || got.Leverage != 3 || !got.StopLossPct.Equal(decimal.NewFromInt(2)) || got.UpdatedAt.IsZero() {
		t.Fatalf("GetConfig = %+v %v %v", got, found, err)
	}

	bots, err := s.BotsForSignal(ctx, symbol, "4h")
	if err != nil || len(bots) != 1 || bots[0].ClerkUserID != watcher {
		t.Fatalf("BotsForSignal = %v %v, want only the watcher", bots, err)
	}
	if bots, _ := s.BotsForSignal(ctx, symbol, "1h"); len(bots) != 0 {
		t.Errorf("a 1h signal matched a 4h bot: %v", bots)
	}
	got.Enabled = false
	if _, err := s.PutConfig(ctx, got); err != nil {
		t.Fatal(err)
	}
	if bots, _ := s.BotsForSignal(ctx, symbol, "4h"); len(bots) != 0 {
		t.Errorf("a disabled bot matched: %v", bots)
	}

	// A bot that follows every symbol matches without a watchlist row, and its options persist.
	all, _, err := s.GetConfig(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	all.SymbolScope, all.Direction, all.OnOpposite = "ALL", "SHORT", "IGNORE"
	if _, err := s.PutConfig(ctx, all); err != nil {
		t.Fatal(err)
	}
	bots, err = s.BotsForSignal(ctx, symbol, "4h")
	if err != nil || len(bots) != 1 || bots[0].ClerkUserID != other || bots[0].Direction != "SHORT" || bots[0].OnOpposite != "IGNORE" {
		t.Fatalf("BotsForSignal with scope ALL = %+v %v, want only the all-symbols bot", bots, err)
	}
}

func TestSignalBotStore_Decisions_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewSignalBotStore(db)
	ctx := context.Background()
	owner := newBotUser(t, db)
	pos := uuid.New()

	opened := SignalBotDecision{
		ClerkUserID: owner, EventID: "sha256:open", Symbol: "ETHUSDT", Timeframe: "4h", Direction: "UP",
		Status: "OPENED", PositionID: &pos, EntryPrice: decimal.NewNullDecimal(decimal.NewFromInt(2000)),
		StopPrice: decimal.NewNullDecimal(decimal.NewFromInt(1960)), TakeProfitPrice: decimal.NewNullDecimal(decimal.NewFromInt(2080)),
	}
	if ok, err := s.RecordDecision(ctx, opened); err != nil || !ok {
		t.Fatalf("RecordDecision = %v %v", ok, err)
	}
	if ok, err := s.RecordDecision(ctx, opened); err != nil || ok {
		t.Fatalf("repeat RecordDecision = %v %v, want a no-op", ok, err)
	}
	if exists, err := s.DecisionExists(ctx, owner, "sha256:open"); err != nil || !exists {
		t.Fatalf("DecisionExists = %v %v", exists, err)
	}
	// An OPENED decision without a position is refused by the table.
	if _, err := s.RecordDecision(ctx, SignalBotDecision{
		ClerkUserID: owner, EventID: "sha256:bad", Symbol: "ETHUSDT", Timeframe: "4h", Direction: "UP", Status: "OPENED",
	}); err == nil {
		t.Error("an OPENED decision without a position was stored")
	}
	for i := 0; i < 3; i++ {
		if _, err := s.RecordDecision(ctx, SignalBotDecision{
			ClerkUserID: owner, EventID: fmt.Sprintf("sha256:skip%d", i), Symbol: "BTCUSDT", Timeframe: "4h",
			Direction: "DOWN", Status: "SKIPPED", Reason: "MANUAL_EXPOSURE",
		}); err != nil {
			t.Fatal(err)
		}
	}

	owned, err := s.DecisionsForPositions(ctx, owner, []uuid.UUID{pos, uuid.New()})
	if err != nil || len(owned) != 1 || owned[0].EventID != "sha256:open" || !owned[0].StopPrice.Decimal.Equal(decimal.NewFromInt(1960)) {
		t.Fatalf("DecisionsForPositions = %+v %v", owned, err)
	}

	if err := s.UpdateOutcome(ctx, owner, "sha256:open", "FAILED", "EXIT_WOULD_TRIGGER", "closed"); err != nil {
		t.Fatalf("UpdateOutcome: %v", err)
	}

	page1, next, err := s.ListDecisions(ctx, owner, "", 3)
	if err != nil || len(page1) != 3 || next == "" {
		t.Fatalf("page 1 = %d rows, next %q, err %v", len(page1), next, err)
	}
	page2, next2, err := s.ListDecisions(ctx, owner, next, 3)
	if err != nil || len(page2) != 1 || next2 != "" {
		t.Fatalf("page 2 = %d rows, next %q, err %v", len(page2), next2, err)
	}
	seen := map[uuid.UUID]bool{}
	for _, d := range append(page1, page2...) {
		if seen[d.ID] {
			t.Errorf("decision %s on both pages", d.ID)
		}
		seen[d.ID] = true
		if d.EventID == "sha256:open" && (d.Status != "FAILED" || d.Reason != "EXIT_WOULD_TRIGGER" || d.PositionID == nil) {
			t.Errorf("updated decision = %+v", d)
		}
	}
	if _, _, err := s.ListDecisions(ctx, owner, "junk", 3); err == nil {
		t.Error("a malformed cursor was accepted")
	}
}

func TestSignalBotStore_Cursor_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewSignalBotStore(db)
	ctx := context.Background()

	// The cursor row is global: start from whatever it holds and only move it forward.
	start, err := s.Cursor(ctx)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if err := s.AdvanceCursor(ctx, start+1); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceCursor(ctx, start); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Cursor(ctx); got != start+1 {
		t.Errorf("cursor = %d, want %d (never moves back)", got, start+1)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `UPDATE signal_bot_cursor SET last_seq = $1`, start) })

	symbol := testSymbol(t, "CUR")
	cleanupSymbols(t, db, symbol)
	sig := NewSignalStore(db)
	event := testEvent(symbol, "4h", "UP", time.Date(2026, 8, 21, 8, 0, 0, 0, time.UTC))
	if err := sig.Record(ctx, event); err != nil {
		t.Fatal(err)
	}
	after, err := s.CrossoversAfter(ctx, 0, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range after {
		found = found || m.EventID == event.EventID
	}
	if !found {
		t.Error("CrossoversAfter(0) does not include a recorded crossover")
	}
}
