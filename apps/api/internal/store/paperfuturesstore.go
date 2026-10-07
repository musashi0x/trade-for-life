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

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// Futures activity entry types beyond the ones spot already spells.
const (
	PaperActivityTransfer           = "TRANSFER"
	PaperActivityPositionLiquidated = "POSITION_LIQUIDATED"
	PaperActivityFundingFee         = "FUNDING_FEE"
)

// Futures income types, spelled as the paper_futures_income CHECK spells them.
const (
	FuturesIncomeTransfer    = "TRANSFER"
	FuturesIncomeRealizedPnL = "REALIZED_PNL"
	FuturesIncomeCommission  = "COMMISSION"
	FuturesIncomeFundingFee  = "FUNDING_FEE"
	FuturesIncomeLiquidation = "LIQUIDATION"
)

// Close reasons of a futures position.
const (
	FuturesCloseClosed     = "CLOSED"
	FuturesCloseLiquidated = "LIQUIDATED"
	FuturesCloseReset      = "RESET"
	FuturesCloseDelisted   = "DELISTED"
)

// Expiry and cancel reasons recorded on futures orders.
const (
	FuturesExpiryReduceOnly         = "REDUCE_ONLY"
	FuturesExpiryNoPosition         = "NO_POSITION"
	FuturesExpiryInsufficientMargin = "INSUFFICIENT_MARGIN"
	FuturesExpiryLeverage           = "LEVERAGE_NOT_ALLOWED"
	FuturesCancelLiquidation        = "LIQUIDATION"
	FuturesCancelDelisted           = "SYMBOL_DELISTED"
)

// Transfer directions.
const (
	TransferSpotToFutures = "SPOT_TO_FUTURES"
	TransferFuturesToSpot = "FUTURES_TO_SPOT"
)

// ErrFuturesPositionNotFound covers "no such position" and "someone else's position" alike.
var ErrFuturesPositionNotFound = errors.New("futures position not found")

// FuturesWallet is the futures wallet row. Balance is the free part only.
type FuturesWallet struct {
	AccountID    uuid.UUID
	Balance      decimal.Decimal
	NetTransfers decimal.Decimal
}

// FuturesPosition is one position lifetime.
type FuturesPosition struct {
	ID             uuid.UUID
	AccountID      uuid.UUID
	Symbol         string
	Side           paperfutures.PositionSide
	Quantity       decimal.Decimal
	EntryPrice     decimal.Decimal
	IsolatedMargin decimal.Decimal
	Leverage       int
	RealizedPnL    decimal.Decimal
	OpenedTime     int64
	OpenedAt       time.Time
	ClosedAt       *time.Time
	ClosedTime     *int64
	CloseReason    *string
}

// Engine is the position as the engine sees it.
func (p FuturesPosition) Engine() paperfutures.Position {
	return paperfutures.Position{
		Side: p.Side, Quantity: p.Quantity, EntryPrice: p.EntryPrice,
		IsolatedMargin: p.IsolatedMargin, Leverage: p.Leverage,
	}
}

// FuturesOrder is one futures order row.
type FuturesOrder struct {
	ID                uuid.UUID
	AccountID         uuid.UUID
	ClientOrderID     string
	Symbol            string
	Side              paperfutures.Side
	Type              paperfutures.OrderType
	Quantity          decimal.NullDecimal
	Price             decimal.NullDecimal
	StopPrice         decimal.NullDecimal
	WorkingType       paperfutures.WorkingType
	ReduceOnly        bool
	ClosePosition     bool
	Leverage          int
	Status            string
	CancelReason      *string
	ExpiryReason      *string
	LockedAmount      decimal.Decimal
	AcceptedAt        time.Time
	AcceptedPriceTime int64
	WorkingTime       *int64
	UpdatedAt         time.Time
}

// FuturesFill is one fill leg.
type FuturesFill struct {
	ID               uuid.UUID
	OrderID          *uuid.UUID
	PositionID       uuid.UUID
	Symbol           string
	Side             paperfutures.Side
	Price            decimal.Decimal
	Quantity         decimal.Decimal
	Fee              decimal.Decimal
	FeeRate          decimal.Decimal
	Liquidity        string
	IsLiquidation    bool
	RealizedPnL      decimal.Decimal
	PositionAmtAfter decimal.Decimal
	ReferencePrice   decimal.Decimal
	ReferenceTime    int64
	FilledAt         time.Time
}

// FuturesIncome is one signed movement of futures money with its cause.
type FuturesIncome struct {
	ID          uuid.UUID
	Type        string
	Symbol      *string
	Amount      decimal.Decimal
	PositionID  *uuid.UUID
	FillID      *uuid.UUID
	TransferID  *uuid.UUID
	FundingTime *int64
	FundingRate decimal.NullDecimal
	MarkPrice   decimal.NullDecimal
	CreatedAt   time.Time
}

// PaperTransfer is one transfer between the spot account and the futures wallet.
type PaperTransfer struct {
	ID        uuid.UUID
	Direction string
	Amount    decimal.Decimal
	ClientRef string
	CreatedAt time.Time
}

// FuturesAccountState is the futures account endpoint's view, read from one snapshot.
type FuturesAccountState struct {
	Account    PaperAccount
	Wallet     FuturesWallet
	Positions  []FuturesPosition
	OpenOrders []FuturesOrder
	// Locked is the sum of open orders' reservations.
	Locked   decimal.Decimal
	Leverage map[string]int
	// SpotFree is the spot account's free USDT, read in the same snapshot, so the transfer
	// dialog can show both sides without a second request.
	SpotFree decimal.Decimal
}

// FuturesSymbolRules is a futures symbol's trading rules and brackets as the engine uses them.
type FuturesSymbolRules struct {
	Symbol   string
	Eligible bool
	Filters  paperfutures.Filters
	Brackets paperfutures.Brackets
}

// PaperFuturesStore persists paper futures. Every mutation is one transaction that locks the
// spot account row and then the futures wallet row, in that order everywhere, so a transfer, a
// reset and a fill on the same user serialise without deadlocking. The arithmetic is
// internal/paperfutures'; this type loads rows, calls it, and writes back what it returned.
type PaperFuturesStore struct {
	paper   *PaperStore
	queries *dbgen.Queries
	now     func() time.Time
}

// NewPaperFuturesStore builds the adapter.
func NewPaperFuturesStore(db *DB) *PaperFuturesStore {
	return &PaperFuturesStore{paper: NewPaperStore(db), queries: dbgen.New(db.Pool), now: time.Now}
}

// EnsureWallet creates the owner's spot paper account (with startingBalance) and futures
// wallet (empty) when either is missing.
func (s *PaperFuturesStore) EnsureWallet(ctx context.Context, clerkUserID string, startingBalance decimal.Decimal) error {
	acct, err := s.paper.EnsureAccount(ctx, clerkUserID, startingBalance)
	if err != nil {
		return err
	}
	if _, err := s.queries.InsertPaperFuturesAccount(ctx, pgUUID(acct.ID)); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("insert futures wallet: %w", err)
	}
	return nil
}

// State reads the owner's futures account in one snapshot.
func (s *PaperFuturesStore) State(ctx context.Context, clerkUserID string) (FuturesAccountState, error) {
	var state FuturesAccountState
	err := s.paper.readTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.GetPaperAccountByUser(ctx, clerkUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPaperAccountNotFound
		}
		if err != nil {
			return fmt.Errorf("get paper account: %w", err)
		}
		state, err = loadFuturesState(ctx, q, acct)
		return err
	})
	return state, err
}

func loadFuturesState(ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount) (FuturesAccountState, error) {
	wallet, err := q.GetPaperFuturesAccount(ctx, acct.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return FuturesAccountState{}, ErrPaperAccountNotFound
	}
	if err != nil {
		return FuturesAccountState{}, fmt.Errorf("get futures wallet: %w", err)
	}
	posRows, err := q.ListOpenPaperFuturesPositionsForAccount(ctx, acct.ID)
	if err != nil {
		return FuturesAccountState{}, fmt.Errorf("list futures positions: %w", err)
	}
	orderRows, err := q.ListOpenPaperFuturesOrdersForAccount(ctx, acct.ID)
	if err != nil {
		return FuturesAccountState{}, fmt.Errorf("list open futures orders: %w", err)
	}
	levRows, err := q.ListPaperFuturesLeverage(ctx, acct.ID)
	if err != nil {
		return FuturesAccountState{}, fmt.Errorf("list futures leverage: %w", err)
	}

	spot, err := loadBalances(ctx, q, acct.ID)
	if err != nil {
		return FuturesAccountState{}, err
	}
	state := FuturesAccountState{
		SpotFree: spot.Get(papertrade.QuoteAsset).Free,
		Account:  accountFromRow(acct),
		Wallet:   walletFromRow(wallet),
		Locked:   decimal.Zero,
		Leverage: make(map[string]int, len(levRows)),
	}
	for _, r := range posRows {
		state.Positions = append(state.Positions, positionFromRow(r))
	}
	for _, r := range orderRows {
		state.OpenOrders = append(state.OpenOrders, futuresOrderFromRow(r))
		state.Locked = state.Locked.Add(r.LockedAmount)
	}
	for _, r := range levRows {
		state.Leverage[r.Symbol] = int(r.Leverage)
	}
	return state, nil
}

// SymbolRules reads a futures symbol's filters and resolved brackets.
func (s *PaperFuturesStore) SymbolRules(ctx context.Context, symbol string) (FuturesSymbolRules, error) {
	return loadSymbolRules(ctx, s.queries, symbol)
}

func loadSymbolRules(ctx context.Context, q *dbgen.Queries, symbol string) (FuturesSymbolRules, error) {
	row, err := q.GetFuturesSymbol(ctx, symbol)
	if errors.Is(err, pgx.ErrNoRows) {
		return FuturesSymbolRules{}, ErrFuturesSymbolNotFound
	}
	if err != nil {
		return FuturesSymbolRules{}, fmt.Errorf("read futures symbol %s: %w", symbol, err)
	}
	return rulesFromRow(row), nil
}

func rulesFromRow(row dbgen.FuturesSymbol) FuturesSymbolRules {
	all := []decimal.NullDecimal{
		row.TickSize, row.StepSize, row.MinQty, row.MaxQty,
		row.MarketStepSize, row.MarketMinQty, row.MarketMaxQty, row.MinNotional,
	}
	complete := true
	for _, v := range all {
		complete = complete && v.Valid
	}
	return FuturesSymbolRules{
		Symbol:   row.Symbol,
		Eligible: row.Eligible,
		Filters: paperfutures.Filters{
			Tradable:       row.Eligible && complete,
			TickSize:       row.TickSize.Decimal,
			MinPrice:       row.MinPrice.Decimal,
			MaxPrice:       row.MaxPrice.Decimal,
			StepSize:       row.StepSize.Decimal,
			MinQty:         row.MinQty.Decimal,
			MaxQty:         row.MaxQty.Decimal,
			MarketStepSize: row.MarketStepSize.Decimal,
			MarketMinQty:   row.MarketMinQty.Decimal,
			MarketMaxQty:   row.MarketMaxQty.Decimal,
			MinNotional:    row.MinNotional.Decimal,
		},
		Brackets: paperfutures.ResolveBrackets(row.Symbol, row.Brackets, row.BracketsUpdatedAt.Time),
	}
}

// lockWallets is the mutation preamble: the spot account first, then the futures wallet.
func lockWallets(ctx context.Context, q *dbgen.Queries, clerkUserID string) (dbgen.PaperAccount, dbgen.PaperFuturesAccount, error) {
	acct, err := lockAccountByUser(ctx, q, clerkUserID)
	if err != nil {
		return dbgen.PaperAccount{}, dbgen.PaperFuturesAccount{}, err
	}
	wallet, err := lockWalletOf(ctx, q, acct)
	return acct, wallet, err
}

func lockWalletOf(ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount) (dbgen.PaperFuturesAccount, error) {
	wallet, err := q.LockPaperFuturesAccount(ctx, acct.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.PaperFuturesAccount{}, ErrPaperAccountNotFound
	}
	if err != nil {
		return dbgen.PaperFuturesAccount{}, fmt.Errorf("lock futures wallet: %w", err)
	}
	return wallet, nil
}

// TransferParams is a transfer request after the API has parsed it.
type TransferParams struct {
	Direction string
	Amount    decimal.Decimal
	ClientRef string
}

// TransferResult is the stored transfer and both wallets' free balances after it. Created is
// false for an idempotent replay.
type TransferResult struct {
	Transfer       PaperTransfer
	SpotFree       decimal.Decimal
	FuturesBalance decimal.Decimal
	Created        bool
}

// Transfer moves USDT between the spot paper account and the futures wallet in one
// transaction: idempotency first (a replay returns the stored transfer before any check), then
// the source's free balance, then both balances, both net_transfers, the transfer row, a
// TRANSFER income entry on the futures side and a TRANSFER activity entry. net_deposits is not
// touched, so moving money back and forth never uses up the top-up cap.
func (s *PaperFuturesStore) Transfer(ctx context.Context, clerkUserID string, p TransferParams) (TransferResult, error) {
	if p.Direction != TransferSpotToFutures && p.Direction != TransferFuturesToSpot {
		return TransferResult{}, &papertrade.Error{Code: papertrade.ErrInvalidOrder.Code,
			Message: fmt.Sprintf("type %q is not %s or %s", p.Direction, TransferSpotToFutures, TransferFuturesToSpot)}
	}
	clientRef := p.ClientRef
	if clientRef == "" {
		clientRef = uuid.NewString()
	}

	var res TransferResult
	err := s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		acct, wallet, err := lockWallets(ctx, q, clerkUserID)
		if err != nil {
			return err
		}
		bal, err := loadBalances(ctx, q, acct.ID)
		if err != nil {
			return err
		}

		existing, err := q.GetPaperTransferByClientRef(ctx, dbgen.GetPaperTransferByClientRefParams{
			AccountID: acct.ID, ClientRef: &clientRef,
		})
		switch {
		case err == nil:
			if existing.Epoch != acct.Epoch || existing.Direction != p.Direction || !existing.Amount.Equal(p.Amount) {
				return &papertrade.Error{Code: papertrade.ErrInvalidOrder.Code,
					Message: "clientRef was already used for a different transfer or before the account was reset"}
			}
			res = TransferResult{
				Transfer: transferFromRow(existing), SpotFree: bal.Get(papertrade.QuoteAsset).Free,
				FuturesBalance: wallet.Balance,
			}
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("look up transfer client ref: %w", err)
		}

		spot := bal.Get(papertrade.QuoteAsset)
		signed := p.Amount
		if p.Direction == TransferSpotToFutures {
			if err := paperfutures.CheckTransfer(p.Amount, spot.Free); err != nil {
				return err
			}
		} else {
			if err := paperfutures.CheckTransfer(p.Amount, wallet.Balance); err != nil {
				return err
			}
			signed = p.Amount.Neg()
		}

		next := bal.Clone()
		spot.Free = spot.Free.Sub(signed)
		next[papertrade.QuoteAsset] = spot
		if err := writeBalances(ctx, q, acct.ID, bal, next); err != nil {
			return err
		}
		updated, err := q.SetPaperFuturesWallet(ctx, dbgen.SetPaperFuturesWalletParams{
			AccountID:    acct.ID,
			Balance:      wallet.Balance.Add(signed),
			NetTransfers: wallet.NetTransfers.Add(signed),
		})
		if err != nil {
			return fmt.Errorf("set futures wallet: %w", err)
		}
		if _, err := q.SetPaperAccountNetTransfers(ctx, dbgen.SetPaperAccountNetTransfersParams{
			ID: acct.ID, NetTransfers: acct.NetTransfers.Sub(signed),
		}); err != nil {
			return fmt.Errorf("set spot net transfers: %w", err)
		}
		row, err := q.InsertPaperTransfer(ctx, dbgen.InsertPaperTransferParams{
			AccountID: acct.ID, Epoch: acct.Epoch, Direction: p.Direction, Amount: p.Amount, ClientRef: &clientRef,
		})
		if err != nil {
			return fmt.Errorf("insert transfer: %w", err)
		}
		if _, err := q.InsertPaperFuturesIncome(ctx, dbgen.InsertPaperFuturesIncomeParams{
			AccountID: acct.ID, Epoch: acct.Epoch, Type: FuturesIncomeTransfer, Amount: signed, TransferID: row.ID,
		}); err != nil {
			return fmt.Errorf("insert transfer income: %w", err)
		}
		if _, err := q.InsertPaperTransferActivity(ctx, dbgen.InsertPaperTransferActivityParams{
			AccountID: acct.ID, Epoch: acct.Epoch, Market: PaperMarketFutures, TransferID: row.ID,
		}); err != nil {
			return fmt.Errorf("insert transfer activity: %w", err)
		}
		res = TransferResult{
			Transfer: transferFromRow(row), SpotFree: spot.Free, FuturesBalance: updated.Balance, Created: true,
		}
		return nil
	})
	return res, err
}

// SetLeverage stores a symbol's leverage. It is refused while the symbol has an open position
// or open orders, and above maxLeverage (the symbol's bracket maximum, resolved by the caller).
func (s *PaperFuturesStore) SetLeverage(ctx context.Context, clerkUserID, symbol string, leverage, maxLeverage int) error {
	if leverage < 1 || leverage > maxLeverage {
		return &papertrade.Error{Code: paperfutures.ErrLeverageNotAllowed.Code,
			Message: fmt.Sprintf("leverage %d is outside 1 to %d for %s", leverage, maxLeverage, symbol)}
	}
	return s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		acct, _, err := lockWallets(ctx, q, clerkUserID)
		if err != nil {
			return err
		}
		if _, err := q.GetOpenPaperFuturesPosition(ctx, dbgen.GetOpenPaperFuturesPositionParams{
			AccountID: acct.ID, Symbol: symbol,
		}); err == nil {
			return paperfutures.ErrLeverageLocked
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read futures position: %w", err)
		}
		open, err := q.CountOpenPaperFuturesOrdersForSymbol(ctx, dbgen.CountOpenPaperFuturesOrdersForSymbolParams{
			AccountID: acct.ID, Symbol: symbol,
		})
		if err != nil {
			return fmt.Errorf("count open futures orders: %w", err)
		}
		if open > 0 {
			return paperfutures.ErrLeverageLocked
		}
		return q.UpsertPaperFuturesLeverage(ctx, dbgen.UpsertPaperFuturesLeverageParams{
			AccountID: acct.ID, Symbol: symbol, Leverage: int32(leverage),
		})
	})
}

// leverageFor reads a symbol's stored leverage, or the default clamped to the symbol's maximum.
func leverageFor(ctx context.Context, q *dbgen.Queries, accountID pgtype.UUID, symbol string, def int, b paperfutures.Brackets) (int, error) {
	stored, err := q.GetPaperFuturesLeverage(ctx, dbgen.GetPaperFuturesLeverageParams{AccountID: accountID, Symbol: symbol})
	switch {
	case err == nil:
		return int(stored), nil
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, fmt.Errorf("read futures leverage: %w", err)
	}
	return min(max(def, 1), b.MaxLeverage()), nil
}

// AdjustMarginParams moves margin into (Add) or out of a position.
type AdjustMarginParams struct {
	Symbol string
	Amount decimal.Decimal
	Add    bool
	// Mark is the fresh mark the reduce check runs against; the caller refuses a stale one.
	Mark decimal.Decimal
}

// AdjustMargin adds isolated margin from the free balance or returns some to it.
func (s *PaperFuturesStore) AdjustMargin(ctx context.Context, clerkUserID string, p AdjustMarginParams) (FuturesPosition, error) {
	var out FuturesPosition
	err := s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		acct, wallet, err := lockWallets(ctx, q, clerkUserID)
		if err != nil {
			return err
		}
		row, err := q.GetOpenPaperFuturesPosition(ctx, dbgen.GetOpenPaperFuturesPositionParams{AccountID: acct.ID, Symbol: p.Symbol})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFuturesPositionNotFound
		}
		if err != nil {
			return fmt.Errorf("read futures position: %w", err)
		}
		pos := positionFromRow(row)

		margin, balance := pos.IsolatedMargin, wallet.Balance
		if p.Add {
			if err := paperfutures.CheckAddMargin(p.Amount, wallet.Balance); err != nil {
				return err
			}
			margin, balance = margin.Add(p.Amount), balance.Sub(p.Amount)
		} else {
			rules, err := loadSymbolRules(ctx, q, p.Symbol)
			if err != nil {
				return err
			}
			if err := paperfutures.CheckReduceMargin(pos.Engine(), p.Amount, p.Mark, rules.Brackets); err != nil {
				return err
			}
			margin, balance = margin.Sub(p.Amount), balance.Add(p.Amount)
		}
		updated, err := q.UpdatePaperFuturesPosition(ctx, dbgen.UpdatePaperFuturesPositionParams{
			ID: row.ID, Quantity: row.Quantity, EntryPrice: row.EntryPrice, IsolatedMargin: margin, RealizedPnl: row.RealizedPnl,
		})
		if err != nil {
			return fmt.Errorf("update futures position: %w", err)
		}
		if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{AccountID: acct.ID, Balance: balance}); err != nil {
			return fmt.Errorf("set futures balance: %w", err)
		}
		out = positionFromRow(updated)
		return nil
	})
	return out, err
}

// clearFuturesForReset is the futures half of a spot reset, run inside ResetAccount's
// transaction under its account lock: cancel open futures orders, close open positions with no
// PnL, and zero the wallet and its net transfers. A user who never opened a futures wallet has
// nothing to clear. It runs whatever PAPER_FUTURES_ENABLED says: the wallet balance is a scalar
// the epoch cannot hide, so skipping it would let a reset mint money.
func clearFuturesForReset(ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, nowMs int64) error {
	if _, err := q.LockPaperFuturesAccount(ctx, acct.ID); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return fmt.Errorf("lock futures wallet: %w", err)
	}
	reason := PaperCancelReasonReset
	if _, err := q.CancelOpenPaperFuturesOrders(ctx, dbgen.CancelOpenPaperFuturesOrdersParams{
		AccountID: acct.ID, Reason: &reason,
	}); err != nil {
		return fmt.Errorf("cancel open futures orders: %w", err)
	}
	if _, err := q.CloseOpenPaperFuturesPositionsForReset(ctx, dbgen.CloseOpenPaperFuturesPositionsForResetParams{
		AccountID: acct.ID, ClosedTime: &nowMs,
	}); err != nil {
		return fmt.Errorf("close futures positions: %w", err)
	}
	if _, err := q.SetPaperFuturesWallet(ctx, dbgen.SetPaperFuturesWalletParams{
		AccountID: acct.ID, Balance: decimal.Zero, NetTransfers: decimal.Zero,
	}); err != nil {
		return fmt.Errorf("zero futures wallet: %w", err)
	}
	return nil
}

func walletFromRow(r dbgen.PaperFuturesAccount) FuturesWallet {
	return FuturesWallet{AccountID: uuidOf(r.AccountID), Balance: r.Balance, NetTransfers: r.NetTransfers}
}

func positionFromRow(r dbgen.PaperFuturesPosition) FuturesPosition {
	p := FuturesPosition{
		ID: uuidOf(r.ID), AccountID: uuidOf(r.AccountID), Symbol: r.Symbol,
		Side: paperfutures.PositionSide(r.Side), Quantity: r.Quantity, EntryPrice: r.EntryPrice,
		IsolatedMargin: r.IsolatedMargin, Leverage: int(r.Leverage), RealizedPnL: r.RealizedPnl,
		OpenedTime: r.OpenedTime, OpenedAt: r.OpenedAt.Time, ClosedTime: r.ClosedTime, CloseReason: r.CloseReason,
	}
	if r.ClosedAt.Valid {
		t := r.ClosedAt.Time
		p.ClosedAt = &t
	}
	return p
}

func futuresOrderFromRow(r dbgen.PaperFuturesOrder) FuturesOrder {
	return FuturesOrder{
		ID: uuidOf(r.ID), AccountID: uuidOf(r.AccountID), ClientOrderID: r.ClientOrderID, Symbol: r.Symbol,
		Side: paperfutures.Side(r.Side), Type: paperfutures.OrderType(r.Type), Quantity: r.Quantity,
		Price: r.Price, StopPrice: r.StopPrice, WorkingType: paperfutures.WorkingType(r.WorkingType),
		ReduceOnly: r.ReduceOnly, ClosePosition: r.ClosePosition, Leverage: int(r.Leverage),
		Status: r.Status, CancelReason: r.CancelReason, ExpiryReason: r.ExpiryReason,
		LockedAmount: r.LockedAmount, AcceptedAt: r.AcceptedAt.Time, AcceptedPriceTime: r.AcceptedPriceTime,
		WorkingTime: r.WorkingTime, UpdatedAt: r.UpdatedAt.Time,
	}
}

func futuresFillFromRow(r dbgen.PaperFuturesFill) FuturesFill {
	return FuturesFill{
		ID: uuidOf(r.ID), OrderID: optionalUUID(r.OrderID), PositionID: uuidOf(r.PositionID), Symbol: r.Symbol,
		Side: paperfutures.Side(r.Side), Price: r.Price, Quantity: r.Quantity, Fee: r.Fee, FeeRate: r.FeeRate,
		Liquidity: r.Liquidity, IsLiquidation: r.IsLiquidation, RealizedPnL: r.RealizedPnl,
		PositionAmtAfter: r.PositionAmtAfter, ReferencePrice: r.ReferencePrice, ReferenceTime: r.ReferenceTime,
		FilledAt: r.FilledAt.Time,
	}
}

func incomeFromRow(r dbgen.PaperFuturesIncome) FuturesIncome {
	return FuturesIncome{
		ID: uuidOf(r.ID), Type: r.Type, Symbol: r.Symbol, Amount: r.Amount,
		PositionID: optionalUUID(r.PositionID), FillID: optionalUUID(r.FillID), TransferID: optionalUUID(r.TransferID),
		FundingTime: r.FundingTime, FundingRate: r.FundingRate, MarkPrice: r.MarkPrice, CreatedAt: r.CreatedAt.Time,
	}
}

func transferFromRow(r dbgen.PaperTransfer) PaperTransfer {
	t := PaperTransfer{ID: uuidOf(r.ID), Direction: r.Direction, Amount: r.Amount, CreatedAt: r.CreatedAt.Time}
	if r.ClientRef != nil {
		t.ClientRef = *r.ClientRef
	}
	return t
}
