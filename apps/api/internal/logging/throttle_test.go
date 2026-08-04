package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
	"time"
)

// throttleLogger captures emitted lines so a test can assert on the count and the
// occurrence attribute rather than on formatting.
func throttleLogger(t *testing.T) (*slog.Logger, func() []map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	logger := New(Options{Service: "test", Level: slog.LevelDebug, Writer: &buf})

	return logger, func() []map[string]any {
		var lines []map[string]any
		decoder := json.NewDecoder(bytes.NewReader(buf.Bytes()))
		for decoder.More() {
			var line map[string]any
			if err := decoder.Decode(&line); err != nil {
				t.Fatalf("decode log line: %v", err)
			}
			lines = append(lines, line)
		}
		return lines
	}
}

// The first occurrence must never be suppressed: a condition that only ever happens once
// would otherwise be invisible.
func TestThrottleEmitsTheFirstOccurrenceImmediately(t *testing.T) {
	logger, lines := throttleLogger(t)
	now := time.Unix(1_700_000_000, 0)
	throttle := newThrottle(time.Minute, func() time.Time { return now })

	throttle.Warn(logger, "binance:429", "binance rate limited", slog.Int("status", 429))

	got := lines()
	if len(got) != 1 {
		t.Fatalf("emitted %d lines, want 1", len(got))
	}
	if got[0]["occurrences"] != float64(1) {
		t.Errorf("occurrences = %v, want 1", got[0]["occurrences"])
	}
	if got[0]["level"] != "WARN" {
		t.Errorf("level = %v, want WARN — a handled failure is not an error", got[0]["level"])
	}
}

func TestThrottleCoalescesRepeatsAndReportsTheCount(t *testing.T) {
	logger, lines := throttleLogger(t)
	now := time.Unix(1_700_000_000, 0)
	throttle := newThrottle(time.Minute, func() time.Time { return now })

	// One line, then nine suppressed inside the interval.
	for i := 0; i < 10; i++ {
		throttle.Warn(logger, "binance:429", "binance rate limited")
		now = now.Add(time.Second)
	}

	if got := lines(); len(got) != 1 {
		t.Fatalf("emitted %d lines for a 10-occurrence streak inside one interval, want 1", len(got))
	}

	// Past the interval the streak reports again, carrying the whole count.
	now = now.Add(time.Minute)
	throttle.Warn(logger, "binance:429", "binance rate limited")

	got := lines()
	if len(got) != 2 {
		t.Fatalf("emitted %d lines, want 2", len(got))
	}
	if got[1]["occurrences"] != float64(11) {
		t.Errorf("occurrences = %v, want 11 for the whole streak", got[1]["occurrences"])
	}
	if got[1]["streak_ms"] != float64(70_000) {
		t.Errorf("streak_ms = %v, want 70000", got[1]["streak_ms"])
	}
}

// Distinct failures must not suppress each other, or one noisy symbol hides every other.
func TestThrottleKeysAreIndependent(t *testing.T) {
	logger, lines := throttleLogger(t)
	now := time.Unix(1_700_000_000, 0)
	throttle := newThrottle(time.Minute, func() time.Time { return now })

	throttle.Warn(logger, "shard:0", "kline stream disconnected")
	throttle.Warn(logger, "shard:1", "kline stream disconnected")

	if got := lines(); len(got) != 2 {
		t.Fatalf("emitted %d lines for two distinct keys, want 2", len(got))
	}
}

// Recovery ends the streak, so the next failure is reported rather than folded into a
// count the system already recovered from.
func TestThrottleResetRestartsTheStreak(t *testing.T) {
	logger, lines := throttleLogger(t)
	now := time.Unix(1_700_000_000, 0)
	throttle := newThrottle(time.Minute, func() time.Time { return now })

	throttle.Warn(logger, "shard:0", "kline stream disconnected")
	throttle.Reset("shard:0")
	now = now.Add(time.Second)
	throttle.Warn(logger, "shard:0", "kline stream disconnected")

	got := lines()
	if len(got) != 2 {
		t.Fatalf("emitted %d lines, want 2", len(got))
	}
	if got[1]["occurrences"] != float64(1) {
		t.Errorf("occurrences = %v after a reset, want 1", got[1]["occurrences"])
	}
}

func TestThrottleBoundsItsKeySpace(t *testing.T) {
	logger, _ := throttleLogger(t)
	now := time.Unix(1_700_000_000, 0)
	throttle := newThrottle(time.Minute, func() time.Time { return now })

	for i := 0; i < maxThrottleKeys*2; i++ {
		throttle.Warn(logger, string(rune(i))+"-key", "upstream failure")
	}

	throttle.mu.Lock()
	tracked := len(throttle.entries)
	throttle.mu.Unlock()

	if tracked > maxThrottleKeys {
		t.Errorf("tracking %d keys, want at most %d", tracked, maxThrottleKeys)
	}
}
