package paperapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// depositRequest is the POST /account/deposit body. Both fields are pointers so "absent" and
// "present but empty" can be told apart, as in placeRequest.
type depositRequest struct {
	Amount    *string `json:"amount"`
	ClientRef *string `json:"clientRef"`
}

// Deposit adds capped virtual USDT to the caller's free balance. The caps, the idempotency
// check and the transaction live in the store; the engine's rejections come back with their
// PAPER_* codes.
//
// Status codes: 201 when a deposit was recorded, 200 when the clientRef replayed a deposit the
// account already has (the body is the original deposit, and nothing was credited again). The
// body is the deposit either way, so a client retrying after a network error does not need to
// branch on which it got.
//
// There is no pre-lock lookup of the clientRef, unlike PlaceOrder: an order's retry has to be
// answered before the symbol and price checks, and a deposit has no such checks to skip, so
// the store's check under the account lock is the only one.
func (h *Handlers) Deposit(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}

	amount, clientRef, err := decodeDepositRequest(c)
	if err != nil {
		return mapError(err)
	}

	res, err := h.store.Deposit(c.Request().Context(), owner, store.DepositParams{
		Amount:    amount,
		ClientRef: clientRef,
		Limits:    h.cfg.Deposit,
	})
	if err != nil {
		return mapError(err)
	}

	status := http.StatusCreated
	if !res.Created {
		status = http.StatusOK
	}
	return c.JSON(status, toDepositDTO(res.Deposit))
}

// decodeDepositRequest parses and shape-checks the body. The contract is closed, as for
// orders: an unknown field is refused rather than ignored, so a typo ("ammount") cannot turn
// into a misleading "amount is required". Every failure is a PAPER_INVALID_ORDER rejection,
// except an oversized body, which keeps its 413. Whether the amount is within the caps is the
// store's call, made under the account lock.
func decodeDepositRequest(c echo.Context) (decimal.Decimal, string, error) {
	var body depositRequest
	dec := json.NewDecoder(c.Request().Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return decimal.Zero, "", httpx.PayloadTooLarge("request body is too large")
		}
		return decimal.Zero, "", reject(papertrade.ErrInvalidOrder,
			"request body must be a JSON object with a string decimal amount")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return decimal.Zero, "", reject(papertrade.ErrInvalidOrder, "request body must be a single JSON object")
	}

	if body.Amount == nil {
		return decimal.Zero, "", reject(papertrade.ErrInvalidOrder, "amount is required")
	}
	amount, err := parseDecimal("amount", body.Amount)
	if err != nil {
		return decimal.Zero, "", err
	}
	if !amount.IsPositive() {
		return decimal.Zero, "", reject(papertrade.ErrInvalidOrder, "amount must be greater than zero")
	}

	var clientRef string
	if body.ClientRef != nil {
		clientRef = *body.ClientRef
		if !clientOrderIDPattern.MatchString(clientRef) {
			return decimal.Zero, "", reject(papertrade.ErrInvalidOrder,
				"clientRef must be 1 to 64 characters of letters, digits and . _ : / -")
		}
	}
	return amount, clientRef, nil
}
