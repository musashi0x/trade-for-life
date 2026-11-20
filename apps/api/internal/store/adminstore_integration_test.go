//go:build integration

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

// Seeds closed, reset and open bot positions plus a manual one, then checks that the list
// figures, the filters and the totals all count them the way the bot trades view does.
func TestAdminStore_BotFiguresFiltersTotals_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewAdminStore(db)
	ctx := context.Background()
	before, err := s.OverviewTotals(ctx)
	if err != nil {
		t.Fatalf("OverviewTotals: %v", err)
	}

	bare := newBotUser(t, db)
	owner := newBotUser(t, db)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM paper_accounts WHERE clerk_user_id = $1`, owner)
	})
	if _, err := NewSignalBotStore(db).PutConfig(ctx, SignalBotConfig{
		ClerkUserID: owner, Enabled: true, Timeframe: "1h", MarginUSDT: decimal.NewFromInt(100),
		Leverage: 3, MaxPositions: 5, StopLossPct: decimal.NewFromInt(2), TakeProfitPct: decimal.NewFromInt(4),
		Direction: "BOTH", SymbolScope: "WATCHLIST", OnOpposite: "REVERSE", TrailingStop: "OFF",
	}); err != nil {
		t.Fatalf("PutConfig: %v", err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO telegram_link (clerk_user_id, chat_id, linked_at) VALUES ($1, 42, NOW())`, owner)
	if _, err := NewPaperStore(db).EnsureAccount(ctx, owner, decimal.NewFromInt(10000)); err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	var account string
	if err := db.Pool.QueryRow(ctx, `SELECT id FROM paper_accounts WHERE clerk_user_id = $1`, owner).Scan(&account); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paper_futures_accounts (account_id, balance) VALUES ($1, 500)`, account)

	// position inserts one position and its fills (fees) and returns its id; reason "" is open.
	// Each gets its own symbol, since an account holds one open position per symbol.
	n := 0
	position := func(realized, reason string, fees ...string) string {
		t.Helper()
		var id string
		closed := reason != ""
		n++
		symbol := fmt.Sprintf("ZZADM%dUSDT", n)
		if err := db.Pool.QueryRow(ctx, `INSERT INTO paper_futures_positions
			(account_id, epoch, symbol, side, quantity, entry_price, isolated_margin, leverage, realized_pnl,
			 opened_time, closed_at, closed_time, close_reason)
			VALUES ($1, 1, $5, 'LONG', CASE WHEN $3 THEN 0 ELSE 1 END, 100, 10, 3, $2, 1,
			        CASE WHEN $3 THEN NOW() END, CASE WHEN $3 THEN 2 END, NULLIF($4, ''))
			RETURNING id`, account, realized, closed, reason, symbol).Scan(&id); err != nil {
			t.Fatalf("insert position: %v", err)
		}
		for _, fee := range fees {
			exec(`INSERT INTO paper_futures_fills (position_id, account_id, epoch, symbol, side, price, quantity, fee,
				fee_rate, liquidity, is_liquidation, position_amt_after, reference_price, reference_time)
				VALUES ($1, $2, 1, $4, 'SELL', 100, 1, $3, 0.0004, 'TAKER', TRUE, 0, 100, 1)`, id, account, fee, symbol)
		}
		return id
	}
	decision := func(event, status, positionID string) {
		t.Helper()
		exec(`INSERT INTO signal_bot_decisions (clerk_user_id, event_id, symbol, timeframe, direction, status, position_id)
			VALUES ($1, $2, 'BTCUSDT', '1h', 'UP', $3, NULLIF($4, '')::uuid)`, owner, event, status, positionID)
	}
	decision("e1", "OPENED", position("10", "CLOSED", "1"))            // +9
	decision("e2", "REVERSED", position("-4", "CLOSED", "0.5", "0.5")) // -5
	decision("e3", "OPENED", position("5", "RESET", "1"))              // a reset books nothing
	decision("e4", "OPENED", position("0", ""))                        // open bot position
	decision("e5", "SKIPPED", "")
	position("7", "") // a manual position: not the bot's

	sums, err := s.UserSummaries(ctx, []string{owner, bare})
	if err != nil {
		t.Fatalf("UserSummaries: %v", err)
	}
	got := sums[owner]
	if got.OpenBotPositions != 1 || got.BotTradeCount != 2 || !got.BotNetPnl.Equal(decimal.NewFromInt(4)) {
		t.Errorf("owner bot figures = open %d trades %d net %s, want 1, 2, 4", got.OpenBotPositions, got.BotTradeCount, got.BotNetPnl)
	}
	// The same rows and formula as GET /v1/paper/bot/trades.
	trades, err := NewSignalBotStore(db).Trades(ctx, owner)
	if err != nil {
		t.Fatalf("Trades: %v", err)
	}
	net := decimal.Zero
	for _, r := range trades {
		net = net.Add(r.RealizedPnL.Sub(r.Fees))
	}
	if len(trades) != got.BotTradeCount || !net.Equal(got.BotNetPnl) {
		t.Errorf("trades view = %d trades net %s, summary = %d net %s", len(trades), net, got.BotTradeCount, got.BotNetPnl)
	}
	if b := sums[bare]; b.OpenBotPositions != 0 || b.BotTradeCount != 0 || !b.BotNetPnl.IsZero() {
		t.Errorf("bare bot figures = %+v", b)
	}

	for _, filter := range []string{FilterBotOn, FilterBotOpen, FilterTelegram} {
		ids, total, err := s.FilteredUserIDs(ctx, filter, 0, 100)
		if err != nil {
			t.Fatalf("FilteredUserIDs(%s): %v", filter, err)
		}
		if !slices.Contains(ids, owner) || slices.Contains(ids, bare) || total < len(ids) {
			t.Errorf("filter %s = %v (total %d), want owner and not bare", filter, ids, total)
		}
		page, _, err := s.FilteredUserIDs(ctx, filter, total, 100)
		if err != nil || len(page) != 0 {
			t.Errorf("filter %s past the end = %v, %v", filter, page, err)
		}
		// Every id a filter returns shows that flag in its summary.
		fsums, err := s.UserSummaries(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			v := fsums[id]
			ok := map[string]bool{FilterBotOn: v.BotEnabled, FilterBotOpen: v.OpenBotPositions > 0, FilterTelegram: v.TelegramLinked}[filter]
			if !ok {
				t.Errorf("filter %s returned %s whose summary is %+v", filter, id, v)
			}
		}
	}

	after, err := s.OverviewTotals(ctx)
	if err != nil {
		t.Fatalf("OverviewTotals: %v", err)
	}
	if d := after.WithSettings - before.WithSettings; d != 2 {
		t.Errorf("withSettings grew by %d, want 2", d)
	}
	if after.BotsEnabled-before.BotsEnabled != 1 || after.OpenBotPositions-before.OpenBotPositions != 1 ||
		after.TelegramLinked-before.TelegramLinked != 1 || after.BotTrades-before.BotTrades != 2 ||
		!after.BotNetPnl.Sub(before.BotNetPnl).Equal(decimal.NewFromInt(4)) {
		t.Errorf("totals delta: before %+v after %+v", before, after)
	}
}
