package prices

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// TickerHashKey maps SYMBOL to "<open>|<high>|<low>|<close>|<volume>|<quoteVolume>|<eventTimeMs>",
// Binance's rolling 24-hour window as the mini-ticker last reported it.
//
// It is a separate hash from HashKey rather than a wider encoding of it: paper fills decode
// HashKey on every order, and a format change there would have to land in every reader at
// once. The worker writes both from the same frames, so they never disagree for long.
const TickerHashKey = "tfl:t24"

// FuturesTickerHashKey is TickerHashKey's futures twin, in the same encoding, written from the
// futures mini-ticker. A separate hash so a perpetual's window never shows on a spot page.
const FuturesTickerHashKey = "tfl:ft24"

// Ticker is one symbol's recorded 24-hour window.
type Ticker struct {
	Open  decimal.Decimal
	High  decimal.Decimal
	Low   decimal.Decimal
	Close decimal.Decimal
	// Volume is in the base asset; QuoteVolume in the quote asset (USDT).
	Volume      decimal.Decimal
	QuoteVolume decimal.Decimal
	// EventTime is Binance's event time in epoch milliseconds. A quiet pair is only
	// reported when it trades, so this is also how old the figures are.
	EventTime int64
}

// WriteTickers records the eligible samples' 24-hour windows in one round trip.
//
// Samples without a window — the parser drops it when any figure is malformed — are skipped.
// The eligibility rule and the later-event-wins rule are the same as Write's.
func (s *Store) WriteTickers(ctx context.Context, samples []binance.PriceSample, eligible func(symbol string) bool) error {
	return writeTickers(ctx, s.redis, TickerHashKey, samples, eligible)
}

// writeTickers records samples' windows in the hash at key.
func writeTickers(
	ctx context.Context, client *redis.Client, key string,
	samples []binance.PriceSample, eligible func(symbol string) bool,
) error {
	newest := make(map[string]binance.PriceSample, len(samples))
	for _, sample := range samples {
		if sample.Stats == nil {
			continue
		}
		if eligible != nil && !eligible(sample.Symbol) {
			continue
		}
		if existing, ok := newest[sample.Symbol]; ok && existing.EventTime >= sample.EventTime {
			continue
		}
		newest[sample.Symbol] = sample
	}
	if len(newest) == 0 {
		return nil
	}

	fields := make([]any, 0, 2*len(newest))
	for symbol, sample := range newest {
		fields = append(fields, symbol, encodeTicker(Ticker{
			Open:        sample.Stats.Open,
			High:        sample.Stats.High,
			Low:         sample.Stats.Low,
			Close:       sample.Price,
			Volume:      sample.Stats.Volume,
			QuoteVolume: sample.Stats.QuoteVolume,
			EventTime:   sample.EventTime,
		}))
	}
	if err := client.HSet(ctx, key, fields...).Err(); err != nil {
		return fmt.Errorf("write %d tickers to %s: %w", len(newest), key, err)
	}
	return nil
}

// Tickers reads several symbols' windows in one round trip. Symbols with none recorded, or
// an unreadable one, are absent from the result.
func (s *Store) Tickers(ctx context.Context, symbols []string) (map[string]Ticker, error) {
	return ReadTickers(ctx, s.redis, TickerHashKey, symbols)
}

// ReadTickers reads several symbols' windows from the ticker hash at key (TickerHashKey or
// FuturesTickerHashKey) in one round trip. Symbols with none recorded, or an unreadable one,
// are absent from the result.
func ReadTickers(ctx context.Context, client *redis.Client, key string, symbols []string) (map[string]Ticker, error) {
	out := make(map[string]Ticker, len(symbols))
	if len(symbols) == 0 {
		return out, nil
	}
	values, err := client.HMGet(ctx, key, symbols...).Result()
	if err != nil {
		return nil, fmt.Errorf("read %d tickers from %s: %w", len(symbols), key, err)
	}
	for i, value := range values {
		raw, isString := value.(string)
		if !isString {
			continue // nil: nothing recorded.
		}
		if ticker, ok := DecodeTicker(raw); ok {
			out[symbols[i]] = ticker
		}
	}
	return out, nil
}

// AllTickers reads every recorded window in one round trip. The hash only ever holds eligible
// symbols (WriteTickers filters, RemoveTickers prunes), so this is the whole tradable set.
// An unreadable value is absent from the result.
func (s *Store) AllTickers(ctx context.Context) (map[string]Ticker, error) {
	values, err := s.redis.HGetAll(ctx, TickerHashKey).Result()
	if err != nil {
		return nil, fmt.Errorf("read all tickers: %w", err)
	}
	out := make(map[string]Ticker, len(values))
	for symbol, raw := range values {
		if ticker, ok := DecodeTicker(raw); ok {
			out[symbol] = ticker
		}
	}
	return out, nil
}

// RemoveTickers deletes the given symbols' windows, so a symbol leaving the universe stops
// reporting 24-hour figures.
func (s *Store) RemoveTickers(ctx context.Context, symbols []string) error {
	if len(symbols) == 0 {
		return nil
	}
	if err := s.redis.HDel(ctx, TickerHashKey, symbols...).Err(); err != nil {
		return fmt.Errorf("remove %d tickers: %w", len(symbols), err)
	}
	return nil
}

func encodeTicker(t Ticker) string {
	return strings.Join([]string{
		t.Open.String(), t.High.String(), t.Low.String(), t.Close.String(),
		t.Volume.String(), t.QuoteVolume.String(), strconv.FormatInt(t.EventTime, 10),
	}, "|")
}

// DecodeTicker parses one TickerHashKey value. A value this package could not have written
// reads as missing, as decode does for prices.
func DecodeTicker(raw string) (Ticker, bool) {
	parts := strings.Split(raw, "|")
	if len(parts) != 7 {
		return Ticker{}, false
	}
	values := make([]decimal.Decimal, 6)
	for i := range values {
		value, err := decimal.NewFromString(parts[i])
		if err != nil || value.IsNegative() {
			return Ticker{}, false
		}
		values[i] = value
	}
	eventTime, err := strconv.ParseInt(parts[6], 10, 64)
	if err != nil || eventTime <= 0 {
		return Ticker{}, false
	}
	return Ticker{
		Open: values[0], High: values[1], Low: values[2], Close: values[3],
		Volume: values[4], QuoteVolume: values[5], EventTime: eventTime,
	}, true
}
