package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// PaperDeposit is one virtual USDT top-up. It belongs to the epoch it was made in; a reset
// hides it from every read along with the rest of that epoch's history.
type PaperDeposit struct {
	ID        uuid.UUID
	ClientRef string
	Amount    decimal.Decimal
	CreatedAt time.Time
}

// DepositParams is a top-up request after the API has parsed it. ClientRef may be empty; the
// store then generates one, since the column is NOT NULL and unique per account. Limits come
// from deployment configuration and are passed per call, like PlaceParams.MaxOpenOrders, so a
// test can set tiny ones.
type DepositParams struct {
	Amount    decimal.Decimal
	ClientRef string
	Limits    papertrade.DepositLimits
}

// DepositResult is the stored deposit. Created is false for an idempotent replay of a
// clientRef already used in the current epoch with the same amount.
type DepositResult struct {
	Deposit PaperDeposit
	Created bool
}

// Deposit adds virtual USDT to the owner's free balance and records it as a net deposit, so
// that equity rises while PnL does not.
//
// Everything happens in one transaction under the account lock, in this order: the
// idempotency check (a replay returns the stored deposit before any cap check, so a retry of a
// deposit that has since pushed the account to its cap still gets its original answer), the
// per-request and account caps against the net_deposits read under the lock, then the deposit
// row, the USDT credit, the new net_deposits and the ACCOUNT_DEPOSIT activity entry. The cap
// compares what the account was given, not what it is worth, so it needs no prices and no
// Redis read while the lock is held.
//
// Rejections (*papertrade.Error) come back unchanged so the handler can map their codes.
func (s *PaperStore) Deposit(ctx context.Context, clerkUserID string, p DepositParams) (DepositResult, error) {
	clientRef := p.ClientRef
	if clientRef == "" {
		clientRef = uuid.NewString()
	}

	var res DepositResult
	err := s.inTx(ctx, func(q *dbgen.Queries) error {
		acct, err := lockAccountByUser(ctx, q, clerkUserID)
		if err != nil {
			return err
		}

		existing, err := q.GetPaperDepositByClientRef(ctx, dbgen.GetPaperDepositByClientRefParams{
			AccountID: acct.ID,
			ClientRef: clientRef,
		})
		switch {
		case err == nil:
			res, err = replayDeposit(existing, acct.Epoch, p.Amount)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("look up deposit client ref: %w", err)
		}

		if err := papertrade.CheckDeposit(p.Amount, acct.StartingBalance, acct.NetDeposits, p.Limits); err != nil {
			return err
		}

		bal, err := loadBalances(ctx, q, acct.ID)
		if err != nil {
			return err
		}
		if err := writeBalances(ctx, q, acct.ID, bal, papertrade.ApplyDeposit(bal, p.Amount)); err != nil {
			return err
		}

		row, err := q.InsertPaperDeposit(ctx, dbgen.InsertPaperDepositParams{
			AccountID: acct.ID,
			Epoch:     acct.Epoch,
			ClientRef: clientRef,
			Amount:    p.Amount,
		})
		if err != nil {
			return fmt.Errorf("insert paper deposit: %w", err)
		}
		updated, err := q.SetPaperAccountNetDeposits(ctx, dbgen.SetPaperAccountNetDepositsParams{
			ID:          acct.ID,
			NetDeposits: acct.NetDeposits.Add(p.Amount),
		})
		if err != nil {
			return fmt.Errorf("set paper net deposits: %w", err)
		}
		if _, err := q.InsertPaperDepositActivity(ctx, dbgen.InsertPaperDepositActivityParams{
			AccountID: updated.ID,
			Epoch:     updated.Epoch,
			DepositID: row.ID,
		}); err != nil {
			return fmt.Errorf("insert paper activity %s: %w", PaperActivityAccountDeposit, err)
		}

		res = DepositResult{Deposit: depositFromRow(row), Created: true}
		return nil
	})
	if err != nil {
		return DepositResult{}, err
	}
	return res, nil
}

// replayDeposit answers a clientRef that already has a row. The unique key spans epochs, so
// the row may predate a reset, in which case reusing the ref is refused rather than replayed:
// the reset hid that deposit, and replaying it would resurrect it. A different amount under
// the same ref is a client bug, refused for the same reason a changed order body would be.
func replayDeposit(row dbgen.PaperDeposit, currentEpoch int32, amount decimal.Decimal) (DepositResult, error) {
	if row.Epoch != currentEpoch {
		return DepositResult{}, &papertrade.Error{
			Code:    papertrade.ErrInvalidOrder.Code,
			Message: "clientRef was already used before the account was reset",
		}
	}
	if !row.Amount.Equal(amount) {
		return DepositResult{}, &papertrade.Error{
			Code: papertrade.ErrInvalidOrder.Code,
			Message: fmt.Sprintf("clientRef was already used for a deposit of %s %s, not %s %s",
				row.Amount, papertrade.QuoteAsset, amount, papertrade.QuoteAsset),
		}
	}
	return DepositResult{Deposit: depositFromRow(row)}, nil
}

func depositFromRow(r dbgen.PaperDeposit) PaperDeposit {
	return PaperDeposit{
		ID:        uuidOf(r.ID),
		ClientRef: r.ClientRef,
		Amount:    r.Amount,
		CreatedAt: r.CreatedAt.Time,
	}
}
