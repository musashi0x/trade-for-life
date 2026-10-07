package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// Activity entry types and reasons for the stop and OCO order kinds, spelled as the
// paper_activity CHECK constraint and Binance spell them.
const (
	PaperActivityOrderTriggered = "ORDER_TRIGGERED"
	PaperActivityOrderExpired   = "ORDER_EXPIRED"

	// PaperExpiryReasonOCO is recorded on the OCO leg that expired because its sibling filled or
	// triggered. Binance reports the same reason; the order DTO exposes it as expiryReason.
	PaperExpiryReasonOCO = "OCO_TRIGGER"
)

// Order-list statuses, as paper_order_lists.list_status spells them.
const (
	PaperListExecStarted = "EXEC_STARTED"
	PaperListAllDone     = "ALL_DONE"
)

// TriggerResult is what a worker trigger attempt did.
//
// Triggered is true when this call started the order working. Fill is set when the triggered
// order was marketable against the triggering sample and filled at once as a taker. Expired
// lists the OCO legs the trigger (or the fill) ended in the same transaction. A result with
// none of these is a no-op: the order was no longer open, had already triggered, or the store's
// re-check did not agree that the sample triggers it.
type TriggerResult struct {
	Order     PaperOrder
	Fill      *PaperFill
	Triggered bool
	Expired   []PaperOrder
}

// TriggerOrder is the worker's path for a stop order the matcher saw trigger.
//
// Under the account lock it re-checks the order (still NEW, current epoch, not yet working)
// and the trigger itself from stored columns. For a trailing order the trigger depends on the
// extreme the worker tracked in memory, which the store cannot recompute; tracked is that
// state. The store accepts it only when it is valid (activated and extreme no earlier than
// acceptance) and uses whichever of it and the stored checkpoint is further from the market,
// so a stale or regressed tracker can never move the extreme back, then recomputes the trigger
// from that extreme and the sample.
//
// A triggered order records working_time (the sample's event time) with a conditional update,
// so two attempts cannot both trigger it, and an ORDER_TRIGGERED entry. A trailing order's
// checkpoint is written by the same update, which is what makes "checkpoint before trigger"
// hold without a separate write. If the order is an OCO stop leg, its sibling expires in the
// same transaction. Then, if the limit is marketable against the triggering sample (the strict
// Marketable rule), the order fills at once as a taker at the slipped sample price capped at
// its limit, which keeps a BUY's cost inside its reservation; otherwise it rests, and only
// samples newer than working_time can fill it.
func (s *PaperStore) TriggerOrder(
	ctx context.Context,
	orderID uuid.UUID,
	sample papertrade.PriceSample,
	tracked *papertrade.TrailingState,
	fees papertrade.FeeSchedule,
) (TriggerResult, error) {
	if err := fees.Validate(); err != nil {
		return TriggerResult{}, err
	}

	var res TriggerResult
	err := s.withOrderLocked(ctx, orderID, func(q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder) error {
		res = TriggerResult{Order: orderFromRow(row)}
		if row.Status != string(papertrade.StatusNew) || row.Epoch != acct.Epoch || row.WorkingTime != nil {
			return nil
		}
		typ := papertrade.OrderType(row.Type)
		if !typ.IsStop() || !row.Price.Valid {
			return fmt.Errorf("paper order %s is open but is not a stop-limit order", orderID)
		}

		params := dbgen.MarkPaperOrderWorkingParams{ID: row.ID, WorkingTime: sample.EventTime}
		if row.TrailingDelta == nil {
			if !row.StopPrice.Valid ||
				!papertrade.StopTriggers(typ, papertrade.Side(row.Side), row.StopPrice.Decimal, row.AcceptedPriceTime, sample) {
				return nil
			}
		} else {
			stop := trailingStopOf(row)
			st, ok := acceptTrailing(stop, storedTrailing(row), tracked)
			if !ok || !stop.Triggers(st, sample) {
				return nil
			}
			params.TrailingTime = &st.ActivatedAt
			params.TrailingExtreme = decimal.NullDecimal{Decimal: st.Extreme, Valid: true}
			params.TrailingExtremeTime = &st.ExtremeTime
		}

		side := papertrade.Side(row.Side)
		limit := row.Price.Decimal
		takes := papertrade.Marketable(side, limit, sample.Price)
		var tick decimal.Decimal
		if takes {
			// Read before anything is written: without a tick the taker price cannot be formed,
			// and failing now leaves the order untriggered to retry on the next sample.
			var err error
			if tick, err = tickSizeOf(ctx, q, row.Symbol); err != nil {
				return err
			}
		}

		working, err := q.MarkPaperOrderWorking(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // Triggered or closed by another writer since the read; nothing written.
		}
		if err != nil {
			return fmt.Errorf("mark paper order working: %w", err)
		}
		if err := insertOrderActivity(ctx, q, acct, PaperActivityOrderTriggered, working, pgtype.UUID{}); err != nil {
			return err
		}
		res = TriggerResult{Order: orderFromRow(working), Triggered: true}
		if working.OrderListID.Valid {
			expired, err := expireSiblingsLocked(ctx, q, acct, working)
			if err != nil {
				return err
			}
			res.Expired = ordersFromRows(expired)
		}
		if !takes {
			return nil
		}

		plan := papertrade.TakerFill(side, limit, working.Quantity, sample, tick, fees)
		leg, ok, err := fillLocked(ctx, q, acct, working, plan)
		if err != nil {
			return err
		}
		if !ok {
			// This transaction set working_time on a NEW row a moment ago, under the lock.
			return fmt.Errorf("paper order %s was not open to fill right after it triggered", orderID)
		}
		filled := leg.result()
		res.Order, res.Fill = filled.Order, filled.Fill
		res.Expired = append(res.Expired, filled.Expired...)
		return nil
	})
	if err != nil {
		return TriggerResult{}, err
	}
	return res, nil
}

// CheckpointTrailing records the worker's trailing state for an open, untriggered trailing
// order. It needs no account lock (see CheckpointPaperOrderTrailing) and is monotonic, so a
// late or repeated checkpoint can never move the stored extreme back toward the market. false
// means nothing was written: the order is gone, working, or not trailing, or the state is not
// one an honest tracker could have produced.
func (s *PaperStore) CheckpointTrailing(ctx context.Context, orderID uuid.UUID, st papertrade.TrailingState) (bool, error) {
	if !st.Active() {
		return false, nil
	}
	n, err := s.queries.CheckpointPaperOrderTrailing(ctx, dbgen.CheckpointPaperOrderTrailingParams{
		ID:          pgUUID(orderID),
		ActivatedAt: st.ActivatedAt,
		Extreme:     st.Extreme,
		ExtremeTime: st.ExtremeTime,
	})
	if err != nil {
		return false, fmt.Errorf("checkpoint paper trailing order: %w", err)
	}
	return n > 0, nil
}

// trailingStopOf is a trailing order row as papertrade's tracking rules see it.
func trailingStopOf(row dbgen.PaperOrder) papertrade.TrailingStop {
	stop := papertrade.TrailingStop{
		Type:              papertrade.OrderType(row.Type),
		Side:              papertrade.Side(row.Side),
		StopPrice:         row.StopPrice.Decimal,
		AcceptedPriceTime: row.AcceptedPriceTime,
	}
	if row.TrailingDelta != nil {
		stop.Delta = *row.TrailingDelta
	}
	return stop
}

// storedTrailing is the row's checkpoint, or the zero (inactive) state when it has none.
func storedTrailing(row dbgen.PaperOrder) papertrade.TrailingState {
	if row.TrailingTime == nil || !row.TrailingExtreme.Valid || row.TrailingExtremeTime == nil {
		return papertrade.TrailingState{}
	}
	return papertrade.TrailingState{
		ActivatedAt: *row.TrailingTime,
		Extreme:     row.TrailingExtreme.Decimal,
		ExtremeTime: *row.TrailingExtremeTime,
	}
}

// acceptTrailing picks the extreme a trailing trigger is judged from: the worker's tracked
// state when it is valid, or the stored checkpoint when that is further from the market. A
// tracked state is valid when tracking started after acceptance and its extreme is no older
// than that start; anything else could not have come from the tracking rules and is ignored.
// false means neither source has an active state.
func acceptTrailing(stop papertrade.TrailingStop, stored papertrade.TrailingState, tracked *papertrade.TrailingState) (papertrade.TrailingState, bool) {
	best := stored
	if tracked != nil && tracked.Active() &&
		tracked.ActivatedAt > stop.AcceptedPriceTime && tracked.ExtremeTime >= tracked.ActivatedAt &&
		!stop.MoreExtreme(stored, *tracked) {
		best = *tracked
		if stored.Active() && stored.ActivatedAt < best.ActivatedAt {
			// Tracking started when it first started, whichever process saw it.
			best.ActivatedAt = stored.ActivatedAt
		}
	}
	return best, best.Active()
}

// tickSizeOf is the symbol's stored tick size, which a taker price is snapped to. A missing or
// non-positive one is an error, not a guess: the order was validated against a real tick at
// placement, and a fill priced on a different grid would silently diverge from placement's.
func tickSizeOf(ctx context.Context, q *dbgen.Queries, symbol string) (decimal.Decimal, error) {
	row, err := q.GetTradableSymbol(ctx, symbol)
	if errors.Is(err, pgx.ErrNoRows) {
		return decimal.Zero, fmt.Errorf("symbol %s is not stored, so its tick size is unknown", symbol)
	}
	if err != nil {
		return decimal.Zero, fmt.Errorf("get symbol %s: %w", symbol, err)
	}
	if !row.TickSize.Valid || !row.TickSize.Decimal.IsPositive() {
		return decimal.Zero, fmt.Errorf("symbol %s has no usable tick size", symbol)
	}
	return row.TickSize.Decimal, nil
}

// filledLeg is what fillLocked wrote.
type filledLeg struct {
	order   dbgen.PaperOrder
	fill    dbgen.PaperFill
	expired []dbgen.PaperOrder
}

func (l filledLeg) result() FillResult {
	f := fillFromRow(l.fill, l.order.Symbol, l.order.Side)
	return FillResult{Order: orderFromRow(l.order), Fill: &f, Expired: ordersFromRows(l.expired)}
}

// fillLocked books plan against an open order and closes it: the reservation goes back to free
// and the fill is charged against free (papertrade.ApplyFill), the order becomes FILLED, and
// the fill and its ORDER_FILLED entry are written.
//
// A standalone order's reservation is its own row's. An OCO leg holds none; the list does, so
// the list's whole reservation is released here, its other leg expires, and the list is done,
// all in this transaction. That is what makes "release once" structural: the only row that
// holds the money is closed by the same statement sequence that returns it.
//
// The caller holds the account lock and has checked the order is NEW; false means the
// conditional update still found it not NEW, and nothing was written.
func fillLocked(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder, plan papertrade.FillPlan,
) (filledLeg, bool, error) {
	base, err := baseAssetOf(row.Symbol)
	if err != nil {
		return filledLeg{}, false, err
	}
	bal, err := loadBalances(ctx, q, acct.ID)
	if err != nil {
		return filledLeg{}, false, err
	}
	pos, err := loadPosition(ctx, q, acct.ID, base)
	if err != nil {
		return filledLeg{}, false, err
	}

	lockAsset, lockAmount := lockedAsset(row), row.LockedAmount
	var list *dbgen.PaperOrderList
	if row.OrderListID.Valid {
		l, err := openListLocked(ctx, q, acct, row)
		if err != nil {
			return filledLeg{}, false, err
		}
		list = &l
		lockAsset, lockAmount = l.LockedAsset, l.LockedAmount
	}

	nextBal, nextPos, err := papertrade.ApplyFill(bal, pos, base, plan, lockAsset, lockAmount)
	if err != nil {
		return filledLeg{}, false, engineFault(fmt.Sprintf("apply fill to paper order %s", uuidOf(row.ID)), err)
	}

	updated, err := q.MarkPaperOrderFilled(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Nothing has been written yet, so committing the empty transaction is harmless.
		return filledLeg{}, false, nil
	}
	if err != nil {
		return filledLeg{}, false, fmt.Errorf("mark paper order filled: %w", err)
	}
	if err := writeBalances(ctx, q, acct.ID, bal, nextBal); err != nil {
		return filledLeg{}, false, err
	}
	if err := writePosition(ctx, q, acct.ID, base, nextPos); err != nil {
		return filledLeg{}, false, err
	}
	fillRow, err := insertFill(ctx, q, updated, plan)
	if err != nil {
		return filledLeg{}, false, err
	}
	if err := insertOrderActivity(ctx, q, acct, PaperActivityOrderFilled, updated, fillRow.ID); err != nil {
		return filledLeg{}, false, err
	}

	leg := filledLeg{order: updated, fill: fillRow}
	if list != nil {
		if leg.expired, err = expireSiblingsLocked(ctx, q, acct, updated); err != nil {
			return filledLeg{}, false, err
		}
		if err := closeListLocked(ctx, q, list.ID); err != nil {
			return filledLeg{}, false, err
		}
	}
	return leg, true, nil
}

// openListLocked loads the open list an open leg belongs to. A NEW leg of a list that is no
// longer EXEC_STARTED means the rows disagree with each other; acting on it could release the
// list's reservation twice, so it is an error.
func openListLocked(ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder) (dbgen.PaperOrderList, error) {
	list, err := q.GetPaperOrderListForAccount(ctx, dbgen.GetPaperOrderListForAccountParams{
		ID: row.OrderListID, AccountID: acct.ID,
	})
	if err != nil {
		return dbgen.PaperOrderList{}, fmt.Errorf("get paper order list of order %s: %w", uuidOf(row.ID), err)
	}
	if list.ListStatus != PaperListExecStarted {
		return dbgen.PaperOrderList{}, fmt.Errorf("paper order %s is open but its list %s is %s",
			uuidOf(row.ID), uuidOf(list.ID), list.ListStatus)
	}
	return list, nil
}

// closeListLocked marks a list done with nothing reserved. The caller has just moved the
// list's reservation back to free in the same transaction.
func closeListLocked(ctx context.Context, q *dbgen.Queries, listID pgtype.UUID) error {
	if _, err := q.ClosePaperOrderList(ctx, listID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("paper order list %s was already done", uuidOf(listID))
		}
		return fmt.Errorf("close paper order list: %w", err)
	}
	return nil
}

// expireSiblingsLocked ends the other open legs of row's list as EXPIRED with the OCO reason
// and writes their ORDER_EXPIRED entries. The list's reservation is not touched: after a
// trigger the remaining leg still needs it, and after a fill the caller releases it.
func expireSiblingsLocked(ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder) ([]dbgen.PaperOrder, error) {
	reason := PaperExpiryReasonOCO
	rows, err := q.ExpirePaperOrderListSiblings(ctx, dbgen.ExpirePaperOrderListSiblingsParams{
		OrderListID: row.OrderListID, ID: row.ID, Reason: &reason,
	})
	if err != nil {
		return nil, fmt.Errorf("expire paper order list siblings: %w", err)
	}
	sortOrderRows(rows)
	for _, r := range rows {
		if err := insertOrderActivity(ctx, q, acct, PaperActivityOrderExpired, r, pgtype.UUID{}); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// insertOrderActivity appends an order's feed entry, carrying its OCO list id when it has one.
// Callers hold the account lock, as for insertActivity.
func insertOrderActivity(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, kind string, order dbgen.PaperOrder, fillID pgtype.UUID,
) error {
	if _, err := q.InsertPaperOrderActivity(ctx, dbgen.InsertPaperOrderActivityParams{
		AccountID:   acct.ID,
		Epoch:       acct.Epoch,
		Type:        kind,
		OrderID:     order.ID,
		FillID:      fillID,
		OrderListID: order.OrderListID,
	}); err != nil {
		return fmt.Errorf("insert paper activity %s: %w", kind, err)
	}
	return nil
}

// sortOrderRows orders rows by id, so statements that return several rows in no defined order
// write their activity entries in a deterministic sequence.
func sortOrderRows(rows []dbgen.PaperOrder) {
	slices.SortFunc(rows, func(a, b dbgen.PaperOrder) int {
		return strings.Compare(uuidOf(a.ID).String(), uuidOf(b.ID).String())
	})
}

func ordersFromRows(rows []dbgen.PaperOrder) []PaperOrder {
	if len(rows) == 0 {
		return nil
	}
	out := make([]PaperOrder, len(rows))
	for i, r := range rows {
		out[i] = orderFromRow(r)
	}
	return out
}
