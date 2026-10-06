//go:build integration

package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
)

// OCO order lists against the docker-compose Postgres:
//
//	cd apps/api && go test -race -tags=integration -run TestPaperStore_OCO ./internal/store/...

// ocoParams is an OCO list against a reference of 100 at t=1000.
func ocoParams(side papertrade.Side, qty, price, stop, stopLimit string) OCOParams {
	return OCOParams{
		Request: papertrade.OCORequest{
			Symbol: paperTestSymbol, BaseAsset: paperTestBase, Side: side,
			Quantity: dec(qty), Price: dec(price), StopPrice: dec(stop), StopLimitPrice: dec(stopLimit),
		},
		Filters:   paperParityFilters,
		Fees:      paperTestFees,
		Reference: sample("100", 1000),
	}
}

func mustPlaceOCO(t *testing.T, s *PaperStore, user string, p OCOParams) OrderListResult {
	t.Helper()
	res, err := s.PlaceOCO(t.Context(), user, p)
	if err != nil {
		t.Fatalf("place OCO: %v", err)
	}
	if len(res.Orders) != 2 {
		t.Fatalf("OCO legs = %d, want 2", len(res.Orders))
	}
	return res
}

// legs splits a list's legs into its stop leg and its limit leg.
func legs(t *testing.T, res OrderListResult) (stop, limit PaperOrder) {
	t.Helper()
	for _, o := range res.Orders {
		switch o.Type {
		case papertrade.TypeStopLossLimit:
			stop = o
		case papertrade.TypeLimitMaker:
			limit = o
		}
	}
	if stop.ID == uuid.Nil || limit.ID == uuid.Nil {
		t.Fatalf("legs %+v, want one STOP_LOSS_LIMIT and one LIMIT_MAKER", res.Orders)
	}
	return stop, limit
}

// listState re-reads a list and its legs through the idempotent lookup.
func listState(t *testing.T, s *PaperStore, user string, res OrderListResult) OrderListResult {
	t.Helper()
	got, found, err := s.FindPlacedOrderList(t.Context(), user, res.List.ListClientOrderID)
	if err != nil || !found {
		t.Fatalf("read list: found %v, err %v", found, err)
	}
	return got
}

func statusOf(res OrderListResult, id uuid.UUID) papertrade.OrderStatus {
	for _, o := range res.Orders {
		if o.ID == id {
			return o.Status
		}
	}
	return ""
}

// Spec: "OCO sell placed" and "Limit leg fill expires the stop leg".
func TestPaperStore_OCOSellLimitLegFillExpiresStopLeg(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	fundBase(t, s, user, "1")

	placed := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideSell, "1", "110.00", "95.00", "94.50"))
	stop, limit := legs(t, placed)
	if placed.List.ListStatus != PaperListExecStarted || placed.List.LockedAsset != paperTestBase || !placed.List.LockedAmount.Equal(dec("1")) {
		t.Fatalf("list = %+v, want EXEC_STARTED holding 1 %s", placed.List, paperTestBase)
	}
	for _, leg := range placed.Orders {
		if leg.Status != papertrade.StatusNew || leg.OrderListID == nil || *leg.OrderListID != placed.List.ID || !leg.LockedAmount.IsZero() {
			t.Fatalf("leg %+v, want NEW, in the list, holding nothing", leg)
		}
	}
	state := mustState(t, s, user)
	wantBalance(t, state, paperTestBase, "0", "1")
	if state.OpenOrderCount != 2 {
		t.Fatalf("open orders = %d, want 2 (each leg counts)", state.OpenOrderCount)
	}

	fr, err := s.FillOrder(ctx, limit.ID, sample("110.01", 2000), paperTestFees)
	if err != nil || fr.Fill == nil {
		t.Fatalf("fill limit leg = %+v, %v; want a fill", fr, err)
	}
	if !fr.Fill.Price.Equal(dec("110")) || fr.Fill.Liquidity != papertrade.LiquidityMaker {
		t.Fatalf("fill %s %s, want 110 MAKER", fr.Fill.Price, fr.Fill.Liquidity)
	}
	if len(fr.Expired) != 1 || fr.Expired[0].ID != stop.ID || fr.Expired[0].Status != papertrade.StatusExpired {
		t.Fatalf("expired = %+v, want the stop leg", fr.Expired)
	}
	if r := fr.Expired[0].CancelReason; r == nil || *r != PaperExpiryReasonOCO {
		t.Fatalf("expiry reason = %v, want %s", r, PaperExpiryReasonOCO)
	}

	after := listState(t, s, user, placed)
	if after.List.ListStatus != PaperListAllDone || !after.List.LockedAmount.IsZero() {
		t.Fatalf("list after the fill = %+v, want ALL_DONE holding nothing", after.List)
	}
	state = mustState(t, s, user)
	wantBalance(t, state, paperTestBase, "0", "0")
	// 10000 - 100 + 110 - 0.11 maker fee.
	wantBalance(t, state, papertrade.QuoteAsset, "10009.89", "0")
	wantTypes(t, activityTypes(t, s, user)[2:],
		PaperActivityOrderCreated, PaperActivityOrderCreated, PaperActivityOrderFilled, PaperActivityOrderExpired)
	entries, _, err := s.ListActivity(ctx, user, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries[2:] {
		if e.OrderListID == nil || *e.OrderListID != placed.List.ID {
			t.Fatalf("activity %s carries list %v, want %s", e.Type, e.OrderListID, placed.List.ID)
		}
	}

	// The expired leg is inert for the worker.
	if res := mustTrigger(t, s, stop.ID, sample("90", 3000), nil); res.Triggered || res.Fill != nil {
		t.Fatalf("trigger of the expired leg = %+v, want a no-op", res)
	}
}

// Spec: "Stop leg trigger expires the limit leg" — and the stop leg keeps the list's funds until
// it fills or is cancelled.
func TestPaperStore_OCOStopLegTriggerKeepsTheReservation(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	storeTestSymbol(t, s)
	user := newPaperUser(t, s)
	ctx := t.Context()
	fundBase(t, s, user, "2")

	// stopLimit == stop, so the touch triggers without filling and the leg rests.
	resting := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideSell, "1", "110", "95", "95"))
	stop, limit := legs(t, resting)
	res := mustTrigger(t, s, stop.ID, sample("95", 2000), nil)
	if !res.Triggered || res.Fill != nil || len(res.Expired) != 1 || res.Expired[0].ID != limit.ID {
		t.Fatalf("trigger = %+v, want triggered, resting, limit leg expired", res)
	}
	mid := listState(t, s, user, resting)
	if mid.List.ListStatus != PaperListExecStarted || !mid.List.LockedAmount.Equal(dec("1")) || statusOf(mid, limit.ID) != papertrade.StatusExpired {
		t.Fatalf("list after the trigger = %+v, want still EXEC_STARTED holding 1 with the limit leg expired", mid)
	}
	wantBalance(t, mustState(t, s, user), paperTestBase, "1", "1")

	// Cancelling the working stop leg releases the list's reservation, once.
	cr, err := s.CancelOrderAndList(ctx, user, stop.ID, "USER")
	if err != nil || cr.Order.Status != papertrade.StatusCanceled || len(cr.Siblings) != 0 || cr.List == nil || cr.List.ListStatus != PaperListAllDone {
		t.Fatalf("cancel working stop leg = %+v, %v", cr, err)
	}
	wantBalance(t, mustState(t, s, user), paperTestBase, "2", "0")

	// The spec's own prices: a 94.50 limit is marketable against the 95 touch, so the stop leg
	// fills at once as a taker and the list is done.
	filled := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideSell, "1", "110.00", "95.00", "94.50"))
	stop, limit = legs(t, filled)
	res = mustTrigger(t, s, stop.ID, sample("95.00", 3000), nil)
	if !res.Triggered || res.Fill == nil || !res.Fill.Price.Equal(dec("94.95")) || len(res.Expired) != 1 || res.Expired[0].ID != limit.ID {
		t.Fatalf("trigger = %+v, want a taker fill at 94.95 and the limit leg expired", res)
	}
	done := listState(t, s, user, filled)
	if done.List.ListStatus != PaperListAllDone || !done.List.LockedAmount.IsZero() {
		t.Fatalf("list = %+v, want ALL_DONE", done.List)
	}
	state := mustState(t, s, user)
	wantBalance(t, state, paperTestBase, "1", "0")
	assertNoNegativeBalances(t, state)
}

// Spec: "Cancelling one leg cancels the list"; DELETE /orderList/:id does the same.
func TestPaperStore_OCOCancelEitherLegOrTheList(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	fundBase(t, s, user, "1")

	for _, via := range []string{"limit leg", "stop leg", "list"} {
		placed := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideSell, "1", "110", "95", "94"))
		stop, limit := legs(t, placed)
		wantBalance(t, mustState(t, s, user), paperTestBase, "0", "1")

		switch via {
		case "list":
			res, err := s.CancelOrderList(ctx, user, placed.List.ID, "USER")
			if err != nil || res.List.ListStatus != PaperListAllDone || len(res.Orders) != 2 {
				t.Fatalf("%s: cancel list = %+v, %v", via, res, err)
			}
		default:
			id, other := limit.ID, stop.ID
			if via == "stop leg" {
				id, other = stop.ID, limit.ID
			}
			cr, err := s.CancelOrderAndList(ctx, user, id, "USER")
			if err != nil || cr.Order.ID != id || len(cr.Siblings) != 1 || cr.Siblings[0].ID != other {
				t.Fatalf("%s: cancel = %+v, %v; want the leg and its sibling", via, cr, err)
			}
		}
		after := listState(t, s, user, placed)
		if statusOf(after, stop.ID) != papertrade.StatusCanceled || statusOf(after, limit.ID) != papertrade.StatusCanceled {
			t.Fatalf("%s: legs = %+v, want both CANCELED", via, after.Orders)
		}
		wantBalance(t, mustState(t, s, user), paperTestBase, "1", "0")

		// Exactly once: a second cancel of either kind finds nothing open.
		if _, err := s.CancelOrder(ctx, user, stop.ID, "USER"); !errors.Is(err, papertrade.ErrOrderNotOpen) {
			t.Fatalf("%s: second leg cancel = %v, want ErrOrderNotOpen", via, err)
		}
		if _, err := s.CancelOrderList(ctx, user, placed.List.ID, "USER"); !errors.Is(err, papertrade.ErrOrderNotOpen) {
			t.Fatalf("%s: second list cancel = %v, want ErrOrderNotOpen", via, err)
		}
		wantBalance(t, mustState(t, s, user), paperTestBase, "1", "0")
	}

	other := newPaperUser(t, s)
	placed := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideSell, "1", "110", "95", "94"))
	if _, err := s.CancelOrderList(ctx, other, placed.List.ID, "USER"); !errors.Is(err, ErrPaperOrderListNotFound) {
		t.Fatalf("another user's list cancel = %v, want ErrPaperOrderListNotFound", err)
	}
	if _, err := s.CancelOrderList(ctx, user, uuid.New(), "USER"); !errors.Is(err, ErrPaperOrderListNotFound) {
		t.Fatalf("unknown list cancel = %v, want ErrPaperOrderListNotFound", err)
	}
}

// A BUY list reserves its dearer leg once; listClientOrderId replays like clientOrderId; the
// open-order cap counts both legs; reset and delisting close lists.
func TestPaperStore_OCOBuyIdempotencyCapResetAndDelist(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()

	p := ocoParams(papertrade.SideBuy, "1", "90", "110", "112")
	p.ListClientOrderID = "list-1"
	p.MaxOpenOrders = 3
	placed := mustPlaceOCO(t, s, user, p)
	wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "9887.888", "112.112")

	replay, err := s.PlaceOCO(ctx, user, p)
	if err != nil || replay.Created || replay.List.ID != placed.List.ID || len(replay.Orders) != 2 {
		t.Fatalf("replay = %+v, %v; want the original list, not created", replay, err)
	}
	wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "9887.888", "112.112")

	second := ocoParams(papertrade.SideBuy, "1", "90", "110", "112")
	second.MaxOpenOrders = 3
	if _, err := s.PlaceOCO(ctx, user, second); !errors.Is(err, papertrade.ErrTooManyOpenOrders) {
		t.Fatalf("third and fourth open orders = %v, want ErrTooManyOpenOrders", err)
	}

	// A fill of the limit leg releases the whole 112.112 and charges 90 + 0.09.
	_, limit := legs(t, placed)
	if fr, err := s.FillOrder(ctx, limit.ID, sample("89.99", 2000), paperTestFees); err != nil || fr.Fill == nil {
		t.Fatalf("fill limit leg = %+v, %v", fr, err)
	}
	wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "9909.91", "0")

	// Reset closes an open list and makes its key unusable in the new epoch.
	open := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideBuy, "1", "90", "110", "112"))
	if _, err := s.ResetAccount(ctx, user, paperStarting); err != nil {
		t.Fatalf("reset: %v", err)
	}
	var status string
	if err := s.db.Pool.QueryRow(ctx, `SELECT list_status FROM paper_order_lists WHERE id = $1`, open.List.ID).Scan(&status); err != nil || status != PaperListAllDone {
		t.Fatalf("list after reset = %q, %v; want ALL_DONE", status, err)
	}
	if _, err := s.PlaceOCO(ctx, user, p); !errors.Is(err, papertrade.ErrInvalidOrder) {
		t.Fatalf("pre-reset listClientOrderId reuse = %v, want ErrInvalidOrder", err)
	}
	if _, _, err := s.FindPlacedOrderList(ctx, user, "list-1"); !errors.Is(err, papertrade.ErrInvalidOrder) {
		t.Fatalf("find pre-reset list = %v, want ErrInvalidOrder", err)
	}

	// Delisting one leg cancels the list; the other leg is then not open.
	delisted := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideBuy, "1", "90", "110", "112"))
	stop, limit := legs(t, delisted)
	if _, ok, err := s.CancelOrderSystem(ctx, stop.ID, "SYMBOL_UNAVAILABLE"); err != nil || !ok {
		t.Fatalf("delist stop leg = %v, %v; want cancelled", ok, err)
	}
	if _, ok, err := s.CancelOrderSystem(ctx, limit.ID, "SYMBOL_UNAVAILABLE"); err != nil || ok {
		t.Fatalf("delist limit leg = %v, %v; want already closed", ok, err)
	}
	wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "10000", "0")

	// The prune drops old-epoch lists once they are old enough.
	if _, err := s.Prune(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	var n int
	if err := s.db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM paper_order_lists WHERE id = ANY($1)`,
		[]uuid.UUID{placed.List.ID, open.List.ID}).Scan(&n); err != nil || n != 0 {
		t.Fatalf("old-epoch lists after prune = %d, %v; want 0", n, err)
	}
}

// 4.6: a fill of one leg racing a cancel of the list resolves to exactly one outcome, and the
// list's reservation comes back exactly once either way.
func TestPaperStore_OCOFillRacingListCancelHasOneOutcome(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	storeTestSymbol(t, s)

	for round := range 12 {
		user := newPaperUser(t, s)
		ctx := context.WithoutCancel(t.Context())
		fundBase(t, s, user, "1")
		placed := mustPlaceOCO(t, s, user, ocoParams(papertrade.SideSell, "1", "110", "95", "94"))
		stop, limit := legs(t, placed)

		var (
			wg        sync.WaitGroup
			filled    bool
			workerErr error
			cancelErr error
		)
		// Alternate which leg the worker acts on, how the user cancels, and who goes first.
		workerDelay, cancelDelay := time.Duration(0), time.Duration(round%3)*250*time.Microsecond
		if round%2 == 1 {
			workerDelay, cancelDelay = cancelDelay, workerDelay
		}
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			time.Sleep(workerDelay)
			if round%2 == 0 {
				fr, err := s.FillOrder(ctx, limit.ID, sample("110.01", 2000), paperTestFees)
				filled, workerErr = fr.Fill != nil, err
				return
			}
			tr, err := s.TriggerOrder(ctx, stop.ID, sample("95", 2000), nil, paperTestFees)
			filled, workerErr = tr.Fill != nil, err
		})
		wg.Go(func() {
			<-start
			time.Sleep(cancelDelay)
			if round%4 < 2 {
				_, cancelErr = s.CancelOrderList(ctx, user, placed.List.ID, "USER")
				return
			}
			_, cancelErr = s.CancelOrder(ctx, user, limit.ID, "USER")
		})
		close(start)
		wg.Wait()

		if workerErr != nil {
			t.Fatalf("round %d: worker error %v", round, workerErr)
		}
		canceled := cancelErr == nil
		if filled == canceled {
			t.Fatalf("round %d: filled %v, canceled %v (cancel err %v); want exactly one", round, filled, canceled, cancelErr)
		}
		if !canceled && !errors.Is(cancelErr, papertrade.ErrOrderNotOpen) {
			t.Fatalf("round %d: losing cancel error %v, want ErrOrderNotOpen", round, cancelErr)
		}

		after := listState(t, s, user, placed)
		if after.List.ListStatus != PaperListAllDone || !after.List.LockedAmount.IsZero() {
			t.Fatalf("round %d: list %+v, want ALL_DONE holding nothing", round, after.List)
		}
		for _, o := range after.Orders {
			if o.Status == papertrade.StatusNew {
				t.Fatalf("round %d: leg %s still NEW", round, o.ID)
			}
		}
		state := mustState(t, s, user)
		assertNoNegativeBalances(t, state)
		if filled {
			wantBalance(t, state, paperTestBase, "0", "0")
		} else {
			wantBalance(t, state, paperTestBase, "1", "0")
		}
	}
}
