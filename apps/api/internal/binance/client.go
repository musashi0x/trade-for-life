package binance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

const (
	// DefaultBaseURL is Binance's public spot REST host. Only public market-data endpoints
	// are used; no request ever carries an API key or a signature.
	DefaultBaseURL = "https://api.binance.com"

	// KlineLimit is the default kline fetch size for the system default EMA configuration.
	// It equals 2.5x the longest default EMA period, so that line has converged well past
	// its SMA seed. Binance charges the same weight for any limit in 101-500, so the
	// extra history is free for upstream — but every extra candle is also paid for in
	// Redis cache bytes, so per-timeframe callers should prefer KlineLimitFor.
	//
	// Deprecated: prefer KlineLimitFor(tf, longestEMA) so the count is sized to the
	// actually-required warm-up rather than the system default.
	KlineLimit = 500

	// KlineLimitFloor is the smallest count we will ever request. Below this the
	// "insufficient history" check inside the scan loop kicks in and treats the symbol
	// as unanalysable, so going lower would just lengthen the cold-start window.
	KlineLimitFloor = 100

	// KlineLimitCeiling matches Binance's upper bound. The API rejects larger limits.
	KlineLimitCeiling = 500

	// DefaultLongestEMA is the system-default longest EMA period. Callers that do not
	// have a per-user setting fall back to this.
	//
	// It must match the web's default ribbon (7·25·50·100·200): the web marks a series
	// with fewer than MIN_CANDLES_FOR_ANALYSIS (250) closed candles as insufficient
	// history, so sizing for 50 (125 candles) left every symbol unlisted.
	DefaultLongestEMA = 200

	// RequestMaxRetries bounds attempts per request.
	RequestMaxRetries = 3

	// maxResponseBytes bounds what is read from a response. exchangeInfo is ~23MB, which
	// is large but bounded; anything beyond this is a malformed or hostile response.
	maxResponseBytes = 64 << 20
)

// RateLimitError is Binance answering 429 or 418.
type RateLimitError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("binance rate limit hit (%d), retry after %s", e.Status, e.RetryAfter)
}

// HTTPError is any other non-2xx response.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("binance request failed: %d", e.Status)
}

// Client is the Binance REST client.
type Client struct {
	baseURL string
	http    *http.Client
	budget  *Budget
	logger  *slog.Logger
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error

	// failures coalesces repeated handled failures. Rate limiting and transport errors
	// repeat across every symbol of a sweep, and a line each would bury the stream.
	failures *logging.Throttle
}

// ClientOptions configures a Client.
type ClientOptions struct {
	BaseURL string
	HTTP    *http.Client
	Budget  *Budget
	Logger  *slog.Logger
	Now     func() time.Time
	Sleep   func(context.Context, time.Duration) error
	// FailureLogInterval bounds how often one repeating failure reports. Zero takes the
	// logging package's default.
	FailureLogInterval time.Duration
}

// NewClient builds a Binance client.
func NewClient(opts ClientOptions) *Client {
	if opts.BaseURL == "" {
		opts.BaseURL = DefaultBaseURL
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 30 * time.Second}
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
	return &Client{
		baseURL:  opts.BaseURL,
		http:     opts.HTTP,
		budget:   opts.Budget,
		logger:   opts.Logger,
		now:      opts.Now,
		sleep:    opts.Sleep,
		failures: logging.NewThrottle(opts.FailureLogInterval),
	}
}

// RetryDelay is the exponential backoff used when no Retry-After is supplied: 500ms, 1s, 2s.
func RetryDelay(attempt int) time.Duration {
	return time.Duration(500*(1<<attempt)) * time.Millisecond
}

// shouldRetry decides whether another attempt is worth making.
//
// A 4xx other than a rate limit is a request the server will reject identically every
// time, so retrying only burns budget.
func shouldRetry(err error, attempt int) bool {
	if attempt >= RequestMaxRetries-1 {
		return false
	}
	var rateLimit *RateLimitError
	if errors.As(err, &rateLimit) {
		return true
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Status >= 500
	}
	// Network-level failure.
	return true
}

// request performs one budgeted, retried GET and decodes the JSON body into out.
func (c *Client) request(ctx context.Context, path string, weight int, out any) error {
	endpoint := endpointOf(path)
	var lastErr error
	attempts := 0

	for attempt := 0; attempt < RequestMaxRetries; attempt++ {
		attempts++
		err := c.attempt(ctx, path, weight, attempt, out)
		if err == nil {
			// The endpoint is answering again, so the next failure starts a fresh streak
			// rather than inflating the count of one the client already recovered from.
			c.failures.Reset(failureKey(endpoint))
			c.failures.Reset(rateLimitKey(endpoint))
			return nil
		}
		lastErr = err

		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !shouldRetry(err, attempt) {
			break
		}

		delay := RetryDelay(attempt)
		var rateLimit *RateLimitError
		if errors.As(err, &rateLimit) {
			delay = rateLimit.RetryAfter
		}
		if err := c.sleep(ctx, delay); err != nil {
			return err
		}
	}

	// Warning rather than error: the caller contains this — one failing symbol is marked
	// errored for the cycle and the cycle continues. Error level is reserved for conditions
	// that stay broken without a human.
	c.failures.Warn(logging.FromContext(ctx), failureKey(endpoint), "binance request failed",
		slog.String("endpoint", endpoint),
		slog.Int("attempts", attempts),
		slog.String("error", lastErr.Error()),
	)

	return lastErr
}

// endpointOf strips the query string, so every symbol's kline request shares one throttle
// key rather than each getting its own line.
func endpointOf(path string) string {
	if q := strings.IndexByte(path, '?'); q >= 0 {
		return path[:q]
	}
	return path
}

func failureKey(endpoint string) string   { return "request:" + endpoint }
func rateLimitKey(endpoint string) string { return "ratelimit:" + endpoint }

func (c *Client) attempt(ctx context.Context, path string, weight, attempt int, out any) error {
	if c.budget != nil {
		release, err := c.budget.Acquire(ctx, weight)
		if err != nil {
			return err
		}
		defer release()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		// Drain before closing so the connection returns to the pool rather than being
		// torn down, which matters at a few hundred requests per sweep.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 {
		retryAfter := RetryDelay(attempt)
		if header := resp.Header.Get("Retry-After"); header != "" {
			if seconds, err := strconv.Atoi(header); err == nil && seconds >= 0 {
				retryAfter = time.Duration(seconds) * time.Second
			}
		}
		// The pause is global and shared: every process must stop, not just this one.
		if c.budget != nil {
			c.budget.Backoff(ctx, retryAfter)
		}

		// Rate limiting is handled by design — the backoff is the handling — so this is a
		// warning. It is throttled because a 429 during a sweep hits request after request.
		c.failures.Warn(logging.FromContext(ctx), rateLimitKey(endpointOf(path)),
			"binance rate limited, backing off",
			slog.String("endpoint", endpointOf(path)),
			slog.Int("status", resp.StatusCode),
			slog.Int64("backoff_ms", retryAfter.Milliseconds()),
			slog.Bool("retry_after_header", resp.Header.Get("Retry-After") != ""),
		)

		return &RateLimitError{Status: resp.StatusCode, RetryAfter: retryAfter}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &HTTPError{Status: resp.StatusCode, Body: string(body)}
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

// FetchExchangeInfo returns the raw symbol listing.
func (c *Client) FetchExchangeInfo(ctx context.Context) ([]RawExchangeSymbol, error) {
	var payload struct {
		Symbols []RawExchangeSymbol `json:"symbols"`
	}
	if err := c.request(ctx, "/api/v3/exchangeInfo", ExchangeInfoWeight, &payload); err != nil {
		return nil, err
	}
	return payload.Symbols, nil
}

// Fetch24hTickers returns the 24-hour ticker snapshot for every symbol.
func (c *Client) Fetch24hTickers(ctx context.Context) ([]RawTicker, error) {
	var tickers []RawTicker
	if err := c.request(ctx, "/api/v3/ticker/24hr", Ticker24hAllWeight, &tickers); err != nil {
		return nil, err
	}
	return tickers, nil
}

// FetchUniverse builds the filtered scan universe.
func (c *Client) FetchUniverse(ctx context.Context, options UniverseFilterOptions) ([]SymbolInfo, bool, error) {
	// Sequential rather than concurrent: both calls draw on the same weight budget, so
	// running them together only makes the second wait inside Acquire rather than here,
	// while making the failure path harder to reason about.
	symbols, err := c.FetchExchangeInfo(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("fetch exchange info: %w", err)
	}
	tickers, err := c.Fetch24hTickers(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("fetch 24h tickers: %w", err)
	}

	universe, truncated := BuildUniverse(symbols, tickers, options)
	if truncated {
		c.logger.Warn("scan universe truncated to the configured maximum",
			slog.Int("max_symbols", options.MaxSymbols),
			slog.Int("eligible_before_truncation", len(symbols)),
		)
	}
	return universe, truncated, nil
}

// RawKline is Binance's mixed-type kline array. Only the leading fields are read.
type RawKline []json.RawMessage

// FetchKlines returns the closed candles for a symbol and timeframe.
func (c *Client) FetchKlines(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, error) {
	// Validated before any network call is issued, so an unsupported timeframe can never
	// reach Binance.
	meta, err := indicators.Meta(string(timeframe))
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	query.Set("symbol", symbol)
	query.Set("interval", meta.Interval)
	query.Set("limit", strconv.Itoa(KlineLimitFor(timeframe, DefaultLongestEMA)))

	var raw []RawKline
	if err := c.request(ctx, "/api/v3/klines?"+query.Encode(), KlineRequestWeight, &raw); err != nil {
		return nil, err
	}

	return ParseKlines(raw, c.now().UnixMilli())
}

// KlineLimitFor returns the smallest candle count that satisfies the 2.5x longest-EMA
// seed rule for the given timeframe, clamped to [KlineLimitFloor, KlineLimitCeiling].
//
// A malformed timeframe or a non-positive longestEMA returns 0, which the caller should
// treat as "do not fetch". A longestEMA larger than the system default (e.g. a user with
// ema_periods=[200]) lifts the ceiling proportionally so the indicator still has enough
// warm-up.
//
// The 2.5x factor is the same rule the old KlineLimit constant encoded for the system
// default of 50 — see the KlineLimit doc comment.
func KlineLimitFor(timeframe indicators.Timeframe, longestEMA int) int {
	if longestEMA <= 0 {
		return 0
	}
	if _, err := indicators.Meta(string(timeframe)); err != nil {
		return 0
	}
	limit := (2 * longestEMA) + (longestEMA / 2) // 2.5x without float math
	if limit < KlineLimitFloor {
		return KlineLimitFloor
	}
	if limit > KlineLimitCeiling {
		return KlineLimitCeiling
	}
	return limit
}

// ParseKlines converts raw kline arrays into candles, dropping the final entry when it is
// still open.
//
// Every downstream computation depends on closed candles only: an in-progress candle
// repaints, and classifying on it would make trend states flicker between scans.
func ParseKlines(raw []RawKline, nowMs int64) ([]indicators.Candle, error) {
	candles := make([]indicators.Candle, 0, len(raw))

	for i, k := range raw {
		if len(k) < 7 {
			return nil, fmt.Errorf("kline %d has %d fields, want at least 7", i, len(k))
		}

		openTime, err := jsonInt(k[0])
		if err != nil {
			return nil, fmt.Errorf("kline %d open time: %w", i, err)
		}
		closeTime, err := jsonInt(k[6])
		if err != nil {
			return nil, fmt.Errorf("kline %d close time: %w", i, err)
		}
		open, err := jsonFloatString(k[1])
		if err != nil {
			return nil, fmt.Errorf("kline %d open: %w", i, err)
		}
		high, err := jsonFloatString(k[2])
		if err != nil {
			return nil, fmt.Errorf("kline %d high: %w", i, err)
		}
		low, err := jsonFloatString(k[3])
		if err != nil {
			return nil, fmt.Errorf("kline %d low: %w", i, err)
		}
		closePrice, err := jsonFloatString(k[4])
		if err != nil {
			return nil, fmt.Errorf("kline %d close: %w", i, err)
		}
		volume, err := jsonFloatString(k[5])
		if err != nil {
			return nil, fmt.Errorf("kline %d volume: %w", i, err)
		}

		candles = append(candles, indicators.Candle{
			OpenTime:  openTime,
			Open:      open,
			High:      high,
			Low:       low,
			Close:     closePrice,
			Volume:    volume,
			CloseTime: closeTime,
		})
	}

	if n := len(candles); n > 0 && candles[n-1].CloseTime >= nowMs {
		candles = candles[:n-1]
	}

	return candles, nil
}

// jsonInt decodes a JSON number into an int64.
func jsonInt(raw json.RawMessage) (int64, error) {
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, err
	}
	return v, nil
}

// jsonFloatString decodes a Binance price field, which arrives as a quoted string.
func jsonFloatString(raw json.RawMessage) (float64, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		// Tolerate a bare number in case Binance ever stops quoting these.
		var f float64
		if numErr := json.Unmarshal(raw, &f); numErr == nil {
			return f, nil
		}
		return 0, err
	}
	return strconv.ParseFloat(s, 64)
}
