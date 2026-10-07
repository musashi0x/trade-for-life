package prices

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// Futures Redis keys. They are separate hashes from the spot ones on purpose: a futures price
// must never fill a spot order, and the spot encoding paper fills decode never changes.
const (
	// FuturesMarkHashKey maps SYMBOL to "<mark>|<index>|<rate>|<nextFundingMs>|<eventMs>". An
	// index or rate the stream did not carry is stored empty.
	FuturesMarkHashKey = "tfl:fpx"
	// FuturesLastHashKey maps SYMBOL to "<last>|<eventMs>", the spot encoding.
	FuturesLastHashKey = "tfl:flast"
	// FuturesMarkLastKey holds the newest mark event time written, for the readiness probe.
	FuturesMarkLastKey = "tfl:fpx:last"
)

// DegradationFuturesPriceFeed names the futures feed on the readiness response.
const DegradationFuturesPriceFeed = "futures_price_feed"

// Mark is one symbol's recorded mark-price update.
type Mark struct {
	MarkPrice       decimal.Decimal
	IndexPrice      decimal.NullDecimal
	FundingRate     decimal.NullDecimal
	NextFundingTime int64
	// EventTime is Binance's event time in epoch ms.
	EventTime int64
}

// FuturesStore reads and writes the futures price hashes. The worker is the only writer.
type FuturesStore struct {
	redis *redis.Client
	now   func() time.Time
}

// NewFuturesStore builds the store. A nil now takes time.Now.
func NewFuturesStore(client *redis.Client, now func() time.Time) *FuturesStore {
	if now == nil {
		now = time.Now
	}
	return &FuturesStore{redis: client, now: now}
}

// WriteMarks records the eligible marks and advances FuturesMarkLastKey in one round trip.
// When a batch carries a symbol twice the later event time wins; nothing written means the
// last-write key does not move.
func (s *FuturesStore) WriteMarks(ctx context.Context, marks []binance.MarkSample, eligible func(string) bool) error {
	newest := make(map[string]binance.MarkSample, len(marks))
	var lastEventTime int64
	for _, mark := range marks {
		if eligible != nil && !eligible(mark.Symbol) {
			continue
		}
		if existing, ok := newest[mark.Symbol]; ok && existing.EventTime >= mark.EventTime {
			continue
		}
		newest[mark.Symbol] = mark
		lastEventTime = max(lastEventTime, mark.EventTime)
	}
	if len(newest) == 0 {
		return nil
	}

	fields := make([]any, 0, 2*len(newest))
	for symbol, mark := range newest {
		fields = append(fields, symbol, encodeMark(mark))
	}
	_, err := s.redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.HSet(ctx, FuturesMarkHashKey, fields...)
		pipe.Set(ctx, FuturesMarkLastKey, lastEventTime, 0)
		return nil
	})
	if err != nil {
		return fmt.Errorf("write %d marks: %w", len(newest), err)
	}
	return nil
}

// WritePrices records the eligible futures last prices.
func (s *FuturesStore) WritePrices(ctx context.Context, samples []binance.PriceSample, eligible func(string) bool) error {
	newest := make(map[string]binance.PriceSample, len(samples))
	for _, sample := range samples {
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
		fields = append(fields, symbol, encode(sample.Price, sample.EventTime))
	}
	if err := s.redis.HSet(ctx, FuturesLastHashKey, fields...).Err(); err != nil {
		return fmt.Errorf("write %d futures prices: %w", len(newest), err)
	}
	return nil
}

// WriteTickers records the eligible futures 24h windows in FuturesTickerHashKey, in the spot
// ticker encoding, so the futures market stream's hub reads them exactly as the spot one
// reads TickerHashKey. Samples without a window are skipped.
func (s *FuturesStore) WriteTickers(ctx context.Context, samples []binance.PriceSample, eligible func(string) bool) error {
	return writeTickers(ctx, s.redis, FuturesTickerHashKey, samples, eligible)
}

// GetMark reads one symbol's mark. An unreadable value reads as missing, as for spot prices:
// a consumer that cannot trust the mark must not liquidate or value on it.
func (s *FuturesStore) GetMark(ctx context.Context, symbol string) (Mark, bool, error) {
	raw, err := s.redis.HGet(ctx, FuturesMarkHashKey, symbol).Result()
	if errors.Is(err, redis.Nil) {
		return Mark{}, false, nil
	}
	if err != nil {
		return Mark{}, false, fmt.Errorf("read mark for %s: %w", symbol, err)
	}
	mark, ok := decodeMark(raw)
	return mark, ok, nil
}

// GetMarks reads several marks in one round trip; missing or unreadable ones are absent.
func (s *FuturesStore) GetMarks(ctx context.Context, symbols []string) (map[string]Mark, error) {
	out := make(map[string]Mark, len(symbols))
	if len(symbols) == 0 {
		return out, nil
	}
	values, err := s.redis.HMGet(ctx, FuturesMarkHashKey, symbols...).Result()
	if err != nil {
		return nil, fmt.Errorf("read %d marks: %w", len(symbols), err)
	}
	for i, value := range values {
		if raw, ok := value.(string); ok {
			if mark, ok := decodeMark(raw); ok {
				out[symbols[i]] = mark
			}
		}
	}
	return out, nil
}

// GetLast reads one symbol's futures last price.
func (s *FuturesStore) GetLast(ctx context.Context, symbol string) (Sample, bool, error) {
	raw, err := s.redis.HGet(ctx, FuturesLastHashKey, symbol).Result()
	if errors.Is(err, redis.Nil) {
		return Sample{}, false, nil
	}
	if err != nil {
		return Sample{}, false, fmt.Errorf("read futures price for %s: %w", symbol, err)
	}
	sample, ok := decode(raw)
	return sample, ok, nil
}

// FeedDegraded reports whether no mark newer than staleAfter has been recorded. Any read
// failure counts as degraded. Marks, not last prices, decide it: a quiet pair can go a while
// without a trade, but every perpetual gets a mark every second.
func (s *FuturesStore) FeedDegraded(ctx context.Context, staleAfter time.Duration) bool {
	raw, err := s.redis.Get(ctx, FuturesMarkLastKey).Result()
	if err != nil {
		return true
	}
	eventTime, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return true
	}
	return s.now().Sub(time.UnixMilli(eventTime)) > staleAfter
}

// Remove deletes retired symbols from the mark, last-price and 24h ticker hashes, so a
// delisted perpetual stops serving a mark that liquidation or valuation could read.
func (s *FuturesStore) Remove(ctx context.Context, symbols []string) error {
	if len(symbols) == 0 {
		return nil
	}
	_, err := s.redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.HDel(ctx, FuturesMarkHashKey, symbols...)
		pipe.HDel(ctx, FuturesLastHashKey, symbols...)
		pipe.HDel(ctx, FuturesTickerHashKey, symbols...)
		return nil
	})
	if err != nil {
		return fmt.Errorf("remove %d futures symbols: %w", len(symbols), err)
	}
	return nil
}

func encodeMark(m binance.MarkSample) string {
	var b strings.Builder
	b.WriteString(m.MarkPrice.String())
	b.WriteByte('|')
	if m.IndexPrice.Valid {
		b.WriteString(m.IndexPrice.Decimal.String())
	}
	b.WriteByte('|')
	if m.FundingRate.Valid {
		b.WriteString(m.FundingRate.Decimal.String())
	}
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(m.NextFundingTime, 10))
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(m.EventTime, 10))
	return b.String()
}

func decodeMark(raw string) (Mark, bool) {
	parts := strings.Split(raw, "|")
	if len(parts) != 5 {
		return Mark{}, false
	}
	mark, err := decimal.NewFromString(parts[0])
	if err != nil || !mark.IsPositive() {
		return Mark{}, false
	}
	next, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return Mark{}, false
	}
	eventTime, err := strconv.ParseInt(parts[4], 10, 64)
	if err != nil || eventTime <= 0 {
		return Mark{}, false
	}
	out := Mark{MarkPrice: mark, NextFundingTime: next, EventTime: eventTime}
	if parts[1] != "" {
		if index, err := decimal.NewFromString(parts[1]); err == nil && index.IsPositive() {
			out.IndexPrice = decimal.NullDecimal{Decimal: index, Valid: true}
		}
	}
	if parts[2] != "" {
		if rate, err := decimal.NewFromString(parts[2]); err == nil {
			out.FundingRate = decimal.NullDecimal{Decimal: rate, Valid: true}
		}
	}
	return out, true
}
