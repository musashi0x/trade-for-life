package marketstream

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Stream defaults.
const (
	// DefaultPingInterval keeps proxies from timing out a quiet stream and lets the client's
	// watchdog tell a live connection from a dead one.
	DefaultPingInterval = 15 * time.Second

	// DefaultWriteTimeout bounds one event write. The server's 60s WriteTimeout is cleared
	// for the stream's lifetime and replaced by this rolling deadline, so a long stream is
	// not cut at 60s and a client that stops reading cannot pin the goroutine.
	DefaultWriteTimeout = 10 * time.Second
)

// Eligibility reports whether a symbol is in the tradable universe.
type Eligibility interface {
	IsEligible(ctx context.Context, symbol string) (bool, error)
}

// HandlerOptions configures the SSE endpoint.
type HandlerOptions struct {
	Hub         *Hub
	Eligibility Eligibility
	// MaxPerCaller caps concurrent streams per caller; MaxStreams per replica.
	MaxPerCaller int
	MaxStreams   int
	Logger       *slog.Logger
	// Path is the route Register mounts; empty means "/market/stream".
	Path string

	// Overrides, for tests.
	PingInterval time.Duration
	WriteTimeout time.Duration
}

// Handler serves `GET /v1/market/stream`, or its futures twin `GET /v1/futures/market/stream`
// when built over a futures hub.
type Handler struct {
	path         string
	hub          *Hub
	eligibility  Eligibility
	limits       *streamLimits
	logger       *slog.Logger
	pingInterval time.Duration
	writeTimeout time.Duration

	shutdown     chan struct{}
	shutdownOnce sync.Once
}

// NewHandler builds the endpoint.
func NewHandler(opts HandlerOptions) *Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.PingInterval <= 0 {
		opts.PingInterval = DefaultPingInterval
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = DefaultWriteTimeout
	}
	if opts.Path == "" {
		opts.Path = "/market/stream"
	}
	return &Handler{
		path:         opts.Path,
		hub:          opts.Hub,
		eligibility:  opts.Eligibility,
		limits:       newStreamLimits(opts.MaxPerCaller, opts.MaxStreams),
		logger:       opts.Logger,
		pingInterval: opts.PingInterval,
		writeTimeout: opts.WriteTimeout,
		shutdown:     make(chan struct{}),
	}
}

// Register mounts the endpoint on the given group — the public one, so it inherits that
// group's session requirement and address limit.
func (h *Handler) Register(g *echo.Group) {
	g.GET(h.path, h.Stream)
}

// Shutdown ends every open stream. It is meant for http.Server.RegisterOnShutdown: Shutdown
// waits for active requests, and a stream never finishes on its own.
func (h *Handler) Shutdown() {
	h.shutdownOnce.Do(func() { close(h.shutdown) })
}

// Stream validates the request, sends a snapshot of the symbol's current state, then relays
// live events until the client leaves, the server shuts down, or the client falls behind.
func (h *Handler) Stream(c echo.Context) error {
	ctx := c.Request().Context()

	symbol := c.QueryParam("symbol")
	if symbol == "" {
		return httpx.BadRequest("symbol is required").WithDetail("field", "symbol")
	}
	if !binance.IsSafeSymbol(symbol) {
		return httpx.BadRequest("symbol is malformed").WithDetail("field", "symbol")
	}
	interval := c.QueryParam("interval")
	if interval == "" {
		return httpx.BadRequest("interval is required").WithDetail("field", "interval")
	}
	if !indicators.IsTimeframe(interval) {
		return httpx.NewError(http.StatusBadRequest, httpx.CodeInvalidTimeframe,
			(&indicators.UnsupportedTimeframeError{Value: interval}).Error()).
			WithDetail("field", "interval")
	}

	// Checked against the stored universe before anything is subscribed: an arbitrary
	// symbol must not become worker interest, which is a Binance subscription.
	eligible, err := h.eligibility.IsEligible(ctx, symbol)
	if err != nil {
		return httpx.Internal(err)
	}
	if !eligible {
		return httpx.BadRequest("symbol is not an eligible market").WithDetail("field", "symbol")
	}

	release, limit, ok := h.limits.acquire(callerKey(c))
	if !ok {
		return httpx.RateLimited("too many concurrent market streams").WithDetail("limit", limit)
	}
	defer release()

	client, err := h.hub.Subscribe(ctx, symbol)
	if err != nil {
		return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
			"the market stream is unavailable").WithCause(err)
	}
	// Placed before the snapshot read, so a failed read still releases the subscription.
	defer client.Close()

	snapshot, err := h.hub.Snapshot(ctx, symbol, interval)
	if err != nil {
		return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
			"the market stream is unavailable").WithCause(err)
	}

	controller := http.NewResponseController(c.Response())
	if err := controller.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return httpx.Internal(err)
	}
	header := c.Response().Header()
	header.Set(echo.HeaderContentType, "text/event-stream")
	header.Set(echo.HeaderCacheControl, "no-cache")
	// Tells nginx-style proxies not to buffer the response; without it events arrive in
	// bursts or not until the buffer fills.
	header.Set("X-Accel-Buffering", "no")
	c.Response().WriteHeader(http.StatusOK)

	w := &eventWriter{response: c.Response(), controller: controller, timeout: h.writeTimeout}
	if err := h.writeSnapshot(w, snapshot, symbol); err != nil {
		return nil // The client left; there is nobody to report to.
	}

	ping := time.NewTicker(h.pingInterval)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return nil
		case <-h.shutdown:
			return nil
		case <-client.Done():
			return nil
		case <-client.Lagged():
			httpx.LoggerFrom(c).Info("market stream client fell behind; closing so it resynchronises",
				slog.String("symbol", symbol), slog.String("market", h.hub.Keys().Market))
			return nil
		case event := <-client.Depth():
			err = w.event(event)
		case event := <-client.Events():
			if event.Kind == KindKline && event.Interval != interval {
				continue
			}
			err = w.event(event)
		case <-ping.C:
			err = w.comment("ping")
		}
		if err != nil {
			httpx.LoggerFrom(c).Debug("market stream write failed", slog.String("error", err.Error()))
			return nil
		}
	}
}

// writeSnapshot sends the current state in the documented order — ticker, book, trades,
// candle — then the stream status when it is known.
func (h *Handler) writeSnapshot(w *eventWriter, snapshot Snapshot, symbol string) error {
	for _, event := range []Event{
		{Kind: KindTicker, Data: snapshot.Ticker},
		{Kind: KindDepth, Data: snapshot.Depth},
		{Kind: KindTrades, Data: snapshot.Trades},
		{Kind: KindKline, Data: snapshot.Kline},
	} {
		if event.Data == nil {
			continue
		}
		if err := w.event(event); err != nil {
			return err
		}
	}
	if status, ok := h.hub.Status(symbol); ok {
		return w.event(status)
	}
	return nil
}

// callerKey identifies a caller for the concurrent-stream cap: the verified account when
// there is one, the address otherwise.
func callerKey(c echo.Context) string {
	if owner, ok := auth.OwnerFromContext(c.Request().Context()); ok {
		return "account:" + owner
	}
	return "address:" + c.RealIP()
}

// eventWriter formats and flushes server-sent events.
type eventWriter struct {
	response   http.ResponseWriter
	controller *http.ResponseController
	timeout    time.Duration
	buf        bytes.Buffer
}

// event writes one `event:`/`data:` block. Data spanning several lines is split across
// several `data:` lines, as the format requires; JSON from this system has none, but a
// value read from Redis is not trusted to be that shape.
func (w *eventWriter) event(event Event) error {
	w.buf.Reset()
	w.buf.WriteString("event: ")
	w.buf.WriteString(event.Kind)
	w.buf.WriteByte('\n')
	for line := range bytes.SplitSeq(event.Data, []byte("\n")) {
		w.buf.WriteString("data: ")
		w.buf.Write(bytes.TrimSuffix(line, []byte("\r")))
		w.buf.WriteByte('\n')
	}
	w.buf.WriteByte('\n')
	return w.write()
}

// comment writes a comment line, which clients ignore and proxies see as traffic.
func (w *eventWriter) comment(text string) error {
	w.buf.Reset()
	w.buf.WriteString(": ")
	w.buf.WriteString(text)
	w.buf.WriteString("\n\n")
	return w.write()
}

func (w *eventWriter) write() error {
	if err := w.controller.SetWriteDeadline(time.Now().Add(w.timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	if _, err := w.response.Write(w.buf.Bytes()); err != nil {
		return err
	}
	return w.controller.Flush()
}

// streamLimits caps concurrent streams per caller and per replica. Like the rate limiters it
// is process-local: the per-caller cap is per replica, and the effective limit scales with
// replica count. It bounds what one caller can hold open, not a quota.
type streamLimits struct {
	perCaller int
	total     int

	mu       sync.Mutex
	open     int
	byCaller map[string]int
}

func newStreamLimits(perCaller, total int) *streamLimits {
	return &streamLimits{perCaller: perCaller, total: total, byCaller: map[string]int{}}
}

// acquire takes a slot for key. It reports the limit that refused it when it cannot.
func (l *streamLimits) acquire(key string) (release func(), limit int, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total > 0 && l.open >= l.total {
		return nil, l.total, false
	}
	if l.perCaller > 0 && l.byCaller[key] >= l.perCaller {
		return nil, l.perCaller, false
	}
	l.open++
	l.byCaller[key]++

	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.open--
			if l.byCaller[key]--; l.byCaller[key] <= 0 {
				delete(l.byCaller, key)
			}
		})
	}, 0, true
}
