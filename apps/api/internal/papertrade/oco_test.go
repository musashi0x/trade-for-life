package papertrade

import "testing"

func ocoReq(side Side, qty, price, stop, stopLimit string) OCORequest {
	r := OCORequest{Symbol: "BTCUSDT", BaseAsset: "BTC", Side: side, Quantity: d(qty), Price: d(price)}
	if stop != "" {
		r.StopPrice = d(stop)
	}
	if stopLimit != "" {
		r.StopLimitPrice = d(stopLimit)
	}
	return r
}

func TestPlanOCO(t *testing.T) {
	t.Parallel()

	ocoFilters := func() Filters {
		f := btcFilters()
		f.OCOAllowed = true
		return f
	}
	ref := PriceSample{Price: d("100.00"), EventTime: 1_000}
	funded := Balances{QuoteAsset: {Free: d("1000")}, "BTC": {Free: d("1")}}

	tests := []struct {
		name      string
		req       OCORequest
		filters   Filters
		wantErr   error
		lockAsset string
		lockAmt   string
	}{
		// Spec: "OCO sell placed" — exactly 1 BTC is reserved, once, for both legs.
		{name: "spec sell", req: ocoReq(SideSell, "1", "110.00", "95.00", "94.50"), lockAsset: "BTC", lockAmt: "1"},
		// A BUY reserves the larger leg: the stop leg's 112 limit, plus the max fee.
		{name: "buy reserves the dearer leg", req: ocoReq(SideBuy, "1", "90", "110", "112"), lockAsset: QuoteAsset, lockAmt: "112.112"},
		{name: "buy whose limit leg is dearer", req: ocoReq(SideBuy, "1", "99", "101", "98"), lockAsset: QuoteAsset, lockAmt: "99.099"},

		// Spec: "Invalid OCO prices".
		{name: "spec sell limit below market", req: ocoReq(SideSell, "1", "98.00", "95", "94"), wantErr: ErrInvalidOCOPrices},
		{name: "sell limit at market", req: ocoReq(SideSell, "1", "100", "95", "94"), wantErr: ErrInvalidOCOPrices},
		{name: "sell stop at market", req: ocoReq(SideSell, "1", "110", "100", "94"), wantErr: ErrInvalidOCOPrices},
		{name: "buy limit above market", req: ocoReq(SideBuy, "1", "101", "110", "111"), wantErr: ErrInvalidOCOPrices},
		{name: "buy stop below market", req: ocoReq(SideBuy, "1", "90", "99", "100"), wantErr: ErrInvalidOCOPrices},

		{name: "symbol does not allow OCO", req: ocoReq(SideSell, "1", "110", "95", "94"), filters: btcFilters(), wantErr: ErrInvalidOrder},
		{name: "missing stop price", req: ocoReq(SideSell, "1", "110", "", "94"), wantErr: ErrInvalidOrder},
		{name: "missing stop limit price", req: ocoReq(SideSell, "1", "110", "95", ""), wantErr: ErrInvalidPrice},
		{name: "stop price off grid", req: ocoReq(SideSell, "1", "110", "95.001", "94"), wantErr: ErrInvalidStopPrice},
		{name: "limit price off grid", req: ocoReq(SideSell, "1", "110.001", "95", "94"), wantErr: ErrInvalidPrice},
		{name: "stop leg below minimum notional", req: ocoReq(SideSell, "0.05", "110", "95", "94"), wantErr: ErrMinNotional},
		{name: "bad side", req: ocoReq("HOLD", "1", "110", "95", "94"), wantErr: ErrInvalidOrder},
		{name: "not enough base", req: ocoReq(SideSell, "2", "110", "95", "94"), wantErr: ErrInsufficientBalance},
		{name: "not enough quote", req: ocoReq(SideBuy, "10", "90", "110", "112"), wantErr: ErrInsufficientBalance},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			filters := tt.filters
			if filters == (Filters{}) {
				filters = ocoFilters()
			}
			plan, err := PlanOCO(tt.req, filters, funded, ref, defaultFees())
			assertPaperErr(t, err, tt.wantErr)
			if tt.wantErr != nil {
				return
			}
			if plan.Lock.LockAsset != tt.lockAsset {
				t.Errorf("LockAsset = %q, want %q", plan.Lock.LockAsset, tt.lockAsset)
			}
			eqDec(t, "LockAmount", plan.Lock.LockAmount, d(tt.lockAmt))
			if plan.Limit.Type != TypeLimitMaker || !plan.Limit.Price.Equal(tt.req.Price) {
				t.Errorf("limit leg = %+v, want LIMIT_MAKER at %s", plan.Limit, tt.req.Price)
			}
			if plan.Stop.Type != TypeStopLossLimit || !plan.Stop.StopPrice.Equal(tt.req.StopPrice) ||
				!plan.Stop.Price.Equal(tt.req.StopLimitPrice) || !plan.Stop.Quantity.Equal(tt.req.Quantity) {
				t.Errorf("stop leg = %+v, want STOP_LOSS_LIMIT %s/%s", plan.Stop, tt.req.StopPrice, tt.req.StopLimitPrice)
			}
		})
	}
}
