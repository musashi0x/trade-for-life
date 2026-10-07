// Package prices stores the live last-trade price of every eligible symbol in Redis.
//
// The worker is the only writer: it holds the Binance mini-ticker connection and records
// each sample here. API replicas read the same hash to fill market orders and value
// positions, which is what lets any replica answer without a Binance connection of its own.
//
// Redis is the right home rather than Postgres because the data is a one-second snapshot
// that is rebuilt within a second of the feed reconnecting. Losing it makes prices
// unavailable until the next frame; it loses nothing durable.
package prices

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// Redis keys.
const (
	// HashKey maps SYMBOL to "<price>|<eventTimeMs>". One hash keeps a batch write to a
	// single HSET and a portfolio read to a single HMGET.
	HashKey = "tfl:px"
	// LastKey holds the newest Binance event time, in epoch milliseconds, of any price
	// written. It is what the readiness probe reads to tell a live feed from a dead one
	// without scanning the hash.
	LastKey = "tfl:px:last"
)

// DegradationPriceFeed names the price feed on the readiness response.
const DegradationPriceFeed = "price_feed"

// Sample is one symbol's recorded price.
//
// The field names and order match papertrade.PriceSample so one converts to the other
// directly; keep them in step.
type Sample struct {
	Price decimal.Decimal
	// EventTime is Binance's event time in epoch milliseconds.
	EventTime int64
}

// Store reads and writes the shared price hash.
type Store struct {
	redis *redis.Client
	now   func() time.Time
}

// NewStore builds the store. A nil now takes time.Now.
func NewStore(client *redis.Client, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{redis: client, now: now}
}

// Write records the eligible samples and advances LastKey, in one pipelined round trip.
//
// Only symbols eligible reports true are written, so a pair outside the universe never
// gains a price that an order could be filled at. A nil eligible writes every sample.
// LastKey moves only when something was written: it means "a price was recorded", and a
// batch of nothing but ineligible symbols recorded none.
//
// When a batch carries the same symbol twice, the later event time wins.
func (s *Store) Write(ctx context.Context, samples []binance.PriceSample, eligible func(symbol string) bool) error {
	newest := make(map[string]binance.PriceSample, len(samples))
	var lastEventTime int64
	for _, sample := range samples {
		if eligible != nil && !eligible(sample.Symbol) {
			continue
		}
		if existing, ok := newest[sample.Symbol]; ok && existing.EventTime >= sample.EventTime {
			continue
		}
		newest[sample.Symbol] = sample
		lastEventTime = max(lastEventTime, sample.EventTime)
	}
	if len(newest) == 0 {
		return nil
	}

	fields := make([]any, 0, 2*len(newest))
	for symbol, sample := range newest {
		fields = append(fields, symbol, encode(sample.Price, sample.EventTime))
	}

	_, err := s.redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.HSet(ctx, HashKey, fields...)
		pipe.Set(ctx, LastKey, lastEventTime, 0)
		return nil
	})
	if err != nil {
		return fmt.Errorf("write %d prices: %w", len(newest), err)
	}
	return nil
}

// Get reads one symbol's price. ok is false when none is recorded.
//
// A stored value this package could not have written reads as missing rather than as an
// error: a consumer that cannot trust the price must refuse to trade on it, which is
// exactly what it does with no price at all.
func (s *Store) Get(ctx context.Context, symbol string) (Sample, bool, error) {
	raw, err := s.redis.HGet(ctx, HashKey, symbol).Result()
	if errors.Is(err, redis.Nil) {
		return Sample{}, false, nil
	}
	if err != nil {
		return Sample{}, false, fmt.Errorf("read price for %s: %w", symbol, err)
	}
	sample, ok := decode(raw)
	return sample, ok, nil
}

// GetMany reads several symbols in one round trip. Symbols with no recorded price, or an
// unreadable one, are absent from the result.
func (s *Store) GetMany(ctx context.Context, symbols []string) (map[string]Sample, error) {
	out := make(map[string]Sample, len(symbols))
	if len(symbols) == 0 {
		return out, nil
	}

	values, err := s.redis.HMGet(ctx, HashKey, symbols...).Result()
	if err != nil {
		return nil, fmt.Errorf("read %d prices: %w", len(symbols), err)
	}
	for i, value := range values {
		raw, isString := value.(string)
		if !isString {
			continue // nil: no price recorded.
		}
		if sample, ok := decode(raw); ok {
			out[symbols[i]] = sample
		}
	}
	return out, nil
}

// LastEventTime reads the newest Binance event time any write recorded. ok is false when
// nothing has been written yet.
func (s *Store) LastEventTime(ctx context.Context) (int64, bool, error) {
	raw, err := s.redis.Get(ctx, LastKey).Result()
	if errors.Is(err, redis.Nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read last price time: %w", err)
	}
	eventTime, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("parse last price time: %w", err)
	}
	return eventTime, true, nil
}

// Remove deletes the given symbols' prices, so a symbol leaving the universe stops serving
// its last price.
func (s *Store) Remove(ctx context.Context, symbols []string) error {
	if len(symbols) == 0 {
		return nil
	}
	if err := s.redis.HDel(ctx, HashKey, symbols...).Err(); err != nil {
		return fmt.Errorf("remove %d prices: %w", len(symbols), err)
	}
	return nil
}

// FeedDegraded reports whether no price newer than staleAfter has been recorded, which is
// how a process without the feed — an API replica — tells that the worker's feed is down.
//
// Any read failure counts as degraded: freshness that cannot be confirmed is not fresh.
// The comparison is Binance's event time against this server's clock, so clock skew moves
// the threshold by the skew; at the default ten seconds, normal NTP drift is noise.
func (s *Store) FeedDegraded(ctx context.Context, staleAfter time.Duration) bool {
	eventTime, ok, err := s.LastEventTime(ctx)
	if err != nil || !ok {
		return true
	}
	return s.now().Sub(time.UnixMilli(eventTime)) > staleAfter
}

func encode(price decimal.Decimal, eventTime int64) string {
	// String keeps every significant digit and drops only trailing zeros, so the stored
	// value is the same decimal Binance sent.
	return price.String() + "|" + strconv.FormatInt(eventTime, 10)
}

func decode(raw string) (Sample, bool) {
	priceText, timeText, found := strings.Cut(raw, "|")
	if !found {
		return Sample{}, false
	}
	price, err := decimal.NewFromString(priceText)
	if err != nil || !price.IsPositive() {
		return Sample{}, false
	}
	eventTime, err := strconv.ParseInt(timeText, 10, 64)
	if err != nil {
		return Sample{}, false
	}
	return Sample{Price: price, EventTime: eventTime}, true
}

// EligibleSet is the set of symbols prices may be recorded for, safe for concurrent use.
//
// It is replaced wholesale on each universe refresh and read on every price sample, so a
// copy-on-write map behind an atomic pointer suits it: reads take no lock on the feed's
// hot path, and a refresh swaps in a new map without readers ever seeing a half-built one.
// The zero value is an empty set.
type EligibleSet struct {
	symbols atomic.Pointer[map[string]struct{}]
}

// Replace swaps in a new set. The slice is copied, so the caller may reuse it.
func (e *EligibleSet) Replace(symbols []string) {
	next := make(map[string]struct{}, len(symbols))
	for _, symbol := range symbols {
		next[symbol] = struct{}{}
	}
	e.symbols.Store(&next)
}

// Contains reports whether a symbol is in the set.
func (e *EligibleSet) Contains(symbol string) bool {
	current := e.symbols.Load()
	if current == nil {
		return false
	}
	_, ok := (*current)[symbol]
	return ok
}

// Len reports the set's size.
func (e *EligibleSet) Len() int {
	current := e.symbols.Load()
	if current == nil {
		return 0
	}
	return len(*current)
}
