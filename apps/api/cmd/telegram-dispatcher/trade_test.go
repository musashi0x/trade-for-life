package main

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

func TestCloseQuantity(t *testing.T) {
	f := paperfutures.Filters{MarketStepSize: d("0.001"), MarketMinQty: d("0.001")}
	tests := []struct {
		pos     string
		pct     int
		qty     string
		all, ok bool
	}{
		{"2", 100, "2", true, true},
		{"2", 50, "1", false, true},
		{"0.007", 33, "0.002", false, true},  // 0.00231 floored to the step
		{"0.010", 95, "0.009", false, true},  // leaves 0.001, exactly the minimum
		{"0.002", 25, "0", false, false},     // 0.0005 floors to zero
		{"0.0015", 90, "0.0015", true, true}, // 0.001 leaves 0.0005, under the minimum
	}
	for _, tt := range tests {
		qty, all, ok := closeQuantity(d(tt.pos), tt.pct, f)
		if ok != tt.ok || all != tt.all || (ok && !qty.Equal(d(tt.qty))) {
			t.Errorf("closeQuantity(%s, %d%%) = %s, all %v, ok %v; want %s, %v, %v", tt.pos, tt.pct, qty, all, ok, tt.qty, tt.all, tt.ok)
		}
	}
}

func TestFindExit(t *testing.T) {
	stop := store.FuturesOrder{ID: uuid.New(), Symbol: "BTCUSDT", Type: paperfutures.TypeStopMarket, ClosePosition: true}
	orders := []store.FuturesOrder{
		{ID: uuid.New(), Symbol: "BTCUSDT", Type: paperfutures.TypeStopMarket}, // not closePosition
		{ID: uuid.New(), Symbol: "ETHUSDT", Type: paperfutures.TypeStopMarket, ClosePosition: true},
		stop,
	}
	if got := findExit(orders, "BTCUSDT", paperfutures.TypeStopMarket); got == nil || got.ID != stop.ID {
		t.Errorf("findExit stop = %+v, want %s", got, stop.ID)
	}
	if got := findExit(orders, "BTCUSDT", paperfutures.TypeTakeProfitMarket); got != nil {
		t.Errorf("findExit take-profit = %+v, want none", got)
	}
}

func TestFillResult(t *testing.T) {
	res := store.FuturesOrderResult{
		Order: store.FuturesOrder{Side: paperfutures.SideSell},
		Fills: []store.FuturesFill{
			{Price: d("100"), Quantity: d("1"), RealizedPnL: d("10"), Fee: d("0.1")},
			{Price: d("103"), Quantity: d("2"), RealizedPnL: d("26"), Fee: d("0.2")},
		},
		Position: &store.FuturesPosition{Quantity: d("4")},
	}
	r, err := fillResult(res)
	if err != nil || r.Quantity != "3" || r.Price != "102" || r.NetPnl != "35.7" || r.Remaining != "4" || r.Side != "SELL" {
		t.Errorf("fillResult = %+v, %v", r, err)
	}
	var refused telegram.Refusal
	if _, err := fillResult(store.FuturesOrderResult{}); !errors.As(err, &refused) {
		t.Errorf("no fills = %v, want a refusal", err)
	}
}
