//go:build integration

package store

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"
)

func TestAdminStore_AuditAndSummaries_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewAdminStore(db)
	ctx := context.Background()
	symbol := testSymbol(t, "ADM")
	owner := newBotUser(t, db, symbol)
	bare := newBotUser(t, db)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM admin_audit_log WHERE target = ANY($1)`, []string{owner, bare})
	})

	if _, err := NewSignalBotStore(db).PutConfig(ctx, SignalBotConfig{
		ClerkUserID: owner, Enabled: true, Timeframe: "4h", MarginUSDT: decimal.NewFromInt(100),
		Leverage: 3, MaxPositions: 5, StopLossPct: decimal.NewFromInt(2), TakeProfitPct: decimal.NewFromInt(4),
		Direction: "BOTH", SymbolScope: "WATCHLIST", OnOpposite: "REVERSE", TrailingStop: "OFF",
	}); err != nil {
		t.Fatalf("PutConfig: %v", err)
	}

	sums, err := s.UserSummaries(ctx, []string{owner, bare, "user_missing"})
	if err != nil {
		t.Fatalf("UserSummaries: %v", err)
	}
	if got := sums[owner]; got.WatchlistCount != 1 || !got.BotEnabled || got.BotTimeframe != "4h" || got.TelegramLinked {
		t.Errorf("owner summary = %+v", got)
	}
	if got, ok := sums[bare]; !ok || got.BotEnabled || got.WatchlistCount != 0 {
		t.Errorf("bare summary = %+v, %v", got, ok)
	}
	if _, ok := sums["user_missing"]; ok {
		t.Error("an id with no settings row has a summary")
	}

	if on, err := s.DisableSignalBot(ctx, owner); err != nil || !on {
		t.Fatalf("DisableSignalBot = %v, %v; want true", on, err)
	}
	if on, err := s.DisableSignalBot(ctx, owner); err != nil || on {
		t.Fatalf("second DisableSignalBot = %v, %v; want false", on, err)
	}
	if on, err := s.DisableSignalBot(ctx, bare); err != nil || on {
		t.Fatalf("DisableSignalBot without config = %v, %v; want false", on, err)
	}

	first, err := s.RecordAudit(ctx, AdminAuditEntry{Actor: "user_admin", Target: owner, Action: "settings.replace",
		Method: "PUT", Path: "/v1/admin/users/x/settings", Request: json.RawMessage(`{"muted":true}`)})
	if err != nil {
		t.Fatalf("RecordAudit: %v", err)
	}
	second, err := s.RecordAudit(ctx, AdminAuditEntry{Actor: "user_admin", Target: owner, Action: "user.ban",
		Method: "POST", Path: "/v1/admin/users/x/ban", Request: json.RawMessage(`not json`)})
	if err != nil {
		t.Fatalf("RecordAudit with a non-JSON body: %v", err)
	}
	if _, err := s.RecordAudit(ctx, AdminAuditEntry{Actor: "user_admin", Target: bare, Action: "user.unban",
		Method: "POST", Path: "/v1/admin/users/y/unban"}); err != nil {
		t.Fatalf("RecordAudit without a body: %v", err)
	}

	rows, err := s.ListAudit(ctx, owner, 0, 10)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != second || rows[1].ID != first || string(rows[0].Request) != `"not json"` {
		t.Fatalf("ListAudit(owner) = %+v", rows)
	}
	page, err := s.ListAudit(ctx, owner, second, 10)
	if err != nil || len(page) != 1 || page[0].ID != first {
		t.Fatalf("ListAudit(before) = %+v, %v", page, err)
	}
}
