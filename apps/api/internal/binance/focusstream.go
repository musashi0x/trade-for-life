package binance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// Focus stream defaults.
const (
	// DefaultFocusControlInterval is how often subscription changes are sent upstream.
	//
	// Binance allows 5 incoming messages per second per connection, and pings and pongs
	// count. Each tick sends at most one UNSUBSCRIBE and one SUBSCRIBE, so with the pong for
	// Binance's ping the connection never exceeds three a second, however fast viewers
	// arrive and leave.
	DefaultFocusControlInterval = time.Second

	// DefaultFocusReadTimeout bounds silence on a connection that carries subscriptions.
	// The book stream alone pushes every 100ms, and Binance pings every 20 seconds, so 30
	// seconds without a frame is a half-open connection. The connection is closed whenever
	// it carries nothing, so an idle socket never has to survive this.
	DefaultFocusReadTimeout = 30 * time.Second
)

// errFocusIdle ends a connection whose desired set has emptied. It is not a failure: the
// run loop goes back to waiting without backoff.
var errFocusIdle = errors.New("no symbols are focused")

// FocusStreamOptions configures a FocusStream.
type FocusStreamOptions struct {
	// BaseURL is the stream host; "/stream" is appended. Empty means Binance.
	BaseURL string
	Dial    Dialer
	Logger  *slog.Logger
	Now     func() time.Time

	// StreamNames lists the streams one focused symbol subscribes to on this connection.
	// Nil takes FocusStreamNames: book, trades and every candle on one socket, as spot
	// serves them. Futures splits them over two connections (FocusDepthStreamNames on the
	// public path, FocusMarketStreamNames on the market path).
	StreamNames func(symbol string) []string
	// Label names the connection in logs; empty means "focus".
	Label string

	// OnDepth, OnTrade, and OnKline receive each parsed frame. They run on the read
	// goroutine and must not block: hand the event to another goroutine and return.
	OnDepth func(DepthEvent)
	OnTrade func(AggTradeEvent)
	OnKline func(KlineFrame)

	// ControlInterval overrides DefaultFocusControlInterval.
	ControlInterval time.Duration
	// ReadTimeout overrides DefaultFocusReadTimeout.
	ReadTimeout time.Duration
	// HealthyAfter overrides DefaultPriceFeedHealthyAfter: a connection must stay up this
	// long before its drop resets the reconnect backoff.
	HealthyAfter time.Duration
	// Backoff maps a zero-based reconnect attempt to a delay. Nil takes ReconnectDelay.
	Backoff func(attempt int) time.Duration
	// ReconnectLogInterval bounds how often a reconnect streak reports.
	ReconnectLogInterval time.Duration
}

// FocusStream holds the one combined-stream connection that carries the book, trades, and
// candles of the symbols people are viewing.
//
// It lives outside the kline pool for the same reason the price feed does: its set is small
// (a capped number of symbols, seven streams each), changes with viewer interest rather than
// with watchlists, and must never steal capacity or control-message budget from the shards
// that carry candle closes for the scanner.
//
// Callers state the desired symbols with SetSymbols as often as they like. Changes are
// coalesced and applied on the next control tick, so a burst of page views costs at most
// one UNSUBSCRIBE and one SUBSCRIBE frame.
type FocusStream struct {
	url             string
	label           string
	streamNames     func(string) []string
	dial            Dialer
	logger          *slog.Logger
	now             func() time.Time
	onDepth         func(DepthEvent)
	onTrade         func(AggTradeEvent)
	onKline         func(KlineFrame)
	controlInterval time.Duration
	readTimeout     time.Duration
	healthyAfter    time.Duration
	backoff         func(int) time.Duration
	throttle        *logging.Throttle

	mu sync.Mutex
	// symbols is the desired symbol set, sorted; desired is its stream names.
	symbols []string
	desired map[string]struct{}
	// live is what the current connection is subscribed to, updated optimistically when a
	// control frame is written and rolled back when Binance rejects it. It is reset when the
	// connection drops: a new connection starts subscribed to nothing.
	live    map[string]struct{}
	pending map[int64]pendingControl

	// wake nudges the run loop out of its idle wait when symbols arrive.
	wake chan struct{}

	requestID   atomic.Int64
	lastMessage atomic.Int64
	badFrames   atomic.Int64
	connected   atomic.Bool
	started     atomic.Bool
}

// Throttle keys. One connection means one key per condition.
const (
	focusReconnectKey = "focus_stream:reconnect"
	focusBadFrameKey  = "focus_stream:bad_frame"
	focusRejectedKey  = "focus_stream:rejected"
)

// NewFocusStream builds the stream. It does not connect until Run, and not until at least
// one symbol is focused.
func NewFocusStream(opts FocusStreamOptions) *FocusStream {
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
	if opts.OnDepth == nil {
		opts.OnDepth = func(DepthEvent) {}
	}
	if opts.OnTrade == nil {
		opts.OnTrade = func(AggTradeEvent) {}
	}
	if opts.OnKline == nil {
		opts.OnKline = func(KlineFrame) {}
	}
	if opts.ControlInterval <= 0 {
		opts.ControlInterval = DefaultFocusControlInterval
	}
	if opts.ReadTimeout <= 0 {
		opts.ReadTimeout = DefaultFocusReadTimeout
	}
	if opts.HealthyAfter <= 0 {
		opts.HealthyAfter = DefaultPriceFeedHealthyAfter
	}
	if opts.Backoff == nil {
		opts.Backoff = ReconnectDelay
	}
	if opts.StreamNames == nil {
		opts.StreamNames = FocusStreamNames
	}
	if opts.Label == "" {
		opts.Label = "focus"
	}

	return &FocusStream{
		url:             opts.BaseURL + "/stream",
		label:           opts.Label,
		streamNames:     opts.StreamNames,
		dial:            opts.Dial,
		logger:          opts.Logger.With(slog.String("connection", opts.Label)),
		now:             opts.Now,
		onDepth:         opts.OnDepth,
		onTrade:         opts.OnTrade,
		onKline:         opts.OnKline,
		controlInterval: opts.ControlInterval,
		readTimeout:     opts.ReadTimeout,
		healthyAfter:    opts.HealthyAfter,
		backoff:         opts.Backoff,
		throttle:        logging.NewThrottle(opts.ReconnectLogInterval),
		desired:         map[string]struct{}{},
		live:            map[string]struct{}{},
		pending:         map[int64]pendingControl{},
		wake:            make(chan struct{}, 1),
	}
}

// SetSymbols replaces the focused set. It never blocks on the network: the change goes
// upstream on the next control tick. Duplicates and empty entries are ignored.
func (f *FocusStream) SetSymbols(symbols []string) {
	unique := make(map[string]struct{}, len(symbols))
	for _, symbol := range symbols {
		if symbol != "" {
			unique[symbol] = struct{}{}
		}
	}
	sorted := make([]string, 0, len(unique))
	desired := make(map[string]struct{}, len(unique)*StreamsPerFocusedSymbol)
	for symbol := range unique {
		sorted = append(sorted, symbol)
		for _, name := range f.streamNames(symbol) {
			desired[name] = struct{}{}
		}
	}
	sort.Strings(sorted)

	f.mu.Lock()
	f.symbols = sorted
	f.desired = desired
	f.mu.Unlock()

	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Symbols reports the focused set, sorted.
func (f *FocusStream) Symbols() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.symbols...)
}

// LiveStreams reports how many streams the current connection is subscribed to.
func (f *FocusStream) LiveStreams() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.live)
}

// Connected reports whether the stream currently holds an open connection.
func (f *FocusStream) Connected() bool { return f.connected.Load() }

// LastMessageAt reports when the newest frame arrived, by this server's clock. The zero time
// means none has arrived since the process started.
func (f *FocusStream) LastMessageAt() time.Time {
	nanos := f.lastMessage.Load()
	if nanos == 0 {
		return time.Time{}
	}
	return time.Unix(0, nanos)
}

// BadFrames counts frames that did not parse, since the process started. A climbing count
// means Binance changed a payload format.
func (f *FocusStream) BadFrames() int64 { return f.badFrames.Load() }

// Run keeps the stream connected while symbols are focused, until the context is cancelled,
// then returns the context's error. Failures are retried with backoff and never end Run.
func (f *FocusStream) Run(ctx context.Context) error {
	if !f.started.CompareAndSwap(false, true) {
		return nil
	}

	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		f.mu.Lock()
		idle := len(f.desired) == 0
		f.mu.Unlock()
		if idle {
			// Nobody is viewing anything: hold no connection rather than an idle one.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-f.wake:
				continue
			}
		}

		connectedAt, established, err := f.connectAndRead(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errFocusIdle) {
			// Closed on purpose because the last symbol left. The next viewer connects at
			// once rather than waiting out a backoff earned by nothing going wrong.
			attempt = 0
			f.logger.Info("focus stream closed; no symbols are focused")
			continue
		}

		if established && f.now().Sub(connectedAt) >= f.healthyAfter {
			attempt = 0
			f.throttle.Reset(focusReconnectKey)
		}

		delay := f.backoff(attempt)
		attempt++

		// Expected operationally — Binance closes every connection after 24 hours — so a
		// warning. Viewers see a stale status meanwhile; nothing else depends on it.
		f.throttle.Warn(f.logger, focusReconnectKey,
			"focus stream disconnected, reconnecting",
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

// connectAndRead holds one connection for its lifetime: the read loop runs here, and a
// controller goroutine applies subscription changes on each tick. Whichever ends first
// closes the connection, which ends the other.
func (f *FocusStream) connectAndRead(ctx context.Context) (connectedAt time.Time, established bool, err error) {
	conn, err := f.dial(ctx, f.url)
	if err != nil {
		return time.Time{}, false, err
	}
	connectedAt = f.now()

	connCtx, cancelConn := context.WithCancel(ctx)
	// ReadMessage does not watch the context; closing the connection is what unblocks it.
	stopWatching := context.AfterFunc(connCtx, func() { _ = conn.Close() })

	var (
		controller    sync.WaitGroup
		controllerErr error
	)
	defer func() {
		cancelConn()
		controller.Wait()
		stopWatching()
		f.connected.Store(false)
		f.mu.Lock()
		f.live = map[string]struct{}{}
		// Replies to the dead connection's requests will never arrive.
		f.pending = map[int64]pendingControl{}
		f.mu.Unlock()
		_ = conn.Close()
	}()

	// Installing a handler replaces gorilla's default, which is the one that sends the pong,
	// so this one must send it. See the kline Stream for what happens otherwise.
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
	f.logger.Info("focus stream connected", slog.Int("symbols", len(f.Symbols())))

	controller.Go(func() {
		controllerErr = f.control(connCtx, conn)
		if controllerErr != nil {
			cancelConn()
		}
	})

	readErr := f.readLoop(conn)
	cancelConn()
	controller.Wait()
	if controllerErr != nil {
		return connectedAt, true, controllerErr
	}
	return connectedAt, true, readErr
}

// control applies the desired set at once, then on every tick, until the connection ends.
// It is the only goroutine that writes data frames to the connection.
func (f *FocusStream) control(ctx context.Context, conn WSConn) error {
	if err := f.reconcile(ctx, conn); err != nil {
		return err
	}
	ticker := time.NewTicker(f.controlInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := f.reconcile(ctx, conn); err != nil {
				return err
			}
		}
	}
}

// reconcile sends at most one UNSUBSCRIBE and one SUBSCRIBE frame covering the whole
// difference between the desired and live sets. An empty desired set ends the connection
// instead: closing is cheaper than unsubscribing and leaves no idle socket behind.
func (f *FocusStream) reconcile(ctx context.Context, conn WSConn) error {
	f.mu.Lock()
	if len(f.desired) == 0 {
		f.mu.Unlock()
		return errFocusIdle
	}
	var toAdd, toRemove []string
	for name := range f.desired {
		if _, ok := f.live[name]; !ok {
			toAdd = append(toAdd, name)
		}
	}
	for name := range f.live {
		if _, ok := f.desired[name]; !ok {
			toRemove = append(toRemove, name)
		}
	}
	f.mu.Unlock()

	// Sorted so frames are deterministic and assertable.
	sort.Strings(toAdd)
	sort.Strings(toRemove)

	if len(toRemove) > 0 {
		if err := f.send(conn, "UNSUBSCRIBE", toRemove); err != nil {
			return err
		}
	}
	if len(toAdd) > 0 {
		if err := f.send(conn, "SUBSCRIBE", toAdd); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// send writes one control frame. The live set and the pending entry are updated before the
// write, under one lock, so a reply that races the write's return still finds both — and a
// rejection rolls back a change that has already been recorded rather than one that has not.
func (f *FocusStream) send(conn WSConn, method string, streams []string) error {
	id := f.requestID.Add(1)

	f.mu.Lock()
	f.pending[id] = pendingControl{method: method, streams: streams}
	f.applyLocked(method, streams, false)
	f.mu.Unlock()

	err := conn.SetWriteDeadline(f.now().Add(writeTimeout))
	if err == nil {
		err = conn.WriteJSON(newControlFrame(method, streams, id))
	}
	if err != nil {
		f.mu.Lock()
		delete(f.pending, id)
		f.applyLocked(method, streams, true)
		f.mu.Unlock()
		return fmt.Errorf("%s %d streams: %w", method, len(streams), err)
	}
	return nil
}

// applyLocked records a control frame's effect on the live set, or undoes it. Callers hold
// the lock.
func (f *FocusStream) applyLocked(method string, streams []string, undo bool) {
	subscribe := method == "SUBSCRIBE"
	if undo {
		subscribe = !subscribe
	}
	for _, name := range streams {
		if subscribe {
			f.live[name] = struct{}{}
		} else {
			delete(f.live, name)
		}
	}
}

// readLoop consumes frames until the connection fails.
func (f *FocusStream) readLoop(conn WSConn) error {
	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if err := conn.SetReadDeadline(f.now().Add(f.readTimeout)); err != nil {
			return err
		}
		f.lastMessage.Store(f.now().UnixNano())
		f.handleFrame(payload)
	}
}

func (f *FocusStream) handleFrame(payload []byte) {
	frame, err := parseFocusFrame(payload)
	if err != nil {
		f.badFrames.Add(1)
		// Reported, not fatal: the next frame may well be fine, and one bad frame must not
		// cost every focused symbol its connection.
		f.throttle.Warn(f.logger, focusBadFrameKey, "focus stream frame did not parse",
			slog.Int("bytes", len(payload)),
			slog.String("error", err.Error()),
		)
		return
	}
	switch frame.kind {
	case frameControl:
		f.handleControlResponse(frame.control)
	case frameDepth:
		f.onDepth(frame.depth)
	case frameTrade:
		f.onTrade(frame.trade)
	case frameKline:
		f.onKline(frame.kline)
	}
}

// handleControlResponse resolves a reply and rolls back a rejected request, so the next tick
// asks again for what Binance refused rather than believing it is subscribed.
func (f *FocusStream) handleControlResponse(response ControlResponse) {
	f.mu.Lock()
	request, known := f.pending[response.ID]
	delete(f.pending, response.ID)
	if known && response.Error != nil {
		f.applyLocked(request.method, request.streams, true)
	}
	f.mu.Unlock()

	switch {
	case !known:
		f.logger.Debug("unmatched focus stream control response", slog.Int64("request_id", response.ID))
	case response.Error != nil:
		// A rejection is retried every tick, so this is throttled to one line per streak.
		// It persists only if Binance refuses the stream outright, which needs a human.
		f.throttle.Warn(f.logger, focusRejectedKey, "binance rejected a focus subscription request",
			slog.Int64("request_id", response.ID),
			slog.String("method", request.method),
			slog.Int("streams", len(request.streams)),
			slog.Any("sample_streams", sampleStreams(request.streams)),
			slog.Int("error_code", response.Error.Code),
			slog.String("error_message", response.Error.Msg),
		)
	default:
		f.throttle.Reset(focusRejectedKey)
		f.logger.Debug("focus stream control request acknowledged",
			slog.Int64("request_id", response.ID),
			slog.String("method", request.method),
			slog.Int("streams", len(request.streams)),
		)
	}
}
