package paperapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// ocoRequest is the POST /orderList/oco body: Binance's legacy OCO shape. price is the
// LIMIT_MAKER leg; stopPrice and stopLimitPrice are the STOP_LOSS_LIMIT leg's trigger and limit.
type ocoRequest struct {
	Symbol            string  `json:"symbol"`
	Side              string  `json:"side"`
	Quantity          *string `json:"quantity"`
	Price             *string `json:"price"`
	StopPrice         *string `json:"stopPrice"`
	StopLimitPrice    *string `json:"stopLimitPrice"`
	ListClientOrderID *string `json:"listClientOrderId"`
}

// orderListDTO is an OCO list (PaperOrderList). Binance reports a list's state twice over;
// both enums are derived from the one stored status so they can never disagree.
type orderListDTO struct {
	Simulated         bool       `json:"simulated"`
	OrderListID       string     `json:"orderListId"`
	ListClientOrderID string     `json:"listClientOrderId"`
	ContingencyType   string     `json:"contingencyType"`
	ListStatusType    string     `json:"listStatusType"`
	ListOrderStatus   string     `json:"listOrderStatus"`
	Symbol            string     `json:"symbol"`
	Orders            []orderDTO `json:"orders"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

func toOrderListDTO(res store.OrderListResult) orderListDTO {
	dto := orderListDTO{
		Simulated:         true,
		OrderListID:       res.List.ID.String(),
		ListClientOrderID: res.List.ListClientOrderID,
		ContingencyType:   res.List.ContingencyType,
		ListStatusType:    res.List.ListStatus,
		ListOrderStatus:   "EXECUTING",
		Orders:            make([]orderDTO, len(res.Orders)),
		CreatedAt:         res.List.CreatedAt.UTC(),
		UpdatedAt:         res.List.UpdatedAt.UTC(),
	}
	if res.List.ListStatus == store.PaperListAllDone {
		dto.ListOrderStatus = "ALL_DONE"
	}
	for i, o := range res.Orders {
		dto.Orders[i] = toOrderDTO(o)
		dto.Symbol = o.Symbol
	}
	return dto
}

// PlaceOCO places an OCO order list.
//
// It mirrors PlaceOrder: 201 for a new list, 200 for a listClientOrderId replay (answered
// before the symbol and price checks), validation before the price read, and a fresh price for
// the strict OCO price rules. Both legs of a new list are announced to the matcher.
func (h *Handlers) PlaceOCO(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()

	req, listClientOrderID, err := decodeOCORequest(c)
	if err != nil {
		return mapError(err)
	}
	if listClientOrderID != "" {
		prior, found, err := h.store.FindPlacedOrderList(ctx, owner, listClientOrderID)
		if err != nil {
			return mapError(err)
		}
		if found {
			return c.JSON(http.StatusOK, toOrderListDTO(prior))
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
	if err := papertrade.ValidateOCO(req, filters); err != nil {
		return mapError(err)
	}

	fees := papertrade.FeeSchedule{Maker: h.cfg.MakerFee, Taker: h.cfg.TakerFee, SlippageBps: h.cfg.SlippageBps}
	if err := fees.Validate(); err != nil {
		return mapError(err)
	}
	sample, found, err := h.prices.Get(ctx, req.Symbol)
	if err != nil {
		return mapError(err)
	}
	if !found || !sample.Price.IsPositive() || h.now().UnixMilli()-sample.EventTime > h.cfg.PriceStaleAfter.Milliseconds() {
		return mapError(papertrade.ErrPriceUnavailable)
	}

	res, err := h.store.PlaceOCO(ctx, owner, store.OCOParams{
		Request:           req,
		ListClientOrderID: listClientOrderID,
		Filters:           filters,
		Fees:              fees,
		Reference:         papertrade.PriceSample(sample),
		MaxOpenOrders:     h.cfg.MaxOpenOrders,
	})
	if err != nil {
		return mapError(err)
	}

	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
		for _, leg := range res.Orders {
			h.publish(c, paperbus.Message{Op: paperbus.OpAdd, Order: leg.OpenRef()})
		}
	}
	return c.JSON(status, toOrderListDTO(res))
}

// CancelOrderList cancels one of the caller's open OCO lists, both legs, and answers with the
// closed list. An id that is not a UUID, another user's list and a pre-reset list are the same
// 404; a list already done is a 409 PAPER_ORDER_NOT_OPEN.
func (h *Handlers) CancelOrderList(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return httpx.NotFound("order list not found")
	}

	res, err := h.store.CancelOrderList(c.Request().Context(), owner, id, cancelReasonUser)
	if err != nil {
		return mapError(err)
	}
	for _, leg := range res.Orders {
		if leg.Status == papertrade.StatusCanceled {
			h.publishRemove(c, leg)
		}
	}
	return c.JSON(http.StatusOK, toOrderListDTO(res))
}

// publishRemove tells the matcher an order is no longer open.
func (h *Handlers) publishRemove(c echo.Context, o store.PaperOrder) {
	h.publish(c, paperbus.Message{Op: paperbus.OpRemove, Order: store.OpenOrderRef{
		OrderID:   o.ID,
		AccountID: o.AccountID,
		Symbol:    o.Symbol,
	}})
}

// decodeOCORequest parses and shape-checks the body into an engine request (without BaseAsset)
// and the optional listClientOrderId, with the same strictness as decodePlaceRequest.
func decodeOCORequest(c echo.Context) (papertrade.OCORequest, string, error) {
	var body ocoRequest
	dec := json.NewDecoder(c.Request().Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return papertrade.OCORequest{}, "", httpx.PayloadTooLarge("request body is too large")
		}
		return papertrade.OCORequest{}, "", reject(papertrade.ErrInvalidOrder,
			"request body must be a JSON object with string decimal fields")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return papertrade.OCORequest{}, "", reject(papertrade.ErrInvalidOrder,
			"request body must be a single JSON object")
	}

	symbol := normalizeSymbol(body.Symbol)
	if !binance.IsSafeSymbol(symbol) {
		return papertrade.OCORequest{}, "", reject(papertrade.ErrSymbolUnavailable, "symbol is not valid")
	}
	req := papertrade.OCORequest{Symbol: symbol, Side: papertrade.Side(body.Side)}
	for _, f := range []struct {
		name string
		raw  *string
		dst  *decimal.Decimal
	}{
		{"quantity", body.Quantity, &req.Quantity},
		{"price", body.Price, &req.Price},
		{"stopPrice", body.StopPrice, &req.StopPrice},
		{"stopLimitPrice", body.StopLimitPrice, &req.StopLimitPrice},
	} {
		v, err := parseDecimal(f.name, f.raw)
		if err != nil {
			return papertrade.OCORequest{}, "", err
		}
		*f.dst = v
	}
	if body.StopPrice != nil && !req.StopPrice.IsPositive() {
		return papertrade.OCORequest{}, "", reject(papertrade.ErrInvalidStopPrice,
			"stop price %s must be greater than zero", req.StopPrice)
	}

	var listClientOrderID string
	if body.ListClientOrderID != nil {
		listClientOrderID = *body.ListClientOrderID
		if !clientOrderIDPattern.MatchString(listClientOrderID) {
			return papertrade.OCORequest{}, "", reject(papertrade.ErrInvalidOrder,
				"listClientOrderId must be 1 to 64 characters of letters, digits and . _ : / -")
		}
	}
	return req, listClientOrderID, nil
}
