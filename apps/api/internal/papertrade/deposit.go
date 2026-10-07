package papertrade

import (
	"fmt"

	"github.com/shopspring/decimal"
)

// DepositLimits are the server's virtual top-up limits, in USDT. Both come from deployment
// configuration, never from the client.
//
// BalanceCap bounds what the account has been given, starting balance plus net deposits, not
// what it is worth. That is deliberate: the check then needs no prices, and losing money
// first cannot buy back allowance, because a loss changes equity and not net deposits.
type DepositLimits struct {
	// TopupMax is the most one request may add.
	TopupMax decimal.Decimal
	// BalanceCap is the most starting balance plus net deposits may total.
	BalanceCap decimal.Decimal
}

// Validate reports limits that cannot work. They are a deployment fault, not a client error,
// so the result is deliberately not an *Error; see Error. Config.Load refuses such values, so
// this is the engine refusing to run on an unvalidated zero value.
func (l DepositLimits) Validate() error {
	if !l.TopupMax.IsPositive() || !l.BalanceCap.IsPositive() {
		return fmt.Errorf("papertrade: invalid deposit limits: top-up max %s and balance cap %s must both be positive",
			l.TopupMax, l.BalanceCap)
	}
	return nil
}

// Remaining is the room left under BalanceCap for an account that started the epoch with
// startingBalance and has since taken netDeposits, never below zero. It is not capped by
// TopupMax: a client shows both numbers and offers the smaller.
func (l DepositLimits) Remaining(startingBalance, netDeposits decimal.Decimal) decimal.Decimal {
	room := l.BalanceCap.Sub(startingBalance).Sub(netDeposits)
	if room.IsNegative() {
		return decimal.Zero
	}
	return room
}

// CheckDeposit decides whether amount may be added to an account that started the epoch with
// startingBalance and has since taken netDeposits. A nil result means it may.
//
// Rejections are PAPER_INVALID_ORDER for an amount that is not a positive USDT figure the
// tables can hold exactly, and PAPER_DEPOSIT_LIMIT, with the figures in the message, for
// either limit. The per-request limit is checked first, so an oversized request is told so
// even when it would also break the account cap.
func CheckDeposit(amount, startingBalance, netDeposits decimal.Decimal, limits DepositLimits) error {
	if err := limits.Validate(); err != nil {
		return err
	}
	if !amount.IsPositive() {
		return reject(ErrInvalidOrder, "deposit amount %s %s must be greater than zero", amount, QuoteAsset)
	}
	// A value with more fractional digits than NUMERIC(38,18) keeps would be rounded on the
	// way in, and the stored amount would no longer equal the one the client may replay.
	if !amount.Round(Scale).Equal(amount) {
		return reject(ErrInvalidOrder, "deposit amount %s %s has more than %d decimal places", amount, QuoteAsset, Scale)
	}
	if amount.GreaterThan(limits.TopupMax) {
		return reject(ErrDepositLimit, "deposit %s %s is above the maximum of %s %s per top-up",
			amount, QuoteAsset, limits.TopupMax, QuoteAsset)
	}

	given := startingBalance.Add(netDeposits)
	if given.Add(amount).GreaterThan(limits.BalanceCap) {
		room := limits.Remaining(startingBalance, netDeposits)
		if room.IsZero() {
			return reject(ErrDepositLimit,
				"deposit %s %s refused: the starting balance plus top-ups is already %s %s, the limit is %s %s; reset the account to start over",
				amount, QuoteAsset, given, QuoteAsset, limits.BalanceCap, QuoteAsset)
		}
		return reject(ErrDepositLimit,
			"deposit %s %s would take the starting balance plus top-ups to %s %s, above the limit of %s %s; at most %s %s can be added",
			amount, QuoteAsset, given.Add(amount), QuoteAsset, limits.BalanceCap, QuoteAsset, room, QuoteAsset)
	}
	return nil
}

// ApplyDeposit returns the balances after crediting amount to free USDT. The input is not
// modified. The caller has already passed CheckDeposit; like the other Apply functions this
// writes down the movement and does not re-decide it.
func ApplyDeposit(bal Balances, amount decimal.Decimal) Balances {
	out := bal.Clone()
	usdt := out[QuoteAsset]
	usdt.Free = usdt.Free.Add(amount)
	out[QuoteAsset] = usdt
	return out
}
