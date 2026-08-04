package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Dedupe defaults.
const (
	// DefaultCooldown is the minimum gap between two alerts for the same symbol, whatever
	// their type. It exists because a symbol crossing, touching, and confirming inside one
	// candle is one event to a human, not three.
	DefaultCooldown = time.Minute

	// MaxDedupeTTL caps how long a dedupe key lives. The key is candle-scoped, so its
	// natural life is one candle duration; this bounds the daily timeframe and stops a
	// clock problem from pinning a key forever.
	MaxDedupeTTL = 48 * time.Hour
)

const (
	dedupeKeyPrefix   = "alerts:dedupe:"
	cooldownKeyPrefix = "alerts:cooldown:"
)

// Decision is why an alert was or was not delivered.
type Decision struct {
	Deliver bool
	// Reason is empty when Deliver is true.
	Reason string
}

// Persisted suppression reasons. These are the only two the database accepts, because they
// are the two that describe a real event the user was not shown — worth keeping so someone
// can see that something fired and was held back rather than never having happened.
const (
	ReasonCooldown = "cooldown"
	ReasonMuted    = "muted"
)

// Non-events. Neither is ever persisted: a duplicate is the same event seen twice, and a
// seeded alert describes market state from before the worker was watching. Recording either
// would put things in a user's history that did not happen to them.
const (
	ReasonDuplicate = "duplicate"
	ReasonSeeding   = "seeding"
)

// ShouldPersist reports whether a decision describes an event worth recording.
func (d Decision) ShouldPersist() bool {
	return d.Deliver || d.Reason == ReasonCooldown || d.Reason == ReasonMuted
}

// Deduper decides whether an alert has already been raised.
//
// State lives in Redis rather than in memory, which is what makes it survive a restart: the
// browser's version held this in memory and re-fired a user's whole feed on every refresh.
// It is shared across processes for the same reason, though today only the single-instance
// worker writes.
type Deduper struct {
	redis    *redis.Client
	logger   *slog.Logger
	now      func() time.Time
	cooldown time.Duration

	// seeding is true during the startup grace period, when dedupe state is being recorded
	// without anything being delivered.
	mu      sync.RWMutex
	seeding bool

	// degraded tracks whether Redis is unreachable, so the transition is logged once rather
	// than per alert.
	fallback map[string]time.Time
}

// DeduperOptions configures a Deduper.
type DeduperOptions struct {
	Redis    *redis.Client
	Logger   *slog.Logger
	Now      func() time.Time
	Cooldown time.Duration
}

// NewDeduper builds the deduper.
func NewDeduper(opts DeduperOptions) *Deduper {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Cooldown <= 0 {
		opts.Cooldown = DefaultCooldown
	}
	return &Deduper{
		redis:    opts.Redis,
		logger:   opts.Logger,
		now:      opts.Now,
		cooldown: opts.Cooldown,
		fallback: map[string]time.Time{},
	}
}

// BeginSeeding puts the deduper into the startup grace period.
//
// During it, every candidate records its dedupe key and nothing is delivered. Without this a
// restart re-raises whatever the current candles happen to satisfy, which to a user looks
// like a burst of alerts for moves that happened while they were not watching.
func (d *Deduper) BeginSeeding() {
	d.mu.Lock()
	d.seeding = true
	d.mu.Unlock()
}

// EndSeeding leaves the grace period. Alerts raised after this are delivered normally.
func (d *Deduper) EndSeeding() {
	d.mu.Lock()
	wasSeeding := d.seeding
	d.seeding = false
	d.mu.Unlock()

	if wasSeeding {
		d.logger.Info("alert grace period over, delivering alerts")
	}
}

// Seeding reports whether the grace period is still in force.
func (d *Deduper) Seeding() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.seeding
}

// Decide records the alert and reports whether it should be delivered.
//
// Recording and checking happen in one round trip: doing them separately lets two evaluators
// both see "not raised" and both deliver, which is precisely the duplicate this exists to
// stop.
//
// The owner is part of every key. Two accounts watching the same symbol are two independent
// feeds, and sharing dedupe state between them would silence one because the other was told.
func (d *Deduper) Decide(
	ctx context.Context, owner string, candidate Candidate, muted bool,
) Decision {
	first := d.claim(ctx, owner, candidate)
	if !first {
		// A duplicate is the same event seen twice, so it is dropped entirely rather than
		// recorded as suppressed — a feed full of "suppressed: duplicate" would be noise
		// about noise.
		return Decision{Deliver: false, Reason: ReasonDuplicate}
	}

	if d.Seeding() {
		// The key is now recorded, which is the entire point of the grace period: the state
		// is warm so the next genuine transition is the first thing a user sees.
		return Decision{Deliver: false, Reason: ReasonSeeding}
	}

	if muted {
		return Decision{Deliver: false, Reason: ReasonMuted}
	}

	if !d.claimCooldown(ctx, owner, candidate.Symbol) {
		return Decision{Deliver: false, Reason: ReasonCooldown}
	}

	return Decision{Deliver: true}
}

// claim records the dedupe key, reporting whether this is the first time it was seen.
func (d *Deduper) claim(ctx context.Context, owner string, candidate Candidate) bool {
	key := dedupeKeyPrefix + owner + ":" + candidate.DedupeKey()
	ttl := dedupeTTL(candidate.Timeframe)

	if d.redis == nil {
		return d.claimLocally(key, ttl)
	}

	// SetNX is the atomic claim: exactly one caller gets true.
	ok, err := d.redis.SetNX(ctx, key, d.now().UnixMilli(), ttl).Result()
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		d.markDegraded(err)
		return d.claimLocally(key, ttl)
	}
	return ok
}

// claimCooldown enforces the per-symbol gap between deliveries.
func (d *Deduper) claimCooldown(ctx context.Context, owner, symbol string) bool {
	key := cooldownKeyPrefix + owner + ":" + symbol

	if d.redis == nil {
		return d.claimLocally(key, d.cooldown)
	}

	ok, err := d.redis.SetNX(ctx, key, d.now().UnixMilli(), d.cooldown).Result()
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		d.markDegraded(err)
		return d.claimLocally(key, d.cooldown)
	}
	return ok
}

// claimLocally is the per-process fallback used while Redis is unreachable.
//
// It is weaker than the shared claim — a second process would not see it — but the worker
// that raises alerts is single-instance, so in practice this preserves the guarantee for as
// long as the outage lasts. What it does not survive is a restart, which is the cost of
// Redis being down rather than a flaw here.
func (d *Deduper) claimLocally(key string, ttl time.Duration) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.now()
	if expiry, seen := d.fallback[key]; seen && now.Before(expiry) {
		return false
	}

	// Sweeping on write keeps the map bounded without a background goroutine; the set is
	// small because every entry expires within a candle or two.
	if len(d.fallback) > 10_000 {
		for existing, expiry := range d.fallback {
			if now.After(expiry) {
				delete(d.fallback, existing)
			}
		}
	}

	d.fallback[key] = now.Add(ttl)
	return true
}

func (d *Deduper) markDegraded(cause error) {
	// Warning rather than error: alerts keep being deduped by the local fallback, so this
	// is reduced capability rather than a broken system.
	d.logger.Warn("alert dedupe degraded to the local fallback",
		slog.String("cause", cause.Error()),
		slog.String("effect", "dedupe state no longer survives a restart"),
	)
}

// dedupeTTL is how long one alert's key lives.
//
// It matches the candle it is keyed on, so the key expires exactly when a new candle could
// legitimately raise the same alert again. A fixed TTL would either hold a 5m key far too
// long or let a 1d key lapse mid-candle.
func dedupeTTL(timeframe indicators.Timeframe) time.Duration {
	duration := timeframe.DurationMs()
	if duration <= 0 {
		// A multi-timeframe alert is not scoped to one timeframe. The longest supported
		// candle is the safe floor: shorter would let one confirmation re-raise while it is
		// still the same event on the slowest timeframe involved.
		duration = indicators.TF1d.DurationMs()
	}

	// Twice the candle, so a key set just after a close still covers the whole of the next
	// one rather than expiring partway through it.
	ttl := 2 * time.Duration(duration) * time.Millisecond
	if ttl > MaxDedupeTTL {
		return MaxDedupeTTL
	}
	return ttl
}

// Reset clears every key for one owner. Used by tests; never by the worker, because
// forgetting what has fired is exactly what re-fires a user's history at them.
func (d *Deduper) Reset(ctx context.Context, owner string) error {
	if d.redis == nil {
		d.mu.Lock()
		d.fallback = map[string]time.Time{}
		d.mu.Unlock()
		return nil
	}

	for _, prefix := range []string{dedupeKeyPrefix, cooldownKeyPrefix} {
		iter := d.redis.Scan(ctx, 0, prefix+owner+":*", 100).Iterator()
		for iter.Next(ctx) {
			if err := d.redis.Del(ctx, iter.Val()).Err(); err != nil {
				return fmt.Errorf("delete %s: %w", iter.Val(), err)
			}
		}
		if err := iter.Err(); err != nil {
			return fmt.Errorf("scan %s: %w", prefix, err)
		}
	}
	return nil
}
