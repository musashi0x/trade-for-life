//go:build integration

package store

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// These run against the docker-compose Postgres, like the spot paper tests, on unique owners
// removed on cleanup. The futures symbol is a test-only row with no stored brackets, so the
// conservative fallback table applies (20x at most).
//
//	cd apps/api && go test -race -tags=integration -run TestPaperFutures ./internal/store/...

const futuresTestSymbol = "ZZFUTURESUSDT"

var futuresTestFees = paperfutures.FeeSchedule{Maker: decimal.Zero, Taker: decimal.Zero}

func newFuturesStore(t *testing.T) *PaperFuturesStore {
	t.Helper()
	db := openPaperTestDB(t)
	s := NewPaperFuturesStore(db)
	valid := func(v string) decimal.NullDecimal { return decimal.NullDecimal{Decimal: dec(v), Valid: true} }
	if err := s.queries.UpsertFuturesSymbol(t.Context(), dbgen.UpsertFuturesSymbolParams{
		Symbol: futuresTestSymbol, BaseAsset: "ZZFUTURES", QuoteAsset: "USDT", Eligible: true,
		TickSize: valid("0.1"), MinPrice: valid("0.1"), MaxPrice: valid("10000000"),
		StepSize: valid("0.001"), MinQty: valid("0.001"), MaxQty: valid("1000"),
		MarketStepSize: valid("0.001"), MarketMinQty: valid("0.001"), MarketMaxQty: valid("1000"),
		MinNotional: valid("5"),
	}); err != nil {
		t.Fatalf("upsert test futures symbol: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM futures_symbols WHERE symbol = $1`, futuresTestSymbol)
	})
	return s
}

func newFuturesUser(t *testing.T, s *PaperFuturesStore) string {
	t.Helper()
	user := newPaperUser(t, s.paper)
	if err := s.EnsureWallet(t.Context(), user, paperStarting); err != nil {
		t.Fatalf("ensure wallet: %v", err)
	}
	return user
}

func fund(t *testing.T, s *PaperFuturesStore, user, amount string) {
	t.Helper()
	if _, err := s.Transfer(t.Context(), user, TransferParams{Direction: TransferSpotToFutures, Amount: dec(amount)}); err != nil {
		t.Fatalf("fund futures wallet: %v", err)
	}
}

func fsample(price string, eventTime int64) paperfutures.PriceSample {
	return paperfutures.PriceSample{Price: dec(price), EventTime: eventTime}
}

func marketOrder(side paperfutures.Side, qty, last string, at int64) FuturesPlaceParams {
	return FuturesPlaceParams{
		Request: paperfutures.OrderRequest{Symbol: futuresTestSymbol, Side: side, Type: paperfutures.TypeMarket, Quantity: dec(qty)},
		Fees:    futuresTestFees, Last: fsample(last, at), Mark: fsample(last, at), DefaultLeverage: 10,
	}
}

func mustFuturesState(t *testing.T, s *PaperFuturesStore, user string) FuturesAccountState {
	t.Helper()
	state, err := s.State(t.Context(), user)
	if err != nil {
		t.Fatalf("futures state: %v", err)
	}
	return state
}

func TestPaperFutures_TransferRoundTripKeepsPnLAndCap(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	ctx := t.Context()

	res, err := s.Transfer(ctx, user, TransferParams{Direction: TransferSpotToFutures, Amount: dec("4000"), ClientRef: "t1"})
	if err != nil {
		t.Fatalf("transfer in: %v", err)
	}
	if !res.SpotFree.Equal(dec("6000")) || !res.FuturesBalance.Equal(dec("4000")) || !res.Created {
		t.Fatalf("transfer in = %+v", res)
	}
	replay, err := s.Transfer(ctx, user, TransferParams{Direction: TransferSpotToFutures, Amount: dec("4000"), ClientRef: "t1"})
	if err != nil || replay.Created || !replay.FuturesBalance.Equal(dec("4000")) {
		t.Fatalf("replay = %+v, %v; want the original and nothing moved", replay, err)
	}

	state := mustFuturesState(t, s, user)
	if !state.Wallet.NetTransfers.Equal(dec("4000")) || !state.Account.NetTransfers.Equal(dec("-4000")) {
		t.Errorf("net transfers: futures %s, spot %s", state.Wallet.NetTransfers, state.Account.NetTransfers)
	}
	spot := mustState(t, s.paper, user)
	equity := spot.Balances.Get(papertrade.QuoteAsset).Total()
	if pnl := papertrade.TotalPnL(equity, spot.Account.StartingBalance, spot.Account.NetDeposits, spot.Account.NetTransfers); !pnl.IsZero() {
		t.Errorf("spot PnL after a transfer out = %s, want 0", pnl)
	}

	if _, err := s.Transfer(ctx, user, TransferParams{Direction: TransferFuturesToSpot, Amount: dec("5000")}); !errors.Is(err, paperfutures.ErrTransferInsufficient) {
		t.Errorf("transfer out of more than is free = %v, want ErrTransferInsufficient", err)
	}
	if _, err := s.Transfer(ctx, user, TransferParams{Direction: TransferFuturesToSpot, Amount: dec("4000")}); err != nil {
		t.Fatalf("transfer back: %v", err)
	}
	spot = mustState(t, s.paper, user)
	if !spot.Account.NetDeposits.IsZero() || !spot.Account.NetTransfers.IsZero() || !spot.Balances.Get(papertrade.QuoteAsset).Free.Equal(dec("10000")) {
		t.Errorf("after a round trip: deposits %s, transfers %s, free %s", spot.Account.NetDeposits, spot.Account.NetTransfers, spot.Balances.Get(papertrade.QuoteAsset).Free)
	}
}

func TestPaperFutures_OpenAndCloseLong(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "1000")
	ctx := t.Context()

	open, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "0.1", "60000", 100))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if open.Position == nil || !open.Position.IsolatedMargin.Equal(dec("600")) || len(open.Fills) != 1 {
		t.Fatalf("open result = %+v", open)
	}
	if state := mustFuturesState(t, s, user); !state.Wallet.Balance.Equal(dec("400")) {
		t.Errorf("balance after open = %s, want 400", state.Wallet.Balance)
	}

	closed, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideSell, "0.1", "61000", 200))
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	if closed.Position == nil || closed.Position.ClosedAt == nil || !closed.Position.RealizedPnL.Equal(dec("100")) {
		t.Fatalf("close result position = %+v", closed.Position)
	}
	state := mustFuturesState(t, s, user)
	if !state.Wallet.Balance.Equal(dec("1100")) || len(state.Positions) != 0 {
		t.Errorf("after close: balance %s, %d open positions", state.Wallet.Balance, len(state.Positions))
	}

	income, _, err := s.ListIncome(ctx, user, FuturesListFilter{}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	var realized int
	for _, i := range income {
		if i.Type == FuturesIncomeRealizedPnL && i.Amount.Equal(dec("100")) {
			realized++
		}
	}
	if realized != 1 {
		t.Errorf("income has %d REALIZED_PNL entries of 100, want 1: %+v", realized, income)
	}
}

func TestPaperFutures_RestingLimitLocksAndCancelReleases(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "1000")
	ctx := t.Context()

	p := FuturesPlaceParams{
		Request:         paperfutures.OrderRequest{Symbol: futuresTestSymbol, Side: paperfutures.SideBuy, Type: paperfutures.TypeLimit, Quantity: dec("0.1"), Price: dec("59000")},
		Fees:            futuresTestFees,
		Last:            fsample("60000", 100),
		Mark:            fsample("60000", 100),
		DefaultLeverage: 10,
	}
	placed, err := s.PlaceOrder(ctx, user, p)
	if err != nil {
		t.Fatalf("place limit: %v", err)
	}
	if placed.Order.Status != FuturesStatusNew || !placed.Order.LockedAmount.Equal(dec("590")) {
		t.Fatalf("resting order = %+v", placed.Order)
	}
	if state := mustFuturesState(t, s, user); !state.Wallet.Balance.Equal(dec("410")) {
		t.Errorf("balance after lock = %s, want 410", state.Wallet.Balance)
	}

	// A touch does not fill; a trade-through does, at the limit.
	if res, err := s.FillLimit(ctx, placed.Order.ID, fsample("59000", 101), futuresTestFees); err != nil || res != nil {
		t.Fatalf("touch = %+v, %v; want no fill", res, err)
	}
	if res, err := s.FillLimit(ctx, placed.Order.ID, fsample("59000", 100), futuresTestFees); err != nil || res != nil {
		t.Fatalf("a sample no newer than acceptance = %+v, %v; want no fill", res, err)
	}

	canceled, err := s.CancelOrder(ctx, user, placed.Order.ID)
	if err != nil || canceled.Status != FuturesStatusCanceled {
		t.Fatalf("cancel = %+v, %v", canceled, err)
	}
	if state := mustFuturesState(t, s, user); !state.Wallet.Balance.Equal(dec("1000")) {
		t.Errorf("balance after cancel = %s, want 1000", state.Wallet.Balance)
	}
	if _, err := s.CancelOrder(ctx, user, placed.Order.ID); !errors.Is(err, paperfutures.ErrOrderNotOpen) {
		t.Errorf("second cancel = %v, want ErrOrderNotOpen", err)
	}
}

func TestPaperFutures_WorkerFillsRestingLimit(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "1000")
	ctx := t.Context()

	placed, err := s.PlaceOrder(ctx, user, FuturesPlaceParams{
		Request: paperfutures.OrderRequest{Symbol: futuresTestSymbol, Side: paperfutures.SideBuy, Type: paperfutures.TypeLimit, Quantity: dec("0.1"), Price: dec("59000")},
		Fees:    futuresTestFees, Last: fsample("60000", 100), Mark: fsample("60000", 100), DefaultLeverage: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.FillLimit(ctx, placed.Order.ID, fsample("58999.9", 101), futuresTestFees)
	if err != nil || res == nil || res.Position == nil {
		t.Fatalf("fill = %+v, %v", res, err)
	}
	if !res.Position.EntryPrice.Equal(dec("59000")) || res.Order.Status != FuturesStatusFilled {
		t.Errorf("filled at %s with status %s, want the 59000 limit and FILLED", res.Position.EntryPrice, res.Order.Status)
	}
	// 1000 − 590 lock + 590 released − 590 margin.
	if state := mustFuturesState(t, s, user); !state.Wallet.Balance.Equal(dec("410")) {
		t.Errorf("balance after fill = %s, want 410", state.Wallet.Balance)
	}
}

func TestPaperFutures_LiquidationRechecksStoredMargin(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "1000")
	ctx := t.Context()

	open, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "1", "100", 100))
	if err != nil {
		t.Fatal(err)
	}
	positionID := open.Position.ID // margin 10 at 10x; liquidates near 91.

	// The worker's view is stale: the user added margin since. The store must re-check.
	if _, err := s.AdjustMargin(ctx, user, AdjustMarginParams{Symbol: futuresTestSymbol, Amount: dec("50"), Add: true}); err != nil {
		t.Fatalf("add margin: %v", err)
	}
	if res, err := s.LiquidatePosition(ctx, positionID, fsample("90", 101)); err != nil || res != nil {
		t.Fatalf("liquidating a re-margined position = %+v, %v; want a no-op", res, err)
	}
	if res, err := s.LiquidatePosition(ctx, positionID, fsample("1", 100)); err != nil || res != nil {
		t.Fatalf("a mark no newer than opening = %+v, %v; want a no-op", res, err)
	}

	before := mustFuturesState(t, s, user).Wallet.Balance
	res, err := s.LiquidatePosition(ctx, positionID, fsample("30", 102))
	if err != nil || res == nil {
		t.Fatalf("liquidate = %+v, %v", res, err)
	}
	if !res.Position.RealizedPnL.Equal(dec("-60")) || res.Position.CloseReason == nil || *res.Position.CloseReason != FuturesCloseLiquidated {
		t.Errorf("liquidated position = %+v", res.Position)
	}
	if after := mustFuturesState(t, s, user).Wallet.Balance; !after.Equal(before) {
		t.Errorf("free balance moved from %s to %s on an isolated liquidation", before, after)
	}
	if res, err := s.LiquidatePosition(ctx, positionID, fsample("20", 103)); err != nil || res != nil {
		t.Errorf("liquidating twice = %+v, %v; want a no-op", res, err)
	}
}

func TestPaperFutures_FundingUsesSizeAtTAndIsIdempotent(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "10000")
	ctx := t.Context()

	// Funding times sit on whole hours (here a whole minute, the normalization unit), so T is
	// 60_000 and the position opens 30s before it.
	if _, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "1", "1000", 30_000)); err != nil {
		t.Fatal(err)
	}
	// One second after T the position doubles; funding for T must see size 1.
	if _, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "1", "1000", 61_000)); err != nil {
		t.Fatal(err)
	}
	// The history entry is stamped a millisecond after T; it must settle the same key.
	stats, err := s.SettleFunding(ctx, futuresTestSymbol, 60_001, dec("0.001"), dec("1000"))
	if err != nil || stats.Settled != 1 {
		t.Fatalf("settle = %+v, %v", stats, err)
	}
	state := mustFuturesState(t, s, user)
	// Two 1000-notional legs at 10x hold 200 margin; funding of 1 × 1000 × 0.001 takes 1.
	if len(state.Positions) != 1 || !state.Positions[0].IsolatedMargin.Equal(dec("199")) {
		t.Fatalf("margin after funding = %+v, want 199", state.Positions)
	}

	again, err := s.SettleFunding(ctx, futuresTestSymbol, 60_000, dec("0.001"), dec("1000"))
	if err != nil || again.Settled != 0 || again.Already != 1 {
		t.Fatalf("replay = %+v, %v; want already settled", again, err)
	}
	if m := mustFuturesState(t, s, user).Positions[0].IsolatedMargin; !m.Equal(dec("199")) {
		t.Errorf("margin after replay = %s, want 199", m)
	}
}

func TestPaperFutures_ResetClearsFuturesAndCannotMint(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	ctx := t.Context()

	fund(t, s, user, "10000")
	if _, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "0.1", "60000", 100)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.paper.ResetAccount(ctx, user, paperStarting); err != nil {
		t.Fatalf("reset: %v", err)
	}
	state := mustFuturesState(t, s, user)
	if !state.Wallet.Balance.IsZero() || !state.Wallet.NetTransfers.IsZero() || len(state.Positions) != 0 {
		t.Fatalf("after reset: wallet %+v, %d positions", state.Wallet, len(state.Positions))
	}

	fund(t, s, user, "10000")
	if _, err := s.Transfer(ctx, user, TransferParams{Direction: TransferSpotToFutures, Amount: dec("1")}); !errors.Is(err, paperfutures.ErrTransferInsufficient) {
		t.Errorf("a second 10000 after reset must not exist: %v", err)
	}
	if b := mustFuturesState(t, s, user).Wallet.Balance; !b.Equal(dec("10000")) {
		t.Errorf("futures balance = %s, want 10000, not 20000", b)
	}
}

func TestPaperFutures_ConcurrentTransferAndOrderCannotOverspend(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "1500")
	ctx := t.Context()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Go(func() {
		_, errs[0] = s.Transfer(ctx, user, TransferParams{Direction: TransferFuturesToSpot, Amount: dec("1000")})
	})
	wg.Go(func() {
		_, errs[1] = s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "0.1", "100000", 100)) // 1000 margin
	})
	wg.Wait()

	if errs[0] == nil && errs[1] == nil {
		t.Fatal("both the transfer and the order succeeded on 1500")
	}
	state := mustFuturesState(t, s, user)
	if state.Wallet.Balance.IsNegative() {
		t.Fatalf("negative balance %s", state.Wallet.Balance)
	}
	held := state.Wallet.Balance
	for _, p := range state.Positions {
		held = held.Add(p.IsolatedMargin)
	}
	spot := mustState(t, s.paper, user).Balances.Get(papertrade.QuoteAsset).Free
	if total := held.Add(spot); !total.Equal(paperStarting) {
		t.Errorf("money across both wallets = %s, want %s", total, paperStarting)
	}
}

func TestPaperFutures_ActivityFeedsSplitByMarket(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "1000")
	ctx := t.Context()
	if _, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "0.01", "60000", 100)); err != nil {
		t.Fatal(err)
	}

	spot, _, err := s.paper.ListActivity(ctx, user, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range spot {
		if e.Type != PaperActivityTransfer {
			t.Errorf("spot feed carries a %s entry", e.Type)
		}
	}
	if len(spot) != 1 {
		t.Errorf("spot feed has %d entries, want just the transfer", len(spot))
	}

	futures, next, err := s.ListActivity(ctx, user, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, e := range futures {
		kinds[e.Type]++
	}
	if kinds[PaperActivityTransfer] != 1 || kinds[PaperActivityOrderCreated] != 1 || kinds[PaperActivityOrderFilled] != 1 {
		t.Errorf("futures feed kinds = %v", kinds)
	}
	if rest, same, _ := s.ListActivity(ctx, user, next, 100); len(rest) != 0 || same != next {
		t.Errorf("polling at the cursor returned %d entries and cursor %d", len(rest), same)
	}
}

func TestPaperFutures_OtherUsersOrderIsNotFound(t *testing.T) {
	s := newFuturesStore(t)
	owner := newFuturesUser(t, s)
	other := newFuturesUser(t, s)
	fund(t, s, owner, "1000")
	placed, err := s.PlaceOrder(t.Context(), owner, FuturesPlaceParams{
		Request: paperfutures.OrderRequest{Symbol: futuresTestSymbol, Side: paperfutures.SideBuy, Type: paperfutures.TypeLimit, Quantity: dec("0.1"), Price: dec("59000")},
		Fees:    futuresTestFees, Last: fsample("60000", 100), Mark: fsample("60000", 100), DefaultLeverage: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelOrder(t.Context(), other, placed.Order.ID); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("cancelling another user's order = %v, want ErrPaperOrderNotFound", err)
	}
	if _, err := s.CancelOrder(t.Context(), other, uuid.New()); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("cancelling a missing order = %v, want ErrPaperOrderNotFound", err)
	}
}

func TestPaperFutures_AmendStopPrice(t *testing.T) {
	s := newFuturesStore(t)
	user := newFuturesUser(t, s)
	fund(t, s, user, "1000")
	ctx := t.Context()

	if _, err := s.PlaceOrder(ctx, user, marketOrder(paperfutures.SideBuy, "0.1", "60000", 100)); err != nil {
		t.Fatalf("open: %v", err)
	}
	stopParams := marketOrder(paperfutures.SideSell, "0", "60000", 200)
	stopParams.Request = paperfutures.OrderRequest{
		Symbol: futuresTestSymbol, Side: paperfutures.SideSell, Type: paperfutures.TypeStopMarket,
		StopPrice: dec("58000"), WorkingType: paperfutures.MarkPrice, ClosePosition: true,
	}
	placed, err := s.PlaceOrder(ctx, user, stopParams)
	if err != nil {
		t.Fatalf("place stop: %v", err)
	}
	id := placed.Order.ID

	amended, err := s.AmendStopPrice(ctx, user, id, dec("59000"), fsample("60000", 300))
	if err != nil || !amended.StopPrice.Decimal.Equal(dec("59000")) || amended.Status != FuturesStatusNew {
		t.Fatalf("amend to 59000 = %+v, %v", amended, err)
	}
	if state := mustFuturesState(t, s, user); len(state.OpenOrders) != 1 || !state.OpenOrders[0].StopPrice.Decimal.Equal(dec("59000")) {
		t.Fatalf("open orders after amend = %+v", state.OpenOrders)
	}

	if _, err := s.AmendStopPrice(ctx, user, id, dec("60500"), fsample("60000", 400)); !errors.Is(err, paperfutures.ErrWouldTriggerImmediately) {
		t.Errorf("amend past the mark = %v, want would-trigger", err)
	}
	if state := mustFuturesState(t, s, user); !state.OpenOrders[0].StopPrice.Decimal.Equal(dec("59000")) {
		t.Errorf("a refused amend changed the stop to %s", state.OpenOrders[0].StopPrice.Decimal)
	}

	other := newFuturesUser(t, s)
	if _, err := s.AmendStopPrice(ctx, other, id, dec("59500"), fsample("60000", 500)); !errors.Is(err, ErrPaperOrderNotFound) {
		t.Errorf("another user's amend = %v, want not found", err)
	}

	if _, err := s.CancelOrder(ctx, user, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AmendStopPrice(ctx, user, id, dec("59500"), fsample("60000", 600)); !errors.Is(err, paperfutures.ErrOrderNotOpen) {
		t.Errorf("amend of a cancelled stop = %v, want not open", err)
	}

	// A long's take-profit sells above the mark: moving it down to or under the mark would
	// trigger at once.
	tpParams := marketOrder(paperfutures.SideSell, "0", "60000", 700)
	tpParams.Request = paperfutures.OrderRequest{
		Symbol: futuresTestSymbol, Side: paperfutures.SideSell, Type: paperfutures.TypeTakeProfitMarket,
		StopPrice: dec("65000"), WorkingType: paperfutures.MarkPrice, ClosePosition: true,
	}
	tp, err := s.PlaceOrder(ctx, user, tpParams)
	if err != nil {
		t.Fatalf("place take-profit: %v", err)
	}
	moved, err := s.AmendStopPrice(ctx, user, tp.Order.ID, dec("66000"), fsample("60000", 800))
	if err != nil || !moved.StopPrice.Decimal.Equal(dec("66000")) {
		t.Fatalf("amend take-profit to 66000 = %+v, %v", moved, err)
	}
	if _, err := s.AmendStopPrice(ctx, user, tp.Order.ID, dec("59000"), fsample("60000", 900)); !errors.Is(err, paperfutures.ErrWouldTriggerImmediately) {
		t.Errorf("take-profit below the mark = %v, want would-trigger", err)
	}
}
