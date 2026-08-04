package binance_test

import (
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

func symbol(base string, opts ...func(*binance.RawExchangeSymbol)) binance.RawExchangeSymbol {
	raw := binance.RawExchangeSymbol{
		Symbol:               base + "USDT",
		Status:               "TRADING",
		BaseAsset:            base,
		QuoteAsset:           "USDT",
		IsSpotTradingAllowed: true,
	}
	for _, opt := range opts {
		opt(&raw)
	}
	return raw
}

func ticker(sym, volume string) binance.RawTicker {
	return binance.RawTicker{
		Symbol: sym, LastPrice: "100", PriceChangePercent: "1.5", QuoteVolume: volume,
	}
}

func TestEligibilityRules(t *testing.T) {
	symbols := []binance.RawExchangeSymbol{
		symbol("BTC"),
		symbol("ETH"),
		symbol("HALTED", func(s *binance.RawExchangeSymbol) { s.Status = "BREAK" }),
		symbol("NOSPOT", func(s *binance.RawExchangeSymbol) { s.IsSpotTradingAllowed = false }),
		{Symbol: "BTCBUSD", Status: "TRADING", BaseAsset: "BTC", QuoteAsset: "BUSD", IsSpotTradingAllowed: true},
	}
	tickers := []binance.RawTicker{
		ticker("BTCUSDT", "500000000"), ticker("ETHUSDT", "200000000"),
		ticker("HALTEDUSDT", "900000000"), ticker("NOSPOTUSDT", "900000000"),
		ticker("BTCBUSD", "900000000"),
	}

	universe, _ := binance.BuildUniverse(symbols, tickers, binance.UniverseFilterOptions{})

	assertSymbols(t, universe, []string{"BTCUSDT", "ETHUSDT"})
}

// A bare suffix match would drop real assets. JUP and SUPER end in "UP" and "PER" — only
// the first is a suffix, and JUP survives because "J" is not a listed asset.
func TestLeveragedTokenDetectionNeedsTheUnderlyingToExist(t *testing.T) {
	symbols := []binance.RawExchangeSymbol{
		symbol("BTC"), symbol("BTCUP"), symbol("BTCDOWN"),
		symbol("ETH"), symbol("ETHBULL"), symbol("ETHBEAR"),
		symbol("JUP"), symbol("SUPER"),
	}
	var tickers []binance.RawTicker
	for _, s := range symbols {
		tickers = append(tickers, ticker(s.Symbol, "1000000"))
	}

	universe, _ := binance.BuildUniverse(symbols, tickers, binance.UniverseFilterOptions{})

	got := map[string]bool{}
	for _, s := range universe {
		got[s.Symbol] = true
	}

	for _, want := range []string{"BTCUSDT", "ETHUSDT", "JUPUSDT", "SUPERUSDT"} {
		if !got[want] {
			t.Errorf("%s was excluded but is a real asset", want)
		}
	}
	for _, unwanted := range []string{"BTCUPUSDT", "BTCDOWNUSDT", "ETHBULLUSDT", "ETHBEARUSDT"} {
		if got[unwanted] {
			t.Errorf("%s is a leveraged token and should have been excluded", unwanted)
		}
	}
}

func TestVolumeFloorAndOrdering(t *testing.T) {
	symbols := []binance.RawExchangeSymbol{symbol("AAA"), symbol("BBB"), symbol("CCC")}
	tickers := []binance.RawTicker{
		ticker("AAAUSDT", "1000"),     // below the floor
		ticker("BBBUSDT", "5000000"),  //
		ticker("CCCUSDT", "90000000"), // most liquid
	}

	universe, truncated := binance.BuildUniverse(symbols, tickers,
		binance.UniverseFilterOptions{MinQuoteVolume24h: 100_000})

	if truncated {
		t.Error("truncated = true with no maximum configured")
	}
	assertSymbols(t, universe, []string{"CCCUSDT", "BBBUSDT"})
}

// An unparseable volume means the snapshot is wrong about that pair, not that the pair is
// illiquid — treating it as zero would silently drop a real symbol under any floor.
func TestUnparseableVolumeIsDropped(t *testing.T) {
	symbols := []binance.RawExchangeSymbol{symbol("AAA"), symbol("BBB")}
	tickers := []binance.RawTicker{ticker("AAAUSDT", "not-a-number"), ticker("BBBUSDT", "5000000")}

	universe, _ := binance.BuildUniverse(symbols, tickers, binance.UniverseFilterOptions{})
	assertSymbols(t, universe, []string{"BBBUSDT"})
}

func TestSymbolWithoutATickerIsDropped(t *testing.T) {
	symbols := []binance.RawExchangeSymbol{symbol("AAA"), symbol("BBB")}
	tickers := []binance.RawTicker{ticker("BBBUSDT", "5000000")}

	universe, _ := binance.BuildUniverse(symbols, tickers, binance.UniverseFilterOptions{})
	assertSymbols(t, universe, []string{"BBBUSDT"})
}

func TestMaxSymbolsKeepsTheMostLiquid(t *testing.T) {
	symbols := []binance.RawExchangeSymbol{symbol("AAA"), symbol("BBB"), symbol("CCC")}
	tickers := []binance.RawTicker{
		ticker("AAAUSDT", "100"), ticker("BBBUSDT", "300"), ticker("CCCUSDT", "200"),
	}

	universe, truncated := binance.BuildUniverse(symbols, tickers,
		binance.UniverseFilterOptions{MaxSymbols: 2})

	if !truncated {
		t.Error("truncated = false, want true")
	}
	assertSymbols(t, universe, []string{"BBBUSDT", "CCCUSDT"})
}

// Equal volume must not reorder between scans, or the screener reshuffles for no reason.
func TestEqualVolumeOrderingIsStable(t *testing.T) {
	symbols := []binance.RawExchangeSymbol{symbol("ZZZ"), symbol("AAA"), symbol("MMM")}
	tickers := []binance.RawTicker{
		ticker("ZZZUSDT", "1000000"), ticker("AAAUSDT", "1000000"), ticker("MMMUSDT", "1000000"),
	}

	for i := 0; i < 20; i++ {
		universe, _ := binance.BuildUniverse(symbols, tickers, binance.UniverseFilterOptions{})
		assertSymbols(t, universe, []string{"AAAUSDT", "MMMUSDT", "ZZZUSDT"})
	}
}

func assertSymbols(t *testing.T, universe []binance.SymbolInfo, want []string) {
	t.Helper()
	got := make([]string, len(universe))
	for i, s := range universe {
		got[i] = s.Symbol
	}
	if len(got) != len(want) {
		t.Fatalf("universe = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("universe = %v, want %v", got, want)
		}
	}
}
