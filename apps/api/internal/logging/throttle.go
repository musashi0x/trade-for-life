package logging

import (
	"log/slog"
	"sync"
	"time"
)

// DefaultThrottleInterval is how long a Throttle coalesces repeats of the same failure.
//
// One minute is short enough that a persistent problem stays visible in a live tail and
// long enough that a symbol failing on every retry of every cycle produces a handful of
// lines rather than hundreds.
const DefaultThrottleInterval = time.Minute

// maxThrottleKeys bounds the tracked set. Keys derive from upstream failures, some of which
// carry a symbol, so an unbounded map is a slow leak on a long-running worker.
const maxThrottleKeys = 1024

// Throttle turns a burst of identical handled failures into one warning line carrying an
// occurrence count.
//
// Rate limiting, backoff, and stream reconnection are all conditions the system recovers
// from by design, so they are warnings rather than errors — but they also repeat, and a
// line per occurrence buries everything else in the stream and outruns retention. The first
// occurrence is emitted immediately so the condition is never invisible; repeats inside the
// interval are counted and reported on the next line.
//
// A Throttle is safe for concurrent use.
type Throttle struct {
	interval time.Duration
	now      func() time.Time

	mu      sync.Mutex
	entries map[string]*throttleEntry
}

type throttleEntry struct {
	// occurrences counts the whole streak, so a reported line says how bad it has been
	// rather than how many landed in the last interval.
	occurrences int
	startedAt   time.Time
	lastSeen    time.Time
	nextReport  time.Time
}

// NewThrottle builds a Throttle. A non-positive interval takes the default.
func NewThrottle(interval time.Duration) *Throttle {
	return newThrottle(interval, time.Now)
}

func newThrottle(interval time.Duration, now func() time.Time) *Throttle {
	if interval <= 0 {
		interval = DefaultThrottleInterval
	}
	if now == nil {
		now = time.Now
	}
	return &Throttle{interval: interval, now: now, entries: map[string]*throttleEntry{}}
}

// Warn emits a warning for the failure identified by key, or counts it against the line
// already emitted for that key inside the current interval.
//
// The emitted line carries `occurrences` — the number of times this failure has happened
// since the streak began — and `streak_ms`, so a reader can tell one flap from a sustained
// outage without correlating timestamps.
func (t *Throttle) Warn(logger *slog.Logger, key, msg string, attrs ...slog.Attr) {
	if logger == nil {
		logger = slog.Default()
	}

	occurrences, streak, report := t.record(key)
	if !report {
		return
	}

	all := make([]any, 0, len(attrs)+2)
	for _, attr := range attrs {
		all = append(all, attr)
	}
	all = append(all,
		slog.Int("occurrences", occurrences),
		slog.Int64("streak_ms", streak.Milliseconds()),
	)
	logger.Warn(msg, all...)
}

// record folds one occurrence in and reports whether it should be emitted.
func (t *Throttle) record(key string) (occurrences int, streak time.Duration, report bool) {
	now := t.now()

	t.mu.Lock()
	defer t.mu.Unlock()

	entry, ok := t.entries[key]
	if !ok {
		t.pruneLocked(now)
		entry = &throttleEntry{startedAt: now}
		t.entries[key] = entry
	}

	entry.occurrences++
	entry.lastSeen = now

	if now.Before(entry.nextReport) {
		return entry.occurrences, now.Sub(entry.startedAt), false
	}
	entry.nextReport = now.Add(t.interval)
	return entry.occurrences, now.Sub(entry.startedAt), true
}

// Reset clears the streak for a key, so the next failure is reported immediately rather
// than being folded into a streak the system has already recovered from.
func (t *Throttle) Reset(key string) {
	t.mu.Lock()
	delete(t.entries, key)
	t.mu.Unlock()
}

// pruneLocked drops entries that have gone quiet, and only once the map has grown enough
// to be worth the scan. Callers hold the lock.
func (t *Throttle) pruneLocked(now time.Time) {
	if len(t.entries) < maxThrottleKeys {
		return
	}
	// An entry untouched for several intervals describes a failure that stopped; keeping it
	// would only suppress the first line of the next streak.
	cutoff := now.Add(-4 * t.interval)
	for key, entry := range t.entries {
		if entry.lastSeen.Before(cutoff) {
			delete(t.entries, key)
		}
	}
	// Everything is recent, which means the key space itself is unbounded rather than the
	// failure being sustained. Dropping the whole set is a bounded, self-correcting reset:
	// the streaks that are still live re-report on their next occurrence.
	if len(t.entries) >= maxThrottleKeys {
		t.entries = map[string]*throttleEntry{}
	}
}
