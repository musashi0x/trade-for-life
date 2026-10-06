package binance

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shopspring/decimal"
)

// MiniTickerStreamPath is the raw-stream path of Binance's all-market mini-ticker.
//
// The raw `/ws/` endpoint is used rather than the combined `/stream` one the kline pool
// connects to. On the combined endpoint every frame is wrapped as
// `{"stream":"!miniTicker@arr","data":[...]}`; on the raw endpoint it is the bare array.
// This connection carries exactly one stream, so the envelope would only name what is
// already known, and the bare array is what ParseMiniTickerArray accepts.
const MiniTickerStreamPath = "/ws/!miniTicker@arr"

// PriceSample is one symbol's last trade price at a Binance event time.
type PriceSample struct {
	Symbol string
	// Price is the exact decimal Binance sent. It is never a float: paper fills and tick
	// validation need the price Binance printed, not its nearest binary approximation.
	Price decimal.Decimal
	// EventTime is Binance's event time in epoch milliseconds. It is Binance's clock, not
	// this server's, which is what lets consumers order samples without trusting local
	// clock sync.
	EventTime int64
}

// rawMiniTicker is one entry of the `!miniTicker@arr` payload. Only the read fields are
// declared.
//
// EventType is declared even though it is never read. encoding/json falls back to
// case-insensitive key matching, and this payload carries both `e` (the event type, a
// string) and `E` (the event time, a number); with only `E` declared, the `e` key would
// bind to it and fail every entry with "cannot unmarshal string into int64". Declaring
// both makes each key an exact match. See rawKline for the same trap on the kline frame.
type rawMiniTicker struct {
	EventType string `json:"e"`
	EventTime int64  `json:"E"`
	Symbol    string `json:"s"`
	Close     string `json:"c"`
}

// ErrNotMiniTickerArray reports a payload that is not the bare mini-ticker array — a
// combined-stream envelope, a control reply, or junk.
var ErrNotMiniTickerArray = errors.New("payload is not a mini-ticker array")

// ParseMiniTickerArray converts a `!miniTicker@arr` frame into price samples.
//
// It fails only when the payload is not a JSON array. An individual entry that will not
// decode, names no symbol, carries no event time, or whose close price is not a positive
// decimal is skipped rather than failing the batch: one malformed symbol must not cost
// every other symbol its price for that second. A zero price is skipped too — filling an
// order at zero would be a free asset, and a missing price is the conservative reading.
func ParseMiniTickerArray(payload []byte) ([]PriceSample, error) {
	samples, _, err := parseMiniTickerArray(payload)
	return samples, err
}

// parseMiniTickerArray is ParseMiniTickerArray that also reports how many entries were
// skipped, which the feed counts so a payload format change shows up in the summary rather
// than as prices silently going stale.
func parseMiniTickerArray(payload []byte) (samples []PriceSample, skipped int, err error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(payload, &entries); err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrNotMiniTickerArray, err)
	}
	if entries == nil {
		// `null` decodes into a nil slice without error, but it is not an array.
		return nil, 0, ErrNotMiniTickerArray
	}

	samples = make([]PriceSample, 0, len(entries))
	for _, entry := range entries {
		var raw rawMiniTicker
		if err := json.Unmarshal(entry, &raw); err != nil {
			skipped++
			continue
		}
		if raw.Symbol == "" || raw.EventTime <= 0 {
			skipped++
			continue
		}
		price, err := decimal.NewFromString(raw.Close)
		if err != nil || !price.IsPositive() {
			skipped++
			continue
		}
		samples = append(samples, PriceSample{
			Symbol:    raw.Symbol,
			Price:     price,
			EventTime: raw.EventTime,
		})
	}
	return samples, skipped, nil
}
