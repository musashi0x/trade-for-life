package papertrade

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"
)

// btcFilters is a typical USDT pair: cent ticks, milli steps, $5 minimum notional.
func btcFilters() Filters {
	return Filters{
		TickSize:    d("0.01"),
		StepSize:    d("0.001"),
		MinQty:      d("0.001"),
		MaxQty:      d("100"),
		MinNotional: d("5"),
	}
}

func limitReq(side Side, price, qty string) OrderRequest {
	return OrderRequest{
		Symbol: "BTCUSDT", BaseAsset: "BTC", Side: side, Type: TypeLimit,
		Price: d(price), Quantity: d(qty),
	}
}

func marketReq(side Side, qty string) OrderRequest {
	return OrderRequest{
		Symbol: "BTCUSDT", BaseAsset: "BTC", Side: side, Type: TypeMarket,
		Quantity: d(qty),
	}
}

func quoteReq(quote string) OrderRequest {
	return OrderRequest{
		Symbol: "BTCUSDT", BaseAsset: "BTC", Side: SideBuy, Type: TypeMarket,
		QuoteQuantity: d(quote),
	}
}

func TestValidateOrder(t *testing.T) {
	t.Parallel()

	with := func(mut func(*Filters)) Filters {
		f := btcFilters()
		mut(&f)
		return f
	}
	reqWith := func(r OrderRequest, mut func(*OrderRequest)) OrderRequest {
		mut(&r)
		return r
	}

	tests := []struct {
		name    string
		req     OrderRequest
		filters Filters
		wantErr error
	}{
		// Accepted shapes.
		{name: "limit buy", req: limitReq(SideBuy, "100", "0.1"), filters: btcFilters()},
		{name: "limit sell", req: limitReq(SideSell, "100", "0.1"), filters: btcFilters()},
		{name: "market buy by quantity", req: marketReq(SideBuy, "0.1"), filters: btcFilters()},
		{name: "market sell by quantity", req: marketReq(SideSell, "0.1"), filters: btcFilters()},
		{name: "market buy by quote", req: quoteReq("100"), filters: btcFilters()},
		{
			name: "market notional is not checked before a price is known",
			req:  marketReq(SideBuy, "0.001"), filters: btcFilters(),
		},
		{name: "notional exactly at minimum", req: limitReq(SideBuy, "100", "0.05"), filters: btcFilters()},
		{name: "quantity exactly at minimum", req: limitReq(SideBuy, "5000", "0.001"), filters: btcFilters()},
		{name: "quantity exactly at maximum", req: limitReq(SideBuy, "100", "100"), filters: btcFilters()},
		{
			name: "zero max quantity means no maximum",
			req:  limitReq(SideBuy, "100", "5000"), filters: with(func(f *Filters) { f.MaxQty = decimal.Zero }),
		},
		{
			name: "non power of ten tick on grid",
			req:  limitReq(SideBuy, "100.05", "1"), filters: with(func(f *Filters) { f.TickSize = d("0.05") }),
		},

		// PAPER_INVALID_ORDER: malformed regardless of symbol.
		{
			name: "unknown side", filters: btcFilters(), wantErr: ErrInvalidOrder,
			req: reqWith(limitReq(SideBuy, "100", "1"), func(r *OrderRequest) { r.Side = "HOLD" }),
		},
		{
			name: "unknown type", filters: btcFilters(), wantErr: ErrInvalidOrder,
			req: reqWith(limitReq(SideBuy, "100", "1"), func(r *OrderRequest) { r.Type = "STOP_LOSS" }),
		},
		{
			name: "both quantity and quote quantity", filters: btcFilters(), wantErr: ErrInvalidOrder,
			req: reqWith(quoteReq("100"), func(r *OrderRequest) { r.Quantity = d("1") }),
		},
		{
			name: "neither quantity nor quote quantity", filters: btcFilters(), wantErr: ErrInvalidOrder,
			req: reqWith(marketReq(SideBuy, "1"), func(r *OrderRequest) { r.Quantity = decimal.Zero }),
		},
		{name: "negative quantity", req: marketReq(SideSell, "-1"), filters: btcFilters(), wantErr: ErrInvalidOrder},
		{name: "negative quote quantity", req: quoteReq("-100"), filters: btcFilters(), wantErr: ErrInvalidOrder},
		{
			name: "quote quantity on a limit buy", filters: btcFilters(), wantErr: ErrInvalidOrder,
			req: OrderRequest{
				Symbol: "BTCUSDT", BaseAsset: "BTC", Side: SideBuy, Type: TypeLimit,
				Price: d("100"), QuoteQuantity: d("100"),
			},
		},
		{
			name: "quote quantity on a market sell", filters: btcFilters(), wantErr: ErrInvalidOrder,
			req: reqWith(quoteReq("100"), func(r *OrderRequest) { r.Side = SideSell }),
		},
		{
			name: "price on a market order", filters: btcFilters(), wantErr: ErrInvalidOrder,
			req: reqWith(marketReq(SideBuy, "1"), func(r *OrderRequest) { r.Price = d("100") }),
		},
		{
			name: "shape is checked before filters", wantErr: ErrInvalidOrder,
			req: reqWith(marketReq(SideBuy, "1"), func(r *OrderRequest) { r.Side = "" }), filters: Filters{},
		},

		// PAPER_SYMBOL_UNAVAILABLE: no filters stored, or not a BASE/USDT pair.
		{name: "no filters at all", req: limitReq(SideBuy, "100", "1"), filters: Filters{}, wantErr: ErrSymbolUnavailable},
		{
			name: "zero tick size", req: limitReq(SideBuy, "100", "1"), wantErr: ErrSymbolUnavailable,
			filters: with(func(f *Filters) { f.TickSize = decimal.Zero }),
		},
		{
			name: "zero step size", req: marketReq(SideBuy, "1"), wantErr: ErrSymbolUnavailable,
			filters: with(func(f *Filters) { f.StepSize = decimal.Zero }),
		},
		{
			name: "negative min notional", req: limitReq(SideBuy, "100", "1"), wantErr: ErrSymbolUnavailable,
			filters: with(func(f *Filters) { f.MinNotional = d("-1") }),
		},
		{
			name: "symbol does not match base asset", filters: btcFilters(), wantErr: ErrSymbolUnavailable,
			req: reqWith(limitReq(SideBuy, "100", "1"), func(r *OrderRequest) { r.Symbol = "ETHUSDT" }),
		},
		{
			name: "non USDT quote", filters: btcFilters(), wantErr: ErrSymbolUnavailable,
			req: reqWith(limitReq(SideBuy, "100", "1"), func(r *OrderRequest) { r.Symbol = "BTCFDUSD" }),
		},
		{
			name: "quote asset as base", filters: btcFilters(), wantErr: ErrSymbolUnavailable,
			req: reqWith(limitReq(SideBuy, "1", "1"), func(r *OrderRequest) {
				r.Symbol, r.BaseAsset = "USDTUSDT", QuoteAsset
			}),
		},
		{
			name: "missing base asset", filters: btcFilters(), wantErr: ErrSymbolUnavailable,
			req: reqWith(limitReq(SideBuy, "100", "1"), func(r *OrderRequest) { r.BaseAsset = "" }),
		},

		// PAPER_INVALID_PRICE.
		{name: "zero limit price", req: limitReq(SideBuy, "0", "1"), filters: btcFilters(), wantErr: ErrInvalidPrice},
		{name: "negative limit price", req: limitReq(SideSell, "-100", "1"), filters: btcFilters(), wantErr: ErrInvalidPrice},
		{name: "price off tick grid", req: limitReq(SideBuy, "100.005", "1"), filters: btcFilters(), wantErr: ErrInvalidPrice},
		{
			name: "price off non power of ten tick", req: limitReq(SideBuy, "100.03", "1"), wantErr: ErrInvalidPrice,
			filters: with(func(f *Filters) { f.TickSize = d("0.05") }),
		},
		{
			name: "price is checked before quantity", req: limitReq(SideBuy, "100.005", "0.0015"),
			filters: btcFilters(), wantErr: ErrInvalidPrice,
		},

		// PAPER_INVALID_QUANTITY.
		{name: "quantity off step grid", req: limitReq(SideBuy, "100", "0.0015"), filters: btcFilters(), wantErr: ErrInvalidQuantity},
		{name: "market quantity off step grid", req: marketReq(SideSell, "0.0015"), filters: btcFilters(), wantErr: ErrInvalidQuantity},
		{
			name: "quantity below minimum", req: limitReq(SideBuy, "1000", "0.005"), wantErr: ErrInvalidQuantity,
			filters: with(func(f *Filters) { f.MinQty = d("0.01") }),
		},
		{name: "quantity above maximum", req: limitReq(SideBuy, "100", "100.001"), filters: btcFilters(), wantErr: ErrInvalidQuantity},
		{
			name: "quantity is checked before notional", req: limitReq(SideBuy, "1", "0.0015"),
			filters: btcFilters(), wantErr: ErrInvalidQuantity,
		},

		// PAPER_MIN_NOTIONAL.
		{name: "limit notional below minimum", req: limitReq(SideBuy, "100", "0.049"), filters: btcFilters(), wantErr: ErrMinNotional},
		{name: "limit sell notional below minimum", req: limitReq(SideSell, "4.99", "1"), filters: btcFilters(), wantErr: ErrMinNotional},
		{name: "quote quantity below minimum", req: quoteReq("4.99"), filters: btcFilters(), wantErr: ErrMinNotional},
		{name: "quote quantity exactly at minimum", req: quoteReq("5"), filters: btcFilters()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assertPaperErr(t, ValidateOrder(tt.req, tt.filters), tt.wantErr)
		})
	}
}

// The web shows these messages verbatim, so each must name the offending value and the limit
// it broke. Checked as exact strings: a loose "contains 1" would pass on almost anything.
func TestValidationMessagesNameTheValueAndTheLimit(t *testing.T) {
	t.Parallel()

	noMinNotional := btcFilters()
	noMinNotional.MinNotional = decimal.Zero
	usdt := Balances{QuoteAsset: {Free: d("1000")}}
	ref := PriceSample{Price: d("100"), EventTime: 1}
	fees := FeeSchedule{Maker: d("0.001"), Taker: d("0.001"), SlippageBps: 5}

	tests := []struct {
		name    string
		req     OrderRequest
		filters Filters
		want    *Error
		message string
	}{
		{
			name: "price off the tick grid", req: limitReq(SideBuy, "100.005", "1"), filters: btcFilters(),
			want: ErrInvalidPrice, message: "price 100.005 is not a multiple of tick size 0.01",
		},
		{
			name: "zero price", req: limitReq(SideBuy, "0", "1"), filters: btcFilters(),
			want: ErrInvalidPrice, message: "price 0 must be greater than zero",
		},
		{
			name: "quantity off the step grid", req: limitReq(SideBuy, "100", "0.0015"), filters: btcFilters(),
			want: ErrInvalidQuantity, message: "quantity 0.0015 is not a multiple of step size 0.001",
		},
		{
			name: "quantity above the maximum", req: limitReq(SideBuy, "100", "100.001"), filters: btcFilters(),
			want: ErrInvalidQuantity, message: "quantity 100.001 is above the maximum 100",
		},
		{
			name: "limit notional below the minimum", req: limitReq(SideBuy, "100", "0.049"), filters: btcFilters(),
			want: ErrMinNotional, message: "order value 4.9 USDT is below the minimum 5 USDT",
		},
		{
			// The spec's scenario: a 1 USDT market buy against a 5 USDT minimum.
			name: "quote amount below the minimum", req: quoteReq("1"), filters: btcFilters(),
			want: ErrMinNotional, message: "order value 1 USDT is below the minimum 5 USDT",
		},
		{
			name: "market notional below the minimum at the fill price", req: marketReq(SideBuy, "0.049"), filters: btcFilters(),
			want: ErrMinNotional, message: "order value 4.90245 USDT is below the minimum 5 USDT",
		},
		{
			name: "quote amount below one step", req: quoteReq("0.05"), filters: noMinNotional,
			want: ErrInvalidQuantity, message: "amount 0.05 USDT buys less than the step size 0.001 BTC at price 100.05",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// PlanPlacement runs ValidateOrder first, so it covers both layers.
			_, err := PlanPlacement(tt.req, tt.filters, usdt, ref, fees)
			assertPaperErr(t, err, tt.want)
			var pe *Error
			if errors.As(err, &pe) && pe.Message != tt.message {
				t.Errorf("message = %q, want %q", pe.Message, tt.message)
			}
		})
	}
}

func TestGridRounding(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		x, unit   string
		wantFloor string
		wantCeil  string
		wantOn    bool
	}{
		{name: "on grid", x: "100.05", unit: "0.01", wantFloor: "100.05", wantCeil: "100.05", wantOn: true},
		{name: "between ticks", x: "100.060005", unit: "0.01", wantFloor: "100.06", wantCeil: "100.07"},
		{name: "below one tick", x: "0.009995", unit: "0.01", wantFloor: "0", wantCeil: "0.01"},
		{name: "non power of ten unit", x: "100.07", unit: "0.05", wantFloor: "100.05", wantCeil: "100.1"},
		{name: "tiny tick", x: "0.0000123456", unit: "0.00000001", wantFloor: "0.00001234", wantCeil: "0.00001235"},
		{name: "negative floors down", x: "-0.015", unit: "0.01", wantFloor: "-0.02", wantCeil: "-0.01"},
		{name: "zero", x: "0", unit: "0.01", wantFloor: "0", wantCeil: "0", wantOn: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			x, unit := d(tt.x), d(tt.unit)
			eqDec(t, "floorTo", floorTo(x, unit), d(tt.wantFloor))
			eqDec(t, "ceilTo", ceilTo(x, unit), d(tt.wantCeil))
			if got := onGrid(x, unit); got != tt.wantOn {
				t.Errorf("onGrid = %v, want %v", got, tt.wantOn)
			}
		})
	}
}
