package binance

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// Binance caps a single connection at 1024 streams. The scan set alone reaches ~390
// symbols across five timeframes — about 1950 streams — so one connection cannot hold the
// subscription set and the streams are sharded across several.
//
// The per-shard cap carries deliberate headroom over the mean rather than sitting just
// above it. Hashing distributes unevenly: at 1950 streams over 16 shards the mean is ~122,
// but the busiest shards land near 140. A cap set close to the mean reports the pool as
// over-subscribed while the total still fits comfortably, which is what happened at 128.
//
// It stays well under Binance's own limit because SUBSCRIBE frames carry the stream names
// inline, and a shard near 1024 produces control frames large enough to risk the
// message-rate limit during a full reconciliation.
const (
	MaxStreamsPerConnection = 1024
	DefaultStreamsPerShard  = 256
	DefaultShardCount       = 16
)

// readTimeout bounds how long a connection may sit silent before it is treated as dead.
//
// Binance sends a ping roughly every 20 seconds. A connection that has gone quiet past
// this is half-open — the TCP session looks alive while no data flows — which is the
// failure mode that silently stops candle closes without ever reporting an error.
const readTimeout = 70 * time.Second

// writeTimeout bounds a control-frame write, so a stalled connection cannot block
// reconciliation for every other shard.
const writeTimeout = 10 * time.Second

// WSConn is the subset of the websocket connection the stream uses, so tests can supply a
// fake without a real server.
type WSConn interface {
	ReadMessage() (messageType int, payload []byte, err error)
	WriteJSON(v any) error
	// WriteControl sends a control frame. It is the only write that may run concurrently
	// with the others, which is what makes replying to a ping from the read loop safe.
	WriteControl(messageType int, data []byte, deadline time.Time) error
	SetReadDeadline(t time.Time) error
	SetWriteDeadline(t time.Time) error
	SetPingHandler(h func(appData string) error)
	Close() error
}

// Dialer opens a connection to the combined-stream endpoint.
type Dialer func(ctx context.Context, url string) (WSConn, error)

// DefaultDialer dials Binance over TLS.
func DefaultDialer(ctx context.Context, url string) (WSConn, error) {
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// StreamOptions configures a Stream.
type StreamOptions struct {
	BaseURL string
	Dial    Dialer
	Logger  *slog.Logger
	Now     func() time.Time

	// OnCandleClose receives every closed candle. It must not block: it runs on the
	// shard's read loop, and a slow handler stops that shard consuming frames.
	OnCandleClose func(CandleCloseEvent)

	// OnReconnect reports how long a shard was disconnected, so the caller can REST
	// backfill the candles that closed during the gap.
	OnReconnect func(shard int, downtime time.Duration, subscriptions []Subscription)

	ShardCount      int
	StreamsPerShard int

	// ReconnectLogInterval bounds how often one shard's reconnect streak reports. Zero
	// takes the logging package's default.
	ReconnectLogInterval time.Duration
}

// Stream maintains the live kline subscriptions across a pool of connections.
//
// Subscriptions are reconciled with SUBSCRIBE and UNSUBSCRIBE control frames rather than by
// reconnecting with a new URL. On a server the desired set changes continuously as accounts
// edit their watchlists; reconnecting per change would drop in-flight candle closes and
// burn through Binance's connection-attempt allowance.
type Stream struct {
	baseURL string
	dial    Dialer
	logger  *slog.Logger
	now     func() time.Time

	onCandleClose func(CandleCloseEvent)
	onReconnect   func(int, time.Duration, []Subscription)

	// reconnects coalesces a shard's repeated reconnect attempts. A shard that cannot reach
	// Binance retries every 30 seconds indefinitely, and a line per attempt across sixteen
	// shards is a steady stream of noise describing one condition.
	reconnects *logging.Throttle

	streamsPerShard int
	shards          []*shard

	requestID atomic.Int64
	started   atomic.Bool
}

// NewStream builds the stream pool.
func NewStream(opts StreamOptions) *Stream {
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
	if opts.ShardCount <= 0 {
		opts.ShardCount = DefaultShardCount
	}
	if opts.StreamsPerShard <= 0 {
		opts.StreamsPerShard = DefaultStreamsPerShard
	}
	if opts.OnCandleClose == nil {
		opts.OnCandleClose = func(CandleCloseEvent) {}
	}
	if opts.OnReconnect == nil {
		opts.OnReconnect = func(int, time.Duration, []Subscription) {}
	}

	s := &Stream{
		baseURL:         opts.BaseURL,
		dial:            opts.Dial,
		logger:          opts.Logger,
		now:             opts.Now,
		onCandleClose:   opts.OnCandleClose,
		onReconnect:     opts.OnReconnect,
		reconnects:      logging.NewThrottle(opts.ReconnectLogInterval),
		streamsPerShard: opts.StreamsPerShard,
	}

	s.shards = make([]*shard, opts.ShardCount)
	for i := range s.shards {
		s.shards[i] = newShard(i, s)
	}
	return s
}

// Capacity is how many streams the pool can hold before it is over-subscribed.
func (s *Stream) Capacity() int { return len(s.shards) * s.streamsPerShard }

// Run starts every shard and blocks until the context is cancelled.
func (s *Stream) Run(ctx context.Context) {
	if !s.started.CompareAndSwap(false, true) {
		return
	}

	var wg sync.WaitGroup
	for _, sh := range s.shards {
		wg.Add(1)
		go func(sh *shard) {
			defer wg.Done()
			sh.run(ctx)
		}(sh)
	}
	wg.Wait()
}

// ShardIndexFor reports which shard carries a stream name.
//
// Hashing rather than filling shards in order keeps a stream on the same connection across
// reconciliations: an order-based assignment would remap most streams whenever one symbol
// left the set, turning a one-symbol change into a full resubscribe.
func (s *Stream) ShardIndexFor(streamName string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(streamName))
	return int(h.Sum32()) % len(s.shards)
}

func (s *Stream) shardFor(streamName string) *shard {
	return s.shards[s.ShardIndexFor(streamName)]
}

// Reconcile makes the live subscriptions match the desired set.
//
// Unknown timeframes are dropped with a warning rather than failing the whole
// reconciliation: one bad entry must not stop every other subscription from being applied.
func (s *Stream) Reconcile(ctx context.Context, desired []Subscription) error {
	byShard := make(map[*shard]map[string]Subscription, len(s.shards))
	for _, sh := range s.shards {
		byShard[sh] = map[string]Subscription{}
	}

	for _, sub := range desired {
		name, err := StreamName(sub.Symbol, sub.Timeframe)
		if err != nil {
			s.logger.Warn("skipping a subscription with an unsupported timeframe",
				slog.String("symbol", sub.Symbol),
				slog.String("timeframe", string(sub.Timeframe)),
			)
			continue
		}
		sh := s.shardFor(name)
		byShard[sh][name] = sub
	}

	var overSubscribed []int
	for _, sh := range s.shards {
		if len(byShard[sh]) > s.streamsPerShard {
			overSubscribed = append(overSubscribed, sh.index)
		}
	}
	if len(overSubscribed) > 0 {
		// Reported rather than silently truncated: a dropped subscription means candle
		// closes stop arriving for that symbol, which looks like a stalled scan rather
		// than a capacity problem.
		s.logger.Error("stream shards are over-subscribed",
			slog.Int("desired_streams", len(desired)),
			slog.Int("capacity", s.Capacity()),
			slog.Any("shards", overSubscribed),
		)
	}

	var errs []error
	for _, sh := range s.shards {
		if err := sh.setDesired(ctx, byShard[sh]); err != nil {
			errs = append(errs, fmt.Errorf("shard %d: %w", sh.index, err))
		}
	}
	return errors.Join(errs...)
}

// Subscriptions reports the current desired set across every shard, sorted for stable
// output.
func (s *Stream) Subscriptions() []Subscription {
	var out []Subscription
	for _, sh := range s.shards {
		out = append(out, sh.subscriptions()...)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Symbol != out[b].Symbol {
			return out[a].Symbol < out[b].Symbol
		}
		return out[a].Timeframe < out[b].Timeframe
	})
	return out
}

// ConnectedShards reports how many shards currently hold an open connection.
func (s *Stream) ConnectedShards() int {
	connected := 0
	for _, sh := range s.shards {
		if sh.isConnected() {
			connected++
		}
	}
	return connected
}

func (s *Stream) nextRequestID() int64 { return s.requestID.Add(1) }

// shard owns one connection and the streams hashed onto it.
type shard struct {
	index  int
	parent *Stream

	mu      sync.Mutex
	desired map[string]Subscription
	// live is what the current connection is actually subscribed to. It diverges from
	// desired between a reconciliation and the next successful write, and is reset on
	// disconnect because a new connection starts with nothing subscribed.
	live map[string]struct{}
	// pending tracks control frames written but not yet answered, so a rejection can be
	// attributed to the streams it was asking about.
	pending map[int64]pendingControl
	conn    WSConn

	connected atomic.Bool
	// wake carries reconciliation requests to the run loop when no connection is up yet.
	wake chan struct{}
}

// pendingControl is one written-but-unanswered control frame.
type pendingControl struct {
	method  string
	streams []string
}

func newShard(index int, parent *Stream) *shard {
	return &shard{
		index:   index,
		parent:  parent,
		desired: map[string]Subscription{},
		live:    map[string]struct{}{},
		pending: map[int64]pendingControl{},
		wake:    make(chan struct{}, 1),
	}
}

// handleControlResponse resolves a reply and repairs the live set when the request was
// rejected.
//
// Rolling the optimistic bookkeeping back is what makes this self-healing: the next
// reconciliation sees the streams missing from live and asks for them again, rather than
// believing a subscription exists that Binance refused.
func (sh *shard) handleControlResponse(response ControlResponse) {
	sh.mu.Lock()
	request, known := sh.pending[response.ID]
	delete(sh.pending, response.ID)

	if known && response.Error != nil {
		switch request.method {
		case "SUBSCRIBE":
			// Never actually subscribed, so drop the optimistic entries.
			for _, name := range request.streams {
				delete(sh.live, name)
			}
		case "UNSUBSCRIBE":
			// Still subscribed upstream, so restore them and let the next diff retry.
			for _, name := range request.streams {
				sh.live[name] = struct{}{}
			}
		}
	}
	sh.mu.Unlock()

	if !known {
		// A reply for a request from a previous connection, or one this shard never sent.
		sh.parent.logger.Warn("unmatched control response",
			slog.Int("shard", sh.index),
			slog.Int64("request_id", response.ID),
		)
		return
	}

	if response.Error != nil {
		// A rejected subscription means those streams deliver nothing, which needs a human
		// if it persists — an invalid symbol will be rejected on every retry.
		sh.parent.logger.Error("binance rejected a subscription request",
			slog.Int("shard", sh.index),
			slog.Int64("request_id", response.ID),
			slog.String("method", request.method),
			slog.Int("streams", len(request.streams)),
			slog.Any("sample_streams", sampleStreams(request.streams)),
			slog.Int("error_code", response.Error.Code),
			slog.String("error_message", response.Error.Msg),
		)
		return
	}

	sh.parent.logger.Debug("control request acknowledged",
		slog.Int("shard", sh.index),
		slog.Int64("request_id", response.ID),
		slog.String("method", request.method),
		slog.Int("streams", len(request.streams)),
	)
}

// sampleStreams bounds what a rejection logs. A shard can carry hundreds of streams, and
// the whole list would dwarf every other line in the output.
func sampleStreams(streams []string) []string {
	const max = 5
	if len(streams) <= max {
		return streams
	}
	return streams[:max]
}

func (sh *shard) isConnected() bool { return sh.connected.Load() }

// reconnectKey scopes the reconnect throttle per shard, so one shard flapping does not
// suppress the first report from another.
func (sh *shard) reconnectKey() string {
	return fmt.Sprintf("reconnect:shard:%d", sh.index)
}

func (sh *shard) subscriptions() []Subscription {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	out := make([]Subscription, 0, len(sh.desired))
	for _, sub := range sh.desired {
		out = append(out, sub)
	}
	return out
}

// setDesired records the new target set and applies the diff when a connection is up.
func (sh *shard) setDesired(ctx context.Context, desired map[string]Subscription) error {
	sh.mu.Lock()
	sh.desired = desired
	conn := sh.conn
	toAdd, toRemove := sh.diffLocked()
	sh.mu.Unlock()

	// Nudge the run loop so an idle shard connects, or a shard whose set emptied can drop
	// its connection.
	select {
	case sh.wake <- struct{}{}:
	default:
	}

	if conn == nil || (len(toAdd) == 0 && len(toRemove) == 0) {
		return nil
	}
	return sh.applyDiff(ctx, conn, toAdd, toRemove)
}

// diffLocked computes what must be subscribed and unsubscribed. Callers hold the lock.
func (sh *shard) diffLocked() (toAdd, toRemove []string) {
	for name := range sh.desired {
		if _, ok := sh.live[name]; !ok {
			toAdd = append(toAdd, name)
		}
	}
	for name := range sh.live {
		if _, ok := sh.desired[name]; !ok {
			toRemove = append(toRemove, name)
		}
	}
	// Sorted so the control frames are deterministic, which makes them assertable.
	sort.Strings(toAdd)
	sort.Strings(toRemove)
	return toAdd, toRemove
}

func (sh *shard) applyDiff(ctx context.Context, conn WSConn, toAdd, toRemove []string) error {
	if len(toRemove) > 0 {
		if err := sh.send(ctx, conn, "UNSUBSCRIBE", toRemove); err != nil {
			return err
		}
		sh.mu.Lock()
		for _, name := range toRemove {
			delete(sh.live, name)
		}
		sh.mu.Unlock()
	}
	if len(toAdd) > 0 {
		if err := sh.send(ctx, conn, "SUBSCRIBE", toAdd); err != nil {
			return err
		}
		sh.mu.Lock()
		for _, name := range toAdd {
			sh.live[name] = struct{}{}
		}
		sh.mu.Unlock()
	}
	return nil
}

func (sh *shard) send(ctx context.Context, conn WSConn, method string, streams []string) error {
	if err := conn.SetWriteDeadline(sh.parent.now().Add(writeTimeout)); err != nil {
		return err
	}

	req := newControlFrame(method, streams, sh.parent.nextRequestID())

	// Recorded before the write, so a reply that arrives while the write is still
	// returning still finds its request.
	sh.mu.Lock()
	sh.pending[req.ID] = pendingControl{method: method, streams: streams}
	sh.mu.Unlock()

	if err := conn.WriteJSON(req); err != nil {
		sh.mu.Lock()
		delete(sh.pending, req.ID)
		sh.mu.Unlock()
		return fmt.Errorf("%s %d streams: %w", method, len(streams), err)
	}
	return ctx.Err()
}

// run keeps the shard connected for as long as it has streams to carry.
func (sh *shard) run(ctx context.Context) {
	attempt := 0
	var disconnectedAt time.Time

	for {
		if ctx.Err() != nil {
			return
		}

		sh.mu.Lock()
		empty := len(sh.desired) == 0
		sh.mu.Unlock()

		if empty {
			// Nothing to carry: hold no connection rather than an idle one.
			select {
			case <-ctx.Done():
				return
			case <-sh.wake:
				continue
			}
		}

		downtime := time.Duration(0)
		if !disconnectedAt.IsZero() {
			downtime = sh.parent.now().Sub(disconnectedAt)
		}

		established, err := sh.connectAndRead(ctx, downtime)

		if ctx.Err() != nil {
			return
		}

		// Both counters reset once a connection actually came up. Without this, backoff
		// keeps growing across a shard's whole lifetime — a connection that drops nightly
		// would eventually sit at the 30s cap permanently — and the reported downtime
		// accumulates across separate outages instead of measuring the current one.
		if established {
			attempt = 0
			disconnectedAt = sh.parent.now()
			// A connection that came up ends the previous streak, so this drop reports
			// immediately instead of being counted against an outage already over.
			sh.parent.reconnects.Reset(sh.reconnectKey())
		} else if disconnectedAt.IsZero() {
			disconnectedAt = sh.parent.now()
		}

		attempt++
		delay := ReconnectDelay(attempt - 1)

		// A dropped connection is expected operationally — Binance closes every
		// connection after 24 hours — so this is a warning, not an error. Repeated
		// identical failures are coalesced into one line carrying the occurrence count.
		sh.parent.reconnects.Warn(sh.parent.logger, sh.reconnectKey(),
			"kline stream disconnected, reconnecting",
			slog.Int("shard", sh.index),
			slog.Int("attempt", attempt),
			slog.Int64("retry_in_ms", delay.Milliseconds()),
			slog.String("error", errString(err)),
		)

		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// connectAndRead holds one connection for its lifetime.
//
// The first return reports whether a connection was actually established, which the caller
// needs to distinguish "the connection came up and later dropped" from "the dial failed" —
// only the former should reset the backoff.
func (sh *shard) connectAndRead(ctx context.Context, downtime time.Duration) (established bool, err error) {
	// Connecting to the bare combined-stream path and subscribing afterwards keeps the
	// stream list out of the URL, which would otherwise grow past what the endpoint
	// accepts once a shard carries a hundred streams.
	conn, err := sh.parent.dial(ctx, sh.parent.baseURL+"/stream")
	if err != nil {
		return false, err
	}

	defer func() {
		sh.connected.Store(false)
		sh.mu.Lock()
		sh.conn = nil
		// A new connection starts subscribed to nothing, so the live set must not
		// survive this one. Keeping it would make the next reconciliation compute an
		// empty diff and leave the shard silently receiving nothing.
		sh.live = map[string]struct{}{}
		// Replies for the dead connection's requests will never arrive.
		sh.pending = map[int64]pendingControl{}
		sh.mu.Unlock()
		_ = conn.Close()
	}()

	// Binance pings roughly every 20 seconds and closes the connection with a policy
	// violation if the pong does not come back.
	//
	// Replying is not optional and not automatic here: gorilla's *default* ping handler
	// sends the pong, and installing a custom handler replaces it. An earlier version of
	// this only refreshed the read deadline, which silently removed the pong and made
	// Binance drop every connection about once a minute.
	conn.SetPingHandler(func(appData string) error {
		if err := conn.SetReadDeadline(sh.parent.now().Add(readTimeout)); err != nil {
			return err
		}
		return conn.WriteControl(
			websocket.PongMessage, []byte(appData), sh.parent.now().Add(writeTimeout))
	})
	if err := conn.SetReadDeadline(sh.parent.now().Add(readTimeout)); err != nil {
		return false, err
	}

	sh.mu.Lock()
	sh.conn = conn
	streams := make([]string, 0, len(sh.desired))
	for name := range sh.desired {
		streams = append(streams, name)
	}
	sort.Strings(streams)
	sh.mu.Unlock()

	if len(streams) > 0 {
		if err := sh.send(ctx, conn, "SUBSCRIBE", streams); err != nil {
			return false, err
		}
		sh.mu.Lock()
		for _, name := range streams {
			sh.live[name] = struct{}{}
		}
		sh.mu.Unlock()
	}

	sh.connected.Store(true)

	if downtime > 0 {
		// The caller REST-backfills the candles that closed while this shard was down.
		sh.parent.onReconnect(sh.index, downtime, sh.subscriptions())
	}

	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return true, err
		}
		if err := conn.SetReadDeadline(sh.parent.now().Add(readTimeout)); err != nil {
			return true, err
		}

		// Control replies share this socket with the data frames, and are checked first
		// because a discarded rejection makes a dead subscription look like a quiet one.
		if response, ok := ParseControlResponse(payload); ok {
			sh.handleControlResponse(response)
		} else if event, ok := ParseCandleCloseMessage(payload); ok {
			sh.parent.onCandleClose(event)
		}

		if ctx.Err() != nil {
			return true, ctx.Err()
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
