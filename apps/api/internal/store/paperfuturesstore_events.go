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
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// LiquidationResult is a liquidation that happened.
type LiquidationResult struct {
	Position FuturesPosition
	Fill     FuturesFill
	Canceled []FuturesOrder
}

// LiquidatePosition liquidates a position the worker reported, after re-checking the condition
// from stored values against the sample. The worker's index can be stale (margin added, the
// position closed or resized since it was built), so its report is only a hint: a position
// that no longer meets the condition, or a sample no newer than the position's opening, is a
// no-op returning nil. When it does liquidate, in one transaction: the symbol's open orders are
// cancelled and their reservations returned, the position closes at its bankruptcy price with
// a realized loss of exactly its isolated margin, and a liquidation fill, LIQUIDATION income
// and POSITION_LIQUIDATED entry are written. The free balance only gains the released
// reservations: an isolated loss never reaches it.
func (s *PaperFuturesStore) LiquidatePosition(
	ctx context.Context, positionID uuid.UUID, mark paperfutures.PriceSample,
) (*LiquidationResult, error) {
	var out *LiquidationResult
	err := s.withPositionLocked(ctx, positionID, func(q *dbgen.Queries, acct dbgen.PaperAccount, wallet dbgen.PaperFuturesAccount, row dbgen.PaperFuturesPosition) error {
		if row.ClosedAt.Valid || row.Epoch != acct.Epoch || mark.EventTime <= row.OpenedTime {
			return nil
		}
		rules, err := loadSymbolRules(ctx, q, row.Symbol)
		if err != nil {
			return err
		}
		pos := positionFromRow(row).Engine()
		if !paperfutures.ShouldLiquidate(pos, mark.Price, rules.Brackets) {
			return nil
		}

		balance, canceled, err := cancelSymbolOrders(ctx, q, acct, wallet.Balance, row.Symbol, FuturesCancelLiquidation)
		if err != nil {
			return err
		}
		if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{AccountID: acct.ID, Balance: balance}); err != nil {
			return fmt.Errorf("set futures balance: %w", err)
		}

		plan := paperfutures.PlanLiquidation(pos)
		reason := FuturesCloseLiquidated
		closed, err := q.ClosePaperFuturesPosition(ctx, dbgen.ClosePaperFuturesPositionParams{
			ID: row.ID, RealizedPnl: row.RealizedPnl.Add(plan.RealizedPnL), ClosedTime: &mark.EventTime, CloseReason: &reason,
		})
		if err != nil {
			return fmt.Errorf("close liquidated position: %w", err)
		}
		fillRow, err := q.InsertPaperFuturesFill(ctx, dbgen.InsertPaperFuturesFillParams{
			PositionID: row.ID, AccountID: acct.ID, Epoch: acct.Epoch, Symbol: row.Symbol,
			Side: string(paperfutures.ClosePositionSide(pos)), Price: plan.Price, Quantity: row.Quantity,
			Fee: decimal.Zero, FeeRate: decimal.Zero, Liquidity: string(paperfutures.Taker), IsLiquidation: true,
			RealizedPnl: plan.RealizedPnL, PositionAmtAfter: decimal.Zero,
			ReferencePrice: mark.Price, ReferenceTime: mark.EventTime,
		})
		if err != nil {
			return fmt.Errorf("insert liquidation fill: %w", err)
		}
		symbol := row.Symbol
		income, err := q.InsertPaperFuturesIncome(ctx, dbgen.InsertPaperFuturesIncomeParams{
			AccountID: acct.ID, Epoch: acct.Epoch, Type: FuturesIncomeLiquidation, Symbol: &symbol,
			Amount: plan.RealizedPnL, PositionID: row.ID, FillID: fillRow.ID,
			MarkPrice: decimal.NullDecimal{Decimal: mark.Price, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("insert liquidation income: %w", err)
		}
		if err := insertFuturesActivity(ctx, q, acct, PaperActivityPositionLiquidated,
			pgtype.UUID{}, fillRow.ID, row.ID, income.ID); err != nil {
			return err
		}
		out = &LiquidationResult{Position: positionFromRow(closed), Fill: futuresFillFromRow(fillRow), Canceled: canceled}
		return nil
	})
	return out, err
}

// cancelSymbolOrders cancels an account's open orders on one symbol under the locks and returns
// the free balance with their reservations released.
func cancelSymbolOrders(
	ctx context.Context, q *dbgen.Queries, acct dbgen.PaperAccount, balance decimal.Decimal, symbol, reason string,
) (decimal.Decimal, []FuturesOrder, error) {
	open, err := q.ListOpenPaperFuturesOrdersForAccount(ctx, acct.ID)
	if err != nil {
		return decimal.Zero, nil, fmt.Errorf("list open futures orders: %w", err)
	}
	released := decimal.Zero
	for _, o := range open {
		if o.Symbol == symbol {
			released = released.Add(o.LockedAmount)
		}
	}
	rows, err := q.CancelOpenPaperFuturesOrdersForSymbol(ctx, dbgen.CancelOpenPaperFuturesOrdersForSymbolParams{
		AccountID: acct.ID, Symbol: symbol, Reason: &reason,
	})
	if err != nil {
		return decimal.Zero, nil, fmt.Errorf("cancel futures orders on %s: %w", symbol, err)
	}
	canceled := make([]FuturesOrder, 0, len(rows))
	for _, r := range rows {
		canceled = append(canceled, futuresOrderFromRow(r))
		if err := insertFuturesActivity(ctx, q, acct, PaperActivityOrderCanceled, r.ID, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
			return decimal.Zero, nil, err
		}
	}
	return balance.Add(released), canceled, nil
}

// FundingSettlement is what one funding time did across a symbol.
type FundingSettlement struct {
	Settled  int
	Already  int
	Skipped  int
	Forgiven decimal.Decimal
}

// SettleFunding charges or credits funding time T (normalized by paperfutures.FundingKey) on
// every position that held size on the symbol at T. Each position settles in its own transaction under its account's locks, so one
// account's failure does not hold up the rest and no lock is held across accounts. Settlement
// is idempotent per position and time: a replay hits the income table's unique key and changes
// nothing. A position from an epoch a reset has since ended is skipped.
func (s *PaperFuturesStore) SettleFunding(
	ctx context.Context, symbol string, fundingTime int64, rate, mark decimal.Decimal,
) (FundingSettlement, error) {
	// The live path passes the announced time and the catch-up the realized one, a few ms
	// apart; both must land on the same key.
	fundingTime = paperfutures.FundingKey(fundingTime)
	rows, err := s.queries.ListPaperFuturesPositionsOpenAt(ctx, dbgen.ListPaperFuturesPositionsOpenAtParams{
		Symbol: symbol, FundingTime: fundingTime,
	})
	if err != nil {
		return FundingSettlement{}, fmt.Errorf("list positions open at funding time: %w", err)
	}
	stats := FundingSettlement{Forgiven: decimal.Zero}
	for _, candidate := range rows {
		outcome, forgiven, err := s.settleOne(ctx, uuidOf(candidate.ID), fundingTime, rate, mark)
		if err != nil {
			return stats, err
		}
		switch outcome {
		case settleDone:
			stats.Settled++
			stats.Forgiven = stats.Forgiven.Add(forgiven)
		case settleAlready:
			stats.Already++
		default:
			stats.Skipped++
		}
	}
	return stats, nil
}

type settleOutcome int

const (
	settleSkipped settleOutcome = iota
	settleDone
	settleAlready
)

func (s *PaperFuturesStore) settleOne(
	ctx context.Context, positionID uuid.UUID, fundingTime int64, rate, mark decimal.Decimal,
) (settleOutcome, decimal.Decimal, error) {
	outcome, forgiven := settleSkipped, decimal.Zero
	err := s.withPositionLocked(ctx, positionID, func(q *dbgen.Queries, acct dbgen.PaperAccount, wallet dbgen.PaperFuturesAccount, row dbgen.PaperFuturesPosition) error {
		if row.Epoch != acct.Epoch {
			return nil
		}
		size, err := q.GetPaperFuturesPositionAmtBefore(ctx, dbgen.GetPaperFuturesPositionAmtBeforeParams{
			PositionID: row.ID, BeforeTime: fundingTime,
		})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !size.IsPositive()) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read position size at funding time: %w", err)
		}

		side := paperfutures.PositionSide(row.Side)
		payment := paperfutures.FundingPayment(side, size, mark, rate)
		open := !row.ClosedAt.Valid
		result := paperfutures.ApplyFunding(open, row.IsolatedMargin, wallet.Balance, payment)

		symbol := row.Symbol
		income, err := q.InsertPaperFuturesIncome(ctx, dbgen.InsertPaperFuturesIncomeParams{
			AccountID: acct.ID, Epoch: acct.Epoch, Type: FuturesIncomeFundingFee, Symbol: &symbol,
			Amount: result.Applied, PositionID: row.ID, FundingTime: &fundingTime,
			FundingRate: decimal.NullDecimal{Decimal: rate, Valid: true},
			MarkPrice:   decimal.NullDecimal{Decimal: mark, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			outcome = settleAlready
			return nil
		}
		if err != nil {
			return fmt.Errorf("insert funding income: %w", err)
		}
		if open {
			if _, err := q.UpdatePaperFuturesPosition(ctx, dbgen.UpdatePaperFuturesPositionParams{
				ID: row.ID, Quantity: row.Quantity, EntryPrice: row.EntryPrice,
				IsolatedMargin: result.Margin, RealizedPnl: row.RealizedPnl,
			}); err != nil {
				return fmt.Errorf("apply funding to margin: %w", err)
			}
		}
		if !result.Balance.Equal(wallet.Balance) {
			if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{AccountID: acct.ID, Balance: result.Balance}); err != nil {
				return fmt.Errorf("apply funding to balance: %w", err)
			}
		}
		if err := insertFuturesActivity(ctx, q, acct, PaperActivityFundingFee, pgtype.UUID{}, pgtype.UUID{}, row.ID, income.ID); err != nil {
			return err
		}
		outcome, forgiven = settleDone, result.Forgiven
		return nil
	})
	return outcome, forgiven, err
}

// CloseDelisted closes every open position on symbols the universe just retired, at each
// symbol's last fresh mark, and cancels their orders. A symbol with no mark in marks keeps its
// positions open until one is available: settling at a guessed price would move money on a
// number nobody observed. It returns how many positions it closed.
func (s *PaperFuturesStore) CloseDelisted(ctx context.Context, marks map[string]paperfutures.PriceSample) (int, error) {
	symbols := make([]string, 0, len(marks))
	for symbol := range marks {
		symbols = append(symbols, symbol)
	}
	if len(symbols) == 0 {
		return 0, nil
	}
	rows, err := s.queries.ListOpenPaperFuturesPositionsForSymbols(ctx, symbols)
	if err != nil {
		return 0, fmt.Errorf("list positions on delisted symbols: %w", err)
	}
	closedCount := 0
	for _, candidate := range rows {
		mark := marks[candidate.Symbol]
		err := s.withPositionLocked(ctx, uuidOf(candidate.ID), func(q *dbgen.Queries, acct dbgen.PaperAccount, wallet dbgen.PaperFuturesAccount, row dbgen.PaperFuturesPosition) error {
			if row.ClosedAt.Valid || row.Epoch != acct.Epoch {
				return nil
			}
			balance, _, err := cancelSymbolOrders(ctx, q, acct, wallet.Balance, row.Symbol, FuturesCancelDelisted)
			if err != nil {
				return err
			}
			realized, after, _ := paperfutures.CloseAtPrice(positionFromRow(row).Engine(), mark.Price, balance)
			if _, err := q.SetPaperFuturesBalance(ctx, dbgen.SetPaperFuturesBalanceParams{AccountID: acct.ID, Balance: after}); err != nil {
				return fmt.Errorf("set futures balance: %w", err)
			}
			reason := FuturesCloseDelisted
			if _, err := q.ClosePaperFuturesPosition(ctx, dbgen.ClosePaperFuturesPositionParams{
				ID: row.ID, RealizedPnl: row.RealizedPnl.Add(realized), ClosedTime: &mark.EventTime, CloseReason: &reason,
			}); err != nil {
				return fmt.Errorf("close delisted position: %w", err)
			}
			symbol := row.Symbol
			if !realized.IsZero() {
				if err := insertIncome(ctx, q, acct, FuturesIncomeRealizedPnL, &symbol, realized, row.ID, pgtype.UUID{}); err != nil {
					return err
				}
			}
			closedCount++
			return nil
		})
		if err != nil {
			return closedCount, err
		}
	}
	return closedCount, nil
}

// withPositionLocked is withFuturesOrderLocked for a position: learn its account, lock the
// spot account then the futures wallet, re-read the position under them.
func (s *PaperFuturesStore) withPositionLocked(
	ctx context.Context, positionID uuid.UUID,
	fn func(q *dbgen.Queries, acct dbgen.PaperAccount, wallet dbgen.PaperFuturesAccount, row dbgen.PaperFuturesPosition) error,
) error {
	advisory, err := s.queries.GetPaperFuturesPositionByID(ctx, pgUUID(positionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFuturesPositionNotFound
	}
	if err != nil {
		return fmt.Errorf("read futures position: %w", err)
	}
	return s.paper.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := q.LockPaperAccountByID(ctx, advisory.AccountID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFuturesPositionNotFound
		}
		if err != nil {
			return fmt.Errorf("lock paper account: %w", err)
		}
		wallet, err := lockWalletOf(ctx, q, acct)
		if err != nil {
			return err
		}
		row, err := q.GetPaperFuturesPositionByID(ctx, pgUUID(positionID))
		if err != nil {
			return fmt.Errorf("reread futures position: %w", err)
		}
		return fn(q, acct, wallet, row)
	})
}
