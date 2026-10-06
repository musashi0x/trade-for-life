package paperapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// decimalPattern is the only number syntax a money field accepts: plain digits with an
// optional fraction, no sign, no exponent, no whitespace. The bounds are NUMERIC(38,18)'s
// (20 integer digits, 18 fractional), so anything that passes can be stored exactly.
//
// shopspring's own parser also takes "1e5", "+1" and " 1", and a JSON number would carry a
// float's rounding before it ever reached us; refusing all of them here is what makes
// "decimal strings on the wire" an enforced rule rather than a convention.
var decimalPattern = regexp.MustCompile(`^[0-9]{1,20}(\.[0-9]{1,18})?$`)

// clientOrderIDPattern is Binance's newClientOrderId alphabet, widened to 64 characters so a
// UUID (the web client's default) fits with room for a prefix.
var clientOrderIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,64}$`)

// placeRequest is the POST /orders body. Decimal fields are pointers so "absent" and
// "present" can be told apart: an explicit empty string is a malformed value, not a missing
// one.
type placeRequest struct {
	Symbol        string  `json:"symbol"`
	Side          string  `json:"side"`
	Type          string  `json:"type"`
	Quantity      *string `json:"quantity"`
	QuoteQuantity *string `json:"quoteQuantity"`
	Price         *string `json:"price"`
	StopPrice     *string `json:"stopPrice"`
	// TrailingDelta is basis points, a JSON integer like Binance's; a fraction or a string is
	// a malformed body.
	TrailingDelta *int64  `json:"trailingDelta"`
	ClientOrderID *string `json:"clientOrderId"`
}

// PlaceOrder places a MARKET, LIMIT, LIMIT_MAKER, STOP_LOSS_LIMIT or TAKE_PROFIT_LIMIT order.
//
// Status codes: 201 when a new order was recorded, 200 when the clientOrderId replayed an
// order the account already has (the body is the original order and fill). 200 rather than
// 201 tells a retrying client that nothing new was created, while the identical body keeps
// "retry after a network error" a no-branch operation for it.
//
// A retry is answered first, before the symbol and price checks: an order that already
// exists must come back unchanged even if its symbol has since been delisted or the feed has
// gone stale, since those checks only guard orders that have yet to be placed.
func (h *Handlers) PlaceOrder(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()

	req, clientOrderID, err := decodePlaceRequest(c)
	if err != nil {
		return mapError(err)
	}

	if clientOrderID != "" {
		prior, found, err := h.store.FindPlacedOrder(ctx, owner, clientOrderID)
		if err != nil {
			return mapError(err)
		}
		if found {
			return c.JSON(http.StatusOK, placeOrderResponse{Order: toOrderDTO(prior.Order), Fill: toFillDTOPtr(prior.Fill)})
		}
	}

	row, err := h.symbols.GetTradableSymbol(ctx, req.Symbol)
	if errors.Is(err, pgx.ErrNoRows) {
		return mapError(reject(papertrade.ErrSymbolUnavailable, "symbol %q is not available for paper trading", req.Symbol))
	}
	if err != nil {
		return mapError(err)
	}
	filters, ok := filtersFor(row)
	if !ok {
		return mapError(reject(papertrade.ErrSymbolUnavailable, "symbol %q is not available for paper trading", req.Symbol))
	}
	req.BaseAsset = row.BaseAsset

	// Validate before reading the price, so a malformed order is a 400 whether or not the
	// feed happens to be fresh. The store validates again under the account lock.
	if err := papertrade.ValidateOrder(req, filters); err != nil {
		return mapError(err)
	}

	fees := papertrade.FeeSchedule{
		Maker:       h.cfg.MakerFee,
		Taker:       h.cfg.TakerFee,
		SlippageBps: h.cfg.SlippageBps,
	}
	if err := fees.Validate(); err != nil {
		// A bad schedule is a deployment fault, not a client error.
		return mapError(err)
	}

	// Every order needs a fresh price, resting limits included: the sample's event time
	// becomes accepted_price_time, the line the matcher never fills across, which is what
	// stops a sample from before the order existed from filling it.
	sample, found, err := h.prices.Get(ctx, req.Symbol)
	if err != nil {
		return mapError(err)
	}
	staleMs := h.cfg.PriceStaleAfter.Milliseconds()
	if !found || !sample.Price.IsPositive() || h.now().UnixMilli()-sample.EventTime > staleMs {
		return mapError(papertrade.ErrPriceUnavailable)
	}

	res, err := h.store.PlaceOrder(ctx, owner, store.PlaceParams{
		Request:       req,
		ClientOrderID: clientOrderID,
		Filters:       filters,
		Fees:          fees,
		Reference:     papertrade.PriceSample(sample),
		MaxOpenOrders: h.cfg.MaxOpenOrders,
	})
	if err != nil {
		return mapError(err)
	}

	// Only a newly created open order is news to the matcher: a resting LIMIT or LIMIT_MAKER,
	// or a stop waiting for its trigger. A fill on placement never enters the index, and a
	// replay was announced the first time.
	if res.Created && res.Fill == nil && res.Order.Status == papertrade.StatusNew {
		h.publish(c, paperbus.Message{Op: paperbus.OpAdd, Order: res.Order.OpenRef()})
	}

	status := http.StatusCreated
	if !res.Created {
		status = http.StatusOK
	}
	return c.JSON(status, placeOrderResponse{Order: toOrderDTO(res.Order), Fill: toFillDTOPtr(res.Fill)})
}

// decodePlaceRequest parses and shape-checks the body into an engine request (without
// BaseAsset, which needs the symbol row) and the optional clientOrderId.
//
// Unknown fields are rejected: the contract is closed, and an ignored typo ("qty") would turn
// into a confusing "quantity must be greater than zero". Every failure here is a
// PAPER_INVALID_ORDER rejection, except an oversized body, which keeps its 413.
func decodePlaceRequest(c echo.Context) (papertrade.OrderRequest, string, error) {
	var body placeRequest
	dec := json.NewDecoder(c.Request().Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return papertrade.OrderRequest{}, "", httpx.PayloadTooLarge("request body is too large")
		}
		return papertrade.OrderRequest{}, "", reject(papertrade.ErrInvalidOrder,
			"request body must be a JSON object with string decimal fields")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return papertrade.OrderRequest{}, "", reject(papertrade.ErrInvalidOrder,
			"request body must be a single JSON object")
	}

	symbol := normalizeSymbol(body.Symbol)
	if !binance.IsSafeSymbol(symbol) {
		return papertrade.OrderRequest{}, "", reject(papertrade.ErrSymbolUnavailable, "symbol is not valid")
	}

	quantity, err := parseDecimal("quantity", body.Quantity)
	if err != nil {
		return papertrade.OrderRequest{}, "", err
	}
	quote, err := parseDecimal("quoteQuantity", body.QuoteQuantity)
	if err != nil {
		return papertrade.OrderRequest{}, "", err
	}
	price, err := parseDecimal("price", body.Price)
	if err != nil {
		return papertrade.OrderRequest{}, "", err
	}
	stopPrice, err := parseDecimal("stopPrice", body.StopPrice)
	if err != nil {
		return papertrade.OrderRequest{}, "", err
	}
	if body.StopPrice != nil && !stopPrice.IsPositive() {
		// The engine reads zero as "no stop price"; an explicit zero is a bad stop price.
		return papertrade.OrderRequest{}, "", reject(papertrade.ErrInvalidStopPrice,
			"stop price %s must be greater than zero", stopPrice)
	}
	var trailingDelta int32
	if body.TrailingDelta != nil {
		// Zero would read as "absent" downstream, and an int32 overflow would wrap; both are a
		// delta no symbol allows, reported as such.
		if *body.TrailingDelta <= 0 || *body.TrailingDelta > math.MaxInt32 {
			return papertrade.OrderRequest{}, "", reject(papertrade.ErrInvalidTrailingDelta,
				"trailing delta %d must be a positive number of basis points", *body.TrailingDelta)
		}
		trailingDelta = int32(*body.TrailingDelta)
	}

	var clientOrderID string
	if body.ClientOrderID != nil {
		clientOrderID = *body.ClientOrderID
		if !clientOrderIDPattern.MatchString(clientOrderID) {
			return papertrade.OrderRequest{}, "", reject(papertrade.ErrInvalidOrder,
				"clientOrderId must be 1 to 64 characters of letters, digits and . _ : / -")
		}
	}

	return papertrade.OrderRequest{
		Symbol:        symbol,
		Side:          papertrade.Side(body.Side),
		Type:          papertrade.OrderType(body.Type),
		Quantity:      quantity,
		QuoteQuantity: quote,
		Price:         price,
		StopPrice:     stopPrice,
		TrailingDelta: trailingDelta,
	}, clientOrderID, nil
}

// parseDecimal reads an optional decimal-string field; absent is zero, which the engine reads
// as "not set".
func parseDecimal(field string, raw *string) (decimal.Decimal, error) {
	if raw == nil {
		return decimal.Zero, nil
	}
	if !decimalPattern.MatchString(*raw) {
		return decimal.Zero, reject(papertrade.ErrInvalidOrder,
			"%s must be a non-negative decimal string such as \"0.001\"", field)
	}
	d, err := decimal.NewFromString(*raw)
	if err != nil {
		// Unreachable after the pattern, but a parse failure must still read as the client's.
		return decimal.Zero, reject(papertrade.ErrInvalidOrder, "%s is not a valid decimal", field)
	}
	return d, nil
}

// filtersFor reports the symbol's trading filters, or false when the symbol cannot be traded:
// not eligible, not a USDT pair, or missing a filter the engine needs. MaxQty alone may be
// absent (the engine reads zero as "no maximum"); tick size, step size, minimum quantity and
// minimum notional are required, so an order the sim accepts is one Binance would not have
// refused for a missing limit. The trailing and OCO permissions come along: an unknown (NULL)
// flag refuses what it governs, and missing trailing bounds take the documented fallback.
func filtersFor(row dbgen.GetTradableSymbolRow) (papertrade.Filters, bool) {
	if !row.Eligible || row.QuoteAsset != papertrade.QuoteAsset {
		return papertrade.Filters{}, false
	}
	if !row.TickSize.Valid || !row.StepSize.Valid || !row.MinQty.Valid || !row.MinNotional.Valid {
		return papertrade.Filters{}, false
	}
	f := papertrade.Filters{
		TickSize:    row.TickSize.Decimal,
		StepSize:    row.StepSize.Decimal,
		MinQty:      row.MinQty.Decimal,
		MinNotional: row.MinNotional.Decimal,
	}
	if row.MaxQty.Valid {
		f.MaxQty = row.MaxQty.Decimal
	}
	f.Trailing = trailingBoundsFor(row)
	f.AllowTrailingStop = row.AllowTrailingStop != nil && *row.AllowTrailingStop
	f.OCOAllowed = row.OcoAllowed != nil && *row.OcoAllowed
	if !f.TickSize.IsPositive() || !f.StepSize.IsPositive() {
		return papertrade.Filters{}, false
	}
	return f, true
}

// trailingBoundsFor is the symbol's TRAILING_DELTA filter, or the documented fallback when it
// publishes none. The universe refresh writes the four columns together or not at all, so any
// one of them being NULL means there is no filter.
func trailingBoundsFor(row dbgen.GetTradableSymbolRow) papertrade.TrailingDeltaBounds {
	if row.MinTrailingAboveDelta == nil || row.MaxTrailingAboveDelta == nil ||
		row.MinTrailingBelowDelta == nil || row.MaxTrailingBelowDelta == nil {
		return papertrade.DefaultTrailingDeltaBounds
	}
	return papertrade.TrailingDeltaBounds{
		MinAbove: *row.MinTrailingAboveDelta,
		MaxAbove: *row.MaxTrailingAboveDelta,
		MinBelow: *row.MinTrailingBelowDelta,
		MaxBelow: *row.MaxTrailingBelowDelta,
	}
}

// BusPublisher is the production Publisher: it forwards to Redis pub/sub on
// paperbus.ChannelName, where the worker's matcher listens.
type BusPublisher struct {
	rdb *redis.Client
}

// NewBusPublisher wraps a Redis client.
func NewBusPublisher(rdb *redis.Client) *BusPublisher { return &BusPublisher{rdb: rdb} }

// Publish implements Publisher.
func (p *BusPublisher) Publish(ctx context.Context, msg paperbus.Message) error {
	return paperbus.Publish(ctx, p.rdb, msg)
}
