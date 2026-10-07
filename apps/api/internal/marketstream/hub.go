package marketstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

// Hub defaults.
const (
	// DefaultClientBuffer bounds the non-book events queued for one client. Live traffic is
	// a few events a second, so a client this far behind is stuck, not slow; it is ended
	// and reconnects to a fresh snapshot rather than being fed a growing backlog.
	DefaultClientBuffer = 256

	// defaultPollInterval is how often the hub reads the 24h ticker for watched symbols and
	// checks them for staleness: one HMGET a second however many clients are connected.
	defaultPollInterval = time.Second

	// redisTimeout bounds each Redis call the hub makes on a client's behalf.
	redisTimeout = 2 * time.Second

	// pubsubBuffer is go-redis's channel between its reader and the hub's dispatch loop.
	pubsubBuffer = 1024
)

// ErrHubClosed is returned by Subscribe once the hub has stopped.
var ErrHubClosed = errors.New("market stream hub is closed")

// Event is one server-sent event for a client: the SSE event name and its JSON data.
type Event struct {
	Kind string
	// Interval is set on kline events so a client stream can keep only its own interval.
	Interval string
	Data     []byte
}

// HubOptions configures a Hub.
type HubOptions struct {
	Redis  *redis.Client
	Logger *slog.Logger
	Now    func() time.Time
	// Keys is the market's Redis namespace. The zero value means SpotKeys.
	Keys Keys

	// Overrides, for tests.
	ClientBuffer      int
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	InterestTTL       time.Duration
	StaleAfter        time.Duration
}

// Hub fans one replica's Redis subscription out to its SSE clients.
//
// One go-redis PubSub carries every symbol this replica serves. A symbol's channel is
// subscribed when its first client arrives and unsubscribed when its last one leaves,
// counted locally, so a replica serving a hundred viewers of BTCUSDT holds one Redis
// subscription for them. The hub never blocks on a client: book updates are latest-wins,
// and a client that falls behind on everything else is cut off to reconnect.
type Hub struct {
	redis  *redis.Client
	keys   Keys
	logger *slog.Logger
	now    func() time.Time

	clientBuffer      int
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	interestTTL       time.Duration
	staleAfter        time.Duration

	pubsub   *redis.PubSub
	failures *logging.Throttle

	// subMu serializes the decision to subscribe or unsubscribe a channel with the Redis
	// call that does it. Without it, a last client leaving and a first client arriving for
	// the same symbol could reach Redis in the wrong order and leave a viewed symbol
	// unsubscribed.
	subMu sync.Mutex

	// mu guards everything below; it is held only for in-memory work, never across I/O.
	mu      sync.Mutex
	symbols map[string]*symbolState
	closed  bool
	done    chan struct{}

	started     atomic.Bool
	badMessages atomic.Int64
}

// symbolState is one served symbol. Guarded by Hub.mu.
type symbolState struct {
	clients      map[*Client]struct{}
	subscribedAt time.Time
	// lastData is when the last book, trade, or kline event arrived; zero means none yet.
	lastData time.Time
	// state is "", StateLive, or StateStale. "" means nothing has arrived and the grace
	// period has not passed: a viewer who just opened the page is connecting, not stale.
	state           string
	tickerEventTime int64
}

// NewHub builds a hub. It serves nothing until Run is started.
func NewHub(opts HubOptions) *Hub {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.Keys = opts.Keys.orSpot()
	if opts.ClientBuffer <= 0 {
		opts.ClientBuffer = DefaultClientBuffer
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = InterestHeartbeat
	}
	if opts.InterestTTL <= 0 {
		opts.InterestTTL = InterestTTL
	}
	if opts.StaleAfter <= 0 {
		opts.StaleAfter = StaleAfter
	}
	return &Hub{
		redis:             opts.Redis,
		keys:              opts.Keys,
		logger:            opts.Logger.With(slog.String("market", opts.Keys.Market)),
		now:               opts.Now,
		clientBuffer:      opts.ClientBuffer,
		pollInterval:      opts.PollInterval,
		heartbeatInterval: opts.HeartbeatInterval,
		interestTTL:       opts.InterestTTL,
		staleAfter:        opts.StaleAfter,
		// No channels yet: each is added with its symbol's first client.
		pubsub:   opts.Redis.Subscribe(context.Background()),
		failures: logging.NewThrottle(0),
		symbols:  map[string]*symbolState{},
		done:     make(chan struct{}),
	}
}

// Run dispatches Redis messages, refreshes interest, and polls the 24h ticker until the
// context is cancelled. Then it closes every client stream and returns.
func (h *Hub) Run(ctx context.Context) {
	if !h.started.CompareAndSwap(false, true) {
		return
	}
	messages := h.pubsub.Channel(redis.WithChannelSize(pubsubBuffer))

	var wg sync.WaitGroup
	wg.Go(func() { h.heartbeatLoop(ctx) })
	wg.Go(func() { h.pollLoop(ctx) })

	defer func() {
		h.mu.Lock()
		h.closed = true
		close(h.done)
		h.mu.Unlock()
		_ = h.pubsub.Close()
		wg.Wait()
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-messages:
			if !ok {
				return
			}
			h.dispatch(msg)
		}
	}
}

// Subscribe registers a client for a symbol. The first client of a symbol subscribes its
// channel and announces interest at once, so the worker focuses it within a second rather
// than at the next heartbeat. The caller must Close the client.
func (h *Hub) Subscribe(ctx context.Context, symbol string) (*Client, error) {
	h.subMu.Lock()
	defer h.subMu.Unlock()

	client := &Client{
		hub:    h,
		symbol: symbol,
		depth:  make(chan Event, 1),
		events: make(chan Event, h.clientBuffer),
		lagged: make(chan struct{}),
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ErrHubClosed
	}
	if state, ok := h.symbols[symbol]; ok {
		state.clients[client] = struct{}{}
		h.mu.Unlock()
		return client, nil
	}
	h.symbols[symbol] = &symbolState{
		clients:      map[*Client]struct{}{client: {}},
		subscribedAt: h.now(),
	}
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()
	if err := h.pubsub.Subscribe(ctx, h.keys.Channel(symbol)); err != nil {
		// No other client can have joined: they wait on subMu.
		h.mu.Lock()
		delete(h.symbols, symbol)
		h.mu.Unlock()
		return nil, fmt.Errorf("subscribe %s: %w", symbol, err)
	}
	if err := h.announce(ctx, []string{symbol}); err != nil {
		// Not fatal: the heartbeat retries within InterestHeartbeat.
		h.failures.Warn(h.logger, "interest", "announcing market stream interest failed",
			slog.String("symbol", symbol), slog.String("error", err.Error()))
	}
	h.logger.Debug("market stream symbol subscribed", slog.String("symbol", symbol))
	return client, nil
}

// remove drops a client, unsubscribing its symbol's channel when it was the last one. The
// interest entry is left to expire: that linger is what keeps a reload from churning the
// worker's subscriptions.
func (h *Hub) remove(client *Client) {
	h.subMu.Lock()
	defer h.subMu.Unlock()

	h.mu.Lock()
	state, ok := h.symbols[client.symbol]
	if !ok {
		h.mu.Unlock()
		return
	}
	delete(state.clients, client)
	if len(state.clients) > 0 {
		h.mu.Unlock()
		return
	}
	delete(h.symbols, client.symbol)
	closed := h.closed
	h.mu.Unlock()

	if closed {
		return // The PubSub is closing with everything on it.
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisTimeout)
	defer cancel()
	if err := h.pubsub.Unsubscribe(ctx, h.keys.Channel(client.symbol)); err != nil {
		// Messages for the symbol keep arriving and are dropped for want of clients; the
		// next subscribe of the symbol reuses the channel.
		h.failures.Warn(h.logger, "unsubscribe", "unsubscribing a market stream channel failed",
			slog.String("symbol", client.symbol), slog.String("error", err.Error()))
		return
	}
	h.logger.Debug("market stream symbol unsubscribed", slog.String("symbol", client.symbol))
}

// dispatch fans one Redis message out to the symbol's clients.
func (h *Hub) dispatch(msg *redis.Message) {
	symbol, ok := h.keys.SymbolFromChannel(msg.Channel)
	if !ok {
		return
	}
	var envelope Envelope
	if err := json.Unmarshal([]byte(msg.Payload), &envelope); err != nil || len(envelope.Data) == 0 ||
		(envelope.Kind != KindDepth && envelope.Kind != KindTrades && envelope.Kind != KindKline) {
		h.badMessages.Add(1)
		h.failures.Warn(h.logger, "bad_message", "market stream message is not a known envelope",
			slog.String("channel", msg.Channel), slog.Int("bytes", len(msg.Payload)))
		return
	}
	event := Event{Kind: envelope.Kind, Interval: envelope.Interval, Data: envelope.Data}

	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	state, ok := h.symbols[symbol]
	if !ok {
		return // Unsubscribed while the message was in flight.
	}
	state.lastData = now
	if state.state != StateLive {
		state.state = StateLive
		h.broadcastLocked(state, statusEvent(symbol, StateLive, now))
	}
	h.broadcastLocked(state, event)
}

// broadcastLocked sends to every client of a symbol. Callers hold h.mu.
func (h *Hub) broadcastLocked(state *symbolState, event Event) {
	for client := range state.clients {
		client.send(event)
	}
}

// heartbeatLoop keeps every served symbol's interest from expiring.
func (h *Hub) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(h.heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		symbols := h.watched()
		if len(symbols) == 0 {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, redisTimeout)
		err := h.announce(callCtx, symbols)
		cancel()
		if err != nil && ctx.Err() == nil {
			h.failures.Warn(h.logger, "interest", "refreshing market stream interest failed",
				slog.Int("symbols", len(symbols)), slog.String("error", err.Error()))
			continue
		}
		h.failures.Reset("interest")
	}
}

// announce raises the symbols' interest expiry. GT only ever moves an expiry later, so
// replicas announcing the same symbol never shorten each other's.
func (h *Hub) announce(ctx context.Context, symbols []string) error {
	expiry := float64(h.now().Add(h.interestTTL).UnixMilli())
	members := make([]redis.Z, len(symbols))
	for i, symbol := range symbols {
		members[i] = redis.Z{Score: expiry, Member: symbol}
	}
	if err := h.redis.ZAddGT(ctx, h.keys.InterestKey, members...).Err(); err != nil {
		return fmt.Errorf("announce %d symbols: %w", len(symbols), err)
	}
	return nil
}

// pollLoop reads the 24h ticker for every served symbol and marks symbols stale or live.
func (h *Hub) pollLoop(ctx context.Context) {
	ticker := time.NewTicker(h.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		h.poll(ctx)
	}
}

func (h *Hub) poll(ctx context.Context) {
	symbols := h.watched()
	if len(symbols) == 0 {
		return
	}

	callCtx, cancel := context.WithTimeout(ctx, redisTimeout)
	tickers, err := prices.ReadTickers(callCtx, h.redis, h.keys.TickerHashKey, symbols)
	cancel()
	if err != nil && ctx.Err() == nil {
		// The ticker goes quiet; staleness below is unaffected.
		h.failures.Warn(h.logger, "ticker", "reading the 24h ticker failed",
			slog.Int("symbols", len(symbols)), slog.String("error", err.Error()))
	}

	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for symbol, state := range h.symbols {
		if ticker, ok := tickers[symbol]; ok && ticker.EventTime != state.tickerEventTime {
			if event, err := TickerEvent(symbol, ticker); err == nil {
				state.tickerEventTime = ticker.EventTime
				h.broadcastLocked(state, event)
			}
		}

		since := state.lastData
		if since.IsZero() {
			since = state.subscribedAt
		}
		if state.state != StateStale && now.Sub(since) > h.staleAfter {
			state.state = StateStale
			h.broadcastLocked(state, statusEvent(symbol, StateStale, state.lastData))
		}
	}
}

// watched lists the symbols this replica serves.
func (h *Hub) watched() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.symbols))
	for symbol := range h.symbols {
		out = append(out, symbol)
	}
	return out
}

// Status reports a symbol's current stream state as an event, and false while it is still
// unknown — subscribed, with no data yet and the grace period not over.
func (h *Hub) Status(symbol string) (Event, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state, ok := h.symbols[symbol]
	if !ok || state.state == "" {
		return Event{}, false
	}
	return statusEvent(symbol, state.state, state.lastData), true
}

// Keys reports the market namespace the hub serves.
func (h *Hub) Keys() Keys { return h.keys }

// Counts reports how many symbols and clients this replica serves.
func (h *Hub) Counts() (symbols, clients int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, state := range h.symbols {
		clients += len(state.clients)
	}
	return len(h.symbols), clients
}

// Snapshot is what a new client is sent before live events: the current state of each kind,
// as event data. A nil field means nothing is recorded for it.
type Snapshot struct {
	Ticker []byte
	Depth  []byte
	// Trades is always set: an empty list is a real answer ("no recent trades").
	Trades []byte
	Kline  []byte
}

// Snapshot reads a symbol's current state in one round trip.
func (h *Hub) Snapshot(ctx context.Context, symbol, interval string) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()

	pipe := h.redis.Pipeline()
	depth := pipe.Get(ctx, h.keys.DepthKey(symbol))
	trades := pipe.LRange(ctx, h.keys.TradesKey(symbol), 0, MaxTrades-1)
	kline := pipe.Get(ctx, h.keys.KlineKey(symbol, interval))
	ticker := pipe.HGet(ctx, h.keys.TickerHashKey, symbol)
	_, _ = pipe.Exec(ctx) // Each command's own error is checked below; a miss is redis.Nil.

	var snapshot Snapshot
	for _, cmd := range []*redis.StringCmd{depth, kline, ticker} {
		if err := cmd.Err(); err != nil && !errors.Is(err, redis.Nil) {
			return Snapshot{}, fmt.Errorf("read %s snapshot: %w", symbol, err)
		}
	}
	if err := trades.Err(); err != nil && !errors.Is(err, redis.Nil) {
		return Snapshot{}, fmt.Errorf("read %s trades: %w", symbol, err)
	}

	if raw := depth.Val(); raw != "" {
		snapshot.Depth = []byte(raw)
	}
	if raw := kline.Val(); raw != "" {
		snapshot.Kline = []byte(raw)
	}
	if raw := ticker.Val(); raw != "" {
		if decoded, ok := prices.DecodeTicker(raw); ok {
			if event, err := TickerEvent(symbol, decoded); err == nil {
				snapshot.Ticker = event.Data
			}
		}
	}

	// The list holds each trade's JSON, newest first; it is spliced into a Trades object
	// rather than decoded and re-encoded.
	list := make([]json.RawMessage, 0, len(trades.Val()))
	for _, raw := range trades.Val() {
		if json.Valid([]byte(raw)) {
			list = append(list, json.RawMessage(raw))
		}
	}
	encoded, err := json.Marshal(struct {
		Symbol   string            `json:"symbol"`
		Snapshot bool              `json:"snapshot"`
		Trades   []json.RawMessage `json:"trades"`
	}{Symbol: symbol, Snapshot: true, Trades: list})
	if err != nil {
		return Snapshot{}, fmt.Errorf("encode %s trades snapshot: %w", symbol, err)
	}
	snapshot.Trades = encoded
	return snapshot, nil
}

// RenderTicker turns a recorded 24h window into its wire shape, deriving the change from
// open and last. The percentage is rounded to two places, as an exchange header shows it.
func RenderTicker(symbol string, t prices.Ticker) Ticker {
	change := t.Close.Sub(t.Open)
	percent := decimal.Zero
	if t.Open.IsPositive() {
		percent = change.Div(t.Open).Mul(decimal.NewFromInt(100))
	}
	return Ticker{
		Symbol:        symbol,
		Open:          t.Open.String(),
		High:          t.High.String(),
		Low:           t.Low.String(),
		Last:          t.Close.String(),
		Volume:        t.Volume.String(),
		QuoteVolume:   t.QuoteVolume.String(),
		Change:        change.String(),
		ChangePercent: percent.StringFixed(2),
		EventTime:     t.EventTime,
	}
}

// TickerEvent renders a recorded 24h window as a ticker event.
func TickerEvent(symbol string, t prices.Ticker) (Event, error) {
	data, err := json.Marshal(RenderTicker(symbol, t))
	if err != nil {
		return Event{}, fmt.Errorf("encode ticker: %w", err)
	}
	return Event{Kind: KindTicker, Data: data}, nil
}

func statusEvent(symbol, state string, lastData time.Time) Event {
	status := Status{Symbol: symbol, State: state}
	if !lastData.IsZero() {
		ms := lastData.UnixMilli()
		status.LastUpdate = &ms
	}
	// Status has no field that can fail to encode.
	data, _ := json.Marshal(status)
	return Event{Kind: KindStatus, Data: data}
}

// Client is one SSE stream's subscription to a symbol.
type Client struct {
	hub    *Hub
	symbol string
	// depth holds at most the newest book: a slow client skips books rather than queueing
	// them, since each one replaces the last.
	depth chan Event
	// events carries everything else, in order.
	events    chan Event
	lagged    chan struct{}
	lagOnce   sync.Once
	closeOnce sync.Once
}

// Depth delivers book snapshots, latest-wins.
func (c *Client) Depth() <-chan Event { return c.depth }

// Events delivers trades, klines, tickers, and status changes in order.
func (c *Client) Events() <-chan Event { return c.events }

// Lagged is closed when the client fell so far behind that events were lost. The stream
// should end so the client reconnects to a consistent snapshot.
func (c *Client) Lagged() <-chan struct{} { return c.lagged }

// Done is closed when the hub stops.
func (c *Client) Done() <-chan struct{} { return c.hub.done }

// Close unregisters the client. It is safe to call more than once.
func (c *Client) Close() {
	c.closeOnce.Do(func() { c.hub.remove(c) })
}

// send never blocks. Only the hub sends, under its lock, which is what makes the book's
// drain-then-send replacement safe.
func (c *Client) send(event Event) {
	if event.Kind == KindDepth {
		select {
		case c.depth <- event:
			return
		default:
		}
		select {
		case <-c.depth:
		default:
		}
		select {
		case c.depth <- event:
		default:
		}
		return
	}
	select {
	case c.events <- event:
	default:
		c.lagOnce.Do(func() { close(c.lagged) })
	}
}
