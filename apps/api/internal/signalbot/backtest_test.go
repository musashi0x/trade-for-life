package signalbot

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// t0 is a confirmation close on the hour, so a 1h signal's candle opened an hour before.
const (
	t0      = int64(1_700_006_400_000)
	quarter = BacktestCandleMs
	hourMs  = 4 * quarter
)

type fakeCandles struct {
	bySymbol map[string]map[int64]indicators.Candle
	err      error
	reads    int
}

func (f *fakeCandles) Page(_ context.Context, symbol string, page int64) ([]indicators.Candle, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	var out []indicators.Candle
	for t, c := range f.bySymbol[symbol] {
		if BacktestPage(t) == page {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OpenTime < out[j].OpenTime })
	return out, nil
}

// set writes a candle; flat fills n candles from t at one price.
func (f *fakeCandles) set(symbol string, t int64, o, h, l, c float64) {
	if f.bySymbol == nil {
		f.bySymbol = map[string]map[int64]indicators.Candle{}
	}
	if f.bySymbol[symbol] == nil {
		f.bySymbol[symbol] = map[int64]indicators.Candle{}
	}
	f.bySymbol[symbol][t] = indicators.Candle{OpenTime: t, Open: o, High: h, Low: l, Close: c, CloseTime: t + quarter - 1}
}

func (f *fakeCandles) flat(symbol string, t int64, n int, price float64) {
	for i := range n {
		f.set(symbol, t+int64(i)*quarter, price, price, price, price)
	}
}

type fakeRules map[string]store.FuturesSymbolRules

func (f fakeRules) SymbolRules(_ context.Context, symbol string) (store.FuturesSymbolRules, bool, error) {
	r, ok := f[symbol]
	return r, ok, nil
}

func rulesFor(symbols ...string) fakeRules {
	out := fakeRules{}
	for _, s := range symbols {
		out[s] = store.FuturesSymbolRules{
			Symbol: s, Eligible: true,
			Filters: paperfutures.Filters{
				Tradable: true, TickSize: d("0.01"), MarketStepSize: d("0.001"), MarketMinQty: d("0.001"),
				MarketMaxQty: d("1000000"), MinNotional: d("5"),
			},
			Brackets: paperfutures.Brackets{Tiers: []paperfutures.Tier{{
				NotionalFloor: decimal.Zero, NotionalCap: d("1000000000"), MaintMarginRate: d("0.004"),
				MaintAmount: decimal.Zero, MaxLeverage: 50,
			}}},
		}
	}
	return out
}

func signal(symbol, direction string, confirmClose int64, seq int64) store.MarketSignal {
	return store.MarketSignal{
		Seq: seq, EventID: symbol + direction, Kind: "CROSSOVER_CONFIRMED", Symbol: symbol, Timeframe: "1h",
		Direction: direction, CandleOpenTime: time.UnixMilli(confirmClose - hourMs),
	}
}

func input(signals []store.MarketSignal, candles *fakeCandles, rules fakeRules) BacktestInput {
	return BacktestInput{
		Config: Config{
			Timeframe: "1h", MarginUSDT: d("100"), Leverage: 2, MaxPositions: 2,
			StopLossPct: d("2"), TakeProfitPct: d("4"),
		},
		StartingBalance: d("1000"),
		Fees:            paperfutures.FeeSchedule{Maker: d("0.0002"), Taker: d("0.0005")},
		Until:           time.UnixMilli(t0 + 2*24*hourMs),
		Signals:         signals, Rules: rules, Candles: candles,
	}
}

// Entry at 100 with margin 100 at 2x buys 2: margin 100, fee 0.1. Stop 98, take-profit 104.
func TestBacktestExits(t *testing.T) {
	tests := []struct {
		name     string
		candles  func(f *fakeCandles)
		kind     string
		exitAt   int64
		exitPx   string
		netPnL   string
		equity   string
		winRate  string
		openLeft int
	}{
		{
			name: "take-profit",
			candles: func(f *fakeCandles) {
				f.set("AAA", t0+quarter, 100, 104.5, 100, 104.2)
			},
			// 2 × 4 − 0.1 − 208 × 0.0005
			kind: CloseTakeProfit, exitAt: t0 + quarter, exitPx: "104", netPnL: "7.796", equity: "1007.796", winRate: "100",
		},
		{
			name:    "stop-loss",
			candles: func(f *fakeCandles) { f.set("AAA", t0+quarter, 100, 100, 97.9, 98) },
			// 2 × −2 − 0.1 − 196 × 0.0005
			kind: CloseStopLoss, exitAt: t0 + quarter, exitPx: "98", netPnL: "-4.198", equity: "995.802", winRate: "0",
		},
		{
			name:    "both exits in one candle: stop wins",
			candles: func(f *fakeCandles) { f.set("AAA", t0+quarter, 100, 104.2, 97.9, 101) },
			kind:    CloseStopLoss, exitAt: t0 + quarter, exitPx: "98", netPnL: "-4.198", equity: "995.802", winRate: "0",
		},
		{
			name:    "exit inside the entry candle",
			candles: func(f *fakeCandles) { f.set("AAA", t0, 100, 100.5, 98, 99) },
			kind:    CloseStopLoss, exitAt: t0, exitPx: "98", netPnL: "-4.198", equity: "995.802", winRate: "0",
		},
		{
			name:    "candle opening past the stop fills at its open",
			candles: func(f *fakeCandles) { f.set("AAA", t0+quarter, 97, 97.5, 96.5, 97) },
			// 2 × −3 − 0.1 − 194 × 0.0005
			kind: CloseStopLoss, exitAt: t0 + quarter, exitPx: "97", netPnL: "-6.197", equity: "993.803", winRate: "0",
		},
		{
			name: "no exit: open at the end, marked at the last close",
			candles: func(f *fakeCandles) {
				f.set("AAA", t0+3*quarter, 101, 101, 101, 101)
			},
			// 2 × 1 − 0.1 entry fee; equity 899.9 + 100 + 2
			kind: CloseOpen, exitPx: "101", netPnL: "1.9", equity: "1001.9", winRate: "0", openLeft: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCandles{}
			f.flat("AAA", t0, 4, 100)
			tc.candles(f)
			res, err := Backtest(context.Background(), input([]store.MarketSignal{signal("AAA", "UP", t0, 1)}, f, rulesFor("AAA")))
			if err != nil {
				t.Fatalf("Backtest: %v", err)
			}
			if len(res.Trades) != 1 {
				t.Fatalf("trades = %+v, want one", res.Trades)
			}
			tr := res.Trades[0]
			if tr.CloseKind != tc.kind || !tr.ExitPrice.Equal(d(tc.exitPx)) || !tr.NetPnL.Equal(d(tc.netPnL)) {
				t.Errorf("trade = %s at %s net %s, want %s at %s net %s", tr.CloseKind, tr.ExitPrice, tr.NetPnL, tc.kind, tc.exitPx, tc.netPnL)
			}
			if tc.kind != CloseOpen && (tr.ExitTime == nil || tr.ExitTime.UnixMilli() != tc.exitAt) {
				t.Errorf("exit time = %v, want %d", tr.ExitTime, tc.exitAt)
			}
			if !tr.EntryPrice.Equal(d("100")) || !tr.Quantity.Equal(d("2")) {
				t.Errorf("entry = %s × %s, want 2 at 100", tr.Quantity, tr.EntryPrice)
			}
			s := res.Summary
			if !s.EndingEquity.Equal(d(tc.equity)) || !s.WinRate.Equal(d(tc.winRate)) || s.OpenPositions != tc.openLeft {
				t.Errorf("summary = equity %s win rate %s open %d, want %s %s %d",
					s.EndingEquity, s.WinRate, s.OpenPositions, tc.equity, tc.winRate, tc.openLeft)
			}
			if tc.kind == CloseOpen && (s.Trades != 0 || !s.UnrealizedPnL.Equal(d("2"))) {
				t.Errorf("open trade counted: trades %d unrealized %s", s.Trades, s.UnrealizedPnL)
			}
		})
	}
}

func TestBacktestSkips(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(in *BacktestInput, f *fakeCandles)
		want   map[string]int
		trades int
	}{
		{
			name: "same direction holds",
			setup: func(in *BacktestInput, _ *fakeCandles) {
				in.Signals = append(in.Signals, signal("AAA", "UP", t0+hourMs, 2))
			},
			want: map[string]int{ReasonSameDirection: 1}, trades: 1,
		},
		{
			name: "max positions",
			setup: func(in *BacktestInput, f *fakeCandles) {
				in.Config.MaxPositions = 1
				f.flat("BBB", t0, 8, 100)
				in.Rules = rulesFor("AAA", "BBB")
				in.Signals = append(in.Signals, signal("BBB", "UP", t0, 2))
			},
			want: map[string]int{ReasonMaxPositions: 1}, trades: 1,
		},
		{
			name:  "wallet unfunded",
			setup: func(in *BacktestInput, _ *fakeCandles) { in.StartingBalance = d("50") },
			want:  map[string]int{ReasonWalletUnfunded: 1},
		},
		{
			name:  "not a perpetual",
			setup: func(in *BacktestInput, _ *fakeCandles) { in.Rules = fakeRules{} },
			want:  map[string]int{ReasonNotPerpetual: 1},
		},
		{
			name: "below minimum notional",
			setup: func(in *BacktestInput, _ *fakeCandles) {
				r := in.Rules.(fakeRules)["AAA"]
				r.Filters.MinNotional = d("1000")
				in.Rules.(fakeRules)["AAA"] = r
			},
			want: map[string]int{ReasonBelowMinNotional: 1},
		},
		{
			name:  "no candle at the entry",
			setup: func(_ *BacktestInput, f *fakeCandles) { delete(f.bySymbol["AAA"], t0) },
			want:  map[string]int{ReasonPriceUnavailable: 1},
		},
		{
			name: "stop beyond liquidation",
			setup: func(in *BacktestInput, _ *fakeCandles) {
				in.Config.Leverage, in.Config.StopLossPct = 20, d("5")
			},
			want: map[string]int{ReasonStopBeyondLiquidation: 1},
		},
		{
			name: "signal at or after the end is ignored",
			setup: func(in *BacktestInput, _ *fakeCandles) {
				in.Signals = []store.MarketSignal{signal("AAA", "UP", in.Until.UnixMilli(), 1)}
			},
			want: map[string]int{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCandles{}
			f.flat("AAA", t0, 8, 100)
			in := input([]store.MarketSignal{signal("AAA", "UP", t0, 1)}, f, rulesFor("AAA"))
			tc.setup(&in, f)
			res, err := Backtest(context.Background(), in)
			if err != nil {
				t.Fatalf("Backtest: %v", err)
			}
			if len(res.Skips) != len(tc.want) {
				t.Errorf("skips = %v, want %v", res.Skips, tc.want)
			}
			for k, v := range tc.want {
				if res.Skips[k] != v {
					t.Errorf("skips[%s] = %d, want %d (all %v)", k, res.Skips[k], v, res.Skips)
				}
			}
			if len(res.Trades) != tc.trades {
				t.Errorf("trades = %d, want %d", len(res.Trades), tc.trades)
			}
		})
	}
}

func TestBacktestReversal(t *testing.T) {
	f := &fakeCandles{}
	f.flat("AAA", t0, 4, 100)
	f.flat("AAA", t0+hourMs, 4, 101)
	signals := []store.MarketSignal{signal("AAA", "UP", t0, 1), signal("AAA", "DOWN", t0+hourMs, 2)}
	res, err := Backtest(context.Background(), input(signals, f, rulesFor("AAA")))
	if err != nil {
		t.Fatalf("Backtest: %v", err)
	}
	if len(res.Trades) != 2 {
		t.Fatalf("trades = %+v, want the reversed long and the open short", res.Trades)
	}
	long, short := res.Trades[0], res.Trades[1]
	// 2 × 1 − 0.1 − 202 × 0.0005
	if long.CloseKind != CloseReversal || !long.ExitPrice.Equal(d("101")) || !long.NetPnL.Equal(d("1.799")) {
		t.Errorf("long = %s at %s net %s, want REVERSAL at 101 net 1.799", long.CloseKind, long.ExitPrice, long.NetPnL)
	}
	// 200 / 101 floored to the 0.001 step.
	if short.Direction != "DOWN" || short.CloseKind != CloseOpen || !short.Quantity.Equal(d("1.98")) {
		t.Errorf("short = %+v, want an open 1.98 short", short)
	}
	if res.Summary.Trades != 1 || res.Summary.Wins != 1 {
		t.Errorf("summary = %+v, want one closed winning trade", res.Summary)
	}
}

func TestBacktestOppositeOptions(t *testing.T) {
	f := &fakeCandles{}
	f.flat("AAA", t0, 4, 100)
	f.flat("AAA", t0+hourMs, 4, 101)
	signals := []store.MarketSignal{signal("AAA", "UP", t0, 1), signal("AAA", "DOWN", t0+hourMs, 2)}
	run := func(direction, opposite string) BacktestResult {
		in := input(signals, f, rulesFor("AAA"))
		in.Config.Direction, in.Config.OnOpposite = direction, opposite
		res, err := Backtest(context.Background(), in)
		if err != nil {
			t.Fatalf("Backtest: %v", err)
		}
		return res
	}

	for _, tt := range []struct{ direction, opposite string }{{TradeBoth, OppositeClose}, {TradeLong, OppositeReverse}} {
		res := run(tt.direction, tt.opposite)
		if len(res.Trades) != 1 || res.Trades[0].CloseKind != CloseSignal || !res.Trades[0].ExitPrice.Equal(d("101")) {
			t.Errorf("%s/%s trades = %+v, want only the long, closed by the signal at 101", tt.direction, tt.opposite, res.Trades)
		}
	}
	if res := run(TradeBoth, OppositeIgnore); len(res.Trades) != 1 || res.Trades[0].CloseKind != CloseOpen ||
		res.Skips[ReasonOppositeIgnored] != 1 {
		t.Errorf("ignore: trades %+v skips %v, want the long still open and one ignored signal", res.Trades, res.Skips)
	}
	if res := run(TradeShort, OppositeReverse); len(res.Trades) != 1 || res.Trades[0].Direction != "DOWN" ||
		res.Skips[ReasonDirectionFiltered] != 1 {
		t.Errorf("short-only: trades %+v skips %v, want only the short", res.Trades, res.Skips)
	}
}

func TestBacktestDrawdownAndSlippage(t *testing.T) {
	f := &fakeCandles{}
	f.flat("AAA", t0, 4, 100)
	f.set("AAA", t0+quarter, 100, 104.5, 100, 104)
	f.flat("BBB", t0+hourMs, 4, 100)
	f.set("BBB", t0+hourMs+quarter, 100, 100, 97.9, 98)
	signals := []store.MarketSignal{signal("AAA", "UP", t0, 1), signal("BBB", "UP", t0+hourMs, 2)}
	res, err := Backtest(context.Background(), input(signals, f, rulesFor("AAA", "BBB")))
	if err != nil {
		t.Fatalf("Backtest: %v", err)
	}
	s := res.Summary
	if s.Trades != 2 || s.Wins != 1 || s.Losses != 1 || !s.WinRate.Equal(d("50")) {
		t.Fatalf("summary = %+v, want one win and one loss", s)
	}
	if !s.MaxDrawdown.Equal(d("4.198")) || !s.NetPnL.Equal(d("3.598")) || !s.GrossProfit.Equal(d("7.796")) || !s.GrossLoss.Equal(d("4.198")) {
		t.Errorf("drawdown %s net %s gross %s/%s, want 4.198 3.598 7.796/4.198", s.MaxDrawdown, s.NetPnL, s.GrossProfit, s.GrossLoss)
	}
	if !s.ReturnPct.Equal(d("0.36")) {
		t.Errorf("return = %s%%, want 0.36", s.ReturnPct)
	}

	// 10 bps slippage moves a buy up and snaps it up to the tick.
	in := input(signals[:1], f, rulesFor("AAA"))
	in.Fees.SlippageBps = 10
	res, err = Backtest(context.Background(), in)
	if err != nil {
		t.Fatalf("Backtest: %v", err)
	}
	if got := res.Trades[0].EntryPrice; !got.Equal(d("100.1")) {
		t.Errorf("slipped entry = %s, want 100.1", got)
	}
}

func TestBacktestEmptyAndErrors(t *testing.T) {
	res, err := Backtest(context.Background(), input(nil, &fakeCandles{}, rulesFor()))
	if err != nil {
		t.Fatalf("Backtest: %v", err)
	}
	if res.Summary.Trades != 0 || !res.Summary.EndingEquity.Equal(d("1000")) || len(res.Skips) != 0 || len(res.Trades) != 0 {
		t.Errorf("empty run = %+v", res)
	}

	f := &fakeCandles{err: ErrBacktestBudget}
	_, err = Backtest(context.Background(), input([]store.MarketSignal{signal("AAA", "UP", t0, 1)}, f, rulesFor("AAA")))
	if !errors.Is(err, ErrBacktestBudget) {
		t.Errorf("err = %v, want ErrBacktestBudget", err)
	}
}

// A 5m confirm closes inside a 15-minute mark candle and is traded at the next one's open.
func TestBacktestShortTimeframeEntersAtNextMarkCandle(t *testing.T) {
	f := &fakeCandles{}
	f.flat("AAA", t0, 8, 100)
	sig := store.MarketSignal{
		Seq: 1, EventID: "AAA5m", Kind: "CROSSOVER_CONFIRMED", Symbol: "AAA", Timeframe: "5m",
		Direction: DirectionUp, CandleOpenTime: time.UnixMilli(t0), // closes at t0+5m
	}
	in := input([]store.MarketSignal{sig}, f, rulesFor("AAA"))
	in.Config.Timeframe = "5m"
	res, err := Backtest(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trades) != 1 || res.Trades[0].EntryTime.UnixMilli() != t0+quarter {
		t.Fatalf("trades = %+v, want one entered at t0+15m", res.Trades)
	}
}

// Entry filters apply to the backtest as they do live.
func TestBacktestEntryFilter(t *testing.T) {
	f := &fakeCandles{}
	f.flat("AAA", t0, 8, 100)
	sig := signal("AAA", DirectionUp, t0, 1)
	sig.Price = d("99")
	sig.Details = []byte(`{"bbMiddle":"100"}`)
	in := input([]store.MarketSignal{sig}, f, rulesFor("AAA"))
	in.Config.EntryBollinger = true
	res, err := Backtest(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trades) != 0 || res.Skips[ReasonEntryFiltered] != 1 {
		t.Fatalf("trades %d, skips %v; want none traded and one ENTRY_FILTERED", len(res.Trades), res.Skips)
	}
}
