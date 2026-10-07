package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
)

type fakeFuturesExchange struct {
	symbols []binance.RawFuturesSymbol
	err     error
}

func (f *fakeFuturesExchange) FetchExchangeInfo(context.Context) ([]binance.RawFuturesSymbol, error) {
	return f.symbols, f.err
}

type fakeFuturesSymbols struct {
	mu         sync.Mutex
	eligible   []string
	retire     []string
	replaced   []binance.FuturesSymbol
	brackets   map[string][]byte
	replaceErr error
}

func (f *fakeFuturesSymbols) ReplaceUniverse(_ context.Context, universe []binance.FuturesSymbol) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.replaceErr != nil {
		return nil, f.replaceErr
	}
	f.replaced = universe
	return f.retire, nil
}

func (f *fakeFuturesSymbols) EligibleSymbols(context.Context) ([]string, error) {
	return f.eligible, nil
}

func (f *fakeFuturesSymbols) SetBrackets(_ context.Context, symbol string, tiers []byte, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.brackets == nil {
		f.brackets = map[string][]byte{}
	}
	f.brackets[symbol] = tiers
	return true, nil
}

type fakeFuturesPrices struct {
	mu      sync.Mutex
	marks   []binance.MarkSample
	prices  []binance.PriceSample
	tickers []binance.PriceSample
	removed []string
}

func (f *fakeFuturesPrices) WriteMarks(_ context.Context, marks []binance.MarkSample, eligible func(string) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range marks {
		if eligible(m.Symbol) {
			f.marks = append(f.marks, m)
		}
	}
	return nil
}

func (f *fakeFuturesPrices) WritePrices(_ context.Context, samples []binance.PriceSample, eligible func(string) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range samples {
		if eligible(s.Symbol) {
			f.prices = append(f.prices, s)
		}
	}
	return nil
}

func (f *fakeFuturesPrices) WriteTickers(_ context.Context, samples []binance.PriceSample, eligible func(string) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range samples {
		if eligible(s.Symbol) {
			f.tickers = append(f.tickers, s)
		}
	}
	return nil
}

func (f *fakeFuturesPrices) Remove(_ context.Context, symbols []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, symbols...)
	return nil
}

func perpetual(symbol string) binance.RawFuturesSymbol {
	return binance.RawFuturesSymbol{
		Symbol: symbol, Status: "TRADING", ContractType: "PERPETUAL",
		BaseAsset: symbol[:len(symbol)-4], QuoteAsset: "USDT", MarginAsset: "USDT",
	}
}

func TestFuturesUniverseRefreshUpdatesEligibilityAndRetires(t *testing.T) {
	logger, _ := testLogger()
	symbols := &fakeFuturesSymbols{retire: []string{"OLDUSDT"}}
	store := &fakeFuturesPrices{}
	var retired []string
	tradifi := perpetual("XAUUSDT")
	tradifi.ContractType = "TRADIFI_PERPETUAL"

	p := newFuturesPipeline(futuresPipelineOptions{
		Exchange:  &fakeFuturesExchange{symbols: []binance.RawFuturesSymbol{perpetual("BTCUSDT"), tradifi}},
		Symbols:   symbols,
		Prices:    store,
		OnRetired: func(_ context.Context, r []string) { retired = r },
		Logger:    logger,
	})
	p.refreshUniverse(context.Background())

	if len(symbols.replaced) != 1 || symbols.replaced[0].Symbol != "BTCUSDT" {
		t.Fatalf("stored universe = %+v, want only BTCUSDT", symbols.replaced)
	}
	if !p.eligible.Contains("BTCUSDT") || p.eligible.Contains("XAUUSDT") {
		t.Error("eligible set does not match the stored universe")
	}
	if len(store.removed) != 1 || store.removed[0] != "OLDUSDT" || len(retired) != 1 {
		t.Errorf("retired prices removed %v, hook got %v; want OLDUSDT for both", store.removed, retired)
	}
}

func TestFuturesUniverseRefreshFailureKeepsTheStoredSet(t *testing.T) {
	logger, _ := testLogger()
	symbols := &fakeFuturesSymbols{eligible: []string{"BTCUSDT"}, replaceErr: errors.New("empty")}
	p := newFuturesPipeline(futuresPipelineOptions{
		Exchange: &fakeFuturesExchange{symbols: []binance.RawFuturesSymbol{perpetual("ETHUSDT")}},
		Symbols:  symbols,
		Prices:   &fakeFuturesPrices{},
		Logger:   logger,
	})
	p.Seed(context.Background())
	p.refreshUniverse(context.Background())
	if !p.eligible.Contains("BTCUSDT") || p.eligible.Contains("ETHUSDT") {
		t.Error("a failed store write must leave the seeded eligible set in place")
	}

	p.exchange = &fakeFuturesExchange{err: errors.New("down")}
	p.refreshUniverse(context.Background())
	if !p.eligible.Contains("BTCUSDT") {
		t.Error("a failed fetch must leave the eligible set in place")
	}
}

func tier(floor, capValue, rate, cum string, leverage int) binance.BracketTier {
	return binance.BracketTier{
		NotionalFloor: decimal.RequireFromString(floor), NotionalCap: decimal.RequireFromString(capValue),
		MaintMarginRate: decimal.RequireFromString(rate), MaintAmount: decimal.RequireFromString(cum),
		MaxLeverage: leverage,
	}
}

func TestFuturesBracketsRefreshStoresOnlyValidListedSymbols(t *testing.T) {
	logger, logs := testLogger()
	symbols := &fakeFuturesSymbols{eligible: []string{"BTCUSDT", "ETHUSDT"}}
	good := []binance.BracketTier{tier("0", "300000", "0.004", "0", 150), tier("300000", "800000", "0.005", "300", 100)}
	bad := []binance.BracketTier{tier("0", "300000", "0.004", "0", 150), tier("300000", "800000", "0.005", "301", 100)}

	p := newFuturesPipeline(futuresPipelineOptions{
		Symbols: symbols,
		Prices:  &fakeFuturesPrices{},
		FetchBrackets: func(context.Context) ([]binance.SymbolBrackets, int, error) {
			return []binance.SymbolBrackets{
				{Symbol: "BTCUSDT", Tiers: good},
				{Symbol: "ETHUSDT", Tiers: bad},
				{Symbol: "XAUUSDT", Tiers: good},
			}, 1, nil
		},
		Logger: logger,
	})
	p.Seed(context.Background())
	p.refreshBrackets(context.Background())

	if len(symbols.brackets) != 1 {
		t.Fatalf("stored brackets for %d symbols, want only BTCUSDT", len(symbols.brackets))
	}
	tiers, err := paperfutures.DecodeTiers(symbols.brackets["BTCUSDT"])
	if err != nil || len(tiers) != 2 || tiers[1].MaintAmount.String() != "300" {
		t.Fatalf("stored BTCUSDT tiers = %+v, %v", tiers, err)
	}

	summary := findLog(logs.lines(t), "futures brackets refreshed with failures")
	if summary == nil {
		t.Fatal("no summary line for a refresh with a rejected symbol")
	}
	for key, want := range map[string]float64{"stored": 1, "rejected": 1, "unlisted": 1, "unparseable": 1} {
		if summary[key] != want {
			t.Errorf("summary %s = %v, want %v", key, summary[key], want)
		}
	}
}

func TestFuturesBracketsFetchFailureTouchesNothing(t *testing.T) {
	logger, _ := testLogger()
	symbols := &fakeFuturesSymbols{eligible: []string{"BTCUSDT"}}
	p := newFuturesPipeline(futuresPipelineOptions{
		Symbols: symbols,
		Prices:  &fakeFuturesPrices{},
		FetchBrackets: func(context.Context) ([]binance.SymbolBrackets, int, error) {
			return nil, 0, errors.New("endpoint retired")
		},
		Logger: logger,
	})
	p.Seed(context.Background())
	p.refreshBrackets(context.Background())
	if len(symbols.brackets) != 0 {
		t.Error("a failed fetch must keep the last stored brackets")
	}
}

func TestFuturesOfferDropsRatherThanBlocksAndFeedsSinks(t *testing.T) {
	logger, _ := testLogger()
	var sunk int
	p := newFuturesPipeline(futuresPipelineOptions{
		Symbols:   &fakeFuturesSymbols{},
		Prices:    &fakeFuturesPrices{},
		Sinks:     []futuresSink{func(context.Context, binance.FuturesFrame) { sunk++ }},
		Logger:    logger,
		QueueSize: 1,
	})
	frame := binance.FuturesFrame{Marks: []binance.MarkSample{{Symbol: "BTCUSDT"}}}
	p.offer(context.Background(), frame)
	p.offer(context.Background(), frame)
	if p.droppedFrames.Load() != 1 || sunk != 2 {
		t.Errorf("dropped %d, sunk %d; want 1 dropped and both frames sunk", p.droppedFrames.Load(), sunk)
	}
}

func TestFuturesWriterRecordsOnlyEligibleSymbols(t *testing.T) {
	logger, _ := testLogger()
	store := &fakeFuturesPrices{}
	p := newFuturesPipeline(futuresPipelineOptions{
		Symbols: &fakeFuturesSymbols{eligible: []string{"BTCUSDT"}},
		Prices:  store,
		Logger:  logger,
	})
	p.Seed(context.Background())
	var interval futuresInterval
	p.write(context.Background(), binance.FuturesFrame{
		Marks:  []binance.MarkSample{{Symbol: "BTCUSDT"}, {Symbol: "XAUUSDT"}},
		Prices: []binance.PriceSample{priceSample("BTCUSDT", "1"), priceSample("XAUUSDT", "2")},
	}, &interval)
	if len(store.tickers) != 1 || interval.tickerWrites != 1 {
		t.Errorf("wrote %d tickers (%+v); want the eligible one", len(store.tickers), interval)
	}
	if len(store.marks) != 1 || len(store.prices) != 1 || interval.markWrites != 1 || interval.priceWrites != 1 {
		t.Errorf("wrote %d marks, %d prices (%+v); want one of each", len(store.marks), len(store.prices), interval)
	}
}
