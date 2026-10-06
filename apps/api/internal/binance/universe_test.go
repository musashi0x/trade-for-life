package binance_test

import (
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"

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

// Filter objects as exchangeInfo sends them, including the fields and filter types the
// parser does not read, so the tests exercise the same mixed shapes the live payload has.
const (
	priceFilter       = `{"filterType":"PRICE_FILTER","minPrice":"0.01000000","maxPrice":"1000000.00000000","tickSize":"0.01000000"}`
	lotSizeFilter     = `{"filterType":"LOT_SIZE","minQty":"0.00001000","maxQty":"9000.00000000","stepSize":"0.00001000"}`
	notionalFilter    = `{"filterType":"NOTIONAL","minNotional":"5.00000000","applyMinToMarket":true,"maxNotional":"9000000.00000000","applyMaxToMarket":false,"avgPriceMins":5}`
	minNotionalFilter = `{"filterType":"MIN_NOTIONAL","minNotional":"10.00000000","applyToMarket":true,"avgPriceMins":5}`
	icebergFilter     = `{"filterType":"ICEBERG_PARTS","limit":10}`
	maxOrdersFilter   = `{"filterType":"MAX_NUM_ORDERS","maxNumOrders":200}`
	// TRAILING_DELTA carries JSON integers, unlike every other filter here.
	trailingFilter = `{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":10,"maxTrailingAboveDelta":2000,"minTrailingBelowDelta":10,"maxTrailingBelowDelta":2000}`
)

func withFilters(filters ...string) func(*binance.RawExchangeSymbol) {
	return func(s *binance.RawExchangeSymbol) {
		for _, f := range filters {
			s.Filters = append(s.Filters, json.RawMessage(f))
		}
	}
}

// dec builds an expected valid field; "" builds an expected null.
func dec(t *testing.T, value string) decimal.NullDecimal {
	t.Helper()
	if value == "" {
		return decimal.NullDecimal{}
	}
	return decimal.NullDecimal{Decimal: decimal.RequireFromString(value), Valid: true}
}

func TestParseSymbolFilters(t *testing.T) {
	tests := []struct {
		name    string
		filters []string
		// Expected values; "" means the field must be null.
		tick, step, minQty, maxQty, minNotional string
	}{
		{
			name:    "full set",
			filters: []string{priceFilter, lotSizeFilter, icebergFilter, notionalFilter, maxOrdersFilter},
			tick:    "0.01", step: "0.00001", minQty: "0.00001", maxQty: "9000", minNotional: "5",
		},
		{
			name:    "legacy MIN_NOTIONAL only",
			filters: []string{priceFilter, lotSizeFilter, minNotionalFilter},
			tick:    "0.01", step: "0.00001", minQty: "0.00001", maxQty: "9000", minNotional: "10",
		},
		{
			name:    "NOTIONAL preferred over MIN_NOTIONAL when both are present",
			filters: []string{priceFilter, lotSizeFilter, minNotionalFilter, notionalFilter},
			tick:    "0.01", step: "0.00001", minQty: "0.00001", maxQty: "9000", minNotional: "5",
		},
		{
			name: "unparseable NOTIONAL does not fall back to MIN_NOTIONAL",
			filters: []string{priceFilter, lotSizeFilter, minNotionalFilter,
				`{"filterType":"NOTIONAL","minNotional":"five"}`},
			tick: "0.01", step: "0.00001", minQty: "0.00001", maxQty: "9000", minNotional: "",
		},
		{
			name:    "missing LOT_SIZE leaves the lot fields null",
			filters: []string{priceFilter, notionalFilter},
			tick:    "0.01", minNotional: "5",
		},
		{
			name:    "no filters at all",
			filters: nil,
		},
		{
			name: "malformed strings are null field by field",
			filters: []string{
				`{"filterType":"PRICE_FILTER","tickSize":"0.01.0"}`,
				`{"filterType":"LOT_SIZE","minQty":"abc","maxQty":"9000.00000000","stepSize":""}`,
				`{"filterType":"NOTIONAL","minNotional":"1e"}`,
			},
			maxQty: "9000",
		},
		{
			name: "a filter whose field has an unexpected type is skipped, not fatal",
			filters: []string{
				`{"filterType":"PRICE_FILTER","tickSize":0.01}`,
				lotSizeFilter, notionalFilter,
			},
			step: "0.00001", minQty: "0.00001", maxQty: "9000", minNotional: "5",
		},
		{
			name: "zero grid sizes are null, zero minimums are kept",
			filters: []string{
				`{"filterType":"PRICE_FILTER","tickSize":"0.00000000"}`,
				`{"filterType":"LOT_SIZE","minQty":"0.00000000","maxQty":"0","stepSize":"0.00000000"}`,
				`{"filterType":"NOTIONAL","minNotional":"0.00000000"}`,
			},
			minQty: "0", minNotional: "0",
		},
		{
			name: "negative values are null",
			filters: []string{
				`{"filterType":"PRICE_FILTER","tickSize":"-0.01"}`,
				`{"filterType":"LOT_SIZE","minQty":"-1","maxQty":"-9000","stepSize":"-0.1"}`,
				`{"filterType":"NOTIONAL","minNotional":"-5"}`,
			},
		},
		{
			name: "the first filter of a repeated type wins",
			filters: []string{priceFilter, lotSizeFilter, notionalFilter,
				`{"filterType":"PRICE_FILTER","tickSize":"1.00000000"}`},
			tick: "0.01", step: "0.00001", minQty: "0.00001", maxQty: "9000", minNotional: "5",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := binance.ParseSymbolFilters(symbol("BTC", withFilters(tt.filters...)))

			fields := []struct {
				field string
				got   decimal.NullDecimal
				want  decimal.NullDecimal
			}{
				{"tick size", got.TickSize, dec(t, tt.tick)},
				{"step size", got.StepSize, dec(t, tt.step)},
				{"min qty", got.MinQty, dec(t, tt.minQty)},
				{"max qty", got.MaxQty, dec(t, tt.maxQty)},
				{"min notional", got.MinNotional, dec(t, tt.minNotional)},
			}
			for _, f := range fields {
				if f.got.Valid != f.want.Valid {
					t.Errorf("%s valid = %v, want %v (value %s)", f.field, f.got.Valid, f.want.Valid, f.got.Decimal)
					continue
				}
				// Compared by value: the parsed "0.01000000" and the expected "0.01" are the
				// same decimal with different exponents.
				if f.want.Valid && !f.got.Decimal.Equal(f.want.Decimal) {
					t.Errorf("%s = %s, want %s", f.field, f.got.Decimal, f.want.Decimal)
				}
			}

			wantComplete := tt.tick != "" && tt.step != "" && tt.minQty != "" && tt.maxQty != "" &&
				tt.minNotional != ""
			if got.Complete() != wantComplete {
				t.Errorf("Complete() = %v, want %v", got.Complete(), wantComplete)
			}
		})
	}
}

func TestParseSymbolFiltersTrailingDelta(t *testing.T) {
	tests := []struct {
		name    string
		filters []string
		want    *binance.TrailingDeltaFilter
	}{
		{
			name:    "integers as exchangeInfo sends them",
			filters: []string{priceFilter, trailingFilter},
			want:    &binance.TrailingDeltaFilter{MinAbove: 10, MaxAbove: 2000, MinBelow: 10, MaxBelow: 2000},
		},
		{
			name: "distinct above and below ranges are kept apart",
			filters: []string{`{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":15,` +
				`"maxTrailingAboveDelta":1500,"minTrailingBelowDelta":20,"maxTrailingBelowDelta":2500}`},
			want: &binance.TrailingDeltaFilter{MinAbove: 15, MaxAbove: 1500, MinBelow: 20, MaxBelow: 2500},
		},
		{
			name: "quoted integers are accepted too",
			filters: []string{`{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":"10",` +
				`"maxTrailingAboveDelta":"2000","minTrailingBelowDelta":"10","maxTrailingBelowDelta":"2000"}`},
			want: &binance.TrailingDeltaFilter{MinAbove: 10, MaxAbove: 2000, MinBelow: 10, MaxBelow: 2000},
		},
		{
			name:    "no TRAILING_DELTA filter",
			filters: []string{priceFilter, lotSizeFilter, notionalFilter},
		},
		{
			name: "a missing bound drops the whole filter",
			filters: []string{`{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":10,` +
				`"maxTrailingAboveDelta":2000,"minTrailingBelowDelta":10}`},
		},
		{
			name: "a zero bound drops the whole filter",
			filters: []string{`{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":0,` +
				`"maxTrailingAboveDelta":2000,"minTrailingBelowDelta":10,"maxTrailingBelowDelta":2000}`},
		},
		{
			name: "a fractional bound drops the whole filter",
			filters: []string{`{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":10.5,` +
				`"maxTrailingAboveDelta":2000,"minTrailingBelowDelta":10,"maxTrailingBelowDelta":2000}`},
		},
		{
			name: "a bound beyond int32 drops the whole filter",
			filters: []string{`{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":10,` +
				`"maxTrailingAboveDelta":4294967296,"minTrailingBelowDelta":10,"maxTrailingBelowDelta":2000}`},
		},
		{
			name: "a minimum above its maximum drops the whole filter",
			filters: []string{`{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":10,` +
				`"maxTrailingAboveDelta":2000,"minTrailingBelowDelta":3000,"maxTrailingBelowDelta":2000}`},
		},
		{
			name: "a non-numeric bound skips the filter without touching the others",
			filters: []string{priceFilter, `{"filterType":"TRAILING_DELTA","minTrailingAboveDelta":"ten",` +
				`"maxTrailingAboveDelta":2000,"minTrailingBelowDelta":10,"maxTrailingBelowDelta":2000}`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := binance.ParseSymbolFilters(symbol("BTC", withFilters(tt.filters...)))
			switch {
			case tt.want == nil && got.TrailingDelta != nil:
				t.Errorf("TrailingDelta = %+v, want nil", *got.TrailingDelta)
			case tt.want != nil && got.TrailingDelta == nil:
				t.Errorf("TrailingDelta = nil, want %+v", *tt.want)
			case tt.want != nil && *got.TrailingDelta != *tt.want:
				t.Errorf("TrailingDelta = %+v, want %+v", *got.TrailingDelta, *tt.want)
			}
		})
	}
}

// The filters reach the universe through exchangeInfo's JSON, so the decode is part of the
// contract: a symbol entry exactly as Binance sends it must carry its rules into SymbolInfo.
func TestBuildUniverseCarriesFiltersFromExchangeInfo(t *testing.T) {
	payload := `{"symbol":"BTCUSDT","status":"TRADING","baseAsset":"BTC","quoteAsset":"USDT",
		"isSpotTradingAllowed":true,"orderTypes":["LIMIT","MARKET"],
		"ocoAllowed":true,"otoAllowed":true,"allowTrailingStop":false,
		"filters":[` + priceFilter + `,` + lotSizeFilter + `,` + icebergFilter + `,` + trailingFilter + `,` +
		notionalFilter + `]}`

	var raw binance.RawExchangeSymbol
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("decode exchangeInfo symbol: %v", err)
	}

	universe, _ := binance.BuildUniverse([]binance.RawExchangeSymbol{raw},
		[]binance.RawTicker{ticker("BTCUSDT", "500000000")}, binance.UniverseFilterOptions{})
	assertSymbols(t, universe, []string{"BTCUSDT"})

	filters := universe[0].Filters
	if !filters.Complete() {
		t.Fatalf("filters = %+v, want a complete set", filters)
	}
	if !filters.TickSize.Decimal.Equal(decimal.RequireFromString("0.01")) {
		t.Errorf("tick size = %s, want 0.01", filters.TickSize.Decimal)
	}
	if !filters.StepSize.Decimal.Equal(decimal.RequireFromString("0.00001")) {
		t.Errorf("step size = %s, want 0.00001", filters.StepSize.Decimal)
	}
	if !filters.MinNotional.Decimal.Equal(decimal.RequireFromString("5")) {
		t.Errorf("min notional = %s, want 5", filters.MinNotional.Decimal)
	}
	wantTrailing := binance.TrailingDeltaFilter{MinAbove: 10, MaxAbove: 2000, MinBelow: 10, MaxBelow: 2000}
	if filters.TrailingDelta == nil || *filters.TrailingDelta != wantTrailing {
		t.Errorf("trailing delta = %v, want %+v", filters.TrailingDelta, wantTrailing)
	}
	if filters.OCOAllowed == nil || !*filters.OCOAllowed {
		t.Errorf("ocoAllowed = %v, want true", filters.OCOAllowed)
	}
	// false is a published answer and must survive as false, not collapse into "unknown".
	if filters.AllowTrailingStop == nil || *filters.AllowTrailingStop {
		t.Errorf("allowTrailingStop = %v, want false", filters.AllowTrailingStop)
	}

	// The public universe response must not grow the filters.
	encoded, err := json.Marshal(universe[0])
	if err != nil {
		t.Fatalf("encode symbol info: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decode symbol info: %v", err)
	}
	if _, present := fields["filters"]; present {
		t.Errorf("SymbolInfo JSON carried filters: %s", encoded)
	}
	if _, present := fields["Filters"]; present {
		t.Errorf("SymbolInfo JSON carried filters: %s", encoded)
	}
}

// An entry without the TRAILING_DELTA filter or the permission flags still decodes and stays
// in the universe; the missing rules come through as unknown rather than as false or zero.
func TestBuildUniverseWithoutTrailingFilterOrFlags(t *testing.T) {
	payload := `{"symbol":"ETHUSDT","status":"TRADING","baseAsset":"ETH","quoteAsset":"USDT",
		"isSpotTradingAllowed":true,
		"filters":[` + priceFilter + `,` + lotSizeFilter + `,` + notionalFilter + `]}`

	var raw binance.RawExchangeSymbol
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		t.Fatalf("decode exchangeInfo symbol: %v", err)
	}
	universe, _ := binance.BuildUniverse([]binance.RawExchangeSymbol{raw},
		[]binance.RawTicker{ticker("ETHUSDT", "500000000")}, binance.UniverseFilterOptions{})
	assertSymbols(t, universe, []string{"ETHUSDT"})

	filters := universe[0].Filters
	if !filters.Complete() {
		t.Errorf("filters = %+v, want a complete set: TRAILING_DELTA is optional", filters)
	}
	if filters.TrailingDelta != nil {
		t.Errorf("trailing delta = %+v, want nil", *filters.TrailingDelta)
	}
	if filters.AllowTrailingStop != nil || filters.OCOAllowed != nil {
		t.Errorf("allowTrailingStop/ocoAllowed = %v/%v, want nil/nil", filters.AllowTrailingStop, filters.OCOAllowed)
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
