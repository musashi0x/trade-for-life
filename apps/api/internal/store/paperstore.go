package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// Activity entry types, spelled as the paper_activity CHECK constraint spells them.
const (
	PaperActivityOrderCreated  = "ORDER_CREATED"
	PaperActivityOrderFilled   = "ORDER_FILLED"
	PaperActivityOrderCanceled = "ORDER_CANCELED"
	PaperActivityAccountReset  = "ACCOUNT_RESET"

	PaperActivityAccountDeposit = "ACCOUNT_DEPOSIT"
)

// Markets on the shared activity feed, spelled as the paper_activity CHECK spells them.
const (
	PaperMarketSpot    = "SPOT"
	PaperMarketFutures = "FUTURES"
)

// PaperCancelReasonReset is recorded on the open orders a reset closes, so a pruned-later
// audit of old-epoch rows can tell them from orders the user cancelled.
const PaperCancelReasonReset = "ACCOUNT_RESET"

// Page bounds. Callers pass the client's limit through; the store clamps it so no request
// can turn a list endpoint into a full-table read.
const (
	paperDefaultPageSize    = 50
	paperMaxPageSize        = 200
	paperDefaultAccountPage = 100
	paperMaxAccountPage     = 1000
)

var (
	// ErrPaperOrderNotFound covers both "no such order" and "someone else's order". The two
	// are deliberately indistinguishable: telling them apart would confirm to user A that an
	// id belongs to user B.
	ErrPaperOrderNotFound = errors.New("paper order not found")

	// ErrPaperAccountNotFound is returned by reads for an owner who has never been through
	// EnsureAccount. Handlers call EnsureAccount first, so seeing it means a wiring bug.
	ErrPaperAccountNotFound = errors.New("paper account not found")

	// ErrInvalidPaperCursor is a cursor the store did not mint. It is a client error (400),
	// never a lookup: there is no row a forged cursor could legitimately point at.
	ErrInvalidPaperCursor = errors.New("paper cursor is not valid")
)

// PaperAccount is the account row. Epoch increments on every reset and is the filter every
// read applies, which is how pre-reset history disappears without being deleted.
type PaperAccount struct {
	ID              uuid.UUID
	ClerkUserID     string
	Epoch           int32
	StartingBalance decimal.Decimal
	// NetDeposits is the virtual USDT topped up in the current epoch; a reset zeroes it.
	NetDeposits decimal.Decimal
	// NetTransfers is the signed net of transfers with the futures wallet this epoch: negative
	// when more went to futures than came back. A reset zeroes it.
	NetTransfers decimal.Decimal
	CreatedAt    time.Time
}

// PaperOrder is one order row. LockedAsset and LockedAmount are exactly what was reserved at
// placement; fill and cancel hand them back to the engine unchanged rather than recomputing
// them, because a recomputed lock that differs by one unit would mint or burn funds.
type PaperOrder struct {
	ID                uuid.UUID
	AccountID         uuid.UUID
	ClientOrderID     string
	Symbol            string
	Side              papertrade.Side
	Type              papertrade.OrderType
	Price             decimal.NullDecimal
	QuoteQuantity     decimal.NullDecimal
	Quantity          decimal.Decimal
	Status            papertrade.OrderStatus
	CancelReason      *string
	LockedAsset       string
	LockedAmount      decimal.Decimal
	AcceptedAt        time.Time
	AcceptedPriceTime int64
	UpdatedAt         time.Time

	// Trigger state, set only on STOP_LOSS_LIMIT and TAKE_PROFIT_LIMIT orders. WorkingTime is
	// the Binance event time of the sample that triggered the order (nil until then);
	// TrailingTime is when trailing tracking became active, and TrailingExtreme with
	// TrailingExtremeTime is the worker's last checkpoint of the price it trails.
	StopPrice           decimal.NullDecimal
	TrailingDelta       *int32
	WorkingTime         *int64
	TrailingTime        *int64
	TrailingExtreme     decimal.NullDecimal
	TrailingExtremeTime *int64
	// OrderListID is the OCO list the order is a leg of, nil for a standalone order.
	OrderListID *uuid.UUID
}

// PaperFill is one fill. Orders fill in full, so an order has at most one.
type PaperFill struct {
	ID, OrderID    uuid.UUID
	Symbol         string
	Side           papertrade.Side
	Price          decimal.Decimal
	Quantity       decimal.Decimal
	QuoteAmount    decimal.Decimal
	Fee            decimal.Decimal
	FeeRate        decimal.Decimal
	ReferencePrice decimal.Decimal
	Liquidity      papertrade.Liquidity
	ReferenceTime  int64
	FilledAt       time.Time
}

// PaperActivity is one feed entry. Order is nil for the entries that are not about an order
// (ACCOUNT_RESET and ACCOUNT_DEPOSIT); Fill is set only for ORDER_FILLED and Deposit only for
// ACCOUNT_DEPOSIT. Order and Fill carry the row's current state, not its state when the entry
// was written.
type PaperActivity struct {
	Seq       int64
	Type      string
	Order     *PaperOrder
	Fill      *PaperFill
	Deposit   *PaperDeposit
	CreatedAt time.Time
	// OrderListID is the OCO list the entry's order belongs to, nil otherwise.
	OrderListID *uuid.UUID
}

// PaperAccountState is everything the account endpoint shows, read from one snapshot so the
// balances, positions and open-order count can never disagree with each other.
type PaperAccountState struct {
	Account        PaperAccount
	Balances       papertrade.Balances
	Positions      map[string]papertrade.Position
	OpenOrderCount int
}

// PlaceParams is a placement after the API has resolved the symbol, read a fresh price, and
// loaded the server's fee schedule. ClientOrderID may be empty; the store then generates one,
// since the column is NOT NULL and unique per account.
type PlaceParams struct {
	Request       papertrade.OrderRequest
	ClientOrderID string
	Filters       papertrade.Filters
	Fees          papertrade.FeeSchedule
	Reference     papertrade.PriceSample
	// MaxOpenOrders caps NEW orders per account. Zero or negative disables the cap.
	MaxOpenOrders int
}

// PlaceResult is the stored order and, when it filled on placement, its fill. Created is
// false for an idempotent replay of a clientOrderId already used in the current epoch.
type PlaceResult struct {
	Order   PaperOrder
	Fill    *PaperFill
	Created bool
}

// OpenOrderRef is what the worker's matcher keeps per open order: enough to evaluate its
// trigger and its fill without a database read on every price sample. It is also the bus
// payload, so every optional field uses its zero value for "absent" (no stop price, no
// trailing delta, not yet working, no checkpoint, not a list leg) and the JSON stays flat.
type OpenOrderRef struct {
	OrderID, AccountID uuid.UUID
	Symbol             string
	Side               papertrade.Side
	// Type is empty in a message from an API that predates stop orders, which only ever
	// announced LIMIT orders; the matcher reads empty as LIMIT.
	Type              papertrade.OrderType
	Price, Quantity   decimal.Decimal
	AcceptedPriceTime int64

	StopPrice     decimal.Decimal
	TrailingDelta int32
	// WorkingTime is the event time of the sample that triggered a stop order; zero until then.
	WorkingTime int64
	// The trailing checkpoint: tracking start, extreme and its event time; zero until written.
	TrailingTime        int64
	TrailingExtreme     decimal.Decimal
	TrailingExtremeTime int64
	OrderListID         uuid.UUID
}

// OpenRef is the matcher's view of an open order.
func (o PaperOrder) OpenRef() OpenOrderRef {
	ref := OpenOrderRef{
		OrderID:           o.ID,
		AccountID:         o.AccountID,
		Symbol:            o.Symbol,
		Side:              o.Side,
		Type:              o.Type,
		Price:             o.Price.Decimal,
		Quantity:          o.Quantity,
		AcceptedPriceTime: o.AcceptedPriceTime,
		StopPrice:         o.StopPrice.Decimal,
		TrailingExtreme:   o.TrailingExtreme.Decimal,
	}
	if o.TrailingDelta != nil {
		ref.TrailingDelta = *o.TrailingDelta
	}
	if o.WorkingTime != nil {
		ref.WorkingTime = *o.WorkingTime
	}
	if o.TrailingTime != nil {
		ref.TrailingTime = *o.TrailingTime
	}
	if o.TrailingExtremeTime != nil {
		ref.TrailingExtremeTime = *o.TrailingExtremeTime
	}
	if o.OrderListID != nil {
		ref.OrderListID = *o.OrderListID
	}
	return ref
}

// EquityPoint is one hourly equity snapshot. NetDeposits is the account's top-up total as of
// the snapshot, and PnL is papertrade.TotalPnL against the epoch's starting balance, so a
// deposit between two points moves Equity but not PnL.
type EquityPoint struct {
	TakenAt      time.Time
	Equity       decimal.Decimal
	NetDeposits  decimal.Decimal
	NetTransfers decimal.Decimal
	PnL          decimal.Decimal
}

// AccountBalances is one account's holdings as the equity job values them. Epoch and
// NetDeposits are read in the same snapshot as the balances, so a snapshot is never filed
// under the wrong epoch and its PnL baseline always matches the equity it was valued from.
type AccountBalances struct {
	AccountID    uuid.UUID
	Epoch        int32
	NetDeposits  decimal.Decimal
	NetTransfers decimal.Decimal
	Balances     papertrade.Balances
}

// PaperStore persists paper trading. Every mutation is one transaction that locks the
// account row FOR UPDATE before reading anything, which serialises writes for one account
// across API replicas and the worker; status changes are conditional on status = 'NEW', so a
// lost race between a fill and a cancel resolves to exactly one outcome.
//
// The arithmetic lives in internal/papertrade. This type only loads rows, calls the engine,
// and writes back exactly what the engine returned.
type PaperStore struct {
	db       *DB
	queries  *dbgen.Queries
	accounts *AccountStore
}

// NewPaperStore builds the adapter.
func NewPaperStore(db *DB) *PaperStore {
	return &PaperStore{db: db, queries: dbgen.New(db.Pool), accounts: NewAccountStore(db)}
}

// EnsureAccount returns the owner's account, creating it with startingBalance free USDT on
// first use. The account row and its seed balance are written in one transaction, so no
// reader can observe an account that exists but holds nothing.
func (s *PaperStore) EnsureAccount(
	ctx context.Context, clerkUserID string, startingBalance decimal.Decimal,
) (PaperAccount, error) {
	if clerkUserID == "" {
		return PaperAccount{}, errors.New("ensure paper account: empty owner")
	}
	if !startingBalance.IsPositive() {
		return PaperAccount{}, fmt.Errorf("ensure paper account: starting balance %s is not positive", startingBalance)
	}
	// paper_accounts FKs user_settings; a user who never opened the settings page has no row.
	if err := s.accounts.EnsureUserSettings(ctx, clerkUserID); err != nil {
		return PaperAccount{}, fmt.Errorf("ensure paper account: %w", err)
	}

	var acct dbgen.PaperAccount
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		row, err := q.InsertPaperAccount(ctx, dbgen.InsertPaperAccountParams{
			ClerkUserID:     clerkUserID,
			StartingBalance: startingBalance,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			// Already exists. Under READ COMMITTED this statement sees the row a concurrent
			// first call just committed.
			row, err = q.GetPaperAccountByUser(ctx, clerkUserID)
			if err != nil {
				return fmt.Errorf("get paper account: %w", err)
			}
			acct = row
			return nil
		}
		if err != nil {
			return fmt.Errorf("insert paper account: %w", err)
		}
		if err := q.UpsertPaperBalance(ctx, dbgen.UpsertPaperBalanceParams{
			AccountID: row.ID,
			Asset:     papertrade.QuoteAsset,
			Free:      startingBalance,
			Locked:    decimal.Zero,
		}); err != nil {
			return fmt.Errorf("seed paper balance: %w", err)
		}
		acct = row
		return nil
	})
	if err != nil {
		return PaperAccount{}, err
	}
	return accountFromRow(acct), nil
}

// AccountState reads the owner's balances, positions and open-order count from one snapshot.
func (s *PaperStore) AccountState(ctx context.Context, clerkUserID string) (PaperAccountState, error) {
	var state PaperAccountState
	err := s.readTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.GetPaperAccountByUser(ctx, clerkUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperAccountNotFound
		}
		if err != nil {
			return fmt.Errorf("get paper account: %w", err)
		}
		state, err = loadAccountState(ctx, q, acct)
		return err
	})
	return state, err
}

// PlaceOrder records a new order and, when the engine fills it on placement, its fill.
//
// Inside the account lock, in order: the idempotency check (a replay returns the stored
// order before any validation, so a retry of an order that has since become invalid still
// gets its original answer), validation, the open-order cap, then the engine's plan against
// the balances read under the lock. Engine rejections (*papertrade.Error) come back
// unchanged so the handler can map their codes.
func (s *PaperStore) PlaceOrder(ctx context.Context, clerkUserID string, p PlaceParams) (PlaceResult, error) {
	clientOrderID := p.ClientOrderID
	if clientOrderID == "" {
		clientOrderID = uuid.NewString()
	}

	var res PlaceResult
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := lockAccountByUser(ctx, q, clerkUserID)
		if err != nil {
			return err
		}

		existing, err := q.GetPaperOrderByClientID(ctx, dbgen.GetPaperOrderByClientIDParams{
			AccountID:     acct.ID,
			ClientOrderID: clientOrderID,
		})
		switch {
		case err == nil:
			if existing.Epoch != acct.Epoch {
				// The unique key spans epochs, so this id cannot be reused; and replaying a
				// pre-reset order would resurrect history the reset hid.
				return &papertrade.Error{
					Code:    papertrade.ErrInvalidOrder.Code,
					Message: "clientOrderId was already used before the account was reset",
				}
			}
			res, err = replayPlacement(ctx, q, existing)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("look up client order id: %w", err)
		}

		if err := papertrade.ValidateOrder(p.Request, p.Filters); err != nil {
			return err
		}
		if p.MaxOpenOrders > 0 {
			open, err := q.CountOpenPaperOrders(ctx, acct.ID)
			if err != nil {
				return fmt.Errorf("count open paper orders: %w", err)
			}
			if open >= int64(p.MaxOpenOrders) {
				return papertrade.ErrTooManyOpenOrders
			}
		}

		bal, err := loadBalances(ctx, q, acct.ID)
		if err != nil {
			return err
		}
		plan, err := papertrade.PlanPlacement(p.Request, p.Filters, bal, p.Reference, p.Fees)
		if err != nil {
			return err
		}

		pending := pendingOrder{acct: acct, req: p.Request, clientOrderID: clientOrderID, plan: plan, ref: p.Reference}
		if plan.Fill != nil {
			res, err = placeFilled(ctx, q, pending, bal)
		} else {
			res, err = placeResting(ctx, q, pending, bal)
		}
		return err
	})
	if err != nil {
		return PlaceResult{}, err
	}
	return res, nil
}

// pendingOrder carries a planned placement into the write helpers.
type pendingOrder struct {
	acct          dbgen.PaperAccount
	req           papertrade.OrderRequest
	clientOrderID string
	plan          papertrade.Placement
	ref           papertrade.PriceSample
}

func (p pendingOrder) insertParams(status papertrade.OrderStatus) dbgen.InsertPaperOrderParams {
	params := dbgen.InsertPaperOrderParams{
		AccountID:         p.acct.ID,
		Epoch:             p.acct.Epoch,
		ClientOrderID:     p.clientOrderID,
		Symbol:            p.req.Symbol,
		Side:              string(p.req.Side),
		Type:              string(p.req.Type),
		Quantity:          p.plan.Quantity,
		Status:            string(status),
		LockedAmount:      decimal.Zero,
		AcceptedPriceTime: p.ref.EventTime,
	}
	if p.req.Type.HasLimitPrice() {
		params.Price = decimal.NullDecimal{Decimal: p.req.Price, Valid: true}
	}
	if p.req.QuoteQuantity.IsPositive() {
		params.QuoteQuantity = decimal.NullDecimal{Decimal: p.req.QuoteQuantity, Valid: true}
	}
	if p.req.StopPrice.IsPositive() {
		params.StopPrice = decimal.NullDecimal{Decimal: p.req.StopPrice, Valid: true}
	}
	if p.req.TrailingDelta > 0 {
		delta := p.req.TrailingDelta
		params.TrailingDelta = &delta
	}
	return params
}

// placeFilled books an order that filled on placement: the order row is written as FILLED,
// and its feed shows both the creation and the fill so a client that only reacts to
// ORDER_FILLED still sees it.
func placeFilled(ctx context.Context, q *dbgen.Queries, p pendingOrder, bal papertrade.Balances) (PlaceResult, error) {
	base := p.req.BaseAsset
	pos, err := loadPosition(ctx, q, p.acct.ID, base)
	if err != nil {
		return PlaceResult{}, err
	}
	nextBal, nextPos, err := papertrade.ApplyFill(bal, pos, base, *p.plan.Fill, "", decimal.Zero)
	if err != nil {
		// PlanPlacement checked affordability against these same balances, so a refusal here
		// is an engine inconsistency, not something the client can fix.
		return PlaceResult{}, engineFault("apply placement fill", err)
	}

	row, err := q.InsertPaperOrder(ctx, p.insertParams(papertrade.StatusFilled))
	if err != nil {
		return PlaceResult{}, fmt.Errorf("insert paper order: %w", err)
	}
	if err := writeBalances(ctx, q, p.acct.ID, bal, nextBal); err != nil {
		return PlaceResult{}, err
	}
	if err := writePosition(ctx, q, p.acct.ID, base, nextPos); err != nil {
		return PlaceResult{}, err
	}
	fillRow, err := insertFill(ctx, q, row, *p.plan.Fill)
	if err != nil {
		return PlaceResult{}, err
	}
	if err := insertActivity(ctx, q, p.acct, PaperActivityOrderCreated, row.ID, pgtype.UUID{}); err != nil {
		return PlaceResult{}, err
	}
	if err := insertActivity(ctx, q, p.acct, PaperActivityOrderFilled, row.ID, fillRow.ID); err != nil {
		return PlaceResult{}, err
	}

	fill := fillFromRow(fillRow, row.Symbol, row.Side)
	return PlaceResult{Order: orderFromRow(row), Fill: &fill, Created: true}, nil
}

// placeResting locks the engine's RestPlan amount and records the order as NEW, storing the
// lock on the order row so fill and cancel can release exactly that amount later.
func placeResting(ctx context.Context, q *dbgen.Queries, p pendingOrder, bal papertrade.Balances) (PlaceResult, error) {
	rest := p.plan.Rest
	nextBal, err := papertrade.LockFunds(bal, rest.LockAsset, rest.LockAmount)
	if err != nil {
		return PlaceResult{}, engineFault("lock placement funds", err)
	}

	params := p.insertParams(papertrade.StatusNew)
	params.LockedAsset = &rest.LockAsset
	params.LockedAmount = rest.LockAmount
	row, err := q.InsertPaperOrder(ctx, params)
	if err != nil {
		return PlaceResult{}, fmt.Errorf("insert paper order: %w", err)
	}
	if err := writeBalances(ctx, q, p.acct.ID, bal, nextBal); err != nil {
		return PlaceResult{}, err
	}
	if err := insertActivity(ctx, q, p.acct, PaperActivityOrderCreated, row.ID, pgtype.UUID{}); err != nil {
		return PlaceResult{}, err
	}
	return PlaceResult{Order: orderFromRow(row), Created: true}, nil
}

// replayPlacement answers a duplicate clientOrderId with the stored order and its fill.
// FindPlacedOrder answers an idempotent retry without touching the order path: it returns
// the order (and its fill, if any) already placed under clientOrderID in the account's
// current epoch. found is false when the id is unused.
//
// The handler calls it before checking the symbol and the price feed, because a retry of an
// order that already exists must return that order even if the symbol has since been delisted
// or the price has gone stale; those checks only matter for an order that has yet to be
// placed. PlaceOrder still repeats the lookup under the account lock, so a retry racing the
// original request is resolved there. An id used only before the last reset is rejected the
// same way PlaceOrder rejects it.
func (s *PaperStore) FindPlacedOrder(ctx context.Context, clerkUserID, clientOrderID string) (PlaceResult, bool, error) {
	var (
		res   PlaceResult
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
		row, err := q.GetPaperOrderByClientID(ctx, dbgen.GetPaperOrderByClientIDParams{
			AccountID:     acct.ID,
			ClientOrderID: clientOrderID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("look up client order id: %w", err)
		}
		if row.Epoch != acct.Epoch {
			return &papertrade.Error{
				Code:    papertrade.ErrInvalidOrder.Code,
				Message: "clientOrderId was already used before the account was reset",
			}
		}
		res, err = replayPlacement(ctx, q, row)
		found = err == nil
		return err
	})
	if err != nil {
		return PlaceResult{}, false, err
	}
	return res, found, nil
}

func replayPlacement(ctx context.Context, q *dbgen.Queries, row dbgen.PaperOrder) (PlaceResult, error) {
	res := PlaceResult{Order: orderFromRow(row)}
	if row.Status != string(papertrade.StatusFilled) {
		return res, nil
	}
	fillRow, err := q.GetPaperFillByOrder(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, nil
	}
	if err != nil {
		return PlaceResult{}, fmt.Errorf("get paper fill: %w", err)
	}
	fill := fillFromRow(fillRow, row.Symbol, row.Side)
	res.Fill = &fill
	return res, nil
}

// FillResult is what a worker fill attempt did. Fill is nil when nothing filled: the order was
// no longer open, or the sample no longer met its limit. Expired lists the OCO legs the fill
// ended in the same transaction, so the matcher can drop them at once.
type FillResult struct {
	Order   PaperOrder
	Fill    *PaperFill
	Expired []PaperOrder
}

// FillOrder is the worker's path for a resting order the matcher saw traded through: a LIMIT,
// a LIMIT_MAKER, or a stop order that has triggered. The matcher's view may be stale, so
// everything is re-checked under the account lock: an order no longer NEW, or a sample that
// no longer satisfies Triggers from the order's maker gate, returns a result with no fill — a
// benign no-op, not an error. The fill uses the order's stored reservation (or its list's),
// never a recomputed one.
//
// An open stop order that has not triggered is an error rather than a no-op. The matcher
// never sends one here; a worker that predates stop orders would, and the error is what makes
// that deploy skew visible instead of quietly leaving the order unmatched.
func (s *PaperStore) FillOrder(
	ctx context.Context, orderID uuid.UUID, sample papertrade.PriceSample, fees papertrade.FeeSchedule,
) (FillResult, error) {
	// MakerFill does not validate the schedule itself; a negative maker fee would pay the user.
	if err := fees.Validate(); err != nil {
		return FillResult{}, err
	}

	var res FillResult
	err := s.withOrderLocked(ctx, orderID, func(q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder) error {
		res = FillResult{Order: orderFromRow(row)}
		if row.Status != string(papertrade.StatusNew) || row.Epoch != acct.Epoch {
			return nil
		}
		gate, err := makerGate(row)
		if err != nil {
			return err
		}
		side := papertrade.Side(row.Side)
		limit := row.Price.Decimal
		if !papertrade.Triggers(side, limit, gate, sample) {
			return nil
		}

		plan := papertrade.MakerFill(side, limit, row.Quantity, sample, fees)
		leg, ok, err := fillLocked(ctx, q, acct, row, plan)
		if err != nil || !ok {
			return err
		}
		res = leg.result()
		return nil
	})
	if err != nil {
		return FillResult{}, err
	}
	return res, nil
}

// makerGate is the event time a sample must be newer than to fill an open order as maker: its
// acceptance for a LIMIT or LIMIT_MAKER, and for a triggered stop the later of acceptance and
// its working time, so the sample that triggered a stop can never also maker-fill it.
func makerGate(row dbgen.PaperOrder) (int64, error) {
	typ := papertrade.OrderType(row.Type)
	switch {
	case !row.Price.Valid || !typ.HasLimitPrice():
		return 0, fmt.Errorf("paper order %s is open but is not a priced limit-style order", uuidOf(row.ID))
	case typ.IsStop() && row.WorkingTime == nil:
		return 0, fmt.Errorf("paper order %s is a %s that has not triggered, so it cannot fill", uuidOf(row.ID), typ)
	case typ.IsStop():
		return max(row.AcceptedPriceTime, *row.WorkingTime), nil
	}
	return row.AcceptedPriceTime, nil
}

// CancelOrder cancels one of the owner's open orders and releases its lock. Another user's
// order, or one from before a reset, is ErrPaperOrderNotFound; one that is no longer open is
// papertrade.ErrOrderNotOpen. An OCO leg cancels its whole list; CancelOrderAndList reports the
// other legs too.
func (s *PaperStore) CancelOrder(
	ctx context.Context, clerkUserID string, orderID uuid.UUID, reason string,
) (PaperOrder, error) {
	res, err := s.CancelOrderAndList(ctx, clerkUserID, orderID, reason)
	if err != nil {
		return PaperOrder{}, err
	}
	return res.Order, nil
}

// CancelOrderSystem is the worker's delisting cancel. It has no owner to check; the bool is
// false when the order was no longer open by the time the lock was taken. An OCO leg cancels
// its whole list (both legs share the symbol, so the other leg was going too).
func (s *PaperStore) CancelOrderSystem(
	ctx context.Context, orderID uuid.UUID, reason string,
) (PaperOrder, bool, error) {
	var (
		order    PaperOrder
		canceled bool
	)
	err := s.withOrderLocked(ctx, orderID, func(q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder) error {
		order = orderFromRow(row)
		if row.Status != string(papertrade.StatusNew) || row.Epoch != acct.Epoch {
			return nil
		}
		if row.OrderListID.Valid {
			list, err := openListLocked(ctx, q, acct, row)
			if err != nil {
				return err
			}
			_, legs, err := cancelListLocked(ctx, q, acct, list, reason)
			if err != nil {
				return err
			}
			for _, leg := range legs {
				if leg.ID == row.ID {
					order, canceled = orderFromRow(leg), true
				}
			}
			return nil
		}
		updated, ok, err := cancelLocked(ctx, q, acct, row, reason)
		if err != nil {
			return err
		}
		if ok {
			order, canceled = orderFromRow(updated), true
		}
		return nil
	})
	if err != nil {
		return PaperOrder{}, false, err
	}
	return order, canceled, nil
}

// cancelLocked releases an open order's stored lock, marks it CANCELED and records the
// activity. The caller holds the account lock and has checked the order is NEW; false means
// the conditional update still found it not NEW, and nothing was written. An OCO leg holds no
// lock of its own and must go through cancelListLocked instead.
func cancelLocked(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder, reason string,
) (dbgen.PaperOrder, bool, error) {
	if row.OrderListID.Valid {
		return dbgen.PaperOrder{}, false, fmt.Errorf("paper order %s is an OCO leg; cancel its list", uuidOf(row.ID))
	}
	bal, err := loadBalances(ctx, q, acct.ID)
	if err != nil {
		return dbgen.PaperOrder{}, false, err
	}
	nextBal := bal
	if row.LockedAmount.IsPositive() {
		nextBal, err = papertrade.ReleaseLock(bal, lockedAsset(row), row.LockedAmount)
		if err != nil {
			return dbgen.PaperOrder{}, false, engineFault(fmt.Sprintf("release lock of paper order %s", uuidOf(row.ID)), err)
		}
	}

	updated, err := q.MarkPaperOrderCanceled(ctx, dbgen.MarkPaperOrderCanceledParams{
		ID:           row.ID,
		CancelReason: optionalString(reason),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.PaperOrder{}, false, nil
	}
	if err != nil {
		return dbgen.PaperOrder{}, false, fmt.Errorf("mark paper order canceled: %w", err)
	}
	if err := writeBalances(ctx, q, acct.ID, bal, nextBal); err != nil {
		return dbgen.PaperOrder{}, false, err
	}
	if err := insertActivity(ctx, q, acct, PaperActivityOrderCanceled, updated.ID, pgtype.UUID{}); err != nil {
		return dbgen.PaperOrder{}, false, err
	}
	return updated, true, nil
}

// ResetAccount returns the account to startingBalance free USDT under a new epoch, and empties
// the futures wallet with it (see clearFuturesForReset).
//
// Open orders and OCO lists are cancelled without releasing their locks one by one, because
// the same transaction deletes every balance row. The ACCOUNT_RESET entry is written under the new
// epoch: reads filter on the current epoch, and a client polling across the reset must see
// the entry that tells it to refetch.
func (s *PaperStore) ResetAccount(
	ctx context.Context, clerkUserID string, startingBalance decimal.Decimal,
) (PaperAccountState, error) {
	if _, err := s.EnsureAccount(ctx, clerkUserID, startingBalance); err != nil {
		return PaperAccountState{}, err
	}

	var state PaperAccountState
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := lockAccountByUser(ctx, q, clerkUserID)
		if err != nil {
			return err
		}
		reason := PaperCancelReasonReset
		if _, err := q.CancelOpenPaperOrders(ctx, dbgen.CancelOpenPaperOrdersParams{
			AccountID:    acct.ID,
			CancelReason: &reason,
		}); err != nil {
			return fmt.Errorf("cancel open paper orders: %w", err)
		}
		if _, err := q.CloseOpenPaperOrderLists(ctx, acct.ID); err != nil {
			return fmt.Errorf("close open paper order lists: %w", err)
		}
		// Both wallets share the epoch, so the futures one is cleared in the same transaction.
		if err := clearFuturesForReset(ctx, q, acct, time.Now().UnixMilli()); err != nil {
			return err
		}
		if err := q.DeletePaperBalances(ctx, acct.ID); err != nil {
			return fmt.Errorf("delete paper balances: %w", err)
		}
		if err := q.DeletePaperPositions(ctx, acct.ID); err != nil {
			return fmt.Errorf("delete paper positions: %w", err)
		}
		if err := q.UpsertPaperBalance(ctx, dbgen.UpsertPaperBalanceParams{
			AccountID: acct.ID,
			Asset:     papertrade.QuoteAsset,
			Free:      startingBalance,
			Locked:    decimal.Zero,
		}); err != nil {
			return fmt.Errorf("seed paper balance: %w", err)
		}
		bumped, err := q.BumpPaperAccountEpoch(ctx, dbgen.BumpPaperAccountEpochParams{
			ID:              acct.ID,
			StartingBalance: startingBalance,
		})
		if err != nil {
			return fmt.Errorf("bump paper account epoch: %w", err)
		}
		if err := insertActivity(ctx, q, bumped, PaperActivityAccountReset, pgtype.UUID{}, pgtype.UUID{}); err != nil {
			return err
		}
		state, err = loadAccountState(ctx, q, bumped)
		return err
	})
	if err != nil {
		return PaperAccountState{}, err
	}
	return state, nil
}

// ListOrders returns one page of the owner's current-epoch orders, newest first. cursor is
// the opaque value a previous call returned ("" for the first page); the returned cursor is
// "" when there are no more pages.
func (s *PaperStore) ListOrders(
	ctx context.Context, clerkUserID string, openOnly bool, cursor string, limit int,
) ([]PaperOrder, string, error) {
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)
	params := dbgen.ListPaperOrdersParams{
		ClerkUserID: clerkUserID,
		OpenOnly:    openOnly,
		RowLimit:    int32(limit + 1),
	}
	if cursor != "" {
		at, id, err := decodePaperCursor(cursorKindOrders, cursor)
		if err != nil {
			return nil, "", err
		}
		params.CursorAcceptedAt = pgTime(at)
		params.CursorID = pgUUID(id)
	}

	rows, err := s.queries.ListPaperOrders(ctx, params)
	if err != nil {
		return nil, "", fmt.Errorf("list paper orders: %w", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := make([]PaperOrder, len(rows))
	for i, row := range rows {
		out[i] = orderFromRow(row)
	}
	next := ""
	if more {
		last := out[len(out)-1]
		next = encodePaperCursor(cursorKindOrders, last.AcceptedAt, last.ID)
	}
	return out, next, nil
}

// ListFills returns one page of the owner's current-epoch fills, newest first; cursors work
// as in ListOrders.
func (s *PaperStore) ListFills(
	ctx context.Context, clerkUserID string, cursor string, limit int,
) ([]PaperFill, string, error) {
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)
	params := dbgen.ListPaperFillsParams{
		ClerkUserID: clerkUserID,
		RowLimit:    int32(limit + 1),
	}
	if cursor != "" {
		at, id, err := decodePaperCursor(cursorKindFills, cursor)
		if err != nil {
			return nil, "", err
		}
		params.CursorFilledAt = pgTime(at)
		params.CursorID = pgUUID(id)
	}

	rows, err := s.queries.ListPaperFills(ctx, params)
	if err != nil {
		return nil, "", fmt.Errorf("list paper fills: %w", err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := make([]PaperFill, len(rows))
	for i, row := range rows {
		out[i] = fillFromListRow(row)
	}
	next := ""
	if more {
		last := out[len(out)-1]
		next = encodePaperCursor(cursorKindFills, last.FilledAt, last.ID)
	}
	return out, next, nil
}

// ListActivity returns the owner's current-epoch feed entries with seq > after, ascending,
// each joined to its order and fill. The returned cursor is the last entry's seq, or after
// itself when nothing is new, so a client can always pass it straight back.
//
// The feed is gap-free per account because every activity insert happens under the account
// lock, so one account's entries commit in seq order; the three reads share one snapshot so
// an entry is never paired with an order row from a later moment than its fill.
func (s *PaperStore) ListActivity(
	ctx context.Context, clerkUserID string, after int64, limit int,
) ([]PaperActivity, int64, error) {
	if after < 0 {
		after = 0
	}
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)

	var out []PaperActivity
	err := s.readTx(ctx, func(q *dbgen.Queries) error {
		rows, err := q.ListPaperActivityAfter(ctx, dbgen.ListPaperActivityAfterParams{
			ClerkUserID: clerkUserID,
			AfterSeq:    after,
			Market:      PaperMarketSpot,
			RowLimit:    int32(limit),
		})
		if err != nil {
			return fmt.Errorf("list paper activity: %w", err)
		}

		var orderIDs, fillIDs, depositIDs []pgtype.UUID
		for _, r := range rows {
			if r.OrderID.Valid {
				orderIDs = append(orderIDs, r.OrderID)
			}
			if r.FillID.Valid {
				fillIDs = append(fillIDs, r.FillID)
			}
			if r.DepositID.Valid {
				depositIDs = append(depositIDs, r.DepositID)
			}
		}
		orders := make(map[uuid.UUID]PaperOrder, len(orderIDs))
		if len(orderIDs) > 0 {
			orderRows, err := q.ListPaperOrdersByIDs(ctx, dbgen.ListPaperOrdersByIDsParams{
				ClerkUserID: clerkUserID, Ids: orderIDs,
			})
			if err != nil {
				return fmt.Errorf("list paper activity orders: %w", err)
			}
			for _, r := range orderRows {
				o := orderFromRow(r)
				orders[o.ID] = o
			}
		}
		fills := make(map[uuid.UUID]PaperFill, len(fillIDs))
		if len(fillIDs) > 0 {
			fillRows, err := q.ListPaperFillsByIDs(ctx, dbgen.ListPaperFillsByIDsParams{
				ClerkUserID: clerkUserID, Ids: fillIDs,
			})
			if err != nil {
				return fmt.Errorf("list paper activity fills: %w", err)
			}
			for _, r := range fillRows {
				f := fillFromListRow(dbgen.ListPaperFillsRow(r))
				fills[f.ID] = f
			}
		}

		deposits := make(map[uuid.UUID]PaperDeposit, len(depositIDs))
		if len(depositIDs) > 0 {
			depositRows, err := q.ListPaperDepositsByIDs(ctx, dbgen.ListPaperDepositsByIDsParams{
				ClerkUserID: clerkUserID, Ids: depositIDs,
			})
			if err != nil {
				return fmt.Errorf("list paper activity deposits: %w", err)
			}
			for _, r := range depositRows {
				d := depositFromRow(r)
				deposits[d.ID] = d
			}
		}

		out = make([]PaperActivity, len(rows))
		for i, r := range rows {
			entry := PaperActivity{Seq: r.Seq, Type: r.Type, CreatedAt: r.CreatedAt.Time, OrderListID: optionalUUID(r.OrderListID)}
			if o, ok := orders[uuidOf(r.OrderID)]; ok && r.OrderID.Valid {
				entry.Order = &o
			}
			if f, ok := fills[uuidOf(r.FillID)]; ok && r.FillID.Valid {
				entry.Fill = &f
			}
			if d, ok := deposits[uuidOf(r.DepositID)]; ok && r.DepositID.Valid {
				entry.Deposit = &d
			}
			out[i] = entry
		}
		return nil
	})
	if err != nil {
		return nil, after, err
	}
	next := after
	if len(out) > 0 {
		next = out[len(out)-1].Seq
	}
	return out, next, nil
}

// EquityRange returns the owner's current-epoch snapshots in [from, to], oldest first.
func (s *PaperStore) EquityRange(ctx context.Context, clerkUserID string, from, to time.Time) ([]EquityPoint, error) {
	rows, err := s.queries.ListPaperEquity(ctx, dbgen.ListPaperEquityParams{
		ClerkUserID: clerkUserID,
		FromTime:    pgTime(from),
		ToTime:      pgTime(to),
	})
	if err != nil {
		return nil, fmt.Errorf("list paper equity: %w", err)
	}
	out := make([]EquityPoint, len(rows))
	for i, r := range rows {
		out[i] = EquityPoint{
			TakenAt:      r.TakenAt.Time,
			Equity:       r.Equity,
			NetDeposits:  r.NetDeposits,
			NetTransfers: r.NetTransfers,
			PnL:          papertrade.TotalPnL(r.Equity, r.StartingBalance, r.NetDeposits, r.NetTransfers),
		}
	}
	return out, nil
}

// ListOpenOrders returns every open order, for the matcher's full reload.
func (s *PaperStore) ListOpenOrders(ctx context.Context) ([]OpenOrderRef, error) {
	rows, err := s.queries.ListOpenPaperOrders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list open paper orders: %w", err)
	}
	out := make([]OpenOrderRef, 0, len(rows))
	for _, r := range rows {
		if ref, ok := openOrderRef(dbgen.ListOpenPaperOrdersForSymbolsRow(r)); ok {
			out = append(out, ref)
		}
	}
	return out, nil
}

// ListOpenOrdersForSymbols returns the open orders on the given symbols, for the delisting
// cancel.
func (s *PaperStore) ListOpenOrdersForSymbols(ctx context.Context, symbols []string) ([]OpenOrderRef, error) {
	if len(symbols) == 0 {
		return []OpenOrderRef{}, nil
	}
	rows, err := s.queries.ListOpenPaperOrdersForSymbols(ctx, symbols)
	if err != nil {
		return nil, fmt.Errorf("list open paper orders for symbols: %w", err)
	}
	out := make([]OpenOrderRef, 0, len(rows))
	for _, r := range rows {
		if ref, ok := openOrderRef(r); ok {
			out = append(out, ref)
		}
	}
	return out, nil
}

// ActiveAccountBalances returns one page of accounts the equity job should value — created,
// reset or traded since `since` — with their balances, ordered by id. Pass the last
// AccountID as afterID for the next page (uuid.Nil for the first); a short page is the last.
// Accounts and balances come from one snapshot so a reset or a deposit mid-page cannot pair
// the old epoch or net deposits with the new balances.
func (s *PaperStore) ActiveAccountBalances(
	ctx context.Context, since time.Time, afterID uuid.UUID, limit int,
) ([]AccountBalances, error) {
	limit = clampPage(limit, paperDefaultAccountPage, paperMaxAccountPage)

	var out []AccountBalances
	err := s.readTx(ctx, func(q *dbgen.Queries) error {
		accts, err := q.ListActivePaperAccounts(ctx, dbgen.ListActivePaperAccountsParams{
			AfterID:  pgUUID(afterID),
			Since:    pgTime(since),
			RowLimit: int32(limit),
		})
		if err != nil {
			return fmt.Errorf("list active paper accounts: %w", err)
		}
		out = make([]AccountBalances, len(accts))
		if len(accts) == 0 {
			return nil
		}
		ids := make([]pgtype.UUID, len(accts))
		index := make(map[uuid.UUID]int, len(accts))
		for i, a := range accts {
			ids[i] = a.ID
			index[uuidOf(a.ID)] = i
			out[i] = AccountBalances{
				AccountID: uuidOf(a.ID), Epoch: a.Epoch, NetDeposits: a.NetDeposits,
				NetTransfers: a.NetTransfers, Balances: papertrade.Balances{},
			}
		}
		rows, err := q.ListPaperBalancesForAccounts(ctx, ids)
		if err != nil {
			return fmt.Errorf("list paper balances for accounts: %w", err)
		}
		for _, r := range rows {
			if i, ok := index[uuidOf(r.AccountID)]; ok {
				out[i].Balances[r.Asset] = papertrade.Balance{Free: r.Free, Locked: r.Locked}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// InsertEquitySnapshot records one snapshot. netDeposits and netTransfers must be the values
// ActiveAccountBalances returned with the balances the equity was computed from, never a fresh
// read: a deposit or transfer between the two would pair equity that lacks it with a baseline
// that has it.
// A second snapshot for the same account and instant is silently ignored, so a rerun after a
// worker restart is harmless.
func (s *PaperStore) InsertEquitySnapshot(
	ctx context.Context, accountID uuid.UUID, epoch int32, takenAt time.Time, equity, netDeposits, netTransfers decimal.Decimal,
) error {
	if _, err := s.queries.InsertPaperEquitySnapshot(ctx, dbgen.InsertPaperEquitySnapshotParams{
		AccountID:    pgUUID(accountID),
		Epoch:        epoch,
		TakenAt:      pgTime(takenAt),
		Equity:       equity,
		NetDeposits:  netDeposits,
		NetTransfers: netTransfers,
	}); err != nil {
		return fmt.Errorf("insert paper equity snapshot: %w", err)
	}
	return nil
}

// Prune deletes snapshots older than the cutoff and old-epoch orders, fills, deposits,
// activity and OCO lists older than it, returning the number of rows deleted. Current-epoch
// history is kept: it is what the user is looking at.
//
// The statements run independently rather than in one transaction. Each is idempotent and
// touches only rows no reader can see, so a failure part-way leaves nothing inconsistent and
// the next run finishes the job.
func (s *PaperStore) Prune(ctx context.Context, olderThan time.Time) (int64, error) {
	cutoff := pgTime(olderThan)
	steps := []struct {
		name string
		run  func(context.Context, pgtype.Timestamptz) (int64, error)
	}{
		{"equity snapshots", s.queries.DeletePaperEquitySnapshotsBefore},
		{"activity", s.queries.DeleteStalePaperActivity},
		{"deposits", s.queries.DeleteStalePaperDeposits},
		{"fills", s.queries.DeleteStalePaperFills},
		{"orders", s.queries.DeleteStalePaperOrders},
		{"order lists", s.queries.DeleteStalePaperOrderLists},
	}
	var total int64
	for _, step := range steps {
		n, err := step.run(ctx, cutoff)
		if err != nil {
			return total, fmt.Errorf("prune paper %s: %w", step.name, err)
		}
		total += n
	}
	return total, nil
}

// inTx runs fn in a READ COMMITTED transaction. That level is deliberate for mutations: each
// statement sees data committed before it started, so balances read after the account lock is
// granted include whatever the previous lock holder wrote. REPEATABLE READ would pin the
// snapshot at the lock statement and fail with a serialization error instead.
//
// fn's error is returned as-is, so *papertrade.Error rejections and the store's sentinels
// reach the caller unwrapped.
func (s *PaperStore) inTx(ctx context.Context, fn func(q *dbgen.Queries) error) error {
	tx, err := s.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin paper transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := fn(s.queries.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit paper transaction: %w", err)
	}
	return nil
}

// readTx runs fn in a read-only REPEATABLE READ transaction, so a multi-statement read sees
// one consistent snapshot. Read-only transactions at this level never fail to serialize.
func (s *PaperStore) readTx(ctx context.Context, fn func(q *dbgen.Queries) error) error {
	tx, err := s.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin paper read transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := fn(s.queries.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit paper read transaction: %w", err)
	}
	return nil
}

// withOrderLocked is the worker preamble: learn the order's account without a lock, lock that
// account, then re-read the order under the lock. The first read is advisory only; the order
// passed to fn is the one read after the lock, which is the only one safe to act on.
func (s *PaperStore) withOrderLocked(
	ctx context.Context,
	orderID uuid.UUID,
	fn func(q *dbgen.Queries, acct dbgen.PaperAccount, row dbgen.PaperOrder) error,
) error {
	accountID, err := s.queries.GetPaperOrderAccountID(ctx, pgUUID(orderID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPaperOrderNotFound
	}
	if err != nil {
		return fmt.Errorf("get paper order account: %w", err)
	}

	return s.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.LockPaperAccountByID(ctx, accountID)
		if errors.Is(err, pgx.ErrNoRows) {
			// The account was deleted (user removed) between the two reads.
			return ErrPaperOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("lock paper account: %w", err)
		}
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
		return fn(q, acct, row)
	})
}

func lockAccountByUser(ctx context.Context, q *dbgen.Queries, clerkUserID string) (dbgen.PaperAccount, error) {
	acct, err := q.LockPaperAccountByUser(ctx, clerkUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.PaperAccount{}, ErrPaperAccountNotFound
	}
	if err != nil {
		return dbgen.PaperAccount{}, fmt.Errorf("lock paper account: %w", err)
	}
	return acct, nil
}

func loadAccountState(ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount) (PaperAccountState, error) {
	bal, err := loadBalances(ctx, q, acct.ID)
	if err != nil {
		return PaperAccountState{}, err
	}
	posRows, err := q.ListPaperPositions(ctx, acct.ID)
	if err != nil {
		return PaperAccountState{}, fmt.Errorf("list paper positions: %w", err)
	}
	positions := make(map[string]papertrade.Position, len(posRows))
	for _, r := range posRows {
		positions[r.Asset] = papertrade.Position{AvgCost: r.AvgCost, RealizedPnL: r.RealizedPnl}
	}
	open, err := q.CountOpenPaperOrders(ctx, acct.ID)
	if err != nil {
		return PaperAccountState{}, fmt.Errorf("count open paper orders: %w", err)
	}
	return PaperAccountState{
		Account:        accountFromRow(acct),
		Balances:       bal,
		Positions:      positions,
		OpenOrderCount: int(open),
	}, nil
}

func loadBalances(ctx context.Context, q *dbgen.Queries, accountID pgtype.UUID) (papertrade.Balances, error) {
	rows, err := q.ListPaperBalances(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("list paper balances: %w", err)
	}
	bal := make(papertrade.Balances, len(rows))
	for _, r := range rows {
		bal[r.Asset] = papertrade.Balance{Free: r.Free, Locked: r.Locked}
	}
	return bal, nil
}

// loadPosition returns the asset's cost basis, or the zero position before its first buy.
func loadPosition(ctx context.Context, q *dbgen.Queries, accountID pgtype.UUID, asset string) (papertrade.Position, error) {
	row, err := q.GetPaperPosition(ctx, dbgen.GetPaperPositionParams{AccountID: accountID, Asset: asset})
	if errors.Is(err, pgx.ErrNoRows) {
		return papertrade.Position{}, nil
	}
	if err != nil {
		return papertrade.Position{}, fmt.Errorf("get paper position: %w", err)
	}
	return papertrade.Position{AvgCost: row.AvgCost, RealizedPnL: row.RealizedPnl}, nil
}

// writeBalances persists every asset whose balance the engine changed, exactly as returned.
// Rows are kept at zero rather than deleted: an emptied asset still has a position row whose
// realized PnL the user expects to keep seeing.
func writeBalances(ctx context.Context, q *dbgen.Queries, accountID pgtype.UUID, before, after papertrade.Balances) error {
	for _, asset := range slices.Sorted(maps.Keys(after)) {
		b := after[asset]
		if old, ok := before[asset]; ok && old.Free.Equal(b.Free) && old.Locked.Equal(b.Locked) {
			continue
		}
		if err := q.UpsertPaperBalance(ctx, dbgen.UpsertPaperBalanceParams{
			AccountID: accountID,
			Asset:     asset,
			Free:      b.Free,
			Locked:    b.Locked,
		}); err != nil {
			return fmt.Errorf("upsert paper balance %s: %w", asset, err)
		}
	}
	return nil
}

func writePosition(ctx context.Context, q *dbgen.Queries, accountID pgtype.UUID, asset string, pos papertrade.Position) error {
	if err := q.UpsertPaperPosition(ctx, dbgen.UpsertPaperPositionParams{
		AccountID:   accountID,
		Asset:       asset,
		AvgCost:     pos.AvgCost,
		RealizedPnl: pos.RealizedPnL,
	}); err != nil {
		return fmt.Errorf("upsert paper position %s: %w", asset, err)
	}
	return nil
}

// insertFill stores the engine's FillPlan verbatim: the fee in particular is the engine's
// rounded-up value, and recomputing it here could disagree with what ApplyFill charged.
func insertFill(ctx context.Context, q *dbgen.Queries, order dbgen.PaperOrder, plan papertrade.FillPlan) (dbgen.PaperFill, error) {
	row, err := q.InsertPaperFill(ctx, dbgen.InsertPaperFillParams{
		OrderID:        order.ID,
		AccountID:      order.AccountID,
		Epoch:          order.Epoch,
		Price:          plan.Price,
		Quantity:       plan.Quantity,
		QuoteAmount:    plan.QuoteAmount,
		Fee:            plan.Fee,
		FeeRate:        plan.FeeRate,
		Liquidity:      string(plan.Liquidity),
		ReferencePrice: plan.ReferencePrice,
		ReferenceTime:  plan.ReferenceTime,
	})
	if err != nil {
		return dbgen.PaperFill{}, fmt.Errorf("insert paper fill: %w", err)
	}
	return row, nil
}

// insertActivity appends a feed entry under the account's current epoch. Callers hold the
// account lock; that is the whole of the gap-free cursor guarantee.
func insertActivity(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, kind string, orderID, fillID pgtype.UUID,
) error {
	if _, err := q.InsertPaperActivity(ctx, dbgen.InsertPaperActivityParams{
		AccountID: acct.ID,
		Epoch:     acct.Epoch,
		Type:      kind,
		OrderID:   orderID,
		FillID:    fillID,
	}); err != nil {
		return fmt.Errorf("insert paper activity %s: %w", kind, err)
	}
	return nil
}

// engineFault turns an engine rejection raised after planning into a plain server error.
// Once PlanPlacement has accepted an order, or an order row records a lock, the engine
// refusing to book it means stored state disagrees with itself; reporting that as, say,
// PAPER_INSUFFICIENT_BALANCE would tell the client to fix something it did not cause. %v
// breaks the chain on purpose so errors.As finds no *papertrade.Error.
func engineFault(op string, err error) error {
	var rejection *papertrade.Error
	if errors.As(err, &rejection) {
		return fmt.Errorf("%s: inconsistent paper state: %v", op, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// baseAssetOf recovers an order's base asset from its symbol. paper_orders stores no base
// asset, and it does not need to: the engine only accepts a symbol equal to base+"USDT", so
// every stored order's symbol has exactly that shape.
func baseAssetOf(symbol string) (string, error) {
	base, ok := strings.CutSuffix(symbol, papertrade.QuoteAsset)
	if !ok || base == "" {
		return "", fmt.Errorf("paper order symbol %q is not a %s pair", symbol, papertrade.QuoteAsset)
	}
	return base, nil
}

func lockedAsset(row dbgen.PaperOrder) string {
	if row.LockedAsset == nil {
		return ""
	}
	return *row.LockedAsset
}

func openOrderRef(r dbgen.ListOpenPaperOrdersForSymbolsRow) (OpenOrderRef, bool) {
	// Every open order is limit-style, so price is always set. A row without one cannot be
	// matched; skipping it keeps the reload going instead of failing the whole index.
	if !r.Price.Valid {
		return OpenOrderRef{}, false
	}
	return PaperOrder{
		ID:                  uuidOf(r.ID),
		AccountID:           uuidOf(r.AccountID),
		Symbol:              r.Symbol,
		Side:                papertrade.Side(r.Side),
		Type:                papertrade.OrderType(r.Type),
		Price:               r.Price,
		Quantity:            r.Quantity,
		AcceptedPriceTime:   r.AcceptedPriceTime,
		StopPrice:           r.StopPrice,
		TrailingDelta:       r.TrailingDelta,
		WorkingTime:         r.WorkingTime,
		TrailingTime:        r.TrailingTime,
		TrailingExtreme:     r.TrailingExtreme,
		TrailingExtremeTime: r.TrailingExtremeTime,
		OrderListID:         optionalUUID(r.OrderListID),
	}.OpenRef(), true
}

func accountFromRow(r dbgen.PaperAccount) PaperAccount {
	return PaperAccount{
		ID:              uuidOf(r.ID),
		ClerkUserID:     r.ClerkUserID,
		Epoch:           r.Epoch,
		StartingBalance: r.StartingBalance,
		NetDeposits:     r.NetDeposits,
		NetTransfers:    r.NetTransfers,
		CreatedAt:       r.CreatedAt.Time,
	}
}

func orderFromRow(r dbgen.PaperOrder) PaperOrder {
	return PaperOrder{
		ID:                uuidOf(r.ID),
		AccountID:         uuidOf(r.AccountID),
		ClientOrderID:     r.ClientOrderID,
		Symbol:            r.Symbol,
		Side:              papertrade.Side(r.Side),
		Type:              papertrade.OrderType(r.Type),
		Price:             r.Price,
		QuoteQuantity:     r.QuoteQuantity,
		Quantity:          r.Quantity,
		Status:            papertrade.OrderStatus(r.Status),
		CancelReason:      r.CancelReason,
		LockedAsset:       lockedAsset(r),
		LockedAmount:      r.LockedAmount,
		AcceptedAt:        r.AcceptedAt.Time,
		AcceptedPriceTime: r.AcceptedPriceTime,
		UpdatedAt:         r.UpdatedAt.Time,

		StopPrice:           r.StopPrice,
		TrailingDelta:       r.TrailingDelta,
		WorkingTime:         r.WorkingTime,
		TrailingTime:        r.TrailingTime,
		TrailingExtreme:     r.TrailingExtreme,
		TrailingExtremeTime: r.TrailingExtremeTime,
		OrderListID:         optionalUUID(r.OrderListID),
	}
}

func fillFromRow(r dbgen.PaperFill, symbol, side string) PaperFill {
	return PaperFill{
		ID:             uuidOf(r.ID),
		OrderID:        uuidOf(r.OrderID),
		Symbol:         symbol,
		Side:           papertrade.Side(side),
		Price:          r.Price,
		Quantity:       r.Quantity,
		QuoteAmount:    r.QuoteAmount,
		Fee:            r.Fee,
		FeeRate:        r.FeeRate,
		ReferencePrice: r.ReferencePrice,
		Liquidity:      papertrade.Liquidity(r.Liquidity),
		ReferenceTime:  r.ReferenceTime,
		FilledAt:       r.FilledAt.Time,
	}
}

func fillFromListRow(r dbgen.ListPaperFillsRow) PaperFill {
	return fillFromRow(dbgen.PaperFill{
		ID:             r.ID,
		OrderID:        r.OrderID,
		AccountID:      r.AccountID,
		Epoch:          r.Epoch,
		Price:          r.Price,
		Quantity:       r.Quantity,
		QuoteAmount:    r.QuoteAmount,
		Fee:            r.Fee,
		FeeRate:        r.FeeRate,
		Liquidity:      r.Liquidity,
		ReferencePrice: r.ReferencePrice,
		ReferenceTime:  r.ReferenceTime,
		FilledAt:       r.FilledAt,
	}, r.Symbol, r.Side)
}

func clampPage(limit, def, max int) int {
	switch {
	case limit <= 0:
		return def
	case limit > max:
		return max
	}
	return limit
}

func pgUUID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }

// optionalUUID maps a nullable UUID column to nil or the id.
func optionalUUID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	u := uuid.UUID(id.Bytes)
	return &u
}

func uuidOf(id pgtype.UUID) uuid.UUID {
	if !id.Valid {
		return uuid.Nil
	}
	return uuid.UUID(id.Bytes)
}

func pgTime(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// Cursor kinds keep an orders cursor from being accepted by the fills list, where it would
// silently page from an unrelated position.
const (
	cursorKindOrders = "o"
	cursorKindFills  = "f"
)

// encodePaperCursor makes the opaque keyset cursor for the newest-first lists: the row's sort
// timestamp in microseconds (Postgres' precision, so the value round-trips exactly) and its
// id as the tie-break. base64url keeps it safe in a query string without escaping.
func encodePaperCursor(kind string, at time.Time, id uuid.UUID) string {
	raw := kind + "|" + strconv.FormatInt(at.UnixMicro(), 10) + "|" + id.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodePaperCursor(kind, cursor string) (time.Time, uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrInvalidPaperCursor
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 || parts[0] != kind {
		return time.Time{}, uuid.Nil, ErrInvalidPaperCursor
	}
	micros, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrInvalidPaperCursor
	}
	id, err := uuid.Parse(parts[2])
	if err != nil {
		return time.Time{}, uuid.Nil, ErrInvalidPaperCursor
	}
	return time.UnixMicro(micros).UTC(), id, nil
}
