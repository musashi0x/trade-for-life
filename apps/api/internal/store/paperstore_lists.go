package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// ErrPaperOrderListNotFound covers both "no such list" and "someone else's list", for the same
// reason ErrPaperOrderNotFound does.
var ErrPaperOrderListNotFound = errors.New("paper order list not found")

// PaperOrderList is one OCO list row. LockedAsset and LockedAmount are the list's single
// reservation for both legs; the legs themselves hold none. LockedAmount is zero once the list
// is ALL_DONE.
type PaperOrderList struct {
	ID                uuid.UUID
	AccountID         uuid.UUID
	ListClientOrderID string
	ContingencyType   string
	ListStatus        string
	LockedAsset       string
	LockedAmount      decimal.Decimal
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// OrderListResult is a list and its legs, the stop leg first. Created is false for an
// idempotent replay of a listClientOrderId already used in the current epoch.
type OrderListResult struct {
	List    PaperOrderList
	Orders  []PaperOrder
	Created bool
}

// OCOParams is an OCO placement after the API has resolved the symbol, read a fresh price and
// loaded the fee schedule. ListClientOrderID may be empty; the store then generates one.
type OCOParams struct {
	Request           papertrade.OCORequest
	ListClientOrderID string
	Filters           papertrade.Filters
	Fees              papertrade.FeeSchedule
	Reference         papertrade.PriceSample
	// MaxOpenOrders caps NEW orders per account, and each leg counts. Zero or negative disables it.
	MaxOpenOrders int
}

// CancelResult is a user cancel of one order. When the order is an OCO leg the whole list is
// cancelled: Siblings are the list's other legs cancelled with it, and List is the closed list.
type CancelResult struct {
	Order    PaperOrder
	Siblings []PaperOrder
	List     *PaperOrderList
}

// PlaceOCO records an OCO list: the list row with its single reservation, then the two legs,
// which reserve nothing themselves.
//
// Inside the account lock, in order: the listClientOrderId idempotency check (a replay returns
// the stored list before any validation, exactly like clientOrderId), the open-order cap with
// both legs counted, then the engine's plan against the balances read under the lock. Engine
// rejections come back unchanged.
func (s *PaperStore) PlaceOCO(ctx context.Context, clerkUserID string, p OCOParams) (OrderListResult, error) {
	listClientOrderID := p.ListClientOrderID
	if listClientOrderID == "" {
		listClientOrderID = uuid.NewString()
	}

	var res OrderListResult
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := lockAccountByUser(ctx, q, clerkUserID)
		if err != nil {
			return err
		}

		existing, err := q.GetPaperOrderListByClientID(ctx, dbgen.GetPaperOrderListByClientIDParams{
			AccountID: acct.ID, ListClientOrderID: listClientOrderID,
		})
		switch {
		case err == nil:
			if existing.Epoch != acct.Epoch {
				return &papertrade.Error{
					Code:    papertrade.ErrInvalidOrder.Code,
					Message: "listClientOrderId was already used before the account was reset",
				}
			}
			res, err = loadListResult(ctx, q, existing)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("look up list client order id: %w", err)
		}

		if err := papertrade.ValidateOCO(p.Request, p.Filters); err != nil {
			return err
		}
		if p.MaxOpenOrders > 0 {
			open, err := q.CountOpenPaperOrders(ctx, acct.ID)
			if err != nil {
				return fmt.Errorf("count open paper orders: %w", err)
			}
			if open+2 > int64(p.MaxOpenOrders) {
				return papertrade.ErrTooManyOpenOrders
			}
		}

		bal, err := loadBalances(ctx, q, acct.ID)
		if err != nil {
			return err
		}
		plan, err := papertrade.PlanOCO(p.Request, p.Filters, bal, p.Reference, p.Fees)
		if err != nil {
			return err
		}
		nextBal, err := papertrade.LockFunds(bal, plan.Lock.LockAsset, plan.Lock.LockAmount)
		if err != nil {
			return engineFault("lock order list funds", err)
		}

		list, err := q.InsertPaperOrderList(ctx, dbgen.InsertPaperOrderListParams{
			AccountID:         acct.ID,
			Epoch:             acct.Epoch,
			ListClientOrderID: listClientOrderID,
			LockedAsset:       plan.Lock.LockAsset,
			LockedAmount:      plan.Lock.LockAmount,
		})
		if err != nil {
			return fmt.Errorf("insert paper order list: %w", err)
		}
		legs := make([]dbgen.PaperOrder, 0, 2)
		for _, req := range []papertrade.OrderRequest{plan.Stop, plan.Limit} {
			row, err := q.InsertPaperOrder(ctx, legInsertParams(acct, list, req, p.Reference))
			if err != nil {
				return fmt.Errorf("insert paper order list leg: %w", err)
			}
			legs = append(legs, row)
		}
		if err := writeBalances(ctx, q, acct.ID, bal, nextBal); err != nil {
			return err
		}
		for _, leg := range legs {
			if err := insertOrderActivity(ctx, q, acct, PaperActivityOrderCreated, leg, pgtype.UUID{}); err != nil {
				return err
			}
		}
		res = OrderListResult{List: listFromRow(list), Orders: ordersFromRows(legs), Created: true}
		return nil
	})
	if err != nil {
		return OrderListResult{}, err
	}
	return res, nil
}

// legInsertParams is one OCO leg's row: NEW, reserving nothing (the list does), and accepted
// against the same reference sample as the list.
func legInsertParams(
	acct dbgen.PaperAccount, list dbgen.PaperOrderList, req papertrade.OrderRequest, ref papertrade.PriceSample,
) dbgen.InsertPaperOrderParams {
	params := dbgen.InsertPaperOrderParams{
		AccountID:         acct.ID,
		Epoch:             acct.Epoch,
		ClientOrderID:     uuid.NewString(),
		Symbol:            req.Symbol,
		Side:              string(req.Side),
		Type:              string(req.Type),
		Price:             decimal.NullDecimal{Decimal: req.Price, Valid: true},
		Quantity:          req.Quantity,
		Status:            string(papertrade.StatusNew),
		LockedAmount:      decimal.Zero,
		AcceptedPriceTime: ref.EventTime,
		OrderListID:       list.ID,
	}
	if req.StopPrice.IsPositive() {
		params.StopPrice = decimal.NullDecimal{Decimal: req.StopPrice, Valid: true}
	}
	return params
}

// FindPlacedOrderList answers an idempotent retry of an OCO placement without touching the
// placement path, exactly as FindPlacedOrder does for single orders: it returns the list (and
// its legs) already placed under listClientOrderID in the current epoch, found false when the
// id is unused, and a PAPER_INVALID_ORDER rejection when it was used before the last reset.
func (s *PaperStore) FindPlacedOrderList(
	ctx context.Context, clerkUserID, listClientOrderID string,
) (OrderListResult, bool, error) {
	var (
		res   OrderListResult
		found bool
	)
	err := s.readTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.GetPaperAccountByUser(ctx, clerkUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get paper account: %w", err)
		}
		row, err := q.GetPaperOrderListByClientID(ctx, dbgen.GetPaperOrderListByClientIDParams{
			AccountID: acct.ID, ListClientOrderID: listClientOrderID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("look up list client order id: %w", err)
		}
		if row.Epoch != acct.Epoch {
			return &papertrade.Error{
				Code:    papertrade.ErrInvalidOrder.Code,
				Message: "listClientOrderId was already used before the account was reset",
			}
		}
		res, err = loadListResult(ctx, q, row)
		found = err == nil
		return err
	})
	if err != nil {
		return OrderListResult{}, false, err
	}
	return res, found, nil
}

// CancelOrderList cancels one of the owner's open OCO lists: both open legs become CANCELED and
// the list's reservation returns to free exactly once. Another user's list, or one from before
// a reset, is ErrPaperOrderListNotFound; a list already done is papertrade.ErrOrderNotOpen.
func (s *PaperStore) CancelOrderList(
	ctx context.Context, clerkUserID string, listID uuid.UUID, reason string,
) (OrderListResult, error) {
	var res OrderListResult
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.LockPaperAccountByUser(ctx, clerkUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperOrderListNotFound
		}
		if err != nil {
			return fmt.Errorf("lock paper account: %w", err)
		}
		list, err := q.GetPaperOrderListForAccount(ctx, dbgen.GetPaperOrderListForAccountParams{
			ID: pgUUID(listID), AccountID: acct.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperOrderListNotFound
		}
		if err != nil {
			return fmt.Errorf("get paper order list: %w", err)
		}
		if list.Epoch != acct.Epoch {
			return ErrPaperOrderListNotFound
		}
		if list.ListStatus != PaperListExecStarted {
			return papertrade.ErrOrderNotOpen
		}
		closed, _, err := cancelListLocked(ctx, q, acct, list, reason)
		if err != nil {
			return err
		}
		res, err = loadListResult(ctx, q, closed)
		return err
	})
	if err != nil {
		return OrderListResult{}, err
	}
	return res, nil
}

// CancelOrderAndList cancels one of the owner's open orders, as CancelOrder does, and when the
// order is an OCO leg cancels its whole list with it, as Binance does. The result names every
// order it cancelled so the caller can tell the matcher about each.
func (s *PaperStore) CancelOrderAndList(
	ctx context.Context, clerkUserID string, orderID uuid.UUID, reason string,
) (CancelResult, error) {
	var res CancelResult
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.LockPaperAccountByUser(ctx, clerkUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("lock paper account: %w", err)
		}
		// The owner is in the statement: the order must belong to the account just locked.
		row, err := q.GetPaperOrderForAccount(ctx, dbgen.GetPaperOrderForAccountParams{
			ID:        pgUUID(orderID),
			AccountID: acct.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("get paper order: %w", err)
		}
		if row.Epoch != acct.Epoch {
			return ErrPaperOrderNotFound
		}
		if row.Status != string(papertrade.StatusNew) {
			return papertrade.ErrOrderNotOpen
		}

		if !row.OrderListID.Valid {
			updated, canceled, err := cancelLocked(ctx, q, acct, row, reason)
			if err != nil {
				return err
			}
			if !canceled {
				return papertrade.ErrOrderNotOpen
			}
			res = CancelResult{Order: orderFromRow(updated)}
			return nil
		}

		list, err := openListLocked(ctx, q, acct, row)
		if err != nil {
			return err
		}
		closed, legs, err := cancelListLocked(ctx, q, acct, list, reason)
		if err != nil {
			return err
		}
		l := listFromRow(closed)
		res = CancelResult{List: &l}
		for _, leg := range legs {
			if leg.ID == row.ID {
				res.Order = orderFromRow(leg)
			} else {
				res.Siblings = append(res.Siblings, orderFromRow(leg))
			}
		}
		if res.Order.ID == uuid.Nil {
			return fmt.Errorf("paper order %s was open but its list cancel did not include it", orderID)
		}
		return nil
	})
	if err != nil {
		return CancelResult{}, err
	}
	return res, nil
}

// cancelListLocked cancels every open leg of an open list and returns the list's reservation to
// free, once, from the list row. The caller holds the account lock and has checked the list is
// EXEC_STARTED. An open list with no open leg means the rows disagree, and is an error rather
// than a silent release.
func cancelListLocked(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, list dbgen.PaperOrderList, reason string,
) (dbgen.PaperOrderList, []dbgen.PaperOrder, error) {
	bal, err := loadBalances(ctx, q, acct.ID)
	if err != nil {
		return dbgen.PaperOrderList{}, nil, err
	}
	nextBal := bal
	if list.LockedAmount.IsPositive() {
		nextBal, err = papertrade.ReleaseLock(bal, list.LockedAsset, list.LockedAmount)
		if err != nil {
			return dbgen.PaperOrderList{}, nil, engineFault(fmt.Sprintf("release lock of paper order list %s", uuidOf(list.ID)), err)
		}
	}

	legs, err := q.CancelPaperOrderListLegs(ctx, dbgen.CancelPaperOrderListLegsParams{
		OrderListID: list.ID, Reason: optionalString(reason),
	})
	if err != nil {
		return dbgen.PaperOrderList{}, nil, fmt.Errorf("cancel paper order list legs: %w", err)
	}
	if len(legs) == 0 {
		return dbgen.PaperOrderList{}, nil, fmt.Errorf("paper order list %s is open but has no open leg", uuidOf(list.ID))
	}
	sortOrderRows(legs)
	closed, err := q.ClosePaperOrderList(ctx, list.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.PaperOrderList{}, nil, fmt.Errorf("paper order list %s was already done", uuidOf(list.ID))
	}
	if err != nil {
		return dbgen.PaperOrderList{}, nil, fmt.Errorf("close paper order list: %w", err)
	}
	if err := writeBalances(ctx, q, acct.ID, bal, nextBal); err != nil {
		return dbgen.PaperOrderList{}, nil, err
	}
	for _, leg := range legs {
		if err := insertOrderActivity(ctx, q, acct, PaperActivityOrderCanceled, leg, pgtype.UUID{}); err != nil {
			return dbgen.PaperOrderList{}, nil, err
		}
	}
	return closed, legs, nil
}

// loadListResult reads a list's legs, stop leg first.
func loadListResult(ctx context.Context, q *dbgen.Queries, list dbgen.PaperOrderList) (OrderListResult, error) {
	legs, err := q.ListPaperOrderListLegs(ctx, list.ID)
	if err != nil {
		return OrderListResult{}, fmt.Errorf("list paper order list legs: %w", err)
	}
	return OrderListResult{List: listFromRow(list), Orders: ordersFromRows(legs)}, nil
}

func listFromRow(r dbgen.PaperOrderList) PaperOrderList {
	return PaperOrderList{
		ID:                uuidOf(r.ID),
		AccountID:         uuidOf(r.AccountID),
		ListClientOrderID: r.ListClientOrderID,
		ContingencyType:   r.ContingencyType,
		ListStatus:        r.ListStatus,
		LockedAsset:       r.LockedAsset,
		LockedAmount:      r.LockedAmount,
		CreatedAt:         r.CreatedAt.Time,
		UpdatedAt:         r.UpdatedAt.Time,
	}
}
