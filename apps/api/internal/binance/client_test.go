package binance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// rawKline builds Binance's mixed-type array: numeric times, quoted prices.
func rawKline(openTime int64, open, high, low, closePrice, volume string, closeTime int64) []any {
	return []any{openTime, open, high, low, closePrice, volume, closeTime,
		"0", 0, "0", "0", "0"}
}

func toRawKlines(t *testing.T, entries ...[]any) []binance.RawKline {
	t.Helper()
	encoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw []binance.RawKline
	if err := json.Unmarshal(encoded, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return raw
}

// An in-progress candle repaints. Classifying on it would make trend states flicker
// between scans, so the final entry is dropped whenever it has not closed yet.
func TestParseKlinesDropsTheInProgressCandle(t *testing.T) {
	now := int64(1_000_000)
	raw := toRawKlines(t,
		rawKline(0, "1", "2", "0.5", "1.5", "10", 100),
		rawKline(100, "1.5", "3", "1", "2", "20", 200),
		// Closes in the future: still open.
		rawKline(200, "2", "4", "2", "3", "30", now+500),
	)

	candles, err := binance.ParseKlines(raw, now)
	if err != nil {
		t.Fatalf("ParseKlines: %v", err)
	}
	if len(candles) != 2 {
		t.Fatalf("got %d candles, want 2", len(candles))
	}
	if candles[1].CloseTime != 200 {
		t.Errorf("newest closeTime = %d, want 200", candles[1].CloseTime)
	}
}

func TestParseKlinesKeepsAFullyClosedSeries(t *testing.T) {
	raw := toRawKlines(t,
		rawKline(0, "1", "2", "0.5", "1.5", "10", 100),
		rawKline(100, "1.5", "3", "1", "2", "20", 200),
	)

	candles, err := binance.ParseKlines(raw, 1_000_000)
	if err != nil {
		t.Fatalf("ParseKlines: %v", err)
	}
	if len(candles) != 2 {
		t.Fatalf("got %d candles, want 2", len(candles))
	}
	if candles[0].Open != 1 || candles[0].High != 2 || candles[0].Low != 0.5 ||
		candles[0].Close != 1.5 || candles[0].Volume != 10 {
		t.Errorf("quoted price fields did not parse: %+v", candles[0])
	}
}

func TestParseKlinesRejectsAMalformedEntry(t *testing.T) {
	var raw []binance.RawKline
	if err := json.Unmarshal([]byte(`[[1,"2","3"]]`), &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, err := binance.ParseKlines(raw, 1_000); err == nil {
		t.Fatal("ParseKlines accepted a 3-field kline")
	}
}

func TestFetchKlinesRejectsAnUnsupportedTimeframeBeforeAnyRequest(t *testing.T) {
	var called atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
	}))
	defer server.Close()

	client := binance.NewClient(binance.ClientOptions{BaseURL: server.URL})
	if _, err := client.FetchKlines(context.Background(), "BTCUSDT", indicators.Timeframe("3m")); err == nil {
		t.Fatal("expected an unsupported-timeframe error")
	}
	if called.Load() != 0 {
		t.Errorf("issued %d requests for an unsupported timeframe, want 0", called.Load())
	}
}

func TestRetriesOnServerErrorThenSucceeds(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode([]any{
			rawKline(0, "1", "2", "0.5", "1.5", "10", 100),
			rawKline(100, "1.5", "3", "1", "2", "20", 200),
		})
	}))
	defer server.Close()

	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Sleep:   func(context.Context, time.Duration) error { return nil },
		Now:     func() time.Time { return time.UnixMilli(1_000_000) },
	})

	candles, err := client.FetchKlines(context.Background(), "BTCUSDT", indicators.TF1h)
	if err != nil {
		t.Fatalf("FetchKlines: %v", err)
	}
	if len(candles) != 2 {
		t.Errorf("got %d candles, want 2", len(candles))
	}
	if attempts.Load() != 3 {
		t.Errorf("attempts = %d, want 3", attempts.Load())
	}
}

// A 4xx other than a rate limit will be rejected identically every time, so retrying only
// burns budget against a per-IP limit.
func TestDoesNotRetryOnClientError(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})

	_, err := client.FetchKlines(context.Background(), "BTCUSDT", indicators.TF1h)
	var httpErr *binance.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want an HTTPError with status 400", err)
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1", attempts.Load())
	}
}

func TestRateLimitResponseHonoursRetryAfter(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode([]any{rawKline(0, "1", "2", "0.5", "1.5", "10", 100)})
	}))
	defer server.Close()

	var slept []time.Duration
	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
		Now: func() time.Time { return time.UnixMilli(1_000_000) },
	})

	if _, err := client.FetchKlines(context.Background(), "BTCUSDT", indicators.TF1h); err != nil {
		t.Fatalf("FetchKlines: %v", err)
	}
	if len(slept) != 1 || slept[0] != 7*time.Second {
		t.Errorf("slept = %v, want a single 7s pause from the Retry-After header", slept)
	}
}

// Without a Retry-After header the client must still back off rather than hammering.
func TestRateLimitWithoutRetryAfterFallsBackToExponentialBackoff(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(418)
	}))
	defer server.Close()

	var slept []time.Duration
	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	})

	_, err := client.FetchKlines(context.Background(), "BTCUSDT", indicators.TF1h)
	var rateLimit *binance.RateLimitError
	if !errors.As(err, &rateLimit) || rateLimit.Status != 418 {
		t.Fatalf("err = %v, want a RateLimitError with status 418", err)
	}
	want := []time.Duration{binance.RetryDelay(0), binance.RetryDelay(1)}
	if len(slept) != len(want) {
		t.Fatalf("slept = %v, want %v", slept, want)
	}
	for i := range want {
		if slept[i] != want[i] {
			t.Fatalf("slept = %v, want %v", slept, want)
		}
	}
}

// captureLogger collects emitted lines so a test can assert on level and occurrence count.
func captureLogger(t *testing.T) (*slog.Logger, func() []map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelDebug, Writer: &buf,
	})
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

func linesWithMessage(lines []map[string]any, msg string) []map[string]any {
	var matched []map[string]any
	for _, line := range lines {
		if line["msg"] == msg {
			matched = append(matched, line)
		}
	}
	return matched
}

// Rate limiting is handled by design, so it is a warning — and repeated identical failures
// are coalesced with a count rather than emitting a line per retry.
func TestRateLimitingIsLoggedOnceAtWarningWithAnOccurrenceCount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	logger, lines := captureLogger(t)
	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Logger:  logger,
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})

	// Three attempts inside one call, all rate limited.
	_, err := client.FetchKlines(logging.WithLogger(context.Background(), logger),
		"BTCUSDT", indicators.TF1h)
	if err == nil {
		t.Fatal("FetchKlines succeeded against a server that only returns 429")
	}

	rateLimited := linesWithMessage(lines(), "binance rate limited, backing off")
	if len(rateLimited) != 1 {
		t.Fatalf("emitted %d rate-limit lines for %d retries, want 1",
			len(rateLimited), binance.RequestMaxRetries)
	}
	if rateLimited[0]["level"] != "WARN" {
		t.Errorf("level = %v, want WARN — rate limiting is handled, not unrecovered",
			rateLimited[0]["level"])
	}
	if rateLimited[0]["backoff_ms"] != float64(1000) {
		t.Errorf("backoff_ms = %v, want 1000", rateLimited[0]["backoff_ms"])
	}

	// The exhausted request is also reported, and also as a warning: the caller contains it
	// by marking the symbol errored and continuing.
	failures := linesWithMessage(lines(), "binance request failed")
	if len(failures) != 1 {
		t.Fatalf("emitted %d request-failure lines, want 1", len(failures))
	}
	if failures[0]["level"] != "WARN" {
		t.Errorf("level = %v, want WARN", failures[0]["level"])
	}
	if failures[0]["attempts"] != float64(binance.RequestMaxRetries) {
		t.Errorf("attempts = %v, want %d", failures[0]["attempts"], binance.RequestMaxRetries)
	}
}

// Each reported line carries how many times the failure has happened, so a reader can tell
// one flap from a sustained outage without correlating timestamps.
func TestRepeatedRateLimitingReportsAnOccurrenceCount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	logger, lines := captureLogger(t)
	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Logger:  logger,
		Sleep:   func(context.Context, time.Duration) error { return nil },
		// Reporting every occurrence, so the count is observable line by line rather than
		// only after a wall-clock interval.
		FailureLogInterval: time.Nanosecond,
	})

	_, _ = client.FetchKlines(logging.WithLogger(context.Background(), logger),
		"BTCUSDT", indicators.TF1h)

	rateLimited := linesWithMessage(lines(), "binance rate limited, backing off")
	if len(rateLimited) != binance.RequestMaxRetries {
		t.Fatalf("emitted %d rate-limit lines, want %d", len(rateLimited), binance.RequestMaxRetries)
	}
	for i, line := range rateLimited {
		if line["occurrences"] != float64(i+1) {
			t.Errorf("line %d occurrences = %v, want %d", i, line["occurrences"], i+1)
		}
	}
}

// A successful request ends the streak, so the next failure reports immediately instead of
// being folded into a count for an outage that is over.
func TestASuccessfulRequestResetsTheFailureStreak(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode([]any{rawKline(0, "1", "2", "0.5", "1.5", "10", 100)})
	}))
	defer server.Close()

	logger, lines := captureLogger(t)
	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Logger:  logger,
		Now:     func() time.Time { return time.UnixMilli(1_000_000) },
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})
	ctx := logging.WithLogger(context.Background(), logger)

	if _, err := client.FetchKlines(ctx, "BTCUSDT", indicators.TF1h); err == nil {
		t.Fatal("the first fetch was expected to fail")
	}

	fail.Store(false)
	if _, err := client.FetchKlines(ctx, "BTCUSDT", indicators.TF1h); err != nil {
		t.Fatalf("the recovered fetch failed: %v", err)
	}

	fail.Store(true)
	if _, err := client.FetchKlines(ctx, "BTCUSDT", indicators.TF1h); err == nil {
		t.Fatal("the third fetch was expected to fail")
	}

	rateLimited := linesWithMessage(lines(), "binance rate limited, backing off")
	if len(rateLimited) != 2 {
		t.Fatalf("emitted %d rate-limit lines across two separate streaks, want 2",
			len(rateLimited))
	}
	if rateLimited[1]["occurrences"] != float64(1) {
		t.Errorf("occurrences after recovery = %v, want 1 — the streak did not reset",
			rateLimited[1]["occurrences"])
	}
}

func TestNoRequestCarriesCredentials(t *testing.T) {
	var seen http.Header
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		query = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode([]any{})
	}))
	defer server.Close()

	client := binance.NewClient(binance.ClientOptions{BaseURL: server.URL})
	if _, err := client.FetchKlines(context.Background(), "BTCUSDT", indicators.TF1h); err != nil {
		t.Fatalf("FetchKlines: %v", err)
	}

	for _, header := range []string{"X-MBX-APIKEY", "Authorization"} {
		if seen.Get(header) != "" {
			t.Errorf("request carried %s", header)
		}
	}
	for _, param := range []string{"signature", "apiKey", "timestamp"} {
		if containsParam(query, param) {
			t.Errorf("request carried the %q parameter: %s", param, query)
		}
	}
}

func containsParam(query, name string) bool {
	values, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	_, ok := values[name]
	return ok
}

// KlineLimitFor applies the 2.5x longest-EMA rule and clamps to the Binance API's 100-500
// range. A default user (longest EMA = 50) gets 125 candles for every supported timeframe;
// aggressive short-EMA users stay at the floor of 100, and aggressive long-EMA users stay
// at the Binance ceiling of 500.
func TestKlineLimitForAppliesTheTwoPointFiveTimesLongestEMARule(t *testing.T) {
	cases := []struct {
		name       string
		timeframe  indicators.Timeframe
		longestEMA int
		want       int
	}{
		{"default 50-period on 5m", indicators.TF5m, 50, 125},
		{"default 50-period on 1d", indicators.TF1d, 50, 125},
		{"aggressive 20-period on 1h floors at 100", indicators.TF1h, 20, 100},
		{"tiny 8-period on 5m floors at 100", indicators.TF5m, 8, 100},
		{"custom 200-period on 1h ceilings at 500", indicators.TF1h, 200, 500},
		{"huge 1000-period on 1d ceilings at 500", indicators.TF1d, 1000, 500},
		{"non-positive longest EMA returns 0", indicators.TF1h, 0, 0},
		{"negative longest EMA returns 0", indicators.TF1h, -1, 0},
		{"malformed timeframe returns 0", indicators.Timeframe("3m"), 50, 0},
		{"empty timeframe returns 0", indicators.Timeframe(""), 50, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := binance.KlineLimitFor(tc.timeframe, tc.longestEMA); got != tc.want {
				t.Errorf("KlineLimitFor(%q, %d) = %d, want %d",
					tc.timeframe, tc.longestEMA, got, tc.want)
			}
		})
	}
}

// The default fetch must leave the web enough closed candles to classify its default
// ribbon: MIN_CANDLES_FOR_ANALYSIS (250) after the still-open final candle is dropped.
// Sizing for a 50-period default returned 124, and the scanner listed nothing.
func TestDefaultLongestEMAFetchCoversTheWebAnalysisMinimum(t *testing.T) {
	const webMinCandlesForAnalysis = 250
	for _, tf := range []indicators.Timeframe{indicators.TF5m, indicators.TF1h, indicators.TF1d} {
		if got := binance.KlineLimitFor(tf, binance.DefaultLongestEMA); got-1 < webMinCandlesForAnalysis {
			t.Errorf("KlineLimitFor(%q, DefaultLongestEMA) = %d, want at least %d closed candles",
				tf, got, webMinCandlesForAnalysis)
		}
	}
}

// The default KlineLimit constant is preserved as a documented alias for the default
// longest-EMA setting, so callers that have not migrated still build.
func TestDefaultKlineLimitMatchesTheTwoPointFiveTimesLongestEMARuleFor50(t *testing.T) {
	if binance.KlineLimitFor(indicators.TF1h, 50) > binance.KlineLimit {
		t.Errorf("KlineLimitFor(1h, 50) = %d, want <= KlineLimit (%d)",
			binance.KlineLimitFor(indicators.TF1h, 50), binance.KlineLimit)
	}
}
