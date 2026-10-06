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
	// Stats is the rolling 24-hour window the same entry carried, or nil when any of its
	// fields was missing or malformed. The price stands on its own either way: a bad volume
	// figure must not cost a symbol its price.
	Stats *Ticker24h
}

// Ticker24h is Binance's rolling 24-hour window for one symbol, as the mini-ticker reports
// it. The last price is PriceSample.Price; Binance derives no change figures on this stream,
// so consumers compute them from Open and the last price.
type Ticker24h struct {
	Open decimal.Decimal
	High decimal.Decimal
	Low  decimal.Decimal
	// Volume is the base-asset volume; QuoteVolume the quote-asset (USDT) volume.
	Volume      decimal.Decimal
	QuoteVolume decimal.Decimal
}

// rawMiniTicker is one entry of the `!miniTicker@arr` payload.
//
// It is decoded key by key, case-sensitively, for two reasons. encoding/json falls back to
// case-insensitive matching, and this payload carries both `e` (the event type, a string)
// and `E` (the event time, a number); tag-based decoding only stays correct while every
// colliding key is declared, and one key Binance adds later can break it. And the fields
// fail independently: a mistyped `c`, `s`, or `E` skips the entry, while a mistyped 24h
// figure only drops the stats — which struct decoding cannot express, since any bad field
// fails the whole entry. See rawKline for the same trap on the kline frame.
type rawMiniTicker struct {
	EventTime int64
	Symbol    string
	Close     string

	Open        string
	High        string
	Low         string
	Volume      string
	QuoteVolume string
	// statsOK is false when any 24h field was present with the wrong JSON type.
	statsOK bool
}

// UnmarshalJSON decodes the entry with exact key lookup. It fails only when the entry is
// not an object or a field the price depends on has the wrong type.
func (m *rawMiniTicker) UnmarshalJSON(payload []byte) error {
	fields, err := exactFields(payload)
	if err != nil {
		return err
	}
	if err := fields.get("E", &m.EventTime); err != nil {
		return fmt.Errorf("mini-ticker event time: %w", err)
	}
	if err := fields.get("s", &m.Symbol); err != nil {
		return fmt.Errorf("mini-ticker symbol: %w", err)
	}
	if err := fields.get("c", &m.Close); err != nil {
		return fmt.Errorf("mini-ticker close: %w", err)
	}

	m.statsOK = fields.get("o", &m.Open) == nil &&
		fields.get("h", &m.High) == nil &&
		fields.get("l", &m.Low) == nil &&
		fields.get("v", &m.Volume) == nil &&
		fields.get("q", &m.QuoteVolume) == nil
	return nil
}

// stats parses the 24h window, or returns nil when any figure is missing, malformed, or
// negative. Open, high, and low are prices and must be positive; volumes may be zero, which
// is what a pair that has not traded in 24 hours reports.
func (m *rawMiniTicker) stats() *Ticker24h {
	if !m.statsOK {
		return nil
	}
	parse := func(raw string, positive bool) (decimal.Decimal, bool) {
		value, err := decimal.NewFromString(raw)
		if err != nil || value.IsNegative() || (positive && !value.IsPositive()) {
			return decimal.Decimal{}, false
		}
		return value, true
	}
	open, ok1 := parse(m.Open, true)
	high, ok2 := parse(m.High, true)
	low, ok3 := parse(m.Low, true)
	volume, ok4 := parse(m.Volume, false)
	quoteVolume, ok5 := parse(m.QuoteVolume, false)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return nil
	}
	return &Ticker24h{Open: open, High: high, Low: low, Volume: volume, QuoteVolume: quoteVolume}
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
			Stats:     raw.stats(),
		})
	}
	return samples, skipped, nil
}
