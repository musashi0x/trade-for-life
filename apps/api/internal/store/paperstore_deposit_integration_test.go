//go:build integration

package store

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
)

// Virtual top-ups against the docker-compose Postgres on :55432; setup and cleanup are those
// of paperstore_integration_test.go.
//
//	cd apps/api && go test -race -tags=integration -run TestPaperStoreDeposit ./internal/store/...

// paperDepositLimits are the production defaults. Tests that need to reach a cap quickly pass
// their own.
var paperDepositLimits = papertrade.DepositLimits{TopupMax: dec("100000"), BalanceCap: dec("1000000")}

func topUp(amount, ref string) DepositParams {
	return DepositParams{Amount: dec(amount), ClientRef: ref, Limits: paperDepositLimits}
}

func mustDeposit(t *testing.T, s *PaperStore, user string, p DepositParams) DepositResult {
	t.Helper()
	res, err := s.Deposit(t.Context(), user, p)
	if err != nil {
		t.Fatalf("deposit %s: %v", p.Amount, err)
	}
	return res
}

func wantNetDeposits(t *testing.T, state PaperAccountState, want string) {
	t.Helper()
	if got := state.Account.NetDeposits; !got.Equal(dec(want)) {
		t.Errorf("net deposits = %s, want %s", got, want)
	}
}

func countRows(t *testing.T, s *PaperStore, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.Pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

// Spec: a user with 10000 free USDT who deposits 5000 has 15000 free, 5000 net deposits and an
// ACCOUNT_DEPOSIT entry; and a top-up is not profit.
func TestPaperStoreDeposit_CreditsFreeUSDTAndIsNotProfit(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	res := mustDeposit(t, s, user, topUp("5000", "top-1"))
	if !res.Created || !res.Deposit.Amount.Equal(dec("5000")) || res.Deposit.ClientRef != "top-1" ||
		res.Deposit.ID == uuid.Nil || res.Deposit.CreatedAt.IsZero() {
		t.Fatalf("deposit = %+v, want a created 5000 deposit with ref top-1", res)
	}

	state := mustState(t, s, user)
	wantBalance(t, state, papertrade.QuoteAsset, "15000", "0")
	wantNetDeposits(t, state, "5000")
	equity, _ := papertrade.Equity(state.Balances, nil, 0, 0)
	if pnl := papertrade.TotalPnL(equity, state.Account.StartingBalance, state.Account.NetDeposits, state.Account.NetTransfers); !pnl.IsZero() {
		t.Errorf("total PnL after a top-up with no trades = %s, want 0 (equity %s)", pnl, equity)
	}

	feed, next, err := s.ListActivity(ctx, user, 0, 10)
	if err != nil || len(feed) != 1 {
		t.Fatalf("activity = %+v (err %v), want one entry", feed, err)
	}
	entry := feed[0]
	if entry.Type != PaperActivityAccountDeposit || entry.Order != nil || entry.Fill != nil ||
		entry.Deposit == nil || entry.Deposit.ID != res.Deposit.ID || !entry.Deposit.Amount.Equal(dec("5000")) {
		t.Errorf("entry = %+v, want ACCOUNT_DEPOSIT carrying deposit %v", entry, res.Deposit.ID)
	}
	if next != entry.Seq {
		t.Errorf("next cursor = %d, want %d", next, entry.Seq)
	}

	// Each top-up adds to the total, and the balance row keeps what the order paths left in it.
	if _, err := s.PlaceOrder(ctx, user, limitBuy("90", "1")); err != nil {
		t.Fatalf("limit buy: %v", err)
	}
	mustDeposit(t, s, user, topUp("0.5", "top-2"))
	state = mustState(t, s, user)
	wantBalance(t, state, papertrade.QuoteAsset, "14910.41", "90.09")
	wantNetDeposits(t, state, "5000.5")
	assertNoNegativeBalances(t, state)
}

// A generated clientRef is stored, so a deposit with none is still a row with a unique key.
func TestPaperStoreDeposit_GeneratesAClientRef(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)

	a := mustDeposit(t, s, user, topUp("1", ""))
	b := mustDeposit(t, s, user, topUp("1", ""))
	if !a.Created || !b.Created || a.Deposit.ID == b.Deposit.ID || a.Deposit.ClientRef == "" ||
		a.Deposit.ClientRef == b.Deposit.ClientRef {
		t.Fatalf("two deposits without a ref = %+v / %+v, want two distinct created rows", a, b)
	}
	wantNetDeposits(t, mustState(t, s, user), "2")
}

// Spec: starting balance plus net deposits is 990000, a 20000 deposit against a 1000000 cap is
// refused with PAPER_DEPOSIT_LIMIT and nothing changes.
func TestPaperStoreDeposit_OverTheAccountCapChangesNothing(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	limits := papertrade.DepositLimits{TopupMax: dec("1000000"), BalanceCap: dec("1000000")}

	mustDeposit(t, s, user, DepositParams{Amount: dec("980000"), ClientRef: "fill-up", Limits: limits})
	before := mustState(t, s, user)
	wantNetDeposits(t, before, "980000")
	feedBefore, _, _ := s.ListActivity(ctx, user, 0, 50)

	_, err := s.Deposit(ctx, user, DepositParams{Amount: dec("20000"), ClientRef: "too-much", Limits: limits})
	var rejection *papertrade.Error
	if !errors.Is(err, papertrade.ErrDepositLimit) || !errors.As(err, &rejection) {
		t.Fatalf("deposit over the cap = %v, want PAPER_DEPOSIT_LIMIT", err)
	}
	if rejection.Message == "" || rejection.Message == papertrade.ErrDepositLimit.Message {
		t.Errorf("message = %q, want one naming the amount and the limit", rejection.Message)
	}

	after := mustState(t, s, user)
	wantBalance(t, after, papertrade.QuoteAsset, "990000", "0")
	wantNetDeposits(t, after, "980000")
	if feedAfter, _, _ := s.ListActivity(ctx, user, 0, 50); len(feedAfter) != len(feedBefore) {
		t.Errorf("a refused deposit left %d activity entries, want %d", len(feedAfter), len(feedBefore))
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM paper_deposits WHERE account_id = $1`, pgUUID(before.Account.ID)); n != 1 {
		t.Errorf("%d deposit rows, want only the first", n)
	}

	// Landing exactly on the cap is allowed, and then nothing more fits.
	mustDeposit(t, s, user, DepositParams{Amount: dec("10000"), ClientRef: "to-the-cap", Limits: limits})
	if _, err := s.Deposit(ctx, user, DepositParams{Amount: dec("0.01"), ClientRef: "one-cent", Limits: limits}); !errors.Is(err, papertrade.ErrDepositLimit) {
		t.Errorf("deposit at the cap = %v, want PAPER_DEPOSIT_LIMIT", err)
	}
}

func TestPaperStoreDeposit_OverThePerRequestMax(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)

	_, err := s.Deposit(t.Context(), user, topUp("100000.01", "big"))
	if !errors.Is(err, papertrade.ErrDepositLimit) {
		t.Fatalf("deposit over the per-request max = %v, want PAPER_DEPOSIT_LIMIT", err)
	}
	mustDeposit(t, s, user, topUp("100000", "max"))
	state := mustState(t, s, user)
	wantBalance(t, state, papertrade.QuoteAsset, "110000", "0")
	wantNetDeposits(t, state, "100000")
}

func TestPaperStoreDeposit_RejectsAmountsTheTablesCannotHold(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)

	for _, amount := range []string{"0", "-5", "1.0000000000000000001"} {
		if _, err := s.Deposit(t.Context(), user, topUp(amount, "")); !errors.Is(err, papertrade.ErrInvalidOrder) {
			t.Errorf("deposit %s = %v, want PAPER_INVALID_ORDER", amount, err)
		}
	}
	wantNetDeposits(t, mustState(t, s, user), "0")
}

func TestPaperStoreDeposit_UnknownAccount(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	_, err := s.Deposit(t.Context(), "test-paper-nobody-"+uuid.NewString(), topUp("1", ""))
	if !errors.Is(err, ErrPaperAccountNotFound) {
		t.Errorf("deposit for an account that does not exist = %v, want ErrPaperAccountNotFound", err)
	}
}

// Spec: resending the same clientRef and amount returns the original deposit and credits once.
// Reusing the ref with another amount, or after a reset, is PAPER_INVALID_ORDER.
func TestPaperStoreDeposit_ClientRefIdempotency(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	first := mustDeposit(t, s, user, topUp("5000", "retry-1"))
	replay := mustDeposit(t, s, user, topUp("5000", "retry-1"))
	if replay.Created || replay.Deposit.ID != first.Deposit.ID || !replay.Deposit.CreatedAt.Equal(first.Deposit.CreatedAt) {
		t.Fatalf("replay = %+v, want the original deposit %v with Created=false", replay, first.Deposit.ID)
	}
	// Scale does not matter: 5000.00 is the same amount as 5000.
	if again := mustDeposit(t, s, user, topUp("5000.00", "retry-1")); again.Created || again.Deposit.ID != first.Deposit.ID {
		t.Errorf("replay with another scale = %+v, want the original", again)
	}
	state := mustState(t, s, user)
	wantBalance(t, state, papertrade.QuoteAsset, "15000", "0")
	wantNetDeposits(t, state, "5000")
	if feed, _, _ := s.ListActivity(ctx, user, 0, 50); len(feed) != 1 {
		t.Errorf("activity has %d entries after a replay, want 1", len(feed))
	}

	// A different amount under the same ref is refused, and nothing moves.
	_, err := s.Deposit(ctx, user, topUp("6000", "retry-1"))
	if !errors.Is(err, papertrade.ErrInvalidOrder) {
		t.Errorf("same ref, other amount = %v, want PAPER_INVALID_ORDER", err)
	}
	wantNetDeposits(t, mustState(t, s, user), "5000")

	// A replay is answered before the caps: it still returns the original once the cap would
	// refuse the same amount as new.
	tight := papertrade.DepositLimits{TopupMax: dec("1000"), BalanceCap: dec("10000")}
	if _, err := s.Deposit(ctx, user, DepositParams{Amount: dec("5000"), ClientRef: "retry-1", Limits: tight}); err != nil {
		t.Errorf("replay under limits it would now break = %v, want the original deposit", err)
	}

	// After a reset the ref is spent: replaying would resurrect a hidden deposit.
	if _, err := s.ResetAccount(ctx, user, paperStarting); err != nil {
		t.Fatalf("reset: %v", err)
	}
	for _, amount := range []string{"5000", "1"} {
		if _, err := s.Deposit(ctx, user, topUp(amount, "retry-1")); !errors.Is(err, papertrade.ErrInvalidOrder) {
			t.Errorf("pre-reset ref with amount %s = %v, want PAPER_INVALID_ORDER", amount, err)
		}
	}
	if state := mustState(t, s, user); !state.Account.NetDeposits.IsZero() {
		t.Errorf("net deposits after refused reuse = %s, want 0", state.Account.NetDeposits)
	}
	mustDeposit(t, s, user, topUp("5000", "retry-2"))
}

// Spec: two parallel deposits that each fit but not together cannot both succeed. The cap is
// checked against net_deposits read under the account lock.
func TestPaperStoreDeposit_ConcurrentDepositsNearTheCap(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	limits := papertrade.DepositLimits{TopupMax: dec("1000"), BalanceCap: dec("11000")} // room: 1000

	for round := range 5 {
		user := newPaperUser(t, s)

		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				<-start
				_, errs[i] = s.Deposit(t.Context(), user, DepositParams{Amount: dec("600"), Limits: limits})
			})
		}
		close(start)
		wg.Wait()

		var ok, refused int
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case errors.Is(err, papertrade.ErrDepositLimit):
				refused++
			default:
				t.Fatalf("round %d: unexpected error %v", round, err)
			}
		}
		if ok != 1 || refused != 1 {
			t.Fatalf("round %d: %d succeeded and %d refused, want exactly one of each", round, ok, refused)
		}
		state := mustState(t, s, user)
		wantBalance(t, state, papertrade.QuoteAsset, "10600", "0")
		wantNetDeposits(t, state, "600")
	}
}

// Racing retries of one deposit: one creates, the other replays the same row, one credit.
func TestPaperStoreDeposit_ConcurrentDuplicateClientRef(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)

	start := make(chan struct{})
	results := make([]DepositResult, 4)
	errs := make([]error, len(results))
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i], errs[i] = s.Deposit(t.Context(), user, topUp("250", "race-1"))
		})
	}
	close(start)
	wg.Wait()

	var created int
	for i, err := range errs {
		if err != nil {
			t.Fatalf("racing duplicate %d: %v", i, err)
		}
		if results[i].Deposit.ID != results[0].Deposit.ID {
			t.Errorf("duplicate %d returned deposit %v, want %v", i, results[i].Deposit.ID, results[0].Deposit.ID)
		}
		if results[i].Created {
			created++
		}
	}
	if created != 1 {
		t.Errorf("%d racing duplicates created a deposit, want exactly 1", created)
	}
	state := mustState(t, s, user)
	wantBalance(t, state, papertrade.QuoteAsset, "10250", "0")
	wantNetDeposits(t, state, "250")
}

// Spec: a reset zeroes net deposits, hides the epoch's deposits from the feed, and restarts the
// cap, because the cap counts what was put in during the epoch.
func TestPaperStoreDeposit_ResetZeroesNetDepositsAndHidesTheFeed(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	limits := papertrade.DepositLimits{TopupMax: dec("1000000"), BalanceCap: dec("1000000")}

	mustDeposit(t, s, user, DepositParams{Amount: dec("5000"), ClientRef: "pre-reset", Limits: limits})
	if feed, _, err := s.ListActivity(ctx, user, 0, 50); err != nil || len(feed) != 1 || feed[0].Deposit == nil {
		t.Fatalf("feed before reset = %+v (err %v), want the deposit entry", feed, err)
	}

	state, err := s.ResetAccount(ctx, user, paperStarting)
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	wantNetDeposits(t, state, "0")
	wantNetDeposits(t, mustState(t, s, user), "0")
	wantBalance(t, state, papertrade.QuoteAsset, "10000", "0")

	feed, _, err := s.ListActivity(ctx, user, 0, 50)
	if err != nil || len(feed) != 1 || feed[0].Type != PaperActivityAccountReset || feed[0].Deposit != nil {
		t.Errorf("feed after reset = %+v (err %v), want only ACCOUNT_RESET with no deposit", feed, err)
	}

	// The cap starts over: the full 990000 of room is available again.
	mustDeposit(t, s, user, DepositParams{Amount: dec("990000"), ClientRef: "post-reset", Limits: limits})
	wantNetDeposits(t, mustState(t, s, user), "990000")
	feed, _, _ = s.ListActivity(ctx, user, 0, 50)
	if len(feed) != 2 || feed[1].Type != PaperActivityAccountDeposit || feed[1].Deposit == nil ||
		feed[1].Deposit.ClientRef != "post-reset" {
		t.Errorf("feed = %+v, want ACCOUNT_RESET then the post-reset deposit", feed)
	}
}

// Spec: a deposit between two snapshots, market unchanged, moves equity but not PnL. The
// snapshot takes its net deposits from the same read as its balances.
func TestPaperStoreDeposit_BetweenSnapshotsLeavesPnLUnchanged(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	acct := mustState(t, s, user).Account

	snapshot := func(at time.Time) {
		t.Helper()
		var mine *AccountBalances
		after := uuid.Nil
		for mine == nil {
			page, err := s.ActiveAccountBalances(ctx, time.Now().Add(-time.Hour), after, 500)
			if err != nil {
				t.Fatalf("active account balances: %v", err)
			}
			for i := range page {
				if page[i].AccountID == acct.ID {
					mine = &page[i]
				}
			}
			if len(page) < 500 {
				break
			}
			after = page[len(page)-1].AccountID
		}
		if mine == nil {
			t.Fatalf("account %v not among the active accounts", acct.ID)
		}
		equity, _ := papertrade.Equity(mine.Balances, nil, 0, 0)
		if err := s.InsertEquitySnapshot(ctx, mine.AccountID, mine.Epoch, at, equity, mine.NetDeposits, mine.NetTransfers); err != nil {
			t.Fatalf("insert snapshot: %v", err)
		}
	}

	t0 := time.Now().Add(-2 * time.Hour).Truncate(time.Hour)
	t1 := t0.Add(time.Hour)
	snapshot(t0)
	mustDeposit(t, s, user, topUp("5000", "between"))
	snapshot(t1)

	points, err := s.EquityRange(ctx, user, t0.Add(-time.Minute), t1.Add(time.Minute))
	if err != nil || len(points) != 2 {
		t.Fatalf("equity range = %+v (err %v), want two points", points, err)
	}
	for i, want := range []struct{ equity, deposits string }{{"10000", "0"}, {"15000", "5000"}} {
		p := points[i]
		if !p.Equity.Equal(dec(want.equity)) || !p.NetDeposits.Equal(dec(want.deposits)) {
			t.Errorf("point %d equity/net deposits = %s/%s, want %s/%s", i, p.Equity, p.NetDeposits, want.equity, want.deposits)
		}
	}
	if !points[0].PnL.Equal(points[1].PnL) || !points[1].PnL.IsZero() {
		t.Errorf("PnL = %s then %s, want 0 both times: the deposit is not profit", points[0].PnL, points[1].PnL)
	}

	// A reset hides both snapshots and the next epoch starts from a zero baseline.
	if _, err := s.ResetAccount(ctx, user, paperStarting); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if points, err := s.EquityRange(ctx, user, t0.Add(-time.Minute), t1.Add(time.Minute)); err != nil || len(points) != 0 {
		t.Errorf("equity after reset = %+v (err %v), want none", points, err)
	}
}

// A deposit counts as activity: an account that was quiet for weeks is valued by the next
// equity run once it is topped up, and the run reads its net deposits.
func TestPaperStoreDeposit_MakesADormantAccountActive(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	acct := mustState(t, s, user).Account

	if _, err := s.db.Pool.Exec(ctx,
		`UPDATE paper_accounts SET updated_at = $2 WHERE id = $1`,
		pgUUID(acct.ID), time.Now().Add(-40*24*time.Hour)); err != nil {
		t.Fatalf("backdate account: %v", err)
	}
	find := func() *AccountBalances {
		after := uuid.Nil
		for {
			page, err := s.ActiveAccountBalances(ctx, time.Now().Add(-time.Hour), after, 500)
			if err != nil {
				t.Fatalf("active account balances: %v", err)
			}
			for i := range page {
				if page[i].AccountID == acct.ID {
					return &page[i]
				}
			}
			if len(page) < 500 {
				return nil
			}
			after = page[len(page)-1].AccountID
		}
	}
	if find() != nil {
		t.Fatal("a dormant account is among the active accounts before any deposit")
	}

	mustDeposit(t, s, user, topUp("1234.5", "wake-up"))
	got := find()
	if got == nil {
		t.Fatal("a topped-up account is not among the active accounts")
	}
	if !got.NetDeposits.Equal(dec("1234.5")) || !got.Balances.Get(papertrade.QuoteAsset).Free.Equal(dec("11234.5")) {
		t.Errorf("active entry = %+v, want net deposits 1234.5 and 11234.5 free USDT", got)
	}
}

// The prune removes old-epoch deposits (and their activity entries) past the cutoff and keeps
// the current epoch's.
func TestPaperStoreDeposit_PruneRemovesOldEpochDeposits(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	acct := mustState(t, s, user).Account
	id := pgUUID(acct.ID)

	mustDeposit(t, s, user, topUp("100", "old-epoch"))
	if _, err := s.ResetAccount(ctx, user, paperStarting); err != nil {
		t.Fatalf("reset: %v", err)
	}
	kept := mustDeposit(t, s, user, topUp("200", "current-epoch"))

	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, q := range []string{
		`UPDATE paper_deposits SET created_at = $2 WHERE account_id = $1 AND epoch = $3`,
		`UPDATE paper_activity SET created_at = $2 WHERE account_id = $1 AND epoch = $3`,
	} {
		if _, err := s.db.Pool.Exec(ctx, q, id, old, acct.Epoch); err != nil {
			t.Fatalf("backdate: %v", err)
		}
	}

	if _, err := s.Prune(ctx, time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM paper_deposits WHERE account_id = $1 AND epoch = $2`, id, acct.Epoch); n != 0 {
		t.Errorf("%d old-epoch deposits survived the prune", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM paper_deposits WHERE account_id = $1 AND id = $2`, id, pgUUID(kept.Deposit.ID)); n != 1 {
		t.Errorf("the current epoch's deposit was pruned")
	}
	feed, _, err := s.ListActivity(ctx, user, 0, 50)
	if err != nil || len(feed) != 2 || feed[1].Deposit == nil || feed[1].Deposit.ID != kept.Deposit.ID {
		t.Errorf("feed after prune = %+v (err %v), want ACCOUNT_RESET and the kept deposit", feed, err)
	}
}
