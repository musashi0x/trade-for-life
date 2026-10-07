// Package binance owns every call to the exchange.
//
// This is the only component in the system that contacts Binance. Limits are per-IP, so
// one shared budget and one shared cache here replace what used to be one of each per
// browser session — which is what lifts the ceiling on how large the scanned universe can
// be.
package binance

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shopspring/decimal"
)

// leveragedTokenSuffixes mark tokens that track a multiple of an underlying asset.
var leveragedTokenSuffixes = []string{"UP", "DOWN", "BULL", "BEAR"}

// RawExchangeSymbol is the subset of Binance's exchangeInfo entry that is actually read.
type RawExchangeSymbol struct {
	Symbol               string `json:"symbol"`
	Status               string `json:"status"`
	BaseAsset            string `json:"baseAsset"`
	QuoteAsset           string `json:"quoteAsset"`
	IsSpotTradingAllowed bool   `json:"isSpotTradingAllowed"`
	// The two permissions paper trading mirrors. Pointers, because a missing key means
	// "exchangeInfo did not say", which is stored as NULL rather than guessed as false.
	AllowTrailingStop *bool `json:"allowTrailingStop"`
	OCOAllowed        *bool `json:"ocoAllowed"`

	// Filters are kept raw and decoded one at a time by ParseSymbolFilters. Binance lists
	// a dozen filter types with differently typed fields, and decoding them into one
	// struct here would let a single unexpected field type fail the whole exchangeInfo
	// payload — taking the universe refresh, and with it the screener, down over a filter
	// only paper trading reads.
	Filters []json.RawMessage `json:"filters"`
}

// RawTicker is the subset of Binance's 24h ticker entry that is actually read.
//
// Binance sends every numeric field as a string, which is why these are not float64.
type RawTicker struct {
	Symbol             string `json:"symbol"`
	LastPrice          string `json:"lastPrice"`
	PriceChangePercent string `json:"priceChangePercent"`
	QuoteVolume        string `json:"quoteVolume"`
}

// UniverseFilterOptions bounds which pairs enter the scan set.
type UniverseFilterOptions struct {
	MinQuoteVolume24h float64
	// MaxSymbols caps the set. Zero means unbounded. When the eligible universe exceeds
	// it, the highest-volume pairs are kept.
	MaxSymbols int
}

// SymbolInfo is a tradable pair that survived the filters.
type SymbolInfo struct {
	Symbol                string  `json:"symbol"`
	BaseAsset             string  `json:"baseAsset"`
	QuoteAsset            string  `json:"quoteAsset"`
	QuoteVolume24h        float64 `json:"quoteVolume24h"`
	LastPrice             float64 `json:"lastPrice"`
	PriceChangePercent24h float64 `json:"priceChangePercent24h"`

	// Filters are persisted with the universe but are not part of the public universe
	// response: the screener does not use them, and exposing them would change a client
	// contract that paper trading serves through its own endpoints.
	Filters SymbolFilters `json:"-"`
}

// SymbolFilters are the Binance trading rules paper trading validates an order against.
//
// Each field is an exact decimal parsed from Binance's string, never a float: tick and step
// validation is a modulo check, and a float a hair off the grid rejects an order Binance
// would accept. A field is invalid (null) when its filter is missing or its value will not
// parse; consumers that need the rules treat any invalid field as "not tradable".
type SymbolFilters struct {
	// TickSize is PRICE_FILTER.tickSize, the price grid.
	TickSize decimal.NullDecimal
	// StepSize, MinQty and MaxQty come from LOT_SIZE.
	StepSize decimal.NullDecimal
	MinQty   decimal.NullDecimal
	MaxQty   decimal.NullDecimal
	// MinNotional is NOTIONAL.minNotional, or the legacy MIN_NOTIONAL.minNotional on a
	// symbol that has not been migrated to NOTIONAL.
	MinNotional decimal.NullDecimal

	// TrailingDelta is the TRAILING_DELTA filter, or nil when the symbol publishes none or
	// publishes one that will not parse. It is optional: a symbol without it is still
	// tradable, and paper trading applies its documented fallback bounds instead.
	TrailingDelta *TrailingDeltaFilter
	// AllowTrailingStop and OCOAllowed are the symbol-level allowTrailingStop and ocoAllowed
	// flags, nil when exchangeInfo omits them.
	AllowTrailingStop *bool
	OCOAllowed        *bool
}

// TrailingDeltaFilter is TRAILING_DELTA: the range, in basis points, a trailingDelta must lie
// in. Binance keeps two ranges, one for trailing orders whose stop sits above the market and
// one for those whose stop sits below it. The four values are all present and valid, or the
// filter is not stored at all, so a consumer never mixes a published bound with a fallback.
type TrailingDeltaFilter struct {
	MinAbove int32
	MaxAbove int32
	MinBelow int32
	MaxBelow int32
}

// Complete reports whether every rule is present, which is what a consumer needs before it
// can validate an order: a symbol missing any one of them is screened but not tradable.
func (f SymbolFilters) Complete() bool {
	return f.TickSize.Valid && f.StepSize.Valid && f.MinQty.Valid && f.MaxQty.Valid &&
		f.MinNotional.Valid
}

// Binance filter types read by ParseSymbolFilters.
const (
	filterPrice       = "PRICE_FILTER"
	filterLotSize     = "LOT_SIZE"
	filterNotional    = "NOTIONAL"
	filterMinNotional = "MIN_NOTIONAL"
	filterTrailing    = "TRAILING_DELTA"
)

// rawSymbolFilter is the union of the fields ParseSymbolFilters reads across filter types.
// Fields a filter does not carry decode as "", which parses as invalid.
//
// TRAILING_DELTA is the one filter whose values are JSON integers rather than strings, so its
// fields are json.Number, which accepts either form; a string field there would fail the
// decode and silently drop the filter.
//
// Unlike the kline frame, no key here collides case-insensitively with another key in the
// same filter object, so tag-based decoding is safe.
type rawSymbolFilter struct {
	FilterType  string `json:"filterType"`
	TickSize    string `json:"tickSize"`
	StepSize    string `json:"stepSize"`
	MinQty      string `json:"minQty"`
	MaxQty      string `json:"maxQty"`
	MinNotional string `json:"minNotional"`

	MinTrailingAboveDelta json.Number `json:"minTrailingAboveDelta"`
	MaxTrailingAboveDelta json.Number `json:"maxTrailingAboveDelta"`
	MinTrailingBelowDelta json.Number `json:"minTrailingBelowDelta"`
	MaxTrailingBelowDelta json.Number `json:"maxTrailingBelowDelta"`
}

// ParseSymbolFilters extracts the trading rules from a symbol's exchangeInfo entry. It is
// pure so the parsing rules are testable without a network call.
//
// A filter that will not decode is skipped, leaving its fields invalid, rather than failing
// the symbol: the symbol still belongs in the universe for screening. When a filter type
// appears more than once the first is used.
//
// Grid sizes must be strictly positive. Binance documents a zero tickSize as "rule
// disabled", and a zero grid would be a division by zero in validation, so a zero or
// negative tick, step or maximum quantity is stored as invalid — the symbol becomes not
// tradable on paper rather than tradable with no rule. Minimums may be zero.
func ParseSymbolFilters(raw RawExchangeSymbol) SymbolFilters {
	byType := make(map[string]rawSymbolFilter, len(raw.Filters))
	for _, payload := range raw.Filters {
		var filter rawSymbolFilter
		if err := json.Unmarshal(payload, &filter); err != nil || filter.FilterType == "" {
			continue
		}
		if _, seen := byType[filter.FilterType]; !seen {
			byType[filter.FilterType] = filter
		}
	}

	var out SymbolFilters
	if price, ok := byType[filterPrice]; ok {
		out.TickSize = parsePositive(price.TickSize)
	}
	if lot, ok := byType[filterLotSize]; ok {
		out.StepSize = parsePositive(lot.StepSize)
		out.MinQty = parseNonNegative(lot.MinQty)
		out.MaxQty = parsePositive(lot.MaxQty)
	}
	// The legacy filter is a fallback for a symbol without NOTIONAL, not for one whose
	// NOTIONAL will not parse: where both exist NOTIONAL is the rule Binance enforces, and
	// silently substituting the older figure would validate against the wrong minimum.
	if notional, ok := byType[filterNotional]; ok {
		out.MinNotional = parseNonNegative(notional.MinNotional)
	} else if legacy, ok := byType[filterMinNotional]; ok {
		out.MinNotional = parseNonNegative(legacy.MinNotional)
	}
	if trailing, ok := byType[filterTrailing]; ok {
		out.TrailingDelta = parseTrailingDelta(trailing)
	}
	out.AllowTrailingStop = raw.AllowTrailingStop
	out.OCOAllowed = raw.OCOAllowed
	return out
}

// parseTrailingDelta reads the four TRAILING_DELTA bounds, all or nothing: each must be a
// positive integer that fits an INT column, and each minimum must not exceed its maximum.
// Anything less returns nil, which consumers read as "no filter" and replace with the
// fallback, rather than validating against a half-published rule.
func parseTrailingDelta(f rawSymbolFilter) *TrailingDeltaFilter {
	raw := [4]json.Number{
		f.MinTrailingAboveDelta, f.MaxTrailingAboveDelta,
		f.MinTrailingBelowDelta, f.MaxTrailingBelowDelta,
	}
	var values [4]int32
	for i, n := range raw {
		// bitSize 32 makes ParseInt reject anything outside int32, so the conversion below
		// cannot truncate.
		v, err := strconv.ParseInt(n.String(), 10, 32)
		if err != nil || v <= 0 {
			return nil
		}
		values[i] = int32(v)
	}
	out := TrailingDeltaFilter{MinAbove: values[0], MaxAbove: values[1], MinBelow: values[2], MaxBelow: values[3]}
	if out.MinAbove > out.MaxAbove || out.MinBelow > out.MaxBelow {
		return nil
	}
	return &out
}

// parsePositive parses an exact decimal that must be greater than zero.
func parsePositive(value string) decimal.NullDecimal {
	parsed := parseDecimal(value)
	if parsed.Valid && !parsed.Decimal.IsPositive() {
		return decimal.NullDecimal{}
	}
	return parsed
}

// parseNonNegative parses an exact decimal that may be zero but not negative.
func parseNonNegative(value string) decimal.NullDecimal {
	parsed := parseDecimal(value)
	if parsed.Valid && parsed.Decimal.IsNegative() {
		return decimal.NullDecimal{}
	}
	return parsed
}

func parseDecimal(value string) decimal.NullDecimal {
	if value == "" {
		return decimal.NullDecimal{}
	}
	parsed, err := decimal.NewFromString(value)
	if err != nil {
		return decimal.NullDecimal{}
	}
	return decimal.NullDecimal{Decimal: parsed, Valid: true}
}

// MaxSymbolLength bounds a symbol in bytes. Binance's longest pair is well inside this; the
// bound is generous because a base asset is not always ASCII — `币安人生USDT` is a listed
// pair, and four CJK runes cost twelve bytes on their own.
const MaxSymbolLength = 48

// IsSafeSymbol reports whether a caller-supplied symbol can be used as a cache key, a query
// parameter, and a log attribute.
//
// It checks safety, not shape. What symbols exist is decided by the stored universe, which
// is the only thing that actually knows; an uppercase-alphanumeric rule looks tighter and is
// simply wrong, because it would reject pairs Binance really lists.
func IsSafeSymbol(value string) bool {
	if value == "" || len(value) > MaxSymbolLength {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == utf8.RuneError {
			return false
		}
	}
	return utf8.ValidString(value)
}

// IsLeveragedToken reports whether a base asset is a leveraged token.
//
// A bare suffix match is not enough: real assets such as JUP and SUPER end in one of these
// strings without being leveraged. A token only counts as leveraged when stripping the
// suffix leaves an asset that is itself listed — BTCUP is leveraged because BTC exists,
// while JUP is not because J does not.
//
// A nil knownAssets skips that check, which is the conservative reading used when the
// listing is unavailable.
func IsLeveragedToken(baseAsset string, knownAssets map[string]struct{}) bool {
	for _, suffix := range leveragedTokenSuffixes {
		if !strings.HasSuffix(baseAsset, suffix) || len(baseAsset) <= len(suffix) {
			continue
		}
		underlying := baseAsset[:len(baseAsset)-len(suffix)]
		if knownAssets == nil {
			return true
		}
		if _, ok := knownAssets[underlying]; ok {
			return true
		}
	}
	return false
}

// IsEligibleSymbol applies the listing-level filters.
func IsEligibleSymbol(raw RawExchangeSymbol, knownAssets map[string]struct{}) bool {
	return raw.Status == "TRADING" &&
		raw.QuoteAsset == "USDT" &&
		raw.IsSpotTradingAllowed &&
		!IsLeveragedToken(raw.BaseAsset, knownAssets)
}

// KnownBaseAssets collects the base assets of every actively trading USDT spot pair, used
// to tell a leveraged token from an asset that merely ends in one of the suffixes.
func KnownBaseAssets(symbols []RawExchangeSymbol) map[string]struct{} {
	assets := make(map[string]struct{}, len(symbols))
	for _, s := range symbols {
		if s.Status == "TRADING" && s.QuoteAsset == "USDT" {
			assets[s.BaseAsset] = struct{}{}
		}
	}
	return assets
}

// BuildUniverse joins the listing with the 24h ticker snapshot and applies the volume
// floor. Kept pure so the filter rules are testable without a network call.
//
// The result is highest-volume first, so a sweep processes the most liquid pairs before
// the tail and a truncated set keeps the pairs that matter.
func BuildUniverse(
	symbols []RawExchangeSymbol,
	tickers []RawTicker,
	options UniverseFilterOptions,
) (universe []SymbolInfo, truncated bool) {
	tickerBySymbol := make(map[string]RawTicker, len(tickers))
	for _, t := range tickers {
		tickerBySymbol[t.Symbol] = t
	}

	assets := KnownBaseAssets(symbols)

	universe = make([]SymbolInfo, 0, len(symbols))
	for _, raw := range symbols {
		if !IsEligibleSymbol(raw, assets) {
			continue
		}

		ticker, ok := tickerBySymbol[raw.Symbol]
		if !ok {
			continue
		}

		quoteVolume, err := strconv.ParseFloat(ticker.QuoteVolume, 64)
		// A pair whose volume will not parse is dropped rather than treated as zero: an
		// unparseable field means the snapshot is wrong about this pair, not that it is
		// illiquid.
		if err != nil || quoteVolume < options.MinQuoteVolume24h {
			continue
		}

		lastPrice, _ := strconv.ParseFloat(ticker.LastPrice, 64)
		change, _ := strconv.ParseFloat(ticker.PriceChangePercent, 64)

		universe = append(universe, SymbolInfo{
			Symbol:                raw.Symbol,
			BaseAsset:             raw.BaseAsset,
			QuoteAsset:            raw.QuoteAsset,
			QuoteVolume24h:        quoteVolume,
			LastPrice:             lastPrice,
			PriceChangePercent24h: change,
			Filters:               ParseSymbolFilters(raw),
		})
	}

	sort.SliceStable(universe, func(a, b int) bool {
		if universe[a].QuoteVolume24h != universe[b].QuoteVolume24h {
			return universe[a].QuoteVolume24h > universe[b].QuoteVolume24h
		}
		// Equal volume is vanishingly rare but must not reorder between scans.
		return universe[a].Symbol < universe[b].Symbol
	})

	if options.MaxSymbols > 0 && len(universe) > options.MaxSymbols {
		universe = universe[:options.MaxSymbols]
		truncated = true
	}

	return universe, truncated
}
