package store_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// These exercise the SQL rather than a stand-in for it, which is the only way to prove that
// paging a real index returns every row once and that the owner filter is in the statement.
// Opt-in: the variable is separate from DATABASE_URL so that running the suite can never
// delete rows from a database someone is using.
//
//	TFL_TEST_DATABASE_URL='postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable' go test ./internal/store/
//
// The database must already be migrated.
func testDB(t *testing.T) *store.DB {
	t.Helper()

	url := os.Getenv("TFL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TFL_TEST_DATABASE_URL is not set")
	}

	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

// testOwner is unique per test, so a run leaves no rows another test could see and two runs
// against the same database do not collide.
func testOwner(t *testing.T) string {
	t.Helper()
	owner := fmt.Sprintf("user_test_%s_%d", t.Name(), time.Now().UnixNano())
	t.Cleanup(func() {
		db := testDB(t)
		_, err := db.Pool.Exec(context.Background(),
			"DELETE FROM alerts WHERE clerk_user_id = $1", owner)
		if err != nil {
			t.Errorf("clean up test alerts: %v", err)
		}
	})
	return owner
}

func candidate(symbol string, candleOpenTime int64) alerts.Candidate {
	return alerts.Candidate{
		Type:           alerts.MtfTrend,
		Symbol:         symbol,
		Timeframes:     []indicators.Timeframe{indicators.TF1h, indicators.TF4h},
		Direction:      indicators.DirectionUp,
		CandleOpenTime: candleOpenTime,
		EmaDistance:    0.004,
		Price:          61_234.5,
	}
}

func TestARaisedAlertIsPersistedWithItsIdentifierAndCycle(t *testing.T) {
	ctx := context.Background()
	alertStore := store.NewAlertStore(testDB(t))
	owner := testOwner(t)

	saved, persisted, err := alertStore.RecordAlert(
		ctx, owner, candidate("BTCUSDT", 1_700_000_000_000),
		alerts.Decision{Deliver: true}, "cycle-abc")
	if err != nil {
		t.Fatalf("record alert: %v", err)
	}
	if !persisted {
		t.Fatal("a delivered alert was not persisted")
	}
	if saved.ID == "" {
		t.Error("no server-assigned identifier was returned")
	}
	if saved.Seq == 0 {
		t.Error("no sequence was assigned")
	}
	if saved.CycleID != "cycle-abc" {
		t.Errorf("cycleId = %q, want cycle-abc", saved.CycleID)
	}
	if saved.FiredAt.IsZero() {
		t.Error("firedAt was not stamped by the server")
	}
	if saved.ReadAt != nil {
		t.Error("a new alert arrived already read")
	}
}

// A cooldown or a mute describes something that happened to the user and was held back; a
// duplicate or a seeded alert did not happen to them at all. Persisting the latter would put
// events in a history that never occurred.
func TestOnlyDecisionsWorthRecordingArePersisted(t *testing.T) {
	ctx := context.Background()
	alertStore := store.NewAlertStore(testDB(t))
	owner := testOwner(t)

	cases := []struct {
		decision alerts.Decision
		want     bool
	}{
		{alerts.Decision{Deliver: true}, true},
		{alerts.Decision{Reason: alerts.ReasonCooldown}, true},
		{alerts.Decision{Reason: alerts.ReasonMuted}, true},
		{alerts.Decision{Reason: alerts.ReasonDuplicate}, false},
		{alerts.Decision{Reason: alerts.ReasonSeeding}, false},
	}

	for i, testCase := range cases {
		_, persisted, err := alertStore.RecordAlert(
			ctx, owner, candidate("BTCUSDT", int64(i)), testCase.decision, "cycle-1")
		if err != nil {
			t.Fatalf("%+v: %v", testCase.decision, err)
		}
		if persisted != testCase.want {
			t.Errorf("%+v: persisted = %v, want %v", testCase.decision, persisted, testCase.want)
		}
	}

	page, err := alertStore.AlertHistory(ctx, owner, store.AlertQuery{
		Limit: 100, IncludeSuppressed: true,
	})
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	if len(page.Alerts) != 3 {
		t.Errorf("history holds %d alerts, want 3", len(page.Alerts))
	}
}

// The property paging exists to have: a history that is not changing is covered exactly
// once, with no row repeated and none stepped over.
func TestPagingARealIndexCoversEveryRowExactlyOnce(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	alertStore := store.NewAlertStore(db)
	owner := testOwner(t)

	// Written in one transaction on purpose: every row then carries the same fired_at,
	// because NOW() is the transaction's timestamp. That is the case a cursor on the
	// timestamp alone cannot address a position inside, and it is a case the worker produces
	// whenever one cycle raises several alerts for an account.
	const batch = 30
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	for i := range batch {
		_, err := tx.Exec(ctx, `
			INSERT INTO alerts (clerk_user_id, type, symbol, timeframes, direction,
			                    candle_open_time, ema_distance, price)
			VALUES ($1, 'MTF_TREND', $2, ARRAY['1h'], 'UP', $3, 0.004, 100)`,
			owner, fmt.Sprintf("SYM%02dUSDT", i), int64(i))
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// And another set at distinct timestamps, so the page boundaries fall both inside and
	// outside the tied group.
	const spread = 25
	for i := range spread {
		if _, _, err := alertStore.RecordAlert(ctx, owner,
			candidate(fmt.Sprintf("SPR%02dUSDT", i), int64(i)),
			alerts.Decision{Deliver: true}, "cycle-1"); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	seen := map[string]int{}
	var previous store.Alert
	cursor := store.AlertCursor{}

	for pages := 0; ; pages++ {
		if pages > batch+spread {
			t.Fatal("paging did not terminate")
		}

		page, err := alertStore.AlertHistory(ctx, owner, store.AlertQuery{Limit: 7, Cursor: cursor})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		for _, alert := range page.Alerts {
			seen[alert.ID]++
			if previous.ID != "" && alert.FiredAt.After(previous.FiredAt) {
				t.Fatalf("history is not newest first across pages: %s then %s",
					previous.FiredAt, alert.FiredAt)
			}
			previous = alert
		}
		if !page.HasMore {
			break
		}
		if len(page.Alerts) == 0 {
			t.Fatal("a cursor was issued for a page with nothing on it")
		}
		cursor = page.Next
	}

	if len(seen) != batch+spread {
		t.Errorf("saw %d distinct alerts, want %d — paging skipped rows", len(seen), batch+spread)
	}
	for id, count := range seen {
		if count != 1 {
			t.Errorf("%s served %d times — paging repeated a row", id, count)
		}
	}
}

// The scoping lives in the statement, so there is no argument a caller could pass that
// reaches another account's rows.
func TestEveryAlertStatementIsScopedToItsOwner(t *testing.T) {
	ctx := context.Background()
	alertStore := store.NewAlertStore(testDB(t))
	mine := testOwner(t)
	theirs := testOwner(t)

	for _, owner := range []string{mine, theirs} {
		if _, _, err := alertStore.RecordAlert(ctx, owner, candidate("BTCUSDT", 1),
			alerts.Decision{Deliver: true}, "cycle-1"); err != nil {
			t.Fatalf("record for %s: %v", owner, err)
		}
	}

	theirPage, err := alertStore.AlertHistory(ctx, theirs, store.AlertQuery{Limit: 10})
	if err != nil {
		t.Fatalf("read their history: %v", err)
	}
	theirAlert := theirPage.Alerts[0].ID

	myPage, err := alertStore.AlertHistory(ctx, mine, store.AlertQuery{Limit: 10})
	if err != nil {
		t.Fatalf("read my history: %v", err)
	}
	if len(myPage.Alerts) != 1 || myPage.Alerts[0].ID == theirAlert {
		t.Fatalf("history served another account's rows: %d alerts", len(myPage.Alerts))
	}

	// Naming their alert by its exact identifier still finds nothing, because the identifier
	// is not what the statement filters on.
	found, err := alertStore.MarkAlertRead(ctx, mine, theirAlert)
	if err != nil {
		t.Fatalf("mark read: %v", err)
	}
	if found {
		t.Error("another account's alert was reachable by identifier")
	}

	if _, err := alertStore.MarkAlertsRead(ctx, mine, []string{theirAlert}); err != nil {
		t.Fatalf("bulk mark read: %v", err)
	}
	if _, err := alertStore.MarkAllAlertsRead(ctx, mine); err != nil {
		t.Fatalf("mark all read: %v", err)
	}

	theirUnread, err := alertStore.UnreadAlertCount(ctx, theirs)
	if err != nil {
		t.Fatalf("their unread count: %v", err)
	}
	if theirUnread != 1 {
		t.Errorf("their unread count = %d, want 1 — another account's read state was changed",
			theirUnread)
	}
}

func TestUnreadCountExcludesReadAndSuppressedAlerts(t *testing.T) {
	ctx := context.Background()
	alertStore := store.NewAlertStore(testDB(t))
	owner := testOwner(t)

	delivered, _, err := alertStore.RecordAlert(ctx, owner, candidate("BTCUSDT", 1),
		alerts.Decision{Deliver: true}, "cycle-1")
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if _, _, err := alertStore.RecordAlert(ctx, owner, candidate("ETHUSDT", 2),
		alerts.Decision{Reason: alerts.ReasonMuted}, "cycle-1"); err != nil {
		t.Fatalf("record suppressed: %v", err)
	}

	count, err := alertStore.UnreadAlertCount(ctx, owner)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("unread = %d, want 1 — a suppressed alert was counted", count)
	}

	if _, err := alertStore.MarkAlertRead(ctx, owner, delivered.ID); err != nil {
		t.Fatalf("mark read: %v", err)
	}
	if count, err = alertStore.UnreadAlertCount(ctx, owner); err != nil || count != 0 {
		t.Errorf("unread = %d (err %v), want 0", count, err)
	}
}

// The first read time is kept, so a second mark-read is a no-op that still reports the row
// as found — otherwise a retry would be indistinguishable from an identifier that is not the
// caller's, which is the one case that must answer 404.
func TestMarkReadIsIdempotentAndKeepsTheFirstReadTime(t *testing.T) {
	ctx := context.Background()
	alertStore := store.NewAlertStore(testDB(t))
	owner := testOwner(t)

	saved, _, err := alertStore.RecordAlert(ctx, owner, candidate("BTCUSDT", 1),
		alerts.Decision{Deliver: true}, "cycle-1")
	if err != nil {
		t.Fatalf("record: %v", err)
	}

	for range 2 {
		found, err := alertStore.MarkAlertRead(ctx, owner, saved.ID)
		if err != nil || !found {
			t.Fatalf("mark read: found = %v, err = %v", found, err)
		}
	}

	page, err := alertStore.AlertHistory(ctx, owner, store.AlertQuery{Limit: 10})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	first := page.Alerts[0].ReadAt
	if first == nil {
		t.Fatal("the alert is not marked read")
	}

	time.Sleep(5 * time.Millisecond)
	if _, err := alertStore.MarkAlertRead(ctx, owner, saved.ID); err != nil {
		t.Fatalf("third mark read: %v", err)
	}
	page, err = alertStore.AlertHistory(ctx, owner, store.AlertQuery{Limit: 10})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if !page.Alerts[0].ReadAt.Equal(*first) {
		t.Errorf("readAt moved from %s to %s on a repeat", first, page.Alerts[0].ReadAt)
	}
}

func TestAMalformedIdentifierIsRejectedRatherThanLookedUp(t *testing.T) {
	ctx := context.Background()
	alertStore := store.NewAlertStore(testDB(t))

	if _, err := alertStore.MarkAlertRead(ctx, "user_x", "not-a-uuid"); err == nil {
		t.Error("a malformed identifier was accepted")
	}
}

func TestTheSweepDeletesOnlyAlertsPastTheCutoff(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	alertStore := store.NewAlertStore(db)
	owner := testOwner(t)

	// fired_at is set directly because the column is server-stamped on insert; there is no
	// supported way to write an old alert, which is the point of it not being a parameter.
	for _, age := range []time.Duration{0, 24 * time.Hour, 40 * 24 * time.Hour} {
		_, err := db.Pool.Exec(ctx, `
			INSERT INTO alerts (clerk_user_id, type, symbol, timeframes, direction,
			                    candle_open_time, ema_distance, price, fired_at)
			VALUES ($1, 'MTF_TREND', 'BTCUSDT', ARRAY['1h'], 'UP', 1, 0.004, 100, NOW() - $2::INTERVAL)`,
			owner, fmt.Sprintf("%d seconds", int(age.Seconds())))
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
	}

	if _, err := alertStore.PruneAlerts(ctx, time.Now().Add(-30*24*time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}

	page, err := alertStore.AlertHistory(ctx, owner, store.AlertQuery{Limit: 10})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(page.Alerts) != 2 {
		t.Errorf("history holds %d alerts after the sweep, want 2", len(page.Alerts))
	}
}
