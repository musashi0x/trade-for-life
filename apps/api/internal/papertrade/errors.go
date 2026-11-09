package papertrade

import (
	"errors"
	"fmt"
)

// Error is a rejection the client caused and can act on. Code is the stable PAPER_*
// string the API puts in its error envelope; Message is safe to show the user.
//
// Errors that are not *Error (a corrupt fill, a negative fee schedule) are server
// faults and should surface as 500s. Keeping the two apart in the type, rather than by
// convention, is what stops an internal bug from being reported as "your order was
// invalid".
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is matches on Code, so a rejection carrying a specific message ("quantity 0.0015 is
// not a multiple of step 0.001") still satisfies errors.Is against the generic
// sentinel. The handler can then branch on the sentinel and show the detailed text.
func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}
	return t.Code == e.Code
}

// Sentinels for every PAPER_* code. The engine returns most of them; ErrTooManyOpenOrders,
// ErrOrderNotOpen and ErrDepositLimit depend on stored account state and are returned by the
// persistence layer, but live here so every code has exactly one definition.
var (
	ErrSymbolUnavailable = &Error{
		Code:    "PAPER_SYMBOL_UNAVAILABLE",
		Message: "symbol is not available for paper trading",
	}
	ErrInvalidPrice = &Error{
		Code:    "PAPER_INVALID_PRICE",
		Message: "price is not valid for this symbol",
	}
	ErrInvalidQuantity = &Error{
		Code:    "PAPER_INVALID_QUANTITY",
		Message: "quantity is not valid for this symbol",
	}
	ErrMinNotional = &Error{
		Code:    "PAPER_MIN_NOTIONAL",
		Message: "order value is below the symbol's minimum notional",
	}
	ErrInsufficientBalance = &Error{
		Code:    "PAPER_INSUFFICIENT_BALANCE",
		Message: "insufficient balance",
	}
	ErrPriceUnavailable = &Error{
		Code:    "PAPER_PRICE_UNAVAILABLE",
		Message: "no recent price is available for this symbol",
	}
	ErrTooManyOpenOrders = &Error{
		Code:    "PAPER_TOO_MANY_OPEN_ORDERS",
		Message: "too many open orders",
	}
	ErrOrderNotOpen = &Error{
		Code:    "PAPER_ORDER_NOT_OPEN",
		Message: "order is not open",
	}
	ErrInvalidOrder = &Error{
		Code:    "PAPER_INVALID_ORDER",
		Message: "order request is malformed",
	}
	ErrWouldTriggerImmediately = &Error{
		Code:    "PAPER_WOULD_TRIGGER_IMMEDIATELY",
		Message: "the stop price would trigger immediately",
	}
	ErrWouldMatchImmediately = &Error{
		Code:    "PAPER_WOULD_MATCH_IMMEDIATELY",
		Message: "a post-only order would match immediately",
	}
	ErrInvalidStopPrice = &Error{
		Code:    "PAPER_INVALID_STOP_PRICE",
		Message: "stop price is not valid for this symbol",
	}
	ErrInvalidTrailingDelta = &Error{
		Code:    "PAPER_INVALID_TRAILING_DELTA",
		Message: "trailing delta is outside the symbol's allowed range",
	}
	ErrInvalidOCOPrices = &Error{
		Code:    "PAPER_INVALID_OCO_PRICES",
		Message: "the OCO prices are not on the correct sides of the market price",
	}
	ErrDepositLimit = &Error{
		Code:    "PAPER_DEPOSIT_LIMIT",
		Message: "the deposit exceeds the allowed top-up",
	}
	// ErrInvalidBotConfig is a signal bot configuration out of bounds; the message names the
	// field and the limit.
	ErrInvalidBotConfig = &Error{
		Code:    "PAPER_INVALID_BOT_CONFIG",
		Message: "the signal bot configuration is not valid",
	}
	// ErrBacktestBusy is a backtest that cannot run now: the caller has one running, or its
	// history is still being fetched. Retrying later succeeds.
	ErrBacktestBusy = &Error{
		Code:    "PAPER_BACKTEST_BUSY",
		Message: "the backtest cannot run right now; try again in a minute",
	}
)

// reject builds a rejection with the sentinel's code and a specific message.
func reject(sentinel *Error, format string, args ...any) *Error {
	return &Error{Code: sentinel.Code, Message: fmt.Sprintf(format, args...)}
}

// errInvalidSchedule reports a fee schedule that is unusable. It is deliberately not an
// *Error: see Error.
func errInvalidSchedule(msg string) error {
	return fmt.Errorf("papertrade: invalid fee schedule: %s", msg)
}
