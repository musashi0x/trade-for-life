package httpx

import (
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
)

// Public endpoints are limited per address rather than per account, because they have no
// account: the limit is what keeps one caller from spending the shared Binance weight
// budget on everyone else's behalf.
//
// The sustained rate is set from what one scanning tab legitimately needs, not from an
// abstract sense of "reasonable". A cold-start sweep is one request per symbol per
// timeframe — roughly 2000 for the full universe across five timeframes — and the old
// browser-side path could issue about 450 of those a minute against Binance's weight
// budget. A limit below that would make moving to this API a visible regression, and most
// of these requests are Redis reads that cost the backend almost nothing.
const (
	DefaultPublicRateLimitPerMinute = 600
	DefaultPublicRateLimitBurst     = 120
)

// maxTrackedAddresses bounds the limiter's memory. The key space is caller-controlled, so
// without a bound a spray of source addresses is itself the attack.
const maxTrackedAddresses = 8192

// RateLimiter is a token bucket per key.
//
// It is per-process rather than shared through Redis. That is a deliberate trade: the
// limiter sits on the hot path of every public request, and a Redis round trip there would
// add latency and a failure mode to the very endpoints that are supposed to keep serving
// when Redis is down. The cost is that the effective limit scales with replica count, which
// is acceptable because this bounds abuse rather than metering a quota — the hard ceiling
// on upstream load is the shared weight budget, which is genuinely shared.
type RateLimiter struct {
	// refillPerSecond is how fast a bucket recovers; burst is its capacity.
	refillPerSecond float64
	burst           float64
	now             func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens   float64
	lastSeen time.Time
}

// NewRateLimiter builds a limiter allowing ratePerMinute sustained with the given burst.
// Non-positive values take the documented defaults.
func NewRateLimiter(ratePerMinute, burst int) *RateLimiter {
	return newRateLimiter(ratePerMinute, burst, time.Now)
}

func newRateLimiter(ratePerMinute, burst int, now func() time.Time) *RateLimiter {
	if ratePerMinute <= 0 {
		ratePerMinute = DefaultPublicRateLimitPerMinute
	}
	if burst <= 0 {
		burst = DefaultPublicRateLimitBurst
	}
	if now == nil {
		now = time.Now
	}
	return &RateLimiter{
		refillPerSecond: float64(ratePerMinute) / 60,
		burst:           float64(burst),
		now:             now,
		buckets:         map[string]*bucket{},
	}
}

// Allow consumes one token for key, reporting how long the caller must wait when there is
// none to consume.
func (l *RateLimiter) Allow(key string) (allowed bool, retryAfter time.Duration) {
	return l.AllowN(key, 1)
}

// AllowN consumes n tokens for key, or none at all.
//
// A request the caller cannot afford is rejected whole rather than partly paid for, so a
// rejection never costs allowance. n is clamped to the burst: a cost larger than the bucket
// could never be paid and would lock the caller out for good. Non-positive n counts as one.
func (l *RateLimiter) AllowN(key string, n int) (allowed bool, retryAfter time.Duration) {
	cost := math.Min(float64(max(n, 1)), l.burst)
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.buckets[key]
	if !ok {
		l.pruneLocked(now)
		entry = &bucket{tokens: l.burst}
		l.buckets[key] = entry
	} else {
		elapsed := now.Sub(entry.lastSeen).Seconds()
		entry.tokens = math.Min(l.burst, entry.tokens+elapsed*l.refillPerSecond)
	}
	entry.lastSeen = now

	if entry.tokens < cost {
		wait := time.Duration((cost-entry.tokens)/l.refillPerSecond*float64(time.Second)) + time.Second
		return false, wait
	}

	entry.tokens -= cost
	return true, 0
}

// pruneLocked drops buckets that have refilled completely, which is the same as having no
// record of the caller at all. Callers hold the lock.
func (l *RateLimiter) pruneLocked(now time.Time) {
	if len(l.buckets) < maxTrackedAddresses {
		return
	}
	// Time to refill a full bucket from empty; past it an entry carries no information.
	idle := time.Duration(l.burst/l.refillPerSecond) * time.Second
	for key, entry := range l.buckets {
		if now.Sub(entry.lastSeen) >= idle {
			delete(l.buckets, key)
		}
	}
	// Every tracked caller is active, so the map is not stale — it is under a distributed
	// flood. Clearing it forfeits accounting rather than growing without bound; the limit
	// re-establishes itself within one burst.
	if len(l.buckets) >= maxTrackedAddresses {
		l.buckets = map[string]*bucket{}
	}
}

// RateLimitByAddress rejects callers exceeding the public request rate.
//
// The address comes from Echo's RealIP, which honours the proxy headers Railway sets. That
// is spoofable by a caller that can forge those headers, which is why this is a containment
// measure and not an authorization one.
func RateLimitByAddress(limiter *RateLimiter) echo.MiddlewareFunc {
	return RateLimitByAddressCost(limiter, nil)
}

// RateLimitByAddressCost is RateLimitByAddress with a per-request cost, for routes where one
// request stands in for many: a batch read is charged for the series it asks for, so
// batching cuts request count without widening what one address may read. A nil cost
// charges one token per request.
func RateLimitByAddressCost(
	limiter *RateLimiter, cost func(echo.Context) int,
) echo.MiddlewareFunc {
	return rateLimit(limiter,
		func(c echo.Context) string { return c.RealIP() },
		cost,
		"too many requests from this address")
}

// RateLimitByKey rejects callers exceeding a rate measured against a key the caller cannot
// choose — the verified account, for the authenticated endpoints.
//
// Keyed by account rather than by address so that one account hammering the API from many
// addresses is still limited, and so that many users behind one office NAT are not limited
// as though they were one caller.
func RateLimitByKey(limiter *RateLimiter, key func(echo.Context) string) echo.MiddlewareFunc {
	return rateLimit(limiter, key, nil, "too many requests for this account")
}

func rateLimit(
	limiter *RateLimiter, key func(echo.Context) string, cost func(echo.Context) int,
	message string,
) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			n := 1
			if cost != nil {
				n = cost(c)
			}
			allowed, retryAfter := limiter.AllowN(key(c), n)
			if allowed {
				return next(c)
			}

			seconds := int(math.Ceil(retryAfter.Seconds()))
			if seconds < 1 {
				seconds = 1
			}
			// Set on the response rather than only in the envelope: a client backing off
			// correctly should not have to parse the body to find out how long.
			c.Response().Header().Set("Retry-After", strconv.Itoa(seconds))

			// The work is not performed: rejecting after doing it would spend the very
			// budget the limit exists to protect.
			return RateLimited(message).WithDetail("retry_after_seconds", seconds)
		}
	}
}
