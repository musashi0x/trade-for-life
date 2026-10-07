package binance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// The two all-market streams the futures feed carries on one combined connection.
const (
	FuturesMarkPriceStream  = "!markPrice@arr@1s"
	FuturesMiniTickerStream = "!miniTicker@arr"

	// FuturesStreamPath is appended to FuturesWSBaseURL. The combined endpoint wraps each
	// frame as {"stream": name, "data": [...]}, which is what tells the two arrays apart.
	FuturesStreamPath = "/stream?streams=" + FuturesMarkPriceStream + "/" + FuturesMiniTickerStream
)

// MarkSample is one symbol's mark-price update.
type MarkSample struct {
	Symbol string
	// MarkPrice is the exact decimal Binance sent; it drives unrealized PnL and liquidation.
	MarkPrice decimal.Decimal
	// IndexPrice and FundingRate are invalid when the entry omitted them or they would not
	// parse. The mark stands on its own: a bad funding figure must not stop liquidation.
	IndexPrice  decimal.NullDecimal
	FundingRate decimal.NullDecimal
	// NextFundingTime is the announced settlement time in epoch ms, zero when absent.
	NextFundingTime int64
	// EventTime is Binance's event time in epoch ms.
	EventTime int64
}

// FuturesFrame is one parsed combined-stream frame: marks, last prices, or neither.
type FuturesFrame struct {
	Marks  []MarkSample
	Prices []PriceSample
	// Skipped counts entries that would not parse.
	Skipped int
}

// ErrUnknownFuturesStream reports a frame from a stream this feed did not subscribe to, or a
// payload without the combined-stream envelope.
var ErrUnknownFuturesStream = errors.New("frame is not from a subscribed futures stream")

// ParseFuturesFrame dispatches a combined-stream frame by its stream name. It fails only when
// the envelope is missing or names an unknown stream; entries inside the array fail one at a
// time, as the spot mini-ticker's do.
func ParseFuturesFrame(payload []byte) (FuturesFrame, error) {
	fields, err := exactFields(payload)
	if err != nil {
		return FuturesFrame{}, fmt.Errorf("%w: %w", ErrUnknownFuturesStream, err)
	}
	var stream string
	if err := fields.get("stream", &stream); err != nil {
		return FuturesFrame{}, fmt.Errorf("%w: stream name: %w", ErrUnknownFuturesStream, err)
	}
	data, ok := fields["data"]
	if !ok {
		return FuturesFrame{}, fmt.Errorf("%w: no data", ErrUnknownFuturesStream)
	}

	switch stream {
	case FuturesMarkPriceStream:
		marks, skipped, err := parseMarkPriceArray(data)
		if err != nil {
			return FuturesFrame{}, err
		}
		return FuturesFrame{Marks: marks, Skipped: skipped}, nil
	case FuturesMiniTickerStream:
		prices, skipped, err := parseMiniTickerArray(data)
		if err != nil {
			return FuturesFrame{}, err
		}
		// The futures mini-ticker's 24h window is not used by paper futures; dropping it keeps
		// a futures sample from ever being mistaken for spot ticker data.
		for i := range prices {
			prices[i].Stats = nil
		}
		return FuturesFrame{Prices: prices, Skipped: skipped}, nil
	default:
		return FuturesFrame{}, fmt.Errorf("%w: %q", ErrUnknownFuturesStream, stream)
	}
}

// parseMarkPriceArray converts a !markPrice@arr payload. Keys are matched exactly: the entry
// carries both `p` (mark) and `P` (estimated settle price), and `e`/`E`, which case-insensitive
// struct decoding would confuse. An entry without a symbol, an event time or a positive mark
// is skipped.
func parseMarkPriceArray(payload []byte) (marks []MarkSample, skipped int, err error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(payload, &entries); err != nil {
		return nil, 0, fmt.Errorf("mark price payload is not an array: %w", err)
	}
	if entries == nil {
		return nil, 0, errors.New("mark price payload is null")
	}

	marks = make([]MarkSample, 0, len(entries))
	for _, entry := range entries {
		sample, ok := parseMarkEntry(entry)
		if !ok {
			skipped++
			continue
		}
		marks = append(marks, sample)
	}
	return marks, skipped, nil
}

func parseMarkEntry(entry json.RawMessage) (MarkSample, bool) {
	fields, err := exactFields(entry)
	if err != nil {
		return MarkSample{}, false
	}
	var (
		symbol, mark, index, rate string
		eventTime, nextFunding    int64
	)
	if fields.get("s", &symbol) != nil || fields.get("p", &mark) != nil || fields.get("E", &eventTime) != nil {
		return MarkSample{}, false
	}
	if symbol == "" || eventTime <= 0 {
		return MarkSample{}, false
	}
	markPrice, err := decimal.NewFromString(mark)
	if err != nil || !markPrice.IsPositive() {
		return MarkSample{}, false
	}

	sample := MarkSample{Symbol: symbol, MarkPrice: markPrice, EventTime: eventTime}
	if fields.get("i", &index) == nil {
		sample.IndexPrice = parsePositive(index)
	}
	if fields.get("r", &rate) == nil {
		// A rate may be negative or zero; only an unparseable one is invalid.
		sample.FundingRate = parseDecimal(rate)
	}
	if fields.get("T", &nextFunding) == nil && nextFunding > 0 {
		sample.NextFundingTime = nextFunding
	}
	return sample, true
}

// FuturesFeedOptions configures a FuturesFeed.
type FuturesFeedOptions struct {
	// BaseURL is the stream root; FuturesStreamPath is appended. Empty means FuturesWSBaseURL.
	BaseURL string
	Dial    Dialer
	Logger  *slog.Logger
	Now     func() time.Time

	// OnFrame receives every parsed frame on the read goroutine and must not block: hand the
	// frame to another goroutine and return. Its slices are shared and must not be modified.
	OnFrame func(ctx context.Context, frame FuturesFrame)

	// ReadTimeout overrides DefaultPriceFeedReadTimeout; HealthyAfter overrides
	// DefaultPriceFeedHealthyAfter; Backoff maps a reconnect attempt to a delay.
	ReadTimeout          time.Duration
	HealthyAfter         time.Duration
	Backoff              func(attempt int) time.Duration
	ReconnectLogInterval time.Duration
}

// FuturesFeed holds the one connection to the futures mark-price and mini-ticker streams.
//
// It is the spot PriceFeed's connection discipline — reconnect with backoff, a backoff reset
// only after a healthy period, a pong sent from the ping handler — over a combined stream. It
// is a separate type rather than a mode of PriceFeed so the spot feed paper fills depend on
// does not change at all.
type FuturesFeed struct {
	url          string
	dial         Dialer
	logger       *slog.Logger
	now          func() time.Time
	onFrame      func(context.Context, FuturesFrame)
	readTimeout  time.Duration
	healthyAfter time.Duration
	backoff      func(int) time.Duration
	throttle     *logging.Throttle

	lastMark  atomic.Int64
	skipped   atomic.Int64
	connected atomic.Bool
	started   atomic.Bool
}

const (
	futuresFeedReconnectKey = "futures_feed:reconnect"
	futuresFeedBadFrameKey  = "futures_feed:bad_frame"
)

// NewFuturesFeed builds the feed. It does not connect until Run.
func NewFuturesFeed(opts FuturesFeedOptions) *FuturesFeed {
	if opts.BaseURL == "" {
		opts.BaseURL = FuturesWSBaseURL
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
	if opts.OnFrame == nil {
		opts.OnFrame = func(context.Context, FuturesFrame) {}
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
	return &FuturesFeed{
		url:          opts.BaseURL + FuturesStreamPath,
		dial:         opts.Dial,
		logger:       opts.Logger,
		now:          opts.Now,
		onFrame:      opts.OnFrame,
		readTimeout:  opts.ReadTimeout,
		healthyAfter: opts.HealthyAfter,
		backoff:      opts.Backoff,
		throttle:     logging.NewThrottle(opts.ReconnectLogInterval),
	}
}

// LastMarkAt reports when the newest mark-price frame arrived, by this server's clock. The
// zero time means none since the process started.
func (f *FuturesFeed) LastMarkAt() time.Time {
	nanos := f.lastMark.Load()
	if nanos == 0 {
		return time.Time{}
	}
	return time.Unix(0, nanos)
}

// SkippedEntries counts array entries dropped because they would not parse.
func (f *FuturesFeed) SkippedEntries() int64 { return f.skipped.Load() }

// Connected reports whether the feed holds an open connection.
func (f *FuturesFeed) Connected() bool { return f.connected.Load() }

// Run keeps the feed connected until the context is cancelled, then returns its error.
func (f *FuturesFeed) Run(ctx context.Context) error {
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
			f.throttle.Reset(futuresFeedReconnectKey)
		}

		delay := f.backoff(attempt)
		attempt++
		// Binance closes every connection after 24 hours, so a drop is a warning. Marks go
		// stale meanwhile: liquidation pauses and the readiness probe reports it.
		f.throttle.Warn(f.logger, futuresFeedReconnectKey,
			"futures feed disconnected, reconnecting",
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

func (f *FuturesFeed) connectAndRead(ctx context.Context) (connectedAt time.Time, established bool, err error) {
	conn, err := f.dial(ctx, f.url)
	if err != nil {
		return time.Time{}, false, err
	}
	connectedAt = f.now()

	stopWatching := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stopWatching()
		f.connected.Store(false)
		_ = conn.Close()
	}()

	// The handler must send the pong itself; see PriceFeed.connectAndRead.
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
	f.logger.Info("futures feed connected", slog.String("stream", FuturesStreamPath))

	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return connectedAt, true, err
		}
		if err := conn.SetReadDeadline(f.now().Add(f.readTimeout)); err != nil {
			return connectedAt, true, err
		}

		frame, err := ParseFuturesFrame(payload)
		if err != nil {
			f.throttle.Warn(f.logger, futuresFeedBadFrameKey,
				"futures feed frame is not a subscribed stream",
				slog.Int("bytes", len(payload)),
				slog.String("error", err.Error()),
			)
			continue
		}
		if len(frame.Marks) > 0 {
			f.lastMark.Store(f.now().UnixNano())
		}
		if frame.Skipped > 0 {
			f.skipped.Add(int64(frame.Skipped))
		}
		if len(frame.Marks) > 0 || len(frame.Prices) > 0 {
			f.onFrame(ctx, frame)
		}
	}
}
