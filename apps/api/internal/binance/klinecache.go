package binance

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// klineCacheVersion is the on-the-wire format version of a cached series.
//
// The first byte of every cached value (binance:klines:*, binance:fapi:klines:*) is this version. Bumping it lets a
// future deploy silently treat old entries as cache misses and re-fetch, with no parse
// error and no migration script.
//
// Version 2: series were cached at 125 candles before DefaultLongestEMA rose to 200;
// the bump drops them so they are re-fetched at the full 500.
const klineCacheVersion uint8 = 2

// klineCacheEntryHeader is the size of the binary header that prefixes a candle series:
//
//	[1 byte version][8 bytes fetchedAtMs BE int64]
//
// = 9 bytes total.
const klineCacheEntryHeader = 9

// klineCacheEntryCandle is the size of one encoded candle:
//
//	[8 bytes OpenTime][8 bytes Open][8 bytes High][8 bytes Low]
//	[8 bytes Close][8 bytes Volume][8 bytes CloseTime]
//
// = 7 × 8 = 56 bytes per candle.
const klineCacheEntryCandle = 56

// DefaultKlineCacheMaxEntries bounds the total number of cached series. It must stay above
// the scan working set (universe × enabled timeframes, 444 × 5 = 2220 today): a cap below it
// turns every sweep into a FIFO cycle larger than the cache, so almost every read misses and
// the upstream budget pins at its ceiling. 4096 leaves room for the universe to grow while
// still bounding the worst case (~115 MB at 500 candles per series).
const DefaultKlineCacheMaxEntries = 4096

// KlineCache holds closed-candle series in Redis, shared by every process and every user.
//
// This is what makes client count independent of upstream load: a hundred clients asking
// for the same symbol and timeframe inside one candle produce at most one Binance request.
type KlineCache struct {
	redis      *redis.Client
	keyPrefix  string
	logger     *slog.Logger
	now        func() time.Time
	maxEntries int

	// degraded tracks whether Redis is currently unreachable, so the transition is logged
	// once rather than per lookup.
	degraded atomic.Bool

	// atCapLogged is set the first time a write evicts another entry, so a single cycle
	// that evicts dozens of entries produces one log line, not dozens.
	atCapLogged atomic.Bool

	// size is the local mirror of the number of entries currently in the cache. It counts
	// writes since the cache was created, not the live key count in Redis, so a flush
	// outside the cache (e.g. an operator DEL) will leave it slightly high until the next
	// eviction rolls the companion list around. That drift is acceptable for a status
	// field; the authoritative cap is the Redis companion list, not this counter.
	size atomic.Int64

	// evictions is the running count of entries removed by the cap, exposed for the status
	// endpoint.
	evictions atomic.Int64
}

// KlineCacheOptions configures a KlineCache.
type KlineCacheOptions struct {
	Redis      *redis.Client
	Logger     *slog.Logger
	Now        func() time.Time
	MaxEntries int
	// KeyPrefix namespaces the entries and their order list. Empty means
	// DefaultKlineCacheKeyPrefix (spot); futures uses FuturesKlineCacheKeyPrefix, so a
	// symbol listed on both markets never reads the other's candles and neither market's
	// cap evicts the other's entries.
	KeyPrefix string
}

// Kline cache key prefixes.
const (
	DefaultKlineCacheKeyPrefix = "binance:klines"
	FuturesKlineCacheKeyPrefix = "binance:fapi:klines"
)

// NewKlineCache builds a cache over the given Redis client. A nil client disables caching
// entirely, which is a valid configuration for a test.
func NewKlineCache(client *redis.Client, logger *slog.Logger, now func() time.Time) *KlineCache {
	return NewKlineCacheWithOptions(KlineCacheOptions{
		Redis:  client,
		Logger: logger,
		Now:    now,
	})
}

// NewKlineCacheWithOptions builds a cache with explicit options. MaxEntries <= 0 takes the
// default. A nil client disables caching entirely, which is a valid configuration for a
// test.
func NewKlineCacheWithOptions(opts KlineCacheOptions) *KlineCache {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultKlineCacheMaxEntries
	}
	keyPrefix := opts.KeyPrefix
	if keyPrefix == "" {
		keyPrefix = DefaultKlineCacheKeyPrefix
	}
	return &KlineCache{
		redis:      opts.Redis,
		keyPrefix:  keyPrefix,
		logger:     logger,
		now:        now,
		maxEntries: maxEntries,
	}
}

func (c *KlineCache) klineKey(symbol string, timeframe indicators.Timeframe) string {
	return fmt.Sprintf("%s:%s:%s", c.keyPrefix, symbol, timeframe)
}

// klineOrderKey is the insertion-ordered companion list of every kline entry currently in
// the cache. The most recently written key is at the head; the oldest is at the tail.
//
// Eviction pops from the tail (oldest). Invalidation removes the key from the middle, which
// the LREM step handles.
func (c *KlineCache) klineOrderKey() string { return c.keyPrefix + ":order" }

// Get returns the cached series when it is still fresh.
//
// Freshness is defined by the candle clock, not by a fixed duration: a series stays valid
// until the candle after its newest one has closed. A time-based TTL would either refetch
// series that cannot have changed or serve a series that has.
func (c *KlineCache) Get(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, bool) {
	if c.redis == nil {
		return nil, false
	}

	raw, err := c.redis.Get(ctx, c.klineKey(symbol, timeframe)).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			c.markDegraded(err)
		}
		return nil, false
	}
	c.markHealthy()

	return c.decodeEntry(ctx, symbol, timeframe, raw)
}

// GetMany returns the fresh cached series for as many symbols as it can in one Redis round
// trip, and names the rest as misses in request order.
//
// Every entry passes through the same version, decode, and freshness checks as Get, so a
// series is a hit here exactly when it would be a hit there. An unreachable cache marks the
// cache degraded and reports every symbol as a miss, which is how Get degrades too.
func (c *KlineCache) GetMany(
	ctx context.Context, symbols []string, timeframe indicators.Timeframe,
) (map[string][]indicators.Candle, []string) {
	hits := make(map[string][]indicators.Candle, len(symbols))
	if len(symbols) == 0 {
		return hits, nil
	}
	if c.redis == nil {
		return hits, append([]string(nil), symbols...)
	}

	keys := make([]string, len(symbols))
	for i, symbol := range symbols {
		keys[i] = c.klineKey(symbol, timeframe)
	}

	values, err := c.redis.MGet(ctx, keys...).Result()
	if err != nil {
		c.markDegraded(err)
		return hits, append([]string(nil), symbols...)
	}
	c.markHealthy()

	var misses []string
	for i, symbol := range symbols {
		// MGET answers nil for an absent key and a string for a present one.
		var raw string
		if i < len(values) {
			raw, _ = values[i].(string)
		}
		if raw == "" {
			misses = append(misses, symbol)
			continue
		}
		candles, ok := c.decodeEntry(ctx, symbol, timeframe, []byte(raw))
		if !ok {
			misses = append(misses, symbol)
			continue
		}
		hits[symbol] = candles
	}
	return hits, misses
}

// GetStored returns the stored series whether or not the candle clock has made it stale.
//
// It exists for the candle-close append: the close event for a series arrives only after
// that candle has closed, which is exactly the moment Get starts reporting the series as
// stale. Every other reader wants Get.
func (c *KlineCache) GetStored(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, bool) {
	if c.redis == nil {
		return nil, false
	}

	raw, err := c.redis.Get(ctx, c.klineKey(symbol, timeframe)).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			c.markDegraded(err)
		}
		return nil, false
	}
	c.markHealthy()

	return c.decodeStored(ctx, symbol, timeframe, raw)
}

// decodeEntry turns a stored value into a series, reporting false for anything that must
// be treated as a miss: a truncated or unknown-version payload, a corrupt one, an empty
// series, or one the candle clock has made stale. Shared by Get and GetMany so the two
// cannot disagree about what counts as a hit.
func (c *KlineCache) decodeEntry(
	ctx context.Context, symbol string, timeframe indicators.Timeframe, raw []byte,
) ([]indicators.Candle, bool) {
	candles, ok := c.decodeStored(ctx, symbol, timeframe, raw)
	if !ok || !c.isFresh(candles, timeframe) {
		return nil, false
	}
	return candles, true
}

// decodeStored applies every check decodeEntry does except freshness.
func (c *KlineCache) decodeStored(
	ctx context.Context, symbol string, timeframe indicators.Timeframe, raw []byte,
) ([]indicators.Candle, bool) {
	if len(raw) < klineCacheEntryHeader {
		// A truncated payload cannot be a v1 entry. Treat as a corrupt miss, the same way
		// the JSON path did.
		c.discardUnknownVersion(ctx, symbol, timeframe, raw)
		return nil, false
	}

	if raw[0] != klineCacheVersion {
		// Today's JSON entries start with '{', which is never a valid v1 first byte (the
		// first byte of v1 is the version itself, which is a small uint8). This branch is
		// the version-byte router: a future deploy that bumps the version lands here and is
		// treated as a silent miss.
		c.discardUnknownVersion(ctx, symbol, timeframe, raw)
		return nil, false
	}

	fetchedAtMs := int64(binary.BigEndian.Uint64(raw[1:9]))
	candles, err := decodeKlineCandles(raw[klineCacheEntryHeader:])
	if err != nil {
		// A corrupt v1 entry is also a miss, not a failure.
		c.logger.Warn("discarding a corrupt cached kline series",
			slog.String("symbol", symbol),
			slog.String("timeframe", string(timeframe)),
			slog.String("error", err.Error()),
		)
		return nil, false
	}

	if len(candles) == 0 {
		return nil, false
	}

	// fetchedAtMs is stored for parity with the previous JSON shape and so a future reader
	// can tell a fresh entry from one written just before a candle closed. The current
	// freshness rule is driven by the candle clock, not by this field.
	_ = fetchedAtMs

	return candles, true
}

// discardUnknownVersion logs once per entry, drops the bad key, and lets the caller
// continue as a cache miss. Used for both legacy-JSON entries and any future version byte
// the running code does not understand.
func (c *KlineCache) discardUnknownVersion(ctx context.Context, symbol string, timeframe indicators.Timeframe, raw []byte) {
	// A 1-byte payload is a 100% unambiguous "wrong version" case; longer payloads are
	// ambiguous (could be JSON legacy or could be a corrupt v1). Either way, dropping the
	// key is the right thing: the next write will overwrite it.
	preview := raw
	if len(preview) > 16 {
		preview = preview[:16]
	}
	c.logger.Warn("discarding a cached kline series with an unknown version",
		slog.String("symbol", symbol),
		slog.String("timeframe", string(timeframe)),
		slog.Uint64("first_byte", uint64(raw[0])),
		slog.Int("payload_bytes", len(raw)),
		slog.String("payload_preview", string(preview)),
	)
	if err := c.redis.Del(ctx, c.klineKey(symbol, timeframe)).Err(); err != nil {
		c.markDegraded(err)
	}
}

// isFresh reports whether the next candle after the newest stored one has yet to close.
func (c *KlineCache) isFresh(candles []indicators.Candle, timeframe indicators.Timeframe) bool {
	duration := timeframe.DurationMs()
	if duration <= 0 {
		return false
	}
	newest := candles[len(candles)-1]
	// The next candle closes one full duration after the newest stored close.
	nextClose := newest.CloseTime + duration
	return c.now().UnixMilli() < nextClose
}

// Put stores a series, expiring it no later than the close of the next candle.
//
// The TTL is a backstop rather than the freshness rule — Get re-derives freshness from the
// candle clock — but it keeps Redis from accumulating series for symbols that leave the
// scan set. The cache is opportunistic: if the entry count is already at MaxEntries, the
// oldest entry is evicted before the new one is written. The eviction counter is exposed
// via State.
func (c *KlineCache) Put(ctx context.Context, symbol string, timeframe indicators.Timeframe, candles []indicators.Candle) {
	if c.redis == nil || len(candles) == 0 {
		return
	}

	ttl := c.ttl(candles, timeframe)
	if ttl <= 0 {
		// Already stale on arrival; storing it would only serve a miss to the next reader.
		return
	}

	payload, err := encodeKlineSeries(c.now().UnixMilli(), candles)
	if err != nil {
		c.logger.Warn("failed to encode a kline series for caching",
			slog.String("symbol", symbol),
			slog.String("error", err.Error()),
		)
		return
	}

	key := c.klineKey(symbol, timeframe)
	if err := c.redis.Set(ctx, key, payload, ttl).Err(); err != nil {
		c.markDegraded(err)
		return
	}
	c.markHealthy()

	// Track the entry in the insertion-ordered companion list. If the list has already
	// grown past the cap, the oldest entry's underlying key is deleted and the size
	// mirror is decremented so the running count stays at the cap. The new entry is
	// pushed last so a future eviction removes this one only after every newer entry has
	// aged out.
	evicted, rewrite, err := c.recordInsertion(ctx, key)
	if err != nil {
		// The companion list failed but the value write succeeded. The entry is readable;
		// the cap will be approximate. That's a degraded state, not a hard failure.
		c.markDegraded(err)
		return
	}
	if !rewrite {
		c.size.Add(1)
	}
	if evicted != "" {
		c.size.Add(-1)
		c.evictions.Add(1)
		c.logAtCapOnce(string(timeframe), evicted)
		if err := c.redis.Del(ctx, evicted).Err(); err != nil {
			c.markDegraded(err)
		}
	}
}

// recordInsertion moves key to the tail of the companion list and, if the list would
// exceed MaxEntries, returns the oldest key (which the caller deletes). rewrite reports
// that key was already listed, so the entry count did not grow. The companion list is
// trimmed to MaxEntries so a single push can never blow past the cap.
func (c *KlineCache) recordInsertion(ctx context.Context, key string) (evicted string, rewrite bool, err error) {
	// Drop any earlier listing of this key first. Without it every refresh of a series
	// appended a duplicate name, so the list filled with repeats and evicted live entries
	// while far fewer than MaxEntries distinct series were cached.
	removed, err := c.redis.LRem(ctx, c.klineOrderKey(), 0, key).Result()
	if err != nil {
		return "", false, err
	}
	rewrite = removed > 0

	// Two round-trips: read the pre-push head and length in one pipeline, then either
	// push (under the cap) or push+trim (at or above the cap). The pre-push read is what
	// makes the eviction decision correct: a single LTRIM-then-LINDEX race would either
	// report the wrong head or the wrong key.
	pipe := c.redis.Pipeline()
	headCmd := pipe.LIndex(ctx, c.klineOrderKey(), 0)
	lenCmd := pipe.LLen(ctx, c.klineOrderKey())
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return "", rewrite, err
	}

	length, err := lenCmd.Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", rewrite, err
	}

	if length < int64(c.maxEntries) {
		if err := c.redis.RPush(ctx, c.klineOrderKey(), key).Err(); err != nil {
			return "", rewrite, err
		}
		return "", rewrite, nil
	}

	// At or above the cap: the current head is the next to be evicted. Read it (it may
	// be redis.Nil if length==0, which we treat as "no eviction"). Then push and trim.
	head, err := headCmd.Result()
	if errors.Is(err, redis.Nil) {
		if err := c.redis.RPush(ctx, c.klineOrderKey(), key).Err(); err != nil {
			return "", rewrite, err
		}
		return "", rewrite, nil
	}
	if err != nil {
		return "", rewrite, err
	}

	tx := c.redis.TxPipeline()
	tx.RPush(ctx, c.klineOrderKey(), key)
	tx.LTrim(ctx, c.klineOrderKey(), -int64(c.maxEntries), -1)
	if _, err := tx.Exec(ctx); err != nil {
		return "", rewrite, err
	}
	return head, rewrite, nil
}

// logAtCapOnce emits a single warning the first time a write evicts another entry, rather
// than a line per eviction. A cycle that evicts dozens of entries produces one line.
func (c *KlineCache) logAtCapOnce(timeframe, evicted string) {
	if c.atCapLogged.CompareAndSwap(false, true) {
		c.logger.Warn("kline cache at the entry cap; oldest entries are being evicted",
			slog.String("evicted_key", evicted),
			slog.String("timeframe", timeframe),
			slog.Int("max_entries", c.maxEntries),
		)
		return
	}
}

// ttl is the time remaining until the next candle closes, plus a small grace period so an
// entry does not vanish in the instant between a reader checking freshness and reading it.
func (c *KlineCache) ttl(candles []indicators.Candle, timeframe indicators.Timeframe) time.Duration {
	duration := timeframe.DurationMs()
	if duration <= 0 {
		return 0
	}
	newest := candles[len(candles)-1]
	remaining := newest.CloseTime + duration - c.now().UnixMilli()
	if remaining <= 0 {
		return 0
	}
	return time.Duration(remaining)*time.Millisecond + 5*time.Second
}

// Invalidate drops a cached series, used when a candle-close event arrives for it.
func (c *KlineCache) Invalidate(ctx context.Context, symbol string, timeframe indicators.Timeframe) {
	if c.redis == nil {
		return
	}
	key := c.klineKey(symbol, timeframe)

	pipe := c.redis.TxPipeline()
	pipe.Del(ctx, key)
	// Remove from the companion list as well, so a future eviction does not try to delete
	// a key that was already gone.
	pipe.LRem(ctx, c.klineOrderKey(), 0, key)
	if _, err := pipe.Exec(ctx); err != nil {
		c.markDegraded(err)
		return
	}
	c.size.Add(-1)
	if c.size.Load() < 0 {
		// Defensive: an external DEL of the companion list can drive the mirror negative.
		// Clamp to zero so a status field never reports a negative count.
		c.size.Store(0)
	}
}

// Degraded reports whether the cache is currently unreachable, for the readiness and
// status endpoints.
func (c *KlineCache) Degraded() bool { return c.degraded.Load() }

// Size returns the local count of writes since this cache was created. It is a
// status-friendly mirror of the live key count, not the authoritative number.
func (c *KlineCache) Size() int { return int(c.size.Load()) }

// MaxEntries returns the configured cap on the number of cached series.
func (c *KlineCache) MaxEntries() int { return c.maxEntries }

// Evictions returns the total number of entries removed by the cap since the cache was
// created.
func (c *KlineCache) Evictions() int64 { return c.evictions.Load() }

// KlineCacheState is a snapshot of the cache for the status endpoint. Renamed to avoid
// collision with the budget.State type in the same package.
type KlineCacheState struct {
	Size       int   `json:"size"`
	MaxEntries int   `json:"maxEntries"`
	Evictions  int64 `json:"evictions"`
	Degraded   bool  `json:"degraded"`
}

// CacheState returns the current cache state for the status endpoint.
func (c *KlineCache) CacheState() KlineCacheState {
	return KlineCacheState{
		Size:       c.Size(),
		MaxEntries: c.MaxEntries(),
		Evictions:  c.Evictions(),
		Degraded:   c.Degraded(),
	}
}

func (c *KlineCache) markDegraded(cause error) {
	// A caller that stopped waiting says nothing about Redis. Counting it as an outage
	// flipped the cache to degraded every time a browser reloaded mid-request.
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return
	}
	if c.degraded.CompareAndSwap(false, true) {
		c.logger.Warn("kline cache unavailable, serving from upstream within the budget",
			slog.String("cause", cause.Error()),
		)
	}
}

func (c *KlineCache) markHealthy() {
	if c.degraded.CompareAndSwap(true, false) {
		c.logger.Warn("kline cache recovered")
	}
}

// encodeKlineSeries produces a v1 binary payload of the form
//
//	[1 byte version=1][8 bytes fetchedAtMs BE int64]
//	[N × 56 bytes of candles, each 7 BE float64 fields in order
//	 OpenTime, Open, High, Low, Close, Volume, CloseTime]
func encodeKlineSeries(fetchedAtMs int64, candles []indicators.Candle) ([]byte, error) {
	if len(candles) == 0 {
		return nil, errors.New("encodeKlineSeries: empty candle slice")
	}
	buf := make([]byte, klineCacheEntryHeader+len(candles)*klineCacheEntryCandle)
	buf[0] = klineCacheVersion
	binary.BigEndian.PutUint64(buf[1:9], uint64(fetchedAtMs))

	offset := klineCacheEntryHeader
	for i, c := range candles {
		binary.BigEndian.PutUint64(buf[offset:offset+8], uint64(c.OpenTime))
		binary.BigEndian.PutUint64(buf[offset+8:offset+16], math.Float64bits(c.Open))
		binary.BigEndian.PutUint64(buf[offset+16:offset+24], math.Float64bits(c.High))
		binary.BigEndian.PutUint64(buf[offset+24:offset+32], math.Float64bits(c.Low))
		binary.BigEndian.PutUint64(buf[offset+32:offset+40], math.Float64bits(c.Close))
		binary.BigEndian.PutUint64(buf[offset+40:offset+48], math.Float64bits(c.Volume))
		binary.BigEndian.PutUint64(buf[offset+48:offset+56], uint64(c.CloseTime))
		offset += klineCacheEntryCandle
		_ = i
	}
	return buf, nil
}

// decodeKlineCandles parses the candle portion of a v1 payload. The header has already
// been read by the caller.
func decodeKlineCandles(buf []byte) ([]indicators.Candle, error) {
	if len(buf)%klineCacheEntryCandle != 0 {
		return nil, fmt.Errorf("payload length %d is not a multiple of %d", len(buf), klineCacheEntryCandle)
	}
	count := len(buf) / klineCacheEntryCandle
	candles := make([]indicators.Candle, count)
	for i := 0; i < count; i++ {
		off := i * klineCacheEntryCandle
		candles[i] = indicators.Candle{
			OpenTime:  int64(binary.BigEndian.Uint64(buf[off : off+8])),
			Open:      math.Float64frombits(binary.BigEndian.Uint64(buf[off+8 : off+16])),
			High:      math.Float64frombits(binary.BigEndian.Uint64(buf[off+16 : off+24])),
			Low:       math.Float64frombits(binary.BigEndian.Uint64(buf[off+24 : off+32])),
			Close:     math.Float64frombits(binary.BigEndian.Uint64(buf[off+32 : off+40])),
			Volume:    math.Float64frombits(binary.BigEndian.Uint64(buf[off+40 : off+48])),
			CloseTime: int64(binary.BigEndian.Uint64(buf[off+48 : off+56])),
		}
	}
	return candles, nil
}
