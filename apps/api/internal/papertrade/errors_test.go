package papertrade

import (
	"errors"
	"fmt"
	"testing"
)

func TestError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sentinel *Error
		code     string
	}{
		{name: "symbol unavailable", sentinel: ErrSymbolUnavailable, code: "PAPER_SYMBOL_UNAVAILABLE"},
		{name: "invalid price", sentinel: ErrInvalidPrice, code: "PAPER_INVALID_PRICE"},
		{name: "invalid quantity", sentinel: ErrInvalidQuantity, code: "PAPER_INVALID_QUANTITY"},
		{name: "min notional", sentinel: ErrMinNotional, code: "PAPER_MIN_NOTIONAL"},
		{name: "insufficient balance", sentinel: ErrInsufficientBalance, code: "PAPER_INSUFFICIENT_BALANCE"},
		{name: "price unavailable", sentinel: ErrPriceUnavailable, code: "PAPER_PRICE_UNAVAILABLE"},
		{name: "too many open orders", sentinel: ErrTooManyOpenOrders, code: "PAPER_TOO_MANY_OPEN_ORDERS"},
		{name: "order not open", sentinel: ErrOrderNotOpen, code: "PAPER_ORDER_NOT_OPEN"},
		{name: "invalid order", sentinel: ErrInvalidOrder, code: "PAPER_INVALID_ORDER"},
		{name: "would trigger immediately", sentinel: ErrWouldTriggerImmediately, code: "PAPER_WOULD_TRIGGER_IMMEDIATELY"},
		{name: "would match immediately", sentinel: ErrWouldMatchImmediately, code: "PAPER_WOULD_MATCH_IMMEDIATELY"},
		{name: "invalid stop price", sentinel: ErrInvalidStopPrice, code: "PAPER_INVALID_STOP_PRICE"},
		{name: "invalid trailing delta", sentinel: ErrInvalidTrailingDelta, code: "PAPER_INVALID_TRAILING_DELTA"},
		{name: "invalid OCO prices", sentinel: ErrInvalidOCOPrices, code: "PAPER_INVALID_OCO_PRICES"},
		{name: "deposit limit", sentinel: ErrDepositLimit, code: "PAPER_DEPOSIT_LIMIT"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.sentinel.Code != tt.code {
				t.Fatalf("Code = %q, want %q", tt.sentinel.Code, tt.code)
			}
			if tt.sentinel.Message == "" {
				t.Error("Message is empty; the API shows it to the user")
			}
			if got, want := tt.sentinel.Error(), tt.code+": "+tt.sentinel.Message; got != want {
				t.Errorf("Error() = %q, want %q", got, want)
			}

			detailed := reject(tt.sentinel, "detail %d", 42)
			if detailed.Message != "detail 42" {
				t.Errorf("reject message = %q, want %q", detailed.Message, "detail 42")
			}
			if !errors.Is(detailed, tt.sentinel) {
				t.Error("errors.Is(detailed, sentinel) = false, want true")
			}
			wrapped := fmt.Errorf("placing order: %w", detailed)
			if !errors.Is(wrapped, tt.sentinel) {
				t.Error("errors.Is(wrapped, sentinel) = false, want true")
			}
			var pe *Error
			if !errors.As(wrapped, &pe) || pe.Code != tt.code {
				t.Errorf("errors.As(wrapped) code = %v, want %q", pe, tt.code)
			}
		})
	}
}

func TestError_Is(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{name: "same sentinel", err: ErrMinNotional, target: ErrMinNotional, want: true},
		{name: "different code", err: ErrMinNotional, target: ErrInvalidPrice, want: false},
		{name: "plain error is never a paper error", err: errors.New("boom"), target: ErrInvalidOrder, want: false},
		{name: "paper error is not a plain target", err: ErrInvalidOrder, target: errors.New("PAPER_INVALID_ORDER"), want: false},
		{name: "schedule fault is not a client error", err: errInvalidSchedule("x"), target: ErrInvalidOrder, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := errors.Is(tt.err, tt.target); got != tt.want {
				t.Errorf("errors.Is(%v, %v) = %v, want %v", tt.err, tt.target, got, tt.want)
			}
		})
	}
}
