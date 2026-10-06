//go:build integration

package store

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// These run against the docker-compose Postgres on :55432. Every test works on accounts owned
// by fresh, unique Clerk ids and deletes their user_settings row on cleanup, which cascades
// through paper_accounts to every paper row. The symbol is never looked up in `symbols`, so
// nothing global is touched.
//
//	cd apps/api && go test -race -tags=integration -run TestPaperStore ./internal/store/...

const (
	paperTestSymbol = "ZZPAPERUSDT"
	paperTestBase   = "ZZPAPER"
)

var (
	paperTestFilters = papertrade.Filters{
		TickSize:    dec("0.01"),
		StepSize:    dec("0.001"),
		MinQty:      dec("0.001"),
		MinNotional: dec("5"),
	}
	paperTestFees = papertrade.FeeSchedule{Maker: dec("0.001"), Taker: dec("0.001"), SlippageBps: 5}
	paperZeroFees = papertrade.FeeSchedule{Maker: decimal.Zero, Taker: decimal.Zero}
	paperStarting = dec("10000")
)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// openPaperTestDB goes through Open, unlike openTestDB, so the pool registers the decimal
// codec exactly as production does.
func openPaperTestDB(t *testing.T) *DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = defaultTestDatabaseURL
	}
	db, err := Open(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unreachable: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

// newPaperUser creates a funded account for a unique owner and removes it after the test.
func newPaperUser(t *testing.T, s *PaperStore) string {
	t.Helper()
	user := "test-paper-" + uuid.NewString()
	t.Cleanup(func() {
		_, _ = s.db.Pool.Exec(context.Background(), `DELETE FROM user_settings WHERE clerk_user_id = $1`, user)
	})
	if _, err := s.EnsureAccount(t.Context(), user, paperStarting); err != nil {
		t.Fatalf("ensure account: %v", err)
	}
	return user
}

func sample(price string, eventTime int64) papertrade.PriceSample {
	return papertrade.PriceSample{Price: dec(price), EventTime: eventTime}
}

// limitBuy rests (the reference of 100 is above the limit) and locks limit*qty*(1+0.001).
func limitBuy(price, qty string) PlaceParams {
	return PlaceParams{
		Request: papertrade.OrderRequest{
			Symbol: paperTestSymbol, BaseAsset: paperTestBase,
			Side: papertrade.SideBuy, Type: papertrade.TypeLimit,
			Price: dec(price), Quantity: dec(qty),
		},
		Filters:   paperTestFilters,
		Fees:      paperTestFees,
		Reference: sample("100", 1000),
	}
}

func market(side papertrade.Side, qty, ref string, fees papertrade.FeeSchedule) PlaceParams {
	return PlaceParams{
		Request: papertrade.OrderRequest{
			Symbol: paperTestSymbol, BaseAsset: paperTestBase,
			Side: side, Type: papertrade.TypeMarket, Quantity: dec(qty),
		},
		Filters:   paperTestFilters,
		Fees:      fees,
		Reference: sample(ref, 1000),
	}
}

func mustState(t *testing.T, s *PaperStore, user string) PaperAccountState {
	t.Helper()
	state, err := s.AccountState(t.Context(), user)
	if err != nil {
		t.Fatalf("account state: %v", err)
	}
	return state
}

func wantBalance(t *testing.T, state PaperAccountState, asset, free, locked string) {
	t.Helper()
	b := state.Balances.Get(asset)
	if !b.Free.Equal(dec(free)) || !b.Locked.Equal(dec(locked)) {
		t.Errorf("%s balance = free %s locked %s, want free %s locked %s", asset, b.Free, b.Locked, free, locked)
	}
}

func assertNoNegativeBalances(t *testing.T, state PaperAccountState) {
	t.Helper()
	for asset, b := range state.Balances {
		if b.Free.IsNegative() || b.Locked.IsNegative() {
			t.Errorf("%s balance is negative: free %s locked %s", asset, b.Free, b.Locked)
		}
	}
}

// Spec: two orders each affordable alone but not together, submitted at once, cannot both be
// accepted. Each lock is 90*66*1.001 = 5945.94 USDT against 10000.
func TestPaperStore_ConcurrentPlacementsCannotOverspend(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))

	for round := range 5 {
		user := newPaperUser(t, s)

		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				<-start
				_, errs[i] = s.PlaceOrder(t.Context(), user, limitBuy("90", "66"))
			})
		}
		close(start)
		wg.Wait()

		var ok, rejected int
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case errors.Is(err, papertrade.ErrInsufficientBalance):
				rejected++
			default:
				t.Fatalf("round %d: unexpected error %v", round, err)
			}
		}
		if ok != 1 || rejected != 1 {
			t.Fatalf("round %d: %d accepted, %d rejected; want exactly one of each", round, ok, rejected)
		}
		wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "4054.06", "5945.94")
	}
}

// Spec: a worker fill racing a user cancel on the same order has exactly one outcome, and the
// books stay balanced whichever wins.
func TestPaperStore_FillRacingCancelHasOneOutcome(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	const rounds = 40
	var fills int
	for round := range rounds {
		placed, err := s.PlaceOrder(ctx, user, limitBuy("90", "1"))
		if err != nil {
			t.Fatalf("round %d: place: %v", round, err)
		}
		id := placed.Order.ID

		var (
			fill      *PaperFill
			fillErr   error
			cancelErr error
			wg        sync.WaitGroup
		)
		// FillOrder does one unlocked read before it reaches the lock, so released together
		// the cancel nearly always wins. Staggering one side by a varying sub-millisecond
		// head start, alternating which, makes both outcomes and the near-ties between them
		// actually occur.
		fillDelay, cancelDelay := time.Duration(0), time.Duration(round%4)*250*time.Microsecond
		if round%2 == 0 {
			fillDelay, cancelDelay = cancelDelay, fillDelay
		}
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			time.Sleep(fillDelay)
			_, fill, fillErr = s.FillOrder(ctx, id, sample("89.99", 2000), paperTestFees)
		})
		wg.Go(func() {
			<-start
			time.Sleep(cancelDelay)
			_, cancelErr = s.CancelOrder(ctx, user, id, "USER")
		})
		close(start)
		wg.Wait()

		if fillErr != nil {
			t.Fatalf("round %d: fill error: %v", round, fillErr)
		}
		filled := fill != nil
		canceled := cancelErr == nil
		if filled == canceled {
			t.Fatalf("round %d: filled=%v canceled=%v (cancel err %v); want exactly one", round, filled, canceled, cancelErr)
		}
		if filled {
			fills++
			if !errors.Is(cancelErr, papertrade.ErrOrderNotOpen) {
				t.Fatalf("round %d: losing cancel error = %v, want ErrOrderNotOpen", round, cancelErr)
			}
		}
	}

	// Each maker fill costs 90 + 0.09 fee; every cancel returns its 90.09 lock in full.
	state := mustState(t, s, user)
	assertNoNegativeBalances(t, state)
	spent := dec("90.09").Mul(decimal.NewFromInt(int64(fills)))
	wantBalance(t, state, papertrade.QuoteAsset, paperStarting.Sub(spent).String(), "0")
	if state.OpenOrderCount != 0 {
		t.Errorf("open orders = %d, want 0", state.OpenOrderCount)
	}
	if fills > 0 {
		wantBalance(t, state, paperTestBase, decimal.NewFromInt(int64(fills)).String(), "0")
		// FillOrder derives the base asset from the symbol; the position must land under it.
		if pos, ok := state.Positions[paperTestBase]; !ok || !pos.AvgCost.Equal(dec("90.09")) {
			t.Errorf("position %s = %+v (present %v), want avg cost 90.09", paperTestBase, pos, ok)
		}
	}
	t.Logf("%d of %d rounds filled", fills, rounds)
	if fills == 0 || fills == rounds {
		t.Errorf("only one outcome ever won (%d of %d filled); the race was not exercised", fills, rounds)
	}
}

// Spec: resending a placement with the same clientOrderId returns the original and moves
// balances once, including when the two submissions race.
func TestPaperStore_DuplicateClientOrderID(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	p := market(papertrade.SideBuy, "1", "100", paperTestFees)
	p.ClientOrderID = "retry-1"
	first, err := s.PlaceOrder(ctx, user, p)
	if err != nil {
		t.Fatalf("first place: %v", err)
	}
	if !first.Created || first.Fill == nil || first.Order.Status != papertrade.StatusFilled {
		t.Fatalf("first = %+v, want a created, filled order", first)
	}
	afterFirst := mustState(t, s, user)

	// A replay answers before validation, so even a now-invalid body gets the original back.
	p.Request.Quantity = dec("0.0001")
	second, err := s.PlaceOrder(ctx, user, p)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if second.Created || second.Order.ID != first.Order.ID {
		t.Fatalf("replay = %+v, want the original order with Created=false", second)
	}
	if second.Fill == nil || second.Fill.ID != first.Fill.ID {
		t.Fatalf("replay fill = %+v, want the original fill %v", second.Fill, first.Fill.ID)
	}
	afterReplay := mustState(t, s, user)
	for _, asset := range []string{papertrade.QuoteAsset, paperTestBase} {
		before, after := afterFirst.Balances.Get(asset), afterReplay.Balances.Get(asset)
		if !before.Free.Equal(after.Free) || !before.Locked.Equal(after.Locked) {
			t.Errorf("%s changed on replay: %+v -> %+v", asset, before, after)
		}
	}

	// Racing duplicates of a resting order: one creates, the other replays the same row.
	rest := limitBuy("90", "1")
	rest.ClientOrderID = "retry-2"
	start := make(chan struct{})
	results := make([]PlaceResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i], errs[i] = s.PlaceOrder(ctx, user, rest)
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("racing duplicate %d: %v", i, err)
		}
	}
	if results[0].Order.ID != results[1].Order.ID || results[0].Created == results[1].Created {
		t.Fatalf("racing duplicates = %+v / %+v, want one created and one replay of the same order", results[0], results[1])
	}
	if got := mustState(t, s, user).Balances.Get(papertrade.QuoteAsset).Locked; !got.Equal(dec("90.09")) {
		t.Errorf("locked USDT = %s, want one lock of 90.09", got)
	}
}

// Spec: a reset restores 10000 USDT and hides every pre-reset order, fill, activity entry and
// equity snapshot from the reads.
func TestPaperStore_ResetHidesOldEpoch(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	if _, err := s.PlaceOrder(ctx, user, market(papertrade.SideBuy, "2", "100", paperTestFees)); err != nil {
		t.Fatalf("market buy: %v", err)
	}
	resting := limitBuy("90", "1")
	resting.ClientOrderID = "before-reset"
	open, err := s.PlaceOrder(ctx, user, resting)
	if err != nil {
		t.Fatalf("limit buy: %v", err)
	}
	before := mustState(t, s, user)
	snapAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := s.InsertEquitySnapshot(ctx, before.Account.ID, before.Account.Epoch, snapAt, dec("10000")); err != nil {
		t.Fatalf("insert pre-reset snapshot: %v", err)
	}

	state, err := s.ResetAccount(ctx, user, paperStarting)
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if state.Account.Epoch != before.Account.Epoch+1 {
		t.Errorf("epoch = %d, want %d", state.Account.Epoch, before.Account.Epoch+1)
	}
	if len(state.Balances) != 1 {
		t.Errorf("balances = %v, want only USDT", state.Balances)
	}
	wantBalance(t, state, papertrade.QuoteAsset, "10000", "0")
	if len(state.Positions) != 0 || state.OpenOrderCount != 0 {
		t.Errorf("positions = %v, open = %d; want none", state.Positions, state.OpenOrderCount)
	}

	orders, _, err := s.ListOrders(ctx, user, false, "", 50)
	if err != nil || len(orders) != 0 {
		t.Errorf("orders after reset = %v (err %v), want none", orders, err)
	}
	fills, _, err := s.ListFills(ctx, user, "", 50)
	if err != nil || len(fills) != 0 {
		t.Errorf("fills after reset = %v (err %v), want none", fills, err)
	}
	feed, _, err := s.ListActivity(ctx, user, 0, 50)
	if err != nil {
		t.Fatalf("activity after reset: %v", err)
	}
	if len(feed) != 1 || feed[0].Type != PaperActivityAccountReset || feed[0].Order != nil {
		t.Errorf("activity after reset = %+v, want one ACCOUNT_RESET entry", feed)
	}
	snaps, err := s.EquityRange(ctx, user, snapAt.Add(-time.Minute), time.Now().Add(time.Minute))
	if err != nil || len(snaps) != 0 {
		t.Errorf("equity after reset = %v (err %v), want the pre-reset snapshot hidden", snaps, err)
	}

	// The cancelled pre-reset order is gone for the user and inert for the worker.
	if _, err := s.CancelOrder(ctx, user, open.Order.ID, "USER"); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("cancel pre-reset order error = %v, want ErrPaperOrderNotFound", err)
	}
	order, fill, err := s.FillOrder(ctx, open.Order.ID, sample("80", 5000), paperTestFees)
	if err != nil || fill != nil || order.Status != papertrade.StatusCanceled {
		t.Errorf("fill pre-reset order = %+v, %v, %v; want the canceled order and no fill", order, fill, err)
	}
	if order.CancelReason == nil || *order.CancelReason != PaperCancelReasonReset {
		t.Errorf("cancel reason = %v, want %s", order.CancelReason, PaperCancelReasonReset)
	}

	// A pre-reset clientOrderId cannot be replayed into the new epoch.
	if _, err := s.PlaceOrder(ctx, user, resting); !errors.Is(err, papertrade.ErrInvalidOrder) {
		t.Errorf("reuse of pre-reset clientOrderId error = %v, want ErrInvalidOrder", err)
	}
}

// Spec: polling the feed with the returned cursor yields every entry exactly once, in order.
func TestPaperStore_ActivityCursor(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	a, err := s.PlaceOrder(ctx, user, limitBuy("90", "1"))
	if err != nil {
		t.Fatalf("place A: %v", err)
	}
	b, err := s.PlaceOrder(ctx, user, market(papertrade.SideBuy, "1", "100", paperTestFees))
	if err != nil {
		t.Fatalf("place B: %v", err)
	}
	if _, fill, err := s.FillOrder(ctx, a.Order.ID, sample("89.5", 2000), paperTestFees); err != nil || fill == nil {
		t.Fatalf("fill A: fill %v, err %v", fill, err)
	}
	c, err := s.PlaceOrder(ctx, user, limitBuy("80", "1"))
	if err != nil {
		t.Fatalf("place C: %v", err)
	}
	if _, err := s.CancelOrder(ctx, user, c.Order.ID, "USER"); err != nil {
		t.Fatalf("cancel C: %v", err)
	}

	want := []struct {
		kind  string
		order uuid.UUID
	}{
		{PaperActivityOrderCreated, a.Order.ID},
		{PaperActivityOrderCreated, b.Order.ID},
		{PaperActivityOrderFilled, b.Order.ID},
		{PaperActivityOrderFilled, a.Order.ID},
		{PaperActivityOrderCreated, c.Order.ID},
		{PaperActivityOrderCanceled, c.Order.ID},
	}

	var got []PaperActivity
	cursor := int64(0)
	for range 10 {
		page, next, err := s.ListActivity(ctx, user, cursor, 2)
		if err != nil {
			t.Fatalf("list activity after %d: %v", cursor, err)
		}
		if len(page) == 0 {
			if next != cursor {
				t.Errorf("empty page moved the cursor %d -> %d", cursor, next)
			}
			break
		}
		got = append(got, page...)
		cursor = next
	}

	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(got), len(want), got)
	}
	for i, entry := range got {
		if i > 0 && entry.Seq <= got[i-1].Seq {
			t.Errorf("entry %d seq %d not after %d", i, entry.Seq, got[i-1].Seq)
		}
		if entry.Type != want[i].kind || entry.Order == nil || entry.Order.ID != want[i].order {
			t.Errorf("entry %d = %s %+v, want %s on %v", i, entry.Type, entry.Order, want[i].kind, want[i].order)
		}
		isFill := entry.Type == PaperActivityOrderFilled
		if isFill != (entry.Fill != nil) || (isFill && entry.Fill.OrderID != entry.Order.ID) {
			t.Errorf("entry %d fill = %+v, want a fill of its order only on ORDER_FILLED", i, entry.Fill)
		}
	}
	if cursor != got[len(got)-1].Seq {
		t.Errorf("final cursor = %d, want last seq %d", cursor, got[len(got)-1].Seq)
	}

	// The worker fill landed under the base asset derived from the order's symbol.
	if pos, ok := mustState(t, s, user).Positions[paperTestBase]; !ok || !pos.AvgCost.IsPositive() {
		t.Errorf("position %s = %+v (present %v), want a cost basis", paperTestBase, pos, ok)
	}
}

// The cursor's gap-free promise under concurrent writers: a poller running alongside many
// placements must end up with exactly the entries a final full read returns.
func TestPaperStore_ActivityFeedConcurrentWritersNoGaps(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	const writers = 16
	done := make(chan struct{})
	var seen []int64
	var pollErr error
	var pollWG sync.WaitGroup
	pollWG.Go(func() {
		cursor := int64(0)
		finished := false
		for {
			page, next, err := s.ListActivity(ctx, user, cursor, 3)
			if err != nil {
				pollErr = err
				return
			}
			for _, e := range page {
				seen = append(seen, e.Seq)
			}
			cursor = next
			if len(page) == 0 && finished {
				return
			}
			select {
			case <-done:
				finished = true
			default:
			}
		}
	})

	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			// Distinct prices keep every order a resting limit, so each write is one entry.
			price := decimal.NewFromInt(int64(50 + i)).String()
			if _, err := s.PlaceOrder(ctx, user, limitBuy(price, "1")); err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	close(done)
	pollWG.Wait()
	if pollErr != nil {
		t.Fatalf("poller: %v", pollErr)
	}

	all, _, err := s.ListActivity(ctx, user, 0, 200)
	if err != nil {
		t.Fatalf("full read: %v", err)
	}
	if len(all) != writers || len(seen) != len(all) {
		t.Fatalf("poller saw %d entries, full read has %d, want %d", len(seen), len(all), writers)
	}
	for i := range all {
		if seen[i] != all[i].Seq {
			t.Fatalf("poller entry %d seq %d, full read has %d", i, seen[i], all[i].Seq)
		}
	}
}

// Spec: user A cannot see or cancel user B's order.
func TestPaperStore_OtherUsersOrderIsNotFound(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	owner := newPaperUser(t, s)
	other := newPaperUser(t, s)
	ctx := t.Context()

	placed, err := s.PlaceOrder(ctx, owner, limitBuy("90", "1"))
	if err != nil {
		t.Fatalf("place: %v", err)
	}
	if _, err := s.CancelOrder(ctx, other, placed.Order.ID, "USER"); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("cross-account cancel error = %v, want ErrPaperOrderNotFound", err)
	}
	if _, err := s.CancelOrder(ctx, other, uuid.New(), "USER"); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("unknown order cancel error = %v, want ErrPaperOrderNotFound", err)
	}
	if _, err := s.CancelOrder(ctx, "test-paper-nobody-"+uuid.NewString(), placed.Order.ID, "USER"); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("cancel by owner without an account error = %v, want ErrPaperOrderNotFound", err)
	}

	orders, _, err := s.ListOrders(ctx, owner, true, "", 10)
	if err != nil || len(orders) != 1 || orders[0].Status != papertrade.StatusNew {
		t.Errorf("owner's open orders = %+v (err %v), want the order still NEW", orders, err)
	}
	if orders, _, err := s.ListOrders(ctx, other, false, "", 10); err != nil || len(orders) != 0 {
		t.Errorf("other user's orders = %+v (err %v), want none", orders, err)
	}
	if feed, _, err := s.ListActivity(ctx, other, 0, 10); err != nil || len(feed) != 0 {
		t.Errorf("other user's activity = %+v (err %v), want none", feed, err)
	}
}

// Spec: buy 1 at 100, buy 1 at 200, sell 1 at 180, fees ignored → average cost 150 throughout,
// realized PnL 30, one unit left.
func TestPaperStore_AverageCostScenario(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	for _, step := range []struct {
		side papertrade.Side
		ref  string
	}{
		{papertrade.SideBuy, "100"},
		{papertrade.SideBuy, "200"},
	} {
		if _, err := s.PlaceOrder(ctx, user, market(step.side, "1", step.ref, paperZeroFees)); err != nil {
			t.Fatalf("%s at %s: %v", step.side, step.ref, err)
		}
	}
	state := mustState(t, s, user)
	wantBalance(t, state, paperTestBase, "2", "0")
	if pos := state.Positions[paperTestBase]; !pos.AvgCost.Equal(dec("150")) || !pos.RealizedPnL.IsZero() {
		t.Errorf("after buys position = %+v, want avg 150 and no realized PnL", pos)
	}

	if _, err := s.PlaceOrder(ctx, user, market(papertrade.SideSell, "1", "180", paperZeroFees)); err != nil {
		t.Fatalf("sell at 180: %v", err)
	}
	state = mustState(t, s, user)
	wantBalance(t, state, paperTestBase, "1", "0")
	wantBalance(t, state, papertrade.QuoteAsset, "9880", "0")
	if pos := state.Positions[paperTestBase]; !pos.AvgCost.Equal(dec("150")) || !pos.RealizedPnL.Equal(dec("30")) {
		t.Errorf("after sell position = %+v, want avg 150 and realized PnL 30", pos)
	}
}

// Placement bookkeeping the scenarios above lean on: the stored lock is the engine's, the cap
// is enforced, cancel releases exactly the lock, and the fill is the engine's plan verbatim.
func TestPaperStore_PlacementBookkeeping(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	capped := limitBuy("90", "1")
	capped.MaxOpenOrders = 2
	var ids []uuid.UUID
	for range 2 {
		res, err := s.PlaceOrder(ctx, user, capped)
		if err != nil {
			t.Fatalf("place: %v", err)
		}
		if res.Order.LockedAsset != papertrade.QuoteAsset || !res.Order.LockedAmount.Equal(dec("90.09")) {
			t.Errorf("stored lock = %s %s, want USDT 90.09", res.Order.LockedAmount, res.Order.LockedAsset)
		}
		ids = append(ids, res.Order.ID)
	}
	if _, err := s.PlaceOrder(ctx, user, capped); !errors.Is(err, papertrade.ErrTooManyOpenOrders) {
		t.Errorf("third order error = %v, want ErrTooManyOpenOrders", err)
	}

	canceled, err := s.CancelOrder(ctx, user, ids[0], "USER")
	if err != nil || canceled.Status != papertrade.StatusCanceled {
		t.Fatalf("cancel = %+v, %v", canceled, err)
	}
	if _, err := s.CancelOrder(ctx, user, ids[0], "USER"); !errors.Is(err, papertrade.ErrOrderNotOpen) {
		t.Errorf("second cancel error = %v, want ErrOrderNotOpen", err)
	}
	wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "9909.91", "90.09")

	// System cancel: open order → canceled; already-canceled → false, no error.
	if _, ok, err := s.CancelOrderSystem(ctx, ids[1], "SYMBOL_UNAVAILABLE"); err != nil || !ok {
		t.Errorf("system cancel = %v, %v; want canceled", ok, err)
	}
	if _, ok, err := s.CancelOrderSystem(ctx, ids[1], "SYMBOL_UNAVAILABLE"); err != nil || ok {
		t.Errorf("repeat system cancel = %v, %v; want not open, no error", ok, err)
	}
	if _, _, err := s.CancelOrderSystem(ctx, uuid.New(), "SYMBOL_UNAVAILABLE"); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("system cancel of unknown order error = %v, want ErrPaperOrderNotFound", err)
	}
	wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "10000", "0")

	// Market buy at ref 100 with 5 bps slippage fills at 100.05 with a 0.1% taker fee.
	res, err := s.PlaceOrder(ctx, user, market(papertrade.SideBuy, "1", "100", paperTestFees))
	if err != nil {
		t.Fatalf("market buy: %v", err)
	}
	f := res.Fill
	if f == nil || !f.Price.Equal(dec("100.05")) || !f.Fee.Equal(dec("0.10005")) ||
		f.Liquidity != papertrade.LiquidityTaker || !f.ReferencePrice.Equal(dec("100")) || f.ReferenceTime != 1000 {
		t.Errorf("market fill = %+v, want 100.05 taker with fee 0.10005 from reference 100@1000", f)
	}

	// A sample older than the order's accepted price time never fills it.
	stale, err := s.PlaceOrder(ctx, user, limitBuy("90", "1"))
	if err != nil {
		t.Fatalf("place: %v", err)
	}
	if order, fill, err := s.FillOrder(ctx, stale.Order.ID, sample("10", 1000), paperTestFees); err != nil || fill != nil || order.Status != papertrade.StatusNew {
		t.Errorf("fill with an old sample = %+v, %v, %v; want the order untouched", order, fill, err)
	}
	open, err := s.ListOpenOrdersForSymbols(ctx, []string{paperTestSymbol})
	if err != nil {
		t.Fatalf("list open orders for symbols: %v", err)
	}
	found := false
	for _, ref := range open {
		found = found || ref.OrderID == stale.Order.ID && ref.Price.Equal(dec("90")) && ref.AcceptedPriceTime == 1000
	}
	if !found {
		t.Errorf("open orders for %s do not include %v", paperTestSymbol, stale.Order.ID)
	}
}

// Order and fill lists page newest first without repeating or skipping a row.
func TestPaperStore_ListPagination(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	const n = 5
	var placed []uuid.UUID
	for range n {
		res, err := s.PlaceOrder(ctx, user, market(papertrade.SideBuy, "0.1", "100", paperTestFees))
		if err != nil {
			t.Fatalf("place: %v", err)
		}
		placed = append(placed, res.Order.ID)
	}

	var orders []PaperOrder
	cursor := ""
	for {
		page, next, err := s.ListOrders(ctx, user, false, cursor, 2)
		if err != nil {
			t.Fatalf("list orders: %v", err)
		}
		orders = append(orders, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(orders) != n {
		t.Fatalf("paged %d orders, want %d", len(orders), n)
	}
	for i := range orders {
		if want := placed[n-1-i]; orders[i].ID != want {
			t.Errorf("order %d = %v, want %v (newest first)", i, orders[i].ID, want)
		}
	}

	var fills []PaperFill
	cursor = ""
	for {
		page, next, err := s.ListFills(ctx, user, cursor, 3)
		if err != nil {
			t.Fatalf("list fills: %v", err)
		}
		fills = append(fills, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(fills) != n || fills[0].OrderID != placed[n-1] || fills[0].Symbol != paperTestSymbol {
		t.Errorf("fills = %d (first %+v), want %d newest first", len(fills), fills[0], n)
	}

	if _, _, err := s.ListOrders(ctx, user, false, "garbage", 2); !errors.Is(err, ErrInvalidPaperCursor) {
		t.Errorf("garbage cursor error = %v, want ErrInvalidPaperCursor", err)
	}
	fillsCursor := encodePaperCursor(cursorKindFills, time.Now(), uuid.New())
	if _, _, err := s.ListOrders(ctx, user, false, fillsCursor, 2); !errors.Is(err, ErrInvalidPaperCursor) {
		t.Errorf("fills cursor on orders error = %v, want ErrInvalidPaperCursor", err)
	}
}

// The equity job's paging read and snapshot write, and the retention prune.
func TestPaperStore_EquityJobAndPrune(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	if _, err := s.PlaceOrder(ctx, user, market(papertrade.SideBuy, "1", "100", paperTestFees)); err != nil {
		t.Fatalf("market buy: %v", err)
	}
	if _, err := s.PlaceOrder(ctx, user, limitBuy("90", "1")); err != nil {
		t.Fatalf("limit buy: %v", err)
	}
	acct := mustState(t, s, user).Account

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
		t.Fatalf("account %v not among active accounts", acct.ID)
	}
	if mine.Epoch != acct.Epoch || !mine.Balances.Get(paperTestBase).Free.Equal(dec("1")) {
		t.Errorf("active entry = %+v, want epoch %d holding 1 %s", mine, acct.Epoch, paperTestBase)
	}

	now := time.Now().Truncate(time.Second)
	for range 2 { // the second write is a silent no-op
		if err := s.InsertEquitySnapshot(ctx, acct.ID, acct.Epoch, now, dec("10001.5")); err != nil {
			t.Fatalf("insert snapshot: %v", err)
		}
	}
	points, err := s.EquityRange(ctx, user, now.Add(-time.Minute), now.Add(time.Minute))
	if err != nil || len(points) != 1 || !points[0].Equity.Equal(dec("10001.5")) {
		t.Fatalf("equity range = %+v (err %v), want one 10001.5 point", points, err)
	}

	// Reset, then backdate the old epoch so a cutoff in 2002 can only reach this account's
	// rows (nothing real in the dev database predates it).
	if _, err := s.ResetAccount(ctx, user, paperStarting); err != nil {
		t.Fatalf("reset: %v", err)
	}
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	id := pgUUID(acct.ID)
	for _, q := range []string{
		`UPDATE paper_activity SET created_at = $2 WHERE account_id = $1 AND epoch = $3`,
		`UPDATE paper_fills SET filled_at = $2 WHERE account_id = $1 AND epoch = $3`,
		`UPDATE paper_orders SET updated_at = $2 WHERE account_id = $1 AND epoch = $3`,
	} {
		if _, err := s.db.Pool.Exec(ctx, q, id, old, acct.Epoch); err != nil {
			t.Fatalf("backdate: %v", err)
		}
	}
	if err := s.InsertEquitySnapshot(ctx, acct.ID, acct.Epoch, old, dec("1")); err != nil {
		t.Fatalf("insert old snapshot: %v", err)
	}

	// Old epoch: 3 activity entries (2 created, 1 filled), 1 fill, 2 orders, plus 1 snapshot.
	pruned, err := s.Prune(ctx, time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if pruned < 7 {
		t.Errorf("pruned %d rows, want at least 7", pruned)
	}
	var left int
	if err := s.db.Pool.QueryRow(ctx, `
		SELECT (SELECT COUNT(*) FROM paper_orders WHERE account_id = $1)
		     + (SELECT COUNT(*) FROM paper_fills WHERE account_id = $1)
		     + (SELECT COUNT(*) FROM paper_activity WHERE account_id = $1 AND epoch = $2)
		     + (SELECT COUNT(*) FROM paper_equity_snapshots WHERE account_id = $1 AND taken_at < '2002-01-01')`,
		id, acct.Epoch).Scan(&left); err != nil {
		t.Fatalf("count leftovers: %v", err)
	}
	if left != 0 {
		t.Errorf("%d old-epoch rows survived the prune", left)
	}
	feed, _, err := s.ListActivity(ctx, user, 0, 10)
	if err != nil || len(feed) != 1 || feed[0].Type != PaperActivityAccountReset {
		t.Errorf("current feed after prune = %+v (err %v), want the ACCOUNT_RESET entry kept", feed, err)
	}
}

// FindPlacedOrder lets the handler answer a retry before the symbol and price checks. It
// must find a current-epoch order with its fill, report an unused id as not found, and reject
// an id that was used only before the last reset.
func TestPaperStore_FindPlacedOrder(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	if _, found, err := s.FindPlacedOrder(ctx, "test-paper-nobody-"+uuid.NewString(), "x"); err != nil || found {
		t.Fatalf("FindPlacedOrder(no account) = found %v err %v, want not found and no error", found, err)
	}
	if _, found, err := s.FindPlacedOrder(ctx, user, "unused"); err != nil || found {
		t.Fatalf("FindPlacedOrder(unused id) = found %v err %v, want not found and no error", found, err)
	}

	p := market(papertrade.SideBuy, "1", "100", paperTestFees)
	p.ClientOrderID = "find-1"
	placed, err := s.PlaceOrder(ctx, user, p)
	if err != nil {
		t.Fatalf("place: %v", err)
	}

	got, found, err := s.FindPlacedOrder(ctx, user, "find-1")
	if err != nil || !found {
		t.Fatalf("FindPlacedOrder(find-1) = found %v err %v, want the placed order", found, err)
	}
	if got.Order.ID != placed.Order.ID || got.Fill == nil || got.Fill.ID != placed.Fill.ID || got.Created {
		t.Fatalf("FindPlacedOrder = %+v, want order %v with fill %v and Created=false", got, placed.Order.ID, placed.Fill.ID)
	}

	if _, err := s.ResetAccount(ctx, user, paperStarting); err != nil {
		t.Fatalf("reset: %v", err)
	}
	_, found, err = s.FindPlacedOrder(ctx, user, "find-1")
	if !errors.Is(err, papertrade.ErrInvalidOrder) || found {
		t.Fatalf("FindPlacedOrder(pre-reset id) = found %v err %v, want PAPER_INVALID_ORDER", found, err)
	}
}

// Until the deposit path exists, a top-up is simulated with SQL. What is under test here is
// that net_deposits reaches the account and every equity point, that each point's PnL takes
// it out, and that a reset zeroes it.
func TestPaperStore_NetDepositsAndEquityPnL(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	acct := mustState(t, s, user).Account

	if _, err := s.db.Pool.Exec(ctx, `
		UPDATE paper_accounts SET net_deposits = 5000 WHERE id = $1`, pgUUID(acct.ID)); err != nil {
		t.Fatalf("simulate deposit: %v", err)
	}
	if got := mustState(t, s, user).Account.NetDeposits; !got.Equal(dec("5000")) {
		t.Errorf("net deposits = %s, want 5000", got)
	}

	// Two snapshots straddling the deposit, market unchanged: equity jumps, PnL does not.
	t0 := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	t1 := t0.Add(time.Hour)
	for _, snap := range []struct {
		at               time.Time
		equity, deposits string
	}{{t0, "10012.5", "0"}, {t1, "15012.5", "5000"}} {
		if _, err := s.db.Pool.Exec(ctx, `
			INSERT INTO paper_equity_snapshots (account_id, epoch, taken_at, equity, net_deposits)
			VALUES ($1, $2, $3, $4, $5)`,
			pgUUID(acct.ID), acct.Epoch, snap.at, dec(snap.equity), dec(snap.deposits)); err != nil {
			t.Fatalf("insert snapshot: %v", err)
		}
	}
	points, err := s.EquityRange(ctx, user, t0.Add(-time.Minute), t1.Add(time.Minute))
	if err != nil || len(points) != 2 {
		t.Fatalf("equity range = %v, %v; want two points", points, err)
	}
	for i, want := range []struct{ deposits, pnl string }{{"0", "12.5"}, {"5000", "12.5"}} {
		if !points[i].NetDeposits.Equal(dec(want.deposits)) || !points[i].PnL.Equal(dec(want.pnl)) {
			t.Errorf("point %d net deposits/pnl = %s/%s, want %s/%s",
				i, points[i].NetDeposits, points[i].PnL, want.deposits, want.pnl)
		}
	}

	state, err := s.ResetAccount(ctx, user, paperStarting)
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if !state.Account.NetDeposits.IsZero() || !mustState(t, s, user).Account.NetDeposits.IsZero() {
		t.Errorf("net deposits after reset = %s, want 0", state.Account.NetDeposits)
	}
}

// The trigger columns written at insert come back on every order read.
func TestPaperStore_OrderTriggerColumnsRoundTrip(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	acct := mustState(t, s, user).Account

	delta, trailingTime, extremeTime := int32(150), int64(1_700_000_000_000), int64(1_700_000_001_000)
	if _, err := s.queries.InsertPaperOrder(ctx, dbgen.InsertPaperOrderParams{
		AccountID: pgUUID(acct.ID), Epoch: acct.Epoch, ClientOrderID: "trail-1",
		Symbol: paperTestSymbol, Side: string(papertrade.SideSell), Type: "STOP_LOSS_LIMIT",
		Price: decimal.NullDecimal{Decimal: dec("95"), Valid: true}, Quantity: dec("1"),
		Status: string(papertrade.StatusCanceled), LockedAmount: decimal.Zero, AcceptedPriceTime: 1000,
		TrailingDelta: &delta, TrailingTime: &trailingTime,
		TrailingExtreme:     decimal.NullDecimal{Decimal: dec("101.25"), Valid: true},
		TrailingExtremeTime: &extremeTime,
	}); err != nil {
		t.Fatalf("insert trailing order: %v", err)
	}

	orders, _, err := s.ListOrders(ctx, user, false, "", 10)
	if err != nil || len(orders) != 1 {
		t.Fatalf("list orders = %v, %v; want one", orders, err)
	}
	o := orders[0]
	if o.Type != "STOP_LOSS_LIMIT" || o.StopPrice.Valid || o.WorkingTime != nil || o.OrderListID != nil {
		t.Errorf("order = %+v, want an untriggered standalone trailing stop", o)
	}
	if o.TrailingDelta == nil || *o.TrailingDelta != delta ||
		o.TrailingTime == nil || *o.TrailingTime != trailingTime ||
		!o.TrailingExtreme.Valid || !o.TrailingExtreme.Decimal.Equal(dec("101.25")) ||
		o.TrailingExtremeTime == nil || *o.TrailingExtremeTime != extremeTime {
		t.Errorf("trailing state did not round-trip: %+v", o)
	}
}
