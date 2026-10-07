package papertrade

import "testing"

func TestEquity(t *testing.T) {
	t.Parallel()

	const (
		now   = int64(100_000)
		limit = int64(10_000)
	)
	fresh := func(price string) PriceSample { return PriceSample{Price: d(price), EventTime: now - 1_000} }

	tests := []struct {
		name      string
		bal       Balances
		prices    map[string]PriceSample
		want      string
		wantStale bool
	}{
		{
			name: "USDT counts free and locked",
			bal:  Balances{QuoteAsset: {Free: d("100"), Locked: d("50")}},
			want: "150",
		},
		{
			name:   "held asset marked at fresh price including locked",
			bal:    Balances{QuoteAsset: {Free: d("100")}, "BTC": {Free: d("1.5"), Locked: d("0.5")}},
			prices: map[string]PriceSample{"BTCUSDT": fresh("200")},
			want:   "500",
		},
		{
			name:      "missing price contributes nothing and flags stale",
			bal:       Balances{QuoteAsset: {Free: d("100")}, "BTC": {Free: d("2")}},
			prices:    map[string]PriceSample{"ETHUSDT": fresh("10")},
			want:      "100",
			wantStale: true,
		},
		{
			name:      "stale price still marks at the last price",
			bal:       Balances{QuoteAsset: {Free: d("100")}, "BTC": {Free: d("2")}},
			prices:    map[string]PriceSample{"BTCUSDT": {Price: d("200"), EventTime: now - limit - 1}},
			want:      "500",
			wantStale: true,
		},
		{
			name:   "price exactly at the limit is fresh",
			bal:    Balances{"BTC": {Free: d("2")}},
			prices: map[string]PriceSample{"BTCUSDT": {Price: d("200"), EventTime: now - limit}},
			want:   "400",
		},
		{
			name:      "non-positive price is treated as missing",
			bal:       Balances{QuoteAsset: {Free: d("1")}, "BTC": {Free: d("2")}},
			prices:    map[string]PriceSample{"BTCUSDT": {Price: d("0"), EventTime: now}},
			want:      "1",
			wantStale: true,
		},
		{
			name: "emptied asset without a price does not flag stale",
			bal:  Balances{QuoteAsset: {Free: d("1")}, "ETH": {Free: d("0"), Locked: d("0")}},
			want: "1",
		},
		{
			name:      "one stale asset among fresh ones",
			bal:       Balances{"BTC": {Free: d("1")}, "ETH": {Free: d("10")}},
			prices:    map[string]PriceSample{"BTCUSDT": fresh("100"), "ETHUSDT": {Price: d("5"), EventTime: 0}},
			want:      "150",
			wantStale: true,
		},
		{
			name: "nil balances",
			bal:  nil,
			want: "0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, stale := Equity(tt.bal, tt.prices, now, limit)
			eqDec(t, "equity", got, d(tt.want))
			if stale != tt.wantStale {
				t.Errorf("stale = %v, want %v", stale, tt.wantStale)
			}
		})
	}
}

func TestUnrealized(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		avg, qty, mark string
		want           string
	}{
		{name: "gain", avg: "150", qty: "1", mark: "180", want: "30"},
		{name: "loss", avg: "150", qty: "2", mark: "140", want: "-20"},
		{name: "flat", avg: "150", qty: "0", mark: "180", want: "0"},
		{name: "fee in basis shows as a loss at entry", avg: "100.1", qty: "1", mark: "100", want: "-0.1"},
		{name: "rounds to storage scale", avg: "100.006666666666666667", qty: "0.5", mark: "100", want: "-0.003333333333333334"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := Unrealized(Position{AvgCost: d(tt.avg)}, d(tt.qty), d(tt.mark))
			eqDec(t, "Unrealized", got, d(tt.want))
		})
	}
}

func TestTotalPnL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                                  string
		equity, starting, deposits, transfers string
		want                                  string
	}{
		{name: "untouched account", equity: "10000", starting: "10000", deposits: "0", want: "0"},
		{name: "a top-up is not profit", equity: "15000", starting: "10000", deposits: "5000", want: "0"},
		{name: "gain on top of a top-up", equity: "15250.5", starting: "10000", deposits: "5000", want: "250.5"},
		{name: "loss", equity: "9500", starting: "10000", deposits: "0", want: "-500"},
		{name: "loss after a top-up", equity: "12000", starting: "10000", deposits: "5000", want: "-3000"},
		{name: "a transfer out is not a loss", equity: "6000", starting: "10000", deposits: "0", transfers: "-4000", want: "0"},
		{name: "a transfer back is not a gain", equity: "11000", starting: "10000", deposits: "0", transfers: "1000", want: "0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			transfers := tt.transfers
			if transfers == "" {
				transfers = "0"
			}
			got := TotalPnL(d(tt.equity), d(tt.starting), d(tt.deposits), d(transfers))
			eqDec(t, "TotalPnL", got, d(tt.want))
		})
	}
}
