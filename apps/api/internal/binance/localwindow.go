package binance

import (
	"sync"
	"time"
)

// localWindow is the in-process rolling weight window used when Redis is unreachable.
//
// It is strictly a degradation: the budget stops being shared, so two processes running on
// the fallback would each spend the full ceiling. That is acceptable only because the
// worker driving ingestion is single-instance by design, and because the alternative —
// refusing all upstream traffic when the cache is down — takes the whole screener offline
// for a dependency that holds no authoritative data.
type localWindow struct {
	mu      sync.Mutex
	window  time.Duration
	entries []localEntry
	until   time.Time
}

type localEntry struct {
	at     time.Time
	weight int
}

func newLocalWindow(window time.Duration) *localWindow {
	return &localWindow{window: window}
}

// prune drops entries that have aged out. Callers hold the lock.
func (w *localWindow) prune(now time.Time) int {
	cutoff := now.Add(-w.window)
	kept := w.entries[:0]
	used := 0
	for _, entry := range w.entries {
		if entry.at.After(cutoff) {
			kept = append(kept, entry)
			used += entry.weight
		}
	}
	w.entries = kept
	return used
}

// reserve mirrors the Lua script's contract: it returns whether the weight was claimed,
// and if not, how long until it could be.
func (w *localWindow) reserve(now time.Time, weight, ceiling int) (granted bool, waitMs int64) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.until.IsZero() && now.Before(w.until) {
		return false, w.until.Sub(now).Milliseconds()
	}

	used := w.prune(now)

	if used+weight <= ceiling {
		w.entries = append(w.entries, localEntry{at: now, weight: weight})
		return true, 0
	}

	needToFree := used + weight - ceiling
	for _, entry := range w.entries {
		needToFree -= entry.weight
		if needToFree <= 0 {
			wait := entry.at.Add(w.window).Sub(now).Milliseconds()
			if wait < 0 {
				wait = 0
			}
			return false, wait
		}
	}

	return false, -1
}

// backoffUntil raises the pause deadline, never lowers it.
func (w *localWindow) backoffUntil(until time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if until.After(w.until) {
		w.until = until
	}
}

// snapshot reports used weight and the backoff deadline in epoch milliseconds.
func (w *localWindow) snapshot(now time.Time) (used int, backoffUntil int64) {
	w.mu.Lock()
	defer w.mu.Unlock()

	used = w.prune(now)
	if !w.until.IsZero() && now.Before(w.until) {
		backoffUntil = w.until.UnixMilli()
	}
	return used, backoffUntil
}
