package binance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// Binance's documented spot REST allowance is 1200 weight per rolling minute. The ceiling
// held here is deliberately below it: exceeding the real limit earns an IP ban, and the
// blast radius of that is now every user at once rather than one browser tab.
const (
	WeightLimitPerMinute  = 1200
	WeightSafetyCeiling   = 900
	WeightWindow          = time.Minute
	MaxConcurrentRequests = 8
)

// Weight costs, from Binance's published table.
const (
	KlineRequestWeight = 2 // limit 101-500
	ExchangeInfoWeight = 20
	Ticker24hAllWeight = 80
)

// DefaultBudgetKeyPrefix names the spot budget's Redis keys. Binance counts weight per API
// family — spot and USDⓈ-M futures each have their own allowance per IP — so a second family
// gets its own prefix, and a futures refresh can never spend weight the spot kline sweep needs.
const DefaultBudgetKeyPrefix = "binance:weight"

// ErrWeightExceedsCeiling means the request could never run: even an empty window has no
// room for it. Waiting would block forever, so this is returned rather than retried.
var ErrWeightExceedsCeiling = errors.New("request weight exceeds the budget ceiling")

// acquireScript reserves weight atomically.
//
// The check and the reservation must happen in one round trip. Doing them as separate
// commands lets two processes both read "there is room" and both reserve, which is exactly
// how a shared budget silently becomes a per-process one.
//
// Returns {granted, usedWeight, waitMs}. A waitMs of -1 means the request can never fit.
var acquireScript = redis.NewScript(`
local now     = tonumber(ARGV[1])
local weight  = tonumber(ARGV[2])
local ceiling = tonumber(ARGV[3])
local window  = tonumber(ARGV[4])
local member  = ARGV[5]

-- A global backoff outranks the budget: when Binance has told us to stop, weight
-- availability is irrelevant.
local backoff = redis.call('GET', KEYS[2])
if backoff then
  local untilMs = tonumber(backoff)
  if untilMs and untilMs > now then
    return {0, 0, untilMs - now}
  end
end

redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - window)

local entries = redis.call('ZRANGE', KEYS[1], 0, -1, 'WITHSCORES')
local used = 0
for i = 1, #entries, 2 do
  local w = tonumber(string.match(entries[i], ':(%d+)$'))
  if w then used = used + w end
end

if used + weight <= ceiling then
  redis.call('ZADD', KEYS[1], now, member)
  -- Expiry is a safety net for an abandoned key, not the pruning mechanism.
  redis.call('PEXPIRE', KEYS[1], window * 2)
  return {1, used + weight, 0}
end

-- Walk the window oldest-first until enough weight would have aged out.
local needToFree = used + weight - ceiling
for i = 1, #entries, 2 do
  local score = tonumber(entries[i + 1])
  local w = tonumber(string.match(entries[i], ':(%d+)$')) or 0
  needToFree = needToFree - w
  if needToFree <= 0 then
    local wait = score + window - now
    if wait < 0 then wait = 0 end
    return {0, used, wait}
  end
end

-- Even an empty window cannot fit this request.
return {0, used, -1}
`)

// backoffScript raises the backoff deadline, never lowers it.
//
// A plain SET would let a short backoff arriving after a long one shorten the pause, which
// is the opposite of what a rate-limit response is asking for.
var backoffScript = redis.NewScript(`
local now     = tonumber(ARGV[1])
local untilMs = tonumber(ARGV[2])

local current = tonumber(redis.call('GET', KEYS[1]))
if current and current >= untilMs then
  return current
end

redis.call('SET', KEYS[1], untilMs, 'PX', untilMs - now + 1000)
return untilMs
`)

// State is a snapshot of the shared budget.
type State struct {
	UsedWeight int `json:"usedWeight"`
	Ceiling    int `json:"ceiling"`
	// BackoffUntil is epoch milliseconds, or 0 when not backing off.
	BackoffUntil int64 `json:"backoffUntil"`
	InFlight     int   `json:"inFlight"`
	// Degraded is true while the budget is running on its local fallback because Redis is
	// unreachable.
	Degraded bool `json:"degraded"`
}

// Budget serialises Binance REST calls behind a rolling one-minute weight budget shared by
// every process.
//
// Weight is the hard constraint; concurrency is bounded separately because unbounded
// parallelism would still burst past the ceiling in the gap between reserving and
// accounting.
type Budget struct {
	redis *redis.Client
	// windowKey and backoffKey are this budget's Redis keys, derived from its key prefix.
	windowKey  string
	backoffKey string
	ceiling    int
	window     time.Duration
	slots      chan struct{}
	logger     *slog.Logger
	now        func() time.Time
	sleep      func(context.Context, time.Duration) error

	inFlight atomic.Int64
	nonce    string
	counter  atomic.Uint64

	// consumed accumulates every grant this process has made. It is monotonic rather than
	// windowed, which is what makes it usable as a cycle meter: a caller reads it at both
	// ends of a fetch cycle and reports the difference.
	consumed atomic.Int64

	// fallback takes over when Redis is unreachable. It is per-process rather than
	// shared, which is safe only because the worker that drives ingestion is
	// single-instance; degradedFor records how long that has been the case.
	mu           sync.Mutex
	degraded     bool
	fallback     *localWindow
	lastDegraded time.Time
}

// BudgetOptions configures a Budget. Zero values take the documented defaults.
type BudgetOptions struct {
	// KeyPrefix names the Redis keys. Empty means DefaultBudgetKeyPrefix, the spot budget.
	KeyPrefix     string
	Ceiling       int
	Window        time.Duration
	MaxConcurrent int
	Logger        *slog.Logger
	Now           func() time.Time
	Sleep         func(context.Context, time.Duration) error
}

// NewBudget builds a shared budget over the given Redis client.
func NewBudget(client *redis.Client, opts BudgetOptions) *Budget {
	if opts.KeyPrefix == "" {
		opts.KeyPrefix = DefaultBudgetKeyPrefix
	}
	if opts.Ceiling <= 0 {
		opts.Ceiling = WeightSafetyCeiling
	}
	if opts.Window <= 0 {
		opts.Window = WeightWindow
	}
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = MaxConcurrentRequests
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepContext
	}

	buf := make([]byte, 6)
	_, _ = rand.Read(buf)

	return &Budget{
		redis:      client,
		windowKey:  opts.KeyPrefix + ":window",
		backoffKey: opts.KeyPrefix + ":backoff_until",
		ceiling:    opts.Ceiling,
		window:     opts.Window,
		slots:      make(chan struct{}, opts.MaxConcurrent),
		logger:     opts.Logger,
		now:        opts.Now,
		sleep:      opts.Sleep,
		nonce:      hex.EncodeToString(buf),
		fallback:   newLocalWindow(opts.Window),
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// maxWait caps a single sleep so a long backoff still re-checks periodically — another
// process may have cleared it, and the deadline may have been raised meanwhile.
const maxWait = 5 * time.Second

// Acquire blocks until the shared window has room for weight, then claims it.
//
// The returned release function must be called when the request completes; it frees the
// concurrency slot. The weight itself is not released — it ages out of the rolling window
// on its own, which is what "rolling" means.
func (b *Budget) Acquire(ctx context.Context, weight int) (release func(), err error) {
	if weight > b.ceiling {
		return nil, fmt.Errorf("%w: weight %d, ceiling %d", ErrWeightExceedsCeiling, weight, b.ceiling)
	}

	// Concurrency slot first: holding weight while waiting for a slot would reserve budget
	// this process cannot yet spend.
	select {
	case b.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// Freeing the slot and decrementing the in-flight count are separate, because the
	// count is only incremented once weight is actually granted. Folding them together
	// would decrement on every abandoned attempt and drive the reported count negative.
	freeSlot := func() { <-b.slots }

	for {
		granted, waitMs, err := b.tryReserve(ctx, weight)
		if err != nil {
			freeSlot()
			return nil, err
		}
		if granted {
			b.inFlight.Add(1)
			b.consumed.Add(int64(weight))
			return func() {
				b.inFlight.Add(-1)
				freeSlot()
			}, nil
		}
		if waitMs < 0 {
			freeSlot()
			return nil, fmt.Errorf("%w: weight %d, ceiling %d", ErrWeightExceedsCeiling, weight, b.ceiling)
		}

		wait := time.Duration(waitMs) * time.Millisecond
		if wait > maxWait {
			wait = maxWait
		}
		if err := b.sleep(ctx, wait); err != nil {
			freeSlot()
			return nil, err
		}
	}
}

// tryReserve makes one attempt, falling back to the local window when Redis is down.
func (b *Budget) tryReserve(ctx context.Context, weight int) (granted bool, waitMs int64, err error) {
	if b.redis != nil {
		now := b.now().UnixMilli()
		member := fmt.Sprintf("%s-%d:%d", b.nonce, b.counter.Add(1), weight)

		result, redisErr := acquireScript.Run(ctx, b.redis,
			[]string{b.windowKey, b.backoffKey},
			now, weight, b.ceiling, b.window.Milliseconds(), member,
		).Int64Slice()

		if redisErr == nil {
			b.markHealthy()
			if len(result) != 3 {
				return false, 0, fmt.Errorf("budget script returned %d values, want 3", len(result))
			}
			return result[0] == 1, result[2], nil
		}

		// A cancelled context is the caller giving up, not a Redis outage.
		if ctx.Err() != nil {
			return false, 0, ctx.Err()
		}
		b.markDegraded(redisErr)
	}

	// Local fallback: conservative, and correct while the single-instance worker is the
	// only thing spending budget.
	granted, waitMs = b.fallback.reserve(b.now(), weight, b.ceiling)
	return granted, waitMs, nil
}

func (b *Budget) markDegraded(cause error) {
	b.mu.Lock()
	first := !b.degraded
	b.degraded = true
	b.lastDegraded = b.now()
	b.mu.Unlock()

	// Logged once per transition rather than per request: a Redis outage during a sweep
	// would otherwise emit a line per symbol per timeframe.
	if first {
		b.logger.Warn("weight budget degraded to the local fallback",
			slog.String("cause", cause.Error()),
			slog.String("effect", "budget is no longer shared across processes"),
		)
	}
}

func (b *Budget) markHealthy() {
	b.mu.Lock()
	recovered := b.degraded
	b.degraded = false
	b.mu.Unlock()

	if recovered {
		b.logger.Warn("weight budget recovered to the shared window")
	}
}

// Backoff pauses every outbound request for at least d, across all processes.
//
// Used when Binance answers 429 or 418. The deadline only ever moves later: a short
// backoff arriving after a long one must not shorten the pause.
func (b *Budget) Backoff(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	now := b.now()
	until := now.Add(d)

	b.fallback.backoffUntil(until)

	if b.redis == nil {
		return
	}
	if err := backoffScript.Run(ctx, b.redis,
		[]string{b.backoffKey}, now.UnixMilli(), until.UnixMilli(),
	).Err(); err != nil && ctx.Err() == nil {
		logging.FromContext(ctx).Warn("failed to publish the shared backoff",
			slog.String("error", err.Error()),
			slog.Int64("backoff_ms", d.Milliseconds()),
		)
	}
}

// Ceiling is the configured safety ceiling, reported alongside consumption so a cycle
// summary carries the headroom rather than requiring the reader to know the constant.
func (b *Budget) Ceiling() int { return b.ceiling }

// Degraded reports whether the budget is running on its per-process fallback, for the
// readiness and status endpoints.
//
// It reads the recorded flag rather than probing Redis, so a readiness check costs nothing
// and cannot itself hang on the dependency it is reporting about.
func (b *Budget) Degraded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.degraded
}

// Consumed is the total weight this process has been granted since it started.
//
// Differences between two readings are what a fetch-cycle summary reports; the absolute
// value has no meaning beyond that.
func (b *Budget) Consumed() int64 { return b.consumed.Load() }

// State reports the current budget for the status endpoint.
func (b *Budget) State(ctx context.Context) State {
	b.mu.Lock()
	degraded := b.degraded
	b.mu.Unlock()

	state := State{
		Ceiling:  b.ceiling,
		InFlight: int(b.inFlight.Load()),
		Degraded: degraded,
	}

	if b.redis == nil || degraded {
		used, until := b.fallback.snapshot(b.now())
		state.UsedWeight = used
		state.BackoffUntil = until
		return state
	}

	now := b.now().UnixMilli()
	entries, err := b.redis.ZRangeByScore(ctx, b.windowKey, &redis.ZRangeBy{
		Min: fmt.Sprintf("%d", now-b.window.Milliseconds()),
		Max: "+inf",
	}).Result()
	if err != nil {
		state.Degraded = true
		return state
	}

	used := 0
	for _, member := range entries {
		used += weightFromMember(member)
	}
	state.UsedWeight = used

	if raw, err := b.redis.Get(ctx, b.backoffKey).Int64(); err == nil && raw > now {
		state.BackoffUntil = raw
	}

	return state
}

// weightFromMember parses the trailing ":<weight>" of a window member.
func weightFromMember(member string) int {
	for i := len(member) - 1; i >= 0; i-- {
		if member[i] == ':' {
			weight := 0
			for _, c := range member[i+1:] {
				if c < '0' || c > '9' {
					return 0
				}
				weight = weight*10 + int(c-'0')
			}
			return weight
		}
	}
	return 0
}
