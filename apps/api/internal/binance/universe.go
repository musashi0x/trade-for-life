// Package binance owns every call to the exchange.
//
// This is the only component in the system that contacts Binance. Limits are per-IP, so
// one shared budget and one shared cache here replace what used to be one of each per
// browser session — which is what lifts the ceiling on how large the scanned universe can
// be.
package binance

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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
