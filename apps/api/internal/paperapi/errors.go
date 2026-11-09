package paperapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// statusByCode fixes the HTTP status of every PAPER_* code. Rejections about the request
// itself are 400. The two codes that depend on state outside the request (a stale price, an
// order that is no longer open) are 409, because the same request could succeed a moment
// later or earlier.
//
// A code missing here is deliberately not given a default status: it means the engine grew a
// rejection this API has not classified, and failing closed to a 500 makes that visible in
// the logs instead of quietly shipping a guess to clients.
var statusByCode = map[string]int{
	papertrade.ErrInvalidOrder.Code:        http.StatusBadRequest,
	papertrade.ErrSymbolUnavailable.Code:   http.StatusBadRequest,
	papertrade.ErrInvalidPrice.Code:        http.StatusBadRequest,
	papertrade.ErrInvalidQuantity.Code:     http.StatusBadRequest,
	papertrade.ErrMinNotional.Code:         http.StatusBadRequest,
	papertrade.ErrInsufficientBalance.Code: http.StatusBadRequest,
	papertrade.ErrTooManyOpenOrders.Code:   http.StatusBadRequest,
	papertrade.ErrPriceUnavailable.Code:    http.StatusConflict,
	papertrade.ErrOrderNotOpen.Code:        http.StatusConflict,

	papertrade.ErrWouldTriggerImmediately.Code: http.StatusBadRequest,
	papertrade.ErrWouldMatchImmediately.Code:   http.StatusBadRequest,
	papertrade.ErrInvalidStopPrice.Code:        http.StatusBadRequest,
	papertrade.ErrInvalidTrailingDelta.Code:    http.StatusBadRequest,
	papertrade.ErrInvalidOCOPrices.Code:        http.StatusBadRequest,
	papertrade.ErrDepositLimit.Code:            http.StatusBadRequest,
	papertrade.ErrInvalidBotConfig.Code:        http.StatusBadRequest,
	papertrade.ErrBacktestBusy.Code:            http.StatusServiceUnavailable,

	// Paper futures. All are about the request against the account's state as it is; the
	// stale-price and not-open cases above already cover the ones that could change on retry.
	paperfutures.ErrSymbolUnavailable.Code:    http.StatusBadRequest,
	paperfutures.ErrInsufficientMargin.Code:   http.StatusBadRequest,
	paperfutures.ErrReduceOnlyRejected.Code:   http.StatusBadRequest,
	paperfutures.ErrLeverageNotAllowed.Code:   http.StatusBadRequest,
	paperfutures.ErrLeverageLocked.Code:       http.StatusBadRequest,
	paperfutures.ErrMarginReduceLimit.Code:    http.StatusBadRequest,
	paperfutures.ErrTransferInsufficient.Code: http.StatusBadRequest,
}

// mapError turns whatever the store or engine returned into the error the handler returns.
//
// An *papertrade.Error is a rejection the client caused, and its message is written for the
// user, so it passes through with its stable code. Everything else is a server fault: the
// client gets the generic internal-error envelope and the cause is logged by httpx's error
// handler under the request id. Never put err.Error() of an unclassified error in a response;
// it can carry SQL text or connection details.
func mapError(err error) error {
	if err == nil {
		return nil
	}

	var apiErr *httpx.APIError
	if errors.As(err, &apiErr) {
		return err
	}

	var rejection *papertrade.Error
	if errors.As(err, &rejection) {
		if status, ok := statusByCode[rejection.Code]; ok {
			return httpx.NewError(status, rejection.Code, rejection.Message)
		}
		return httpx.Internal(fmt.Errorf("unclassified paper rejection %q: %w", rejection.Code, err))
	}

	switch {
	case errors.Is(err, store.ErrPaperOrderNotFound):
		// Also the answer for another user's order: the two are indistinguishable on purpose.
		return httpx.NotFound("order not found")
	case errors.Is(err, store.ErrPaperOrderListNotFound):
		return httpx.NotFound("order list not found")
	case errors.Is(err, store.ErrInvalidPaperCursor):
		return httpx.BadRequest("cursor is not valid")
	case errors.Is(err, store.ErrFuturesPositionNotFound):
		return httpx.NotFound("position not found")
	case errors.Is(err, store.ErrFuturesSymbolNotFound):
		return httpx.NewError(http.StatusBadRequest, paperfutures.ErrSymbolUnavailable.Code, "symbol is not available for paper futures")
	}
	return httpx.Internal(err)
}

// reject builds an engine-style rejection for a failure the handler itself detects, so those
// failures leave through the same mapError path (and carry the same codes) as the engine's.
func reject(sentinel *papertrade.Error, format string, args ...any) *papertrade.Error {
	return &papertrade.Error{Code: sentinel.Code, Message: fmt.Sprintf(format, args...)}
}
