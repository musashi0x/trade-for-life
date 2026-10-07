package binance

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// Price feed defaults.
const (
	// DefaultPriceFeedReadTimeout bounds how long the mini-ticker connection may sit silent
	// before it is treated as dead.
	//
	// It is much tighter than the kline pool's readTimeout because this stream is never
	// quiet: Binance pushes the array every second whenever any symbol traded, which on the
	// whole spot market is always. Thirty seconds of silence is a half-open connection, and
	// waiting the kline pool's seventy would leave every paper price stale for a minute
	// before anything noticed.
	DefaultPriceFeedReadTimeout = 30 * time.Second

	// DefaultPriceFeedHealthyAfter is how long a connection must stay up before its drop
	// resets the reconnect backoff.
	//
	// Resetting on every successful dial — what the kline pool does — would turn a server
	// that accepts the connection and immediately closes it (a connection limit, an IP
	// ban) into a reconnect every second. Requiring a healthy period keeps the backoff
	// growing through that, while a connection that lived for its full 24 hours still
	// reconnects at once.
	DefaultPriceFeedHealthyAfter = time.Minute
)

// PriceFeedOptions configures a PriceFeed.
type PriceFeedOptions struct {
	// BaseURL is the stream host; MiniTickerStreamPath is appended. Empty means Binance.
	BaseURL string
	Dial    Dialer
	Logger  *slog.Logger
	Now     func() time.Time

	// OnSamples receives every batch of parsed prices. It runs on the feed's read
	// goroutine and must not block: a slow handler stops the connection consuming frames,
	// and once the read deadline passes the feed drops the connection as dead. Hand the
	// batch to another goroutine and return. The slice is not reused by the feed, but it
	// is shared with whoever else the caller fans it out to, so it must not be modified.
	OnSamples func(ctx context.Context, samples []PriceSample)

	// ReadTimeout overrides DefaultPriceFeedReadTimeout.
	ReadTimeout time.Duration
	// HealthyAfter overrides DefaultPriceFeedHealthyAfter.
	HealthyAfter time.Duration
	// Backoff maps a zero-based reconnect attempt to a delay. Nil takes ReconnectDelay.
	Backoff func(attempt int) time.Duration
	// ReconnectLogInterval bounds how often a reconnect streak reports. Zero takes the
	// logging package's default.
	ReconnectLogInterval time.Duration
}

// PriceFeed holds the one connection to Binance's all-market mini-ticker stream.
//
// It lives outside the kline Stream pool on purpose. That pool shards per-symbol streams by
// hash and reconciles them with SUBSCRIBE frames; a single all-market stream fits neither
// its accounting nor its reconciliation, and has no subscriptions to reconcile at all — the
// stream name is the URL.
type PriceFeed struct {
	url          string
	dial         Dialer
	logger       *slog.Logger
	now          func() time.Time
	onSamples    func(context.Context, []PriceSample)
	readTimeout  time.Duration
	healthyAfter time.Duration
	backoff      func(int) time.Duration

	// throttle coalesces repeated reconnect and bad-frame reports. A feed that cannot
	// reach Binance retries every 30 seconds indefinitely, and a line per attempt is noise
	// describing one condition.
	throttle *logging.Throttle

	// lastMessage is the receive time, in Unix nanoseconds, of the newest frame that parsed
	// as a mini-ticker array. Zero means none yet.
	lastMessage atomic.Int64
	skipped     atomic.Int64
	connected   atomic.Bool
	started     atomic.Bool
}

// Throttle keys. One feed means one key per condition.
const (
	priceFeedReconnectKey = "price_feed:reconnect"
	priceFeedBadFrameKey  = "price_feed:bad_frame"
)

// NewPriceFeed builds the feed. It does not connect until Run.
func NewPriceFeed(opts PriceFeedOptions) *PriceFeed {
	if opts.BaseURL == "" {
		opts.BaseURL = DefaultWSBaseURL
	}
	if opts.Dial == nil {
		opts.Dial = DefaultDialer
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.OnSamples == nil {
		opts.OnSamples = func(context.Context, []PriceSample) {}
	}
	if opts.ReadTimeout <= 0 {
		opts.ReadTimeout = DefaultPriceFeedReadTimeout
	}
	if opts.HealthyAfter <= 0 {
		opts.HealthyAfter = DefaultPriceFeedHealthyAfter
	}
	if opts.Backoff == nil {
		opts.Backoff = ReconnectDelay
	}

	return &PriceFeed{
		url:          opts.BaseURL + MiniTickerStreamPath,
		dial:         opts.Dial,
		logger:       opts.Logger,
		now:          opts.Now,
		onSamples:    opts.OnSamples,
		readTimeout:  opts.ReadTimeout,
		healthyAfter: opts.HealthyAfter,
		backoff:      opts.Backoff,
		throttle:     logging.NewThrottle(opts.ReconnectLogInterval),
	}
}

// LastMessageAt reports when the newest mini-ticker array arrived, by this server's clock.
// The zero time means none has arrived since the process started.
func (f *PriceFeed) LastMessageAt() time.Time {
	nanos := f.lastMessage.Load()
	if nanos == 0 {
		return time.Time{}
	}
	return time.Unix(0, nanos)
}

// SkippedEntries counts array entries dropped because they would not parse, since the
// process started. A climbing count means Binance changed the payload format.
func (f *PriceFeed) SkippedEntries() int64 { return f.skipped.Load() }

// Connected reports whether the feed currently holds an open connection.
func (f *PriceFeed) Connected() bool { return f.connected.Load() }

// Run keeps the feed connected until the context is cancelled, then returns the context's
// error. Dial failures and dropped connections are retried with backoff and never end Run:
// an outage is something to wait out, not a reason to stop the worker.
func (f *PriceFeed) Run(ctx context.Context) error {
	if !f.started.CompareAndSwap(false, true) {
		return nil
	}

	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		connectedAt, established, err := f.connectAndRead(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if established && f.now().Sub(connectedAt) >= f.healthyAfter {
			attempt = 0
			// A healthy connection ends the previous streak, so this drop reports at once
			// instead of being counted against an outage that is already over.
			f.throttle.Reset(priceFeedReconnectKey)
		}

		delay := f.backoff(attempt)
		attempt++

		// A dropped connection is expected — Binance closes every connection after 24
		// hours — so this is a warning, not an error. Prices go stale meanwhile, which the
		// readiness probe reports.
		f.throttle.Warn(f.logger, priceFeedReconnectKey,
			"price feed disconnected, reconnecting",
			slog.Int("attempt", attempt),
			slog.Bool("was_connected", established),
			slog.Int64("retry_in_ms", delay.Milliseconds()),
			slog.String("error", errString(err)),
		)

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// connectAndRead holds one connection for its lifetime.
//
// established reports whether the dial succeeded, and connectedAt when, so the caller can
// tell a connection that came up and later dropped from one that never came up.
func (f *PriceFeed) connectAndRead(ctx context.Context) (connectedAt time.Time, established bool, err error) {
	conn, err := f.dial(ctx, f.url)
	if err != nil {
		return time.Time{}, false, err
	}
	connectedAt = f.now()

	// ReadMessage does not watch the context, so cancellation closes the connection to
	// unblock it. Without this a shutdown would wait out the read deadline.
	stopWatching := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stopWatching()
		f.connected.Store(false)
		_ = conn.Close()
	}()

	// Binance pings roughly every 20 seconds and closes the connection if the pong does
	// not come back. Installing a handler replaces gorilla's default, which is the one that
	// sends the pong — so this handler must send it itself. See the kline Stream, which
	// lost every connection about once a minute when an earlier version only refreshed the
	// deadline here.
	conn.SetPingHandler(func(appData string) error {
		if err := conn.SetReadDeadline(f.now().Add(f.readTimeout)); err != nil {
			return err
		}
		return conn.WriteControl(websocket.PongMessage, []byte(appData), f.now().Add(writeTimeout))
	})
	if err := conn.SetReadDeadline(f.now().Add(f.readTimeout)); err != nil {
		return connectedAt, true, err
	}

	f.connected.Store(true)
	f.logger.Info("price feed connected", slog.String("stream", MiniTickerStreamPath))

	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return connectedAt, true, err
		}
		if err := conn.SetReadDeadline(f.now().Add(f.readTimeout)); err != nil {
			return connectedAt, true, err
		}

		samples, skipped, err := parseMiniTickerArray(payload)
		if err != nil {
			// The raw endpoint sends nothing but the array, so anything else means the
			// connection or the format is not what this code expects. Reported, not fatal:
			// the next frame may well be fine.
			f.throttle.Warn(f.logger, priceFeedBadFrameKey,
				"price feed frame is not a mini-ticker array",
				slog.Int("bytes", len(payload)),
				slog.String("error", err.Error()),
			)
			continue
		}

		f.lastMessage.Store(f.now().UnixNano())
		if skipped > 0 {
			f.skipped.Add(int64(skipped))
		}
		if len(samples) > 0 {
			f.onSamples(ctx, samples)
		}
	}
}
