package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// Futures order statuses, spelled as the CHECK spells them.
const (
	FuturesStatusNew      = "NEW"
	FuturesStatusFilled   = "FILLED"
	FuturesStatusCanceled = "CANCELED"
	FuturesStatusExpired  = "EXPIRED"
)

// FuturesPlaceParams is a placement after the API has read fresh prices and loaded the fee
// schedule. The store resolves the symbol's rules and brackets itself, inside the transaction.
type FuturesPlaceParams struct {
	Request       paperfutures.OrderRequest
	ClientOrderID string
	Fees          paperfutures.FeeSchedule
	// Last is the futures last-price sample; Mark the mark sample. Both are fresh: the caller
	// refuses a stale one before calling.
	Last            paperfutures.PriceSample
	Mark            paperfutures.PriceSample
	DefaultLeverage int
	// MaxOpenOrders caps NEW futures orders per account; zero disables it.
	MaxOpenOrders int
}

// FuturesOrderResult is an order and what it did: its fill legs and the position they left,
// when it filled. Created is false for an idempotent replay; Expired is true when a worker
// path ended the order without a fill.
type FuturesOrderResult struct {
	Order    FuturesOrder
	Fills    []FuturesFill
	Position *FuturesPosition
	Created  bool
	Expired  bool
}

// FindOrder answers an idempotent retry outside the order path: the order (and its fills)
// already placed under clientOrderID in the current epoch. found is false when the id is
// unused. The handler calls it before reading prices, so a retry of an order that already
// exists gets its original answer even if the feed has since gone stale; PlaceOrder repeats
// the lookup under the locks for a retry that races the original.
func (s *PaperFuturesStore) FindOrder(ctx context.Context, clerkUserID, clientOrderID string) (FuturesOrderResult, bool, error) {
	var (
		res   FuturesOrderResult
		found bool
	)
	err := s.paper.readTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.GetPaperAccountByUser(ctx, clerkUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get paper account: %w", err)
		}
		row, err := q.GetPaperFuturesOrderByClientID(ctx, dbgen.GetPaperFuturesOrderByClientIDParams{
			AccountID: acct.ID, ClientOrderID: clientOrderID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("look up futures client order id: %w", err)
		}
		if row.Epoch != acct.Epoch {
			return &papertrade.Error{Code: papertrade.ErrInvalidOrder.Code,
				Message: "clientOrderId was already used before the account was reset"}
		}
		res, err = replayFuturesPlacement(ctx, q, row)
		found = err == nil
		return err
	})
	return res, found, err
}

// PlaceOrder records a futures order and fills it at once when it is a MARKET or a marketable
// LIMIT. In the lock order (spot account, then futures wallet): the idempotency check, the
// symbol's rules, validation, the open-order cap, the reduce-only and would-trigger checks,
// then either an immediate fill through the engine or a resting order with its reservation.
func (s *PaperFuturesStore) PlaceOrder(ctx context.Context, clerkUserID string, p FuturesPlaceParams) (FuturesOrderResult, error) {
	clientOrderID := p.ClientOrderID
	if clientOrderID == "" {
		clientOrderID = uuid.NewString()
	}
	req := p.Request

	var res FuturesOrderResult
	err := s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		acct, wallet, err := lockWallets(ctx, q, clerkUserID)
		if err != nil {
			return err
		}

		existing, err := q.GetPaperFuturesOrderByClientID(ctx, dbgen.GetPaperFuturesOrderByClientIDParams{
			AccountID: acct.ID, ClientOrderID: clientOrderID,
		})
		switch {
		case err == nil:
			if existing.Epoch != acct.Epoch {
				return &papertrade.Error{Code: papertrade.ErrInvalidOrder.Code,
					Message: "clientOrderId was already used before the account was reset"}
			}
			res, err = replayFuturesPlacement(ctx, q, existing)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("look up futures client order id: %w", err)
		}

		rules, err := loadSymbolRules(ctx, q, req.Symbol)
		if errors.Is(err, ErrFuturesSymbolNotFound) {
			return paperfutures.ErrSymbolUnavailable
		}
		if err != nil {
			return err
		}
		if err := paperfutures.ValidateOrder(req, rules.Filters); err != nil {
			return err
		}
		if p.MaxOpenOrders > 0 && req.Type != paperfutures.TypeMarket {
			open, err := q.CountOpenPaperFuturesOrders(ctx, dbgen.CountOpenPaperFuturesOrdersParams{AccountID: acct.ID, Epoch: acct.Epoch})
			if err != nil {
				return fmt.Errorf("count open futures orders: %w", err)
			}
			if open >= int64(p.MaxOpenOrders) {
				return paperfutures.ErrTooManyOpenOrders
			}
		}
		leverage, err := leverageFor(ctx, q, acct.ID, req.Symbol, p.DefaultLeverage, rules.Brackets)
		if err != nil {
			return err
		}
		posRow, pos, err := openPosition(ctx, q, acct.ID, req.Symbol)
		if err != nil {
			return err
		}
		if req.ReduceOnly && !paperfutures.ReduceOnlyAllowed(pos, req.Side) {
			return paperfutures.ErrReduceOnlyRejected
		}

		order := pendingFuturesOrder{acct: acct, wallet: wallet, req: req, clientOrderID: clientOrderID, leverage: leverage}
		tick := rules.Filters.TickSize

		switch req.Type {
		case paperfutures.TypeMarket:
			price := paperfutures.TakerPrice(req.Side, p.Last.Price, tick, p.Fees)
			if !req.ReduceOnly {
				if err := paperfutures.CheckMinNotional(req.Quantity.Mul(price), rules.Filters); err != nil {
					return err
				}
			}
			order.ref = p.Last
			res, err = placeFilledFutures(ctx, q, order, posRow, pos, price, p.Fees.Taker, paperfutures.Taker, rules.Brackets)
			return err

		case paperfutures.TypeLimit:
			order.ref = p.Last
			if paperfutures.Marketable(req.Side, req.Price, p.Last.Price) {
				price := paperfutures.LimitTakerPrice(req.Side, req.Price, p.Last.Price, tick, p.Fees)
				res, err = placeFilledFutures(ctx, q, order, posRow, pos, price, p.Fees.Taker, paperfutures.Taker, rules.Brackets)
				return err
			}
			res, err = placeRestingFutures(ctx, q, order, pos, req.Price, p.Fees, rules.Brackets)
			return err

		default: // a stop type
			working := p.Last
			if req.WorkingType == paperfutures.MarkPrice {
				working = p.Mark
			}
			if paperfutures.StopConditionMet(req.Type, req.Side, req.StopPrice, working.Price) {
				return &papertrade.Error{Code: paperfutures.ErrWouldTriggerImmediately.Code,
					Message: fmt.Sprintf("stop price %s would trigger at once against %s", req.StopPrice, working.Price)}
			}
			order.ref = working
			res, err = placeRestingFutures(ctx, q, order, pos, req.StopPrice, p.Fees, rules.Brackets)
			return err
		}
	})
	if err != nil {
		return FuturesOrderResult{}, err
	}
	return res, nil
}

type pendingFuturesOrder struct {
	acct          dbgen.PaperAccount
	wallet        dbgen.PaperFuturesAccount
	req           paperfutures.OrderRequest
	clientOrderID string
	leverage      int
	ref           paperfutures.PriceSample
}

func (p pendingFuturesOrder) insertParams(status string, lock decimal.Decimal) dbgen.InsertPaperFuturesOrderParams {
	workingType := p.req.WorkingType
	if workingType == "" {
		workingType = paperfutures.ContractPrice
	}
	params := dbgen.InsertPaperFuturesOrderParams{
		AccountID: p.acct.ID, Epoch: p.acct.Epoch, ClientOrderID: p.clientOrderID, Symbol: p.req.Symbol,
		Side: string(p.req.Side), Type: string(p.req.Type), WorkingType: string(workingType),
		ReduceOnly: p.req.ReduceOnly, ClosePosition: p.req.ClosePosition, Leverage: int32(p.leverage),
		Status: status, LockedAmount: lock, AcceptedPriceTime: p.ref.EventTime,
	}
	if !p.req.ClosePosition {
		params.Quantity = decimal.NullDecimal{Decimal: p.req.Quantity, Valid: true}
	}
	if p.req.Type == paperfutures.TypeLimit {
		params.Price = decimal.NullDecimal{Decimal: p.req.Price, Valid: true}
	}
	if p.req.Type.IsStop() {
		params.StopPrice = decimal.NullDecimal{Decimal: p.req.StopPrice, Valid: true}
	}
	return params
}

// placeFilledFutures books an order that fills on placement. The engine refusing it (margin,
// leverage) refuses the placement, so nothing is written.
func placeFilledFutures(
	ctx context.Context, q *dbgen.Queries, p pendingFuturesOrder, posRow *dbgen.PaperFuturesPosition,
	pos paperfutures.Position, price, feeRate decimal.Decimal, liquidity paperfutures.Liquidity, b paperfutures.Brackets,
) (FuturesOrderResult, error) {
	plan, err := paperfutures.PlanFill(paperfutures.FillInput{
		Position: pos, Side: p.req.Side, Quantity: p.req.Quantity, Price: price, FeeRate: feeRate,
		Leverage: p.leverage, ReduceOnly: p.req.ReduceOnly, Brackets: b, Balance: p.wallet.Balance,
	})
	if err != nil {
		return FuturesOrderResult{}, err
	}
	row, err := q.InsertPaperFuturesOrder(ctx, p.insertParams(FuturesStatusFilled, decimal.Zero))
	if err != nil {
		return FuturesOrderResult{}, fmt.Errorf("insert futures order: %w", err)
	}
	if err := insertFuturesActivity(ctx, q, p.acct, PaperActivityOrderCreated, row.ID, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
		return FuturesOrderResult{}, err
	}
	fills, position, err := bookFill(ctx, q, p.acct, row, posRow, plan, price, feeRate, liquidity, p.ref)
	if err != nil {
		return FuturesOrderResult{}, err
	}
	return FuturesOrderResult{Order: futuresOrderFromRow(row), Fills: fills, Position: position, Created: true}, nil
}

// placeRestingFutures reserves the order's margin and fee from the free balance and records
// it as NEW. Reduce-only and close-position orders reserve nothing. An order that could add
// exposure is also checked against the brackets now, so one that could never fill is refused
// rather than left to expire.
func placeRestingFutures(
	ctx context.Context, q *dbgen.Queries, p pendingFuturesOrder, pos paperfutures.Position,
	refPrice decimal.Decimal, fees paperfutures.FeeSchedule, b paperfutures.Brackets,
) (FuturesOrderResult, error) {
	lock := decimal.Zero
	if !p.req.ReduceOnly && !p.req.ClosePosition {
		exposure := p.req.Quantity
		if pos.Open() {
			if paperfutures.ReduceOnlyAllowed(pos, p.req.Side) {
				exposure = p.req.Quantity.Sub(pos.Quantity)
			} else {
				exposure = pos.Quantity.Add(p.req.Quantity)
			}
		}
		if exposure.IsPositive() {
			if err := paperfutures.CheckLeverage(exposure.Mul(refPrice), p.leverage, b); err != nil {
				return FuturesOrderResult{}, err
			}
		}
		lock = paperfutures.OrderLock(p.req.Quantity, refPrice, p.leverage, fees)
		if lock.GreaterThan(p.wallet.Balance) {
			return FuturesOrderResult{}, &papertrade.Error{Code: paperfutures.ErrInsufficientMargin.Code,
				Message: fmt.Sprintf("the order reserves %s USDT (margin and fee) but %s is free%s",
					lock, p.wallet.Balance, paperfutures.FundingHint(lock, p.wallet.Balance))}
		}
	}

	row, err := q.InsertPaperFuturesOrder(ctx, p.insertParams(FuturesStatusNew, lock))
	if err != nil {
		return FuturesOrderResult{}, fmt.Errorf("insert futures order: %w", err)
	}
	if lock.IsPositive() {
		if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{
			AccountID: p.acct.ID, Balance: p.wallet.Balance.Sub(lock),
		}); err != nil {
			return FuturesOrderResult{}, fmt.Errorf("reserve futures order: %w", err)
		}
	}
	if err := insertFuturesActivity(ctx, q, p.acct, PaperActivityOrderCreated, row.ID, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
		return FuturesOrderResult{}, err
	}
	return FuturesOrderResult{Order: futuresOrderFromRow(row), Created: true}, nil
}

func replayFuturesPlacement(ctx context.Context, q *dbgen.Queries, row dbgen.PaperFuturesOrder) (FuturesOrderResult, error) {
	res := FuturesOrderResult{Order: futuresOrderFromRow(row)}
	if row.Status != FuturesStatusFilled {
		return res, nil
	}
	fills, err := q.ListPaperFuturesFillsByOrder(ctx, row.ID)
	if err != nil {
		return FuturesOrderResult{}, fmt.Errorf("list futures fills: %w", err)
	}
	for _, f := range fills {
		res.Fills = append(res.Fills, futuresFillFromRow(f))
	}
	return res, nil
}

// bookFill writes everything one engine fill plan decided: the position rows (an update, a
// close, a new row, or a close and a new row for a flip), one fill row per leg, commission and
// realized-PnL income, the free balance, the order's FILLED status, and an ORDER_FILLED entry.
// The engine's numbers are written as they are; nothing here recomputes money.
func bookFill(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, order dbgen.PaperFuturesOrder,
	posRow *dbgen.PaperFuturesPosition, plan paperfutures.FillPlan, price, feeRate decimal.Decimal,
	liquidity paperfutures.Liquidity, ref paperfutures.PriceSample,
) ([]FuturesFill, *FuturesPosition, error) {
	var (
		fills     []FuturesFill
		resulting *dbgen.PaperFuturesPosition
		lastFill  pgtype.UUID
	)
	for _, leg := range plan.Legs {
		var positionID pgtype.UUID
		switch leg.Kind {
		case paperfutures.LegClose:
			positionID = posRow.ID
			realized := posRow.RealizedPnl.Add(leg.RealizedPnL)
			if plan.ClosedExisting {
				reason := FuturesCloseClosed
				closed, err := q.ClosePaperFuturesPosition(ctx, dbgen.ClosePaperFuturesPositionParams{
					ID: posRow.ID, RealizedPnl: realized, ClosedTime: &ref.EventTime, CloseReason: &reason,
				})
				if err != nil {
					return nil, nil, fmt.Errorf("close futures position: %w", err)
				}
				resulting = &closed
			} else {
				updated, err := q.UpdatePaperFuturesPosition(ctx, dbgen.UpdatePaperFuturesPositionParams{
					ID: posRow.ID, Quantity: plan.Position.Quantity, EntryPrice: plan.Position.EntryPrice,
					IsolatedMargin: plan.Position.IsolatedMargin, RealizedPnl: realized,
				})
				if err != nil {
					return nil, nil, fmt.Errorf("reduce futures position: %w", err)
				}
				resulting = &updated
			}
		case paperfutures.LegIncrease:
			positionID = posRow.ID
			updated, err := q.UpdatePaperFuturesPosition(ctx, dbgen.UpdatePaperFuturesPositionParams{
				ID: posRow.ID, Quantity: plan.Position.Quantity, EntryPrice: plan.Position.EntryPrice,
				IsolatedMargin: plan.Position.IsolatedMargin, RealizedPnl: posRow.RealizedPnl,
			})
			if err != nil {
				return nil, nil, fmt.Errorf("increase futures position: %w", err)
			}
			resulting = &updated
		case paperfutures.LegOpen:
			created, err := q.InsertPaperFuturesPosition(ctx, dbgen.InsertPaperFuturesPositionParams{
				AccountID: acct.ID, Epoch: acct.Epoch, Symbol: order.Symbol, Side: string(plan.Position.Side),
				Quantity: plan.Position.Quantity, EntryPrice: plan.Position.EntryPrice,
				IsolatedMargin: plan.Position.IsolatedMargin, Leverage: int32(plan.Position.Leverage),
				OpenedTime: ref.EventTime,
			})
			if err != nil {
				return nil, nil, fmt.Errorf("open futures position: %w", err)
			}
			positionID = created.ID
			resulting = &created
		}

		fillRow, err := q.InsertPaperFuturesFill(ctx, dbgen.InsertPaperFuturesFillParams{
			OrderID: order.ID, PositionID: positionID, AccountID: acct.ID, Epoch: acct.Epoch,
			Symbol: order.Symbol, Side: order.Side, Price: price, Quantity: leg.Quantity, Fee: leg.Fee,
			FeeRate: feeRate, Liquidity: string(liquidity), RealizedPnl: leg.RealizedPnL,
			PositionAmtAfter: leg.PositionAmtAfter, ReferencePrice: ref.Price, ReferenceTime: ref.EventTime,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("insert futures fill: %w", err)
		}
		lastFill = fillRow.ID
		fills = append(fills, futuresFillFromRow(fillRow))

		symbol := order.Symbol
		if leg.Fee.IsPositive() {
			if err := insertIncome(ctx, q, acct, FuturesIncomeCommission, &symbol, leg.Fee.Neg(), positionID, fillRow.ID); err != nil {
				return nil, nil, err
			}
		}
		if leg.Kind == paperfutures.LegClose && !leg.RealizedPnL.IsZero() {
			if err := insertIncome(ctx, q, acct, FuturesIncomeRealizedPnL, &symbol, leg.RealizedPnL, positionID, fillRow.ID); err != nil {
				return nil, nil, err
			}
		}
	}

	if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{AccountID: acct.ID, Balance: plan.Balance}); err != nil {
		return nil, nil, fmt.Errorf("set futures balance: %w", err)
	}
	if order.Status == FuturesStatusNew {
		if _, err := q.MarkPaperFuturesOrderFilled(ctx, dbgen.MarkPaperFuturesOrderFilledParams{
			ID: order.ID, WorkingTime: workingTimeOf(order, ref),
		}); err != nil {
			return nil, nil, fmt.Errorf("mark futures order filled: %w", err)
		}
	}
	var positionID pgtype.UUID
	if resulting != nil {
		positionID = resulting.ID
	}
	if err := insertFuturesActivity(ctx, q, acct, PaperActivityOrderFilled, order.ID, lastFill, positionID, pgtype.UUID{}); err != nil {
		return nil, nil, err
	}
	var out *FuturesPosition
	if resulting != nil {
		p := positionFromRow(*resulting)
		out = &p
	}
	return fills, out, nil
}

// workingTimeOf records the triggering sample's time on a stop; other types have none.
func workingTimeOf(order dbgen.PaperFuturesOrder, ref paperfutures.PriceSample) *int64 {
	if paperfutures.OrderType(order.Type).IsStop() {
		t := ref.EventTime
		return &t
	}
	return nil
}

// CancelOrder cancels the owner's open futures order and returns its reservation to the free
// balance. A non-open order is ErrOrderNotOpen; another user's is ErrPaperOrderNotFound.
func (s *PaperFuturesStore) CancelOrder(ctx context.Context, clerkUserID string, orderID uuid.UUID) (FuturesOrder, error) {
	var out FuturesOrder
	err := s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		acct, wallet, err := lockWallets(ctx, q, clerkUserID)
		if err != nil {
			return err
		}
		row, err := q.GetPaperFuturesOrderForUser(ctx, dbgen.GetPaperFuturesOrderForUserParams{
			ClerkUserID: clerkUserID, ID: pgUUID(orderID),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("read futures order: %w", err)
		}
		if row.Status != FuturesStatusNew {
			return paperfutures.ErrOrderNotOpen
		}
		canceled, err := cancelFuturesLocked(ctx, q, acct, wallet.Balance, row, "USER")
		out = canceled
		return err
	})
	return out, err
}

// AmendStopPrice moves the trigger price of the owner's open STOP_MARKET or
// TAKE_PROFIT_MARKET order: the signal bot's trailing stop and the Telegram /sl and /tp. working is a fresh sample of the order's working price: a stop that
// would trigger against it at once is ErrWouldTriggerImmediately and nothing changes. A
// non-open order is ErrOrderNotOpen; another user's is ErrPaperOrderNotFound.
//
// shortcut: no activity entry records the move; the order keeps its id, so the activity feed
// shows the stop's current price only. Add an ORDER_AMENDED entry if users ask for the trail.
func (s *PaperFuturesStore) AmendStopPrice(
	ctx context.Context, clerkUserID string, orderID uuid.UUID, stop decimal.Decimal, working paperfutures.PriceSample,
) (FuturesOrder, error) {
	var out FuturesOrder
	err := s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		if _, _, err := lockWallets(ctx, q, clerkUserID); err != nil {
			return err
		}
		row, err := q.GetPaperFuturesOrderForUser(ctx, dbgen.GetPaperFuturesOrderForUserParams{
			ClerkUserID: clerkUserID, ID: pgUUID(orderID),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("read futures order: %w", err)
		}
		typ := paperfutures.OrderType(row.Type)
		if row.Status != FuturesStatusNew || !typ.IsStop() {
			return paperfutures.ErrOrderNotOpen
		}
		if !stop.IsPositive() {
			return &papertrade.Error{Code: paperfutures.ErrInvalidOrder.Code, Message: fmt.Sprintf("stop price %s must be positive", stop)}
		}
		if paperfutures.StopConditionMet(typ, paperfutures.Side(row.Side), stop, working.Price) {
			return &papertrade.Error{Code: paperfutures.ErrWouldTriggerImmediately.Code,
				Message: fmt.Sprintf("stop price %s would trigger at once against %s", stop, working.Price)}
		}
		updated, err := q.SetPaperFuturesOrderStopPrice(ctx, dbgen.SetPaperFuturesOrderStopPriceParams{
			ID: row.ID, StopPrice: decimal.NullDecimal{Decimal: stop, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return paperfutures.ErrOrderNotOpen
		}
		if err != nil {
			return fmt.Errorf("amend futures stop price: %w", err)
		}
		out = futuresOrderFromRow(updated)
		return nil
	})
	return out, err
}

// cancelFuturesLocked cancels one open order under the locks and releases its reservation.
func cancelFuturesLocked(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, balance decimal.Decimal,
	row dbgen.PaperFuturesOrder, reason string,
) (FuturesOrder, error) {
	canceled, err := q.MarkPaperFuturesOrderCanceled(ctx, dbgen.MarkPaperFuturesOrderCanceledParams{ID: row.ID, Reason: &reason})
	if errors.Is(err, pgx.ErrNoRows) {
		return FuturesOrder{}, paperfutures.ErrOrderNotOpen
	}
	if err != nil {
		return FuturesOrder{}, fmt.Errorf("cancel futures order: %w", err)
	}
	if row.LockedAmount.IsPositive() {
		if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{
			AccountID: acct.ID, Balance: balance.Add(row.LockedAmount),
		}); err != nil {
			return FuturesOrder{}, fmt.Errorf("release futures order: %w", err)
		}
	}
	if err := insertFuturesActivity(ctx, q, acct, PaperActivityOrderCanceled, row.ID, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
		return FuturesOrder{}, err
	}
	return futuresOrderFromRow(canceled), nil
}

// FillLimit is the worker's maker fill of a resting LIMIT. The store re-checks everything
// under the locks: the order is still NEW, the sample still trades through its price, and the
// position still allows it. A reduce-only order whose position has closed or flipped expires;
// one the engine refuses for margin or leverage expires too, returning its reservation. A
// sample that no longer qualifies is a no-op (nil result, no error).
func (s *PaperFuturesStore) FillLimit(
	ctx context.Context, orderID uuid.UUID, sample paperfutures.PriceSample, fees paperfutures.FeeSchedule,
) (*FuturesOrderResult, error) {
	return s.workerFill(ctx, orderID, func(row dbgen.PaperFuturesOrder) (fillSpec, bool) {
		if paperfutures.OrderType(row.Type) != paperfutures.TypeLimit ||
			!paperfutures.LimitTriggers(paperfutures.Side(row.Side), row.Price.Decimal, row.AcceptedPriceTime, sample) {
			return fillSpec{}, false
		}
		return fillSpec{price: row.Price.Decimal, feeRate: fees.Maker, liquidity: paperfutures.Maker, ref: sample}, true
	})
}

// TriggerStop is the worker's trigger of a STOP_MARKET or TAKE_PROFIT_MARKET. working is the
// sample of the order's working price (last or mark); last is the latest last-price sample the
// market fill prices from. Like FillLimit, it re-checks under the locks.
func (s *PaperFuturesStore) TriggerStop(
	ctx context.Context, orderID uuid.UUID, working, last paperfutures.PriceSample, fees paperfutures.FeeSchedule,
) (*FuturesOrderResult, error) {
	return s.workerFill(ctx, orderID, func(row dbgen.PaperFuturesOrder) (fillSpec, bool) {
		typ := paperfutures.OrderType(row.Type)
		if !typ.IsStop() || !paperfutures.StopTriggers(typ, paperfutures.Side(row.Side), row.StopPrice.Decimal, row.AcceptedPriceTime, working) {
			return fillSpec{}, false
		}
		return fillSpec{taker: true, last: last, feeRate: fees.Taker, liquidity: paperfutures.Taker, ref: working, fees: fees}, true
	})
}

type fillSpec struct {
	price     decimal.Decimal
	feeRate   decimal.Decimal
	liquidity paperfutures.Liquidity
	ref       paperfutures.PriceSample
	// taker prices the fill from last at execution, slipped and snapped to tick.
	taker bool
	last  paperfutures.PriceSample
	fees  paperfutures.FeeSchedule
}

func (s *PaperFuturesStore) workerFill(
	ctx context.Context, orderID uuid.UUID, qualify func(dbgen.PaperFuturesOrder) (fillSpec, bool),
) (*FuturesOrderResult, error) {
	var out *FuturesOrderResult
	err := s.withFuturesOrderLocked(ctx, orderID, func(q *dbgen.Queries, acct dbgen.PaperAccount, wallet dbgen.PaperFuturesAccount, row dbgen.PaperFuturesOrder) error {
		if row.Status != FuturesStatusNew || row.Epoch != acct.Epoch {
			return nil
		}
		spec, ok := qualify(row)
		if !ok {
			return nil
		}
		rules, err := loadSymbolRules(ctx, q, row.Symbol)
		if err != nil {
			return err
		}
		posRow, pos, err := openPosition(ctx, q, acct.ID, row.Symbol)
		if err != nil {
			return err
		}

		side := paperfutures.Side(row.Side)
		qty := row.Quantity.Decimal
		reduceOnly := row.ReduceOnly
		if row.ClosePosition {
			if !pos.Open() || paperfutures.ClosePositionSide(pos) != side {
				res, err := expireFutures(ctx, q, acct, wallet.Balance, row, FuturesExpiryNoPosition, spec.ref)
				out = res
				return err
			}
			qty, reduceOnly = pos.Quantity, true
		}
		if reduceOnly && !paperfutures.ReduceOnlyAllowed(pos, side) {
			res, err := expireFutures(ctx, q, acct, wallet.Balance, row, FuturesExpiryReduceOnly, spec.ref)
			out = res
			return err
		}

		price := spec.price
		if spec.taker {
			price = paperfutures.TakerPrice(side, spec.last.Price, rules.Filters.TickSize, spec.fees)
		}
		plan, err := paperfutures.PlanFill(paperfutures.FillInput{
			Position: pos, Side: side, Quantity: qty, Price: price, FeeRate: spec.feeRate,
			Leverage: int(row.Leverage), ReduceOnly: reduceOnly, Brackets: rules.Brackets,
			Balance: wallet.Balance, Lock: row.LockedAmount,
		})
		var rejection *papertrade.Error
		switch {
		case errors.As(err, &rejection) && rejection.Code == paperfutures.ErrInsufficientMargin.Code:
			res, err := expireFutures(ctx, q, acct, wallet.Balance, row, FuturesExpiryInsufficientMargin, spec.ref)
			out = res
			return err
		case errors.As(err, &rejection) && rejection.Code == paperfutures.ErrLeverageNotAllowed.Code:
			res, err := expireFutures(ctx, q, acct, wallet.Balance, row, FuturesExpiryLeverage, spec.ref)
			out = res
			return err
		case err != nil:
			return engineFault("plan futures fill", err)
		}

		fills, position, err := bookFill(ctx, q, acct, row, posRow, plan, price, spec.feeRate, spec.liquidity, spec.ref)
		if err != nil {
			return err
		}
		updated, err := q.GetPaperFuturesOrderByID(ctx, row.ID)
		if err != nil {
			return fmt.Errorf("reread futures order: %w", err)
		}
		out = &FuturesOrderResult{Order: futuresOrderFromRow(updated), Fills: fills, Position: position}
		return nil
	})
	return out, err
}

// expireFutures ends an order without a fill and returns its reservation.
func expireFutures(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, balance decimal.Decimal,
	row dbgen.PaperFuturesOrder, reason string, ref paperfutures.PriceSample,
) (*FuturesOrderResult, error) {
	expired, err := q.MarkPaperFuturesOrderExpired(ctx, dbgen.MarkPaperFuturesOrderExpiredParams{
		ID: row.ID, Reason: &reason, WorkingTime: workingTimeOf(row, ref),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("expire futures order: %w", err)
	}
	if row.LockedAmount.IsPositive() {
		if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{
			AccountID: acct.ID, Balance: balance.Add(row.LockedAmount),
		}); err != nil {
			return nil, fmt.Errorf("release futures order: %w", err)
		}
	}
	if err := insertFuturesActivity(ctx, q, acct, PaperActivityOrderExpired, row.ID, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
		return nil, err
	}
	return &FuturesOrderResult{Order: futuresOrderFromRow(expired), Expired: true}, nil
}

// withFuturesOrderLocked is the worker preamble: learn the order's account without a lock, take
// the spot account lock and then the futures wallet lock, then re-read the order under them.
func (s *PaperFuturesStore) withFuturesOrderLocked(
	ctx context.Context, orderID uuid.UUID,
	fn func(q *dbgen.Queries, acct dbgen.PaperAccount, wallet dbgen.PaperFuturesAccount, row dbgen.PaperFuturesOrder) error,
) error {
	advisory, err := s.queries.GetPaperFuturesOrderByID(ctx, pgUUID(orderID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPaperOrderNotFound
	}
	if err != nil {
		return fmt.Errorf("read futures order: %w", err)
	}
	return s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.LockPaperAccountByID(ctx, advisory.AccountID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("lock paper account: %w", err)
		}
		wallet, err := lockWalletOf(ctx, q, acct)
		if err != nil {
			return err
		}
		row, err := q.GetPaperFuturesOrderByID(ctx, pgUUID(orderID))
		if err != nil {
			return fmt.Errorf("reread futures order: %w", err)
		}
		return fn(q, acct, wallet, row)
	})
}

// openPosition reads the open position on a symbol, if any.
func openPosition(ctx context.Context, q *dbgen.Queries, accountID pgtype.UUID, symbol string) (*dbgen.PaperFuturesPosition, paperfutures.Position, error) {
	row, err := q.GetOpenPaperFuturesPosition(ctx, dbgen.GetOpenPaperFuturesPositionParams{AccountID: accountID, Symbol: symbol})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, paperfutures.Position{}, nil
	}
	if err != nil {
		return nil, paperfutures.Position{}, fmt.Errorf("read futures position: %w", err)
	}
	return &row, positionFromRow(row).Engine(), nil
}

func insertFuturesActivity(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, kind string,
	orderID, fillID, positionID, incomeID pgtype.UUID,
) error {
	if _, err := q.InsertPaperFuturesActivity(ctx, dbgen.InsertPaperFuturesActivityParams{
		AccountID: acct.ID, Epoch: acct.Epoch, Type: kind, FuturesOrderID: orderID,
		FuturesFillID: fillID, FuturesPositionID: positionID, FuturesIncomeID: incomeID,
	}); err != nil {
		return fmt.Errorf("insert futures activity %s: %w", kind, err)
	}
	return nil
}

func insertIncome(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, kind string, symbol *string,
	amount decimal.Decimal, positionID, fillID pgtype.UUID,
) error {
	if _, err := q.InsertPaperFuturesIncome(ctx, dbgen.InsertPaperFuturesIncomeParams{
		AccountID: acct.ID, Epoch: acct.Epoch, Type: kind, Symbol: symbol, Amount: amount,
		PositionID: positionID, FillID: fillID,
	}); err != nil {
		return fmt.Errorf("insert futures income %s: %w", kind, err)
	}
	return nil
}
