package binance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// USDⓈ-M futures hosts and limits. Like spot, only public market data is read; no request
// carries an API key or a signature. GET /fapi/v1/leverageBracket is signed (USER_DATA) and
// is never called: brackets come from FetchBrackets instead.
const (
	// FuturesBaseURL is Binance's USDⓈ-M futures REST host.
	FuturesBaseURL = "https://fapi.binance.com"

	// FuturesWSBaseURL is the market-stream root on fstream. The legacy root without
	// "/market" accepts a connection and then sends nothing (checked 2026-10-07), so a
	// silent socket there is this path, not an outage.
	FuturesWSBaseURL = "wss://fstream.binance.com/market"

	// FuturesPublicWSBaseURL is the public-stream root on fstream. Partial book depth
	// (`<symbol>@depth20@100ms`) is served only here, while aggTrade and kline are served
	// only on the market root (both checked 2026-10-07), so the futures focus stream holds
	// one socket on each.
	FuturesPublicWSBaseURL = "wss://fstream.binance.com/public"

	// FuturesBudgetKeyPrefix names the futures budget's Redis keys. Binance counts futures
	// weight separately from spot, so the two budgets never draw on each other.
	FuturesBudgetKeyPrefix = "binance:fapi:weight"

	// FuturesWeightLimitPerMinute is the REQUEST_WEIGHT limit futures exchangeInfo publishes;
	// the ceiling held here stays well below it, as the spot one does.
	FuturesWeightLimitPerMinute = 2400
	FuturesWeightSafetyCeiling  = 1200

	FuturesExchangeInfoWeight = 1
	FuturesFundingRateWeight  = 1

	// FuturesFundingRateMaxLimit is the most entries one fundingRate request returns.
	FuturesFundingRateMaxLimit = 1000
)

// Futures contract and asset names the universe filter keeps.
const (
	futuresContractPerpetual = "PERPETUAL"
	futuresQuoteAsset        = "USDT"
	futuresStatusTrading     = "TRADING"
)

// FuturesClient reads Binance's USDⓈ-M public REST endpoints. It is a Client pointed at the
// futures host and the futures budget, so retries, backoff and failure reporting are the
// spot client's, and the type keeps a futures path from being sent to the spot host.
type FuturesClient struct {
	client *Client
}

// NewFuturesClient builds a futures client. An empty BaseURL means FuturesBaseURL; opts.Budget
// should be a budget built with FuturesBudgetKeyPrefix.
func NewFuturesClient(opts ClientOptions) *FuturesClient {
	if opts.BaseURL == "" {
		opts.BaseURL = FuturesBaseURL
	}
	return &FuturesClient{client: NewClient(opts)}
}

// RawFuturesSymbol is one exchangeInfo entry. Filters stay raw for the reason spot's do: one
// unexpected field type must not fail the whole listing.
type RawFuturesSymbol struct {
	Symbol       string            `json:"symbol"`
	Status       string            `json:"status"`
	ContractType string            `json:"contractType"`
	BaseAsset    string            `json:"baseAsset"`
	QuoteAsset   string            `json:"quoteAsset"`
	MarginAsset  string            `json:"marginAsset"`
	Filters      []json.RawMessage `json:"filters"`
}

// FuturesKlineWeight is GET /fapi/v1/klines' weight for a limit: 1 below 100, 2 below 500,
// 5 up to 1000, 10 above. Unlike spot's flat weight it grows with the limit, and the
// 500-candle series the API serves lands in the 5 bracket.
func FuturesKlineWeight(limit int) int {
	switch {
	case limit < 100:
		return 1
	case limit < 500:
		return 2
	case limit <= 1000:
		return 5
	default:
		return 10
	}
}

// FetchKlines returns the closed candles of a perpetual, in exactly the shape and count the
// spot Client.FetchKlines returns, so the futures chart is served by the same response type.
func (f *FuturesClient) FetchKlines(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, error) {
	// Validated before any network call, as spot does.
	meta, err := indicators.Meta(string(timeframe))
	if err != nil {
		return nil, err
	}
	limit := KlineLimitFor(timeframe, DefaultLongestEMA)

	query := url.Values{}
	query.Set("symbol", symbol)
	query.Set("interval", meta.Interval)
	query.Set("limit", strconv.Itoa(limit))

	var raw []RawKline
	if err := f.client.request(ctx, "/fapi/v1/klines?"+query.Encode(), FuturesKlineWeight(limit), &raw); err != nil {
		return nil, err
	}
	return ParseKlines(raw, f.client.now().UnixMilli())
}

// FetchMarkKlines returns the closed mark-price candles of a perpetual that open in
// [startMs, endMs], oldest first, at most limit of them. The rows have kline shape with zero
// volumes; weight follows the klines tiers.
func (f *FuturesClient) FetchMarkKlines(ctx context.Context, symbol, interval string, startMs, endMs int64, limit int) ([]indicators.Candle, error) {
	query := url.Values{}
	query.Set("symbol", symbol)
	query.Set("interval", interval)
	query.Set("startTime", strconv.FormatInt(startMs, 10))
	query.Set("endTime", strconv.FormatInt(endMs, 10))
	query.Set("limit", strconv.Itoa(limit))

	var raw []RawKline
	if err := f.client.request(ctx, "/fapi/v1/markPriceKlines?"+query.Encode(), FuturesKlineWeight(limit), &raw); err != nil {
		return nil, err
	}
	return ParseKlines(raw, f.client.now().UnixMilli())
}

// FetchExchangeInfo returns the raw futures listing.
func (f *FuturesClient) FetchExchangeInfo(ctx context.Context) ([]RawFuturesSymbol, error) {
	var payload struct {
		Symbols []RawFuturesSymbol `json:"symbols"`
	}
	if err := f.client.request(ctx, "/fapi/v1/exchangeInfo", FuturesExchangeInfoWeight, &payload); err != nil {
		return nil, err
	}
	return payload.Symbols, nil
}

// FuturesFilters are the trading rules paper futures validates against. Every field is
// invalid when exchangeInfo omits it or it will not parse; Complete says whether the symbol
// can be traded at all.
type FuturesFilters struct {
	// TickSize, MinPrice and MaxPrice come from PRICE_FILTER.
	TickSize decimal.NullDecimal
	MinPrice decimal.NullDecimal
	MaxPrice decimal.NullDecimal
	// StepSize, MinQty and MaxQty come from LOT_SIZE, which limit orders obey.
	StepSize decimal.NullDecimal
	MinQty   decimal.NullDecimal
	MaxQty   decimal.NullDecimal
	// MarketStepSize, MarketMinQty and MarketMaxQty come from MARKET_LOT_SIZE, which market
	// orders (and stop-market orders when they trigger) obey.
	MarketStepSize decimal.NullDecimal
	MarketMinQty   decimal.NullDecimal
	MarketMaxQty   decimal.NullDecimal
	// MinNotional is MIN_NOTIONAL.notional. Futures spells the key "notional", where spot's
	// NOTIONAL filter spells it "minNotional".
	MinNotional decimal.NullDecimal
}

// Complete reports whether every rule an order needs is present.
func (f FuturesFilters) Complete() bool {
	return f.TickSize.Valid && f.StepSize.Valid && f.MinQty.Valid && f.MaxQty.Valid &&
		f.MarketStepSize.Valid && f.MarketMinQty.Valid && f.MarketMaxQty.Valid &&
		f.MinNotional.Valid
}

// FuturesSymbol is one eligible perpetual with its rules.
type FuturesSymbol struct {
	Symbol     string
	BaseAsset  string
	QuoteAsset string
	Filters    FuturesFilters
}

// rawFuturesFilter is the union of the fields ParseFuturesFilters reads. No two keys in one
// futures filter object collide case-insensitively, so tag-based decoding is safe here.
type rawFuturesFilter struct {
	FilterType string `json:"filterType"`
	TickSize   string `json:"tickSize"`
	MinPrice   string `json:"minPrice"`
	MaxPrice   string `json:"maxPrice"`
	StepSize   string `json:"stepSize"`
	MinQty     string `json:"minQty"`
	MaxQty     string `json:"maxQty"`
	Notional   string `json:"notional"`
}

// ParseFuturesFilters extracts the trading rules from one exchangeInfo entry. A filter that
// will not decode is skipped rather than failing the symbol; when a type appears twice the
// first wins. Grid sizes and maximums must be positive, as for spot; a zero grid would be a
// division by zero in validation.
func ParseFuturesFilters(raw RawFuturesSymbol) FuturesFilters {
	byType := make(map[string]rawFuturesFilter, len(raw.Filters))
	for _, payload := range raw.Filters {
		var filter rawFuturesFilter
		if err := json.Unmarshal(payload, &filter); err != nil || filter.FilterType == "" {
			continue
		}
		if _, seen := byType[filter.FilterType]; !seen {
			byType[filter.FilterType] = filter
		}
	}

	var out FuturesFilters
	if price, ok := byType["PRICE_FILTER"]; ok {
		out.TickSize = parsePositive(price.TickSize)
		out.MinPrice = parseNonNegative(price.MinPrice)
		out.MaxPrice = parseNonNegative(price.MaxPrice)
	}
	if lot, ok := byType["LOT_SIZE"]; ok {
		out.StepSize = parsePositive(lot.StepSize)
		out.MinQty = parseNonNegative(lot.MinQty)
		out.MaxQty = parsePositive(lot.MaxQty)
	}
	if lot, ok := byType["MARKET_LOT_SIZE"]; ok {
		out.MarketStepSize = parsePositive(lot.StepSize)
		out.MarketMinQty = parseNonNegative(lot.MinQty)
		out.MarketMaxQty = parsePositive(lot.MaxQty)
	}
	if notional, ok := byType["MIN_NOTIONAL"]; ok {
		out.MinNotional = parseNonNegative(notional.Notional)
	}
	return out
}

// IsEligibleFuturesSymbol reports whether paper futures lists a symbol: a USDT-margined,
// USDT-quoted PERPETUAL that is TRADING. TRADIFI_PERPETUAL, quarterlies, USDC and other
// margin assets are out of scope, and a symbol that is unsafe as a key is never listed.
func IsEligibleFuturesSymbol(raw RawFuturesSymbol) bool {
	return raw.ContractType == futuresContractPerpetual &&
		raw.QuoteAsset == futuresQuoteAsset &&
		raw.MarginAsset == futuresQuoteAsset &&
		raw.Status == futuresStatusTrading &&
		IsSafeSymbol(raw.Symbol)
}

// BuildFuturesUniverse returns the eligible symbols with their rules, in listing order. A
// symbol listed twice keeps its first entry.
func BuildFuturesUniverse(raw []RawFuturesSymbol) []FuturesSymbol {
	out := make([]FuturesSymbol, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, symbol := range raw {
		if !IsEligibleFuturesSymbol(symbol) {
			continue
		}
		if _, dup := seen[symbol.Symbol]; dup {
			continue
		}
		seen[symbol.Symbol] = struct{}{}
		out = append(out, FuturesSymbol{
			Symbol:     symbol.Symbol,
			BaseAsset:  symbol.BaseAsset,
			QuoteAsset: symbol.QuoteAsset,
			Filters:    ParseFuturesFilters(symbol),
		})
	}
	return out
}

// FundingRate is one realized funding settlement from GET /fapi/v1/fundingRate.
type FundingRate struct {
	Symbol string
	// FundingTime is the settlement time in epoch ms. Binance stamps it a few milliseconds
	// after the announced next-funding time (…600001), so matching needs a tolerance.
	FundingTime int64
	Rate        decimal.Decimal
	// MarkPrice is the mark the settlement used, invalid when Binance omitted it.
	MarkPrice decimal.NullDecimal
}

type rawFundingRate struct {
	Symbol      string `json:"symbol"`
	FundingTime int64  `json:"fundingTime"`
	FundingRate string `json:"fundingRate"`
	MarkPrice   string `json:"markPrice"`
}

// FetchFundingRates returns the realized settlements for one symbol in [startMs, endMs],
// oldest first. An entry whose rate will not parse is dropped: settling at a guessed rate
// would move money on a number Binance never published.
func (f *FuturesClient) FetchFundingRates(ctx context.Context, symbol string, startMs, endMs int64) ([]FundingRate, error) {
	query := url.Values{}
	query.Set("symbol", symbol)
	query.Set("startTime", strconv.FormatInt(startMs, 10))
	query.Set("endTime", strconv.FormatInt(endMs, 10))
	query.Set("limit", strconv.Itoa(FuturesFundingRateMaxLimit))

	var raw []rawFundingRate
	if err := f.client.request(ctx, "/fapi/v1/fundingRate?"+query.Encode(), FuturesFundingRateWeight, &raw); err != nil {
		return nil, err
	}
	return parseFundingRates(raw), nil
}

func parseFundingRates(raw []rawFundingRate) []FundingRate {
	out := make([]FundingRate, 0, len(raw))
	for _, entry := range raw {
		rate, err := decimal.NewFromString(entry.FundingRate)
		if err != nil || entry.FundingTime <= 0 || entry.Symbol == "" {
			continue
		}
		out = append(out, FundingRate{
			Symbol:      entry.Symbol,
			FundingTime: entry.FundingTime,
			Rate:        rate,
			MarkPrice:   parsePositive(entry.MarkPrice),
		})
	}
	return out
}

// ParseFundingRates decodes a fundingRate response body, for tests and fixtures.
func ParseFundingRates(payload []byte) ([]FundingRate, error) {
	var raw []rawFundingRate
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("decode funding rates: %w", err)
	}
	return parseFundingRates(raw), nil
}
