package binance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// klineFrame builds a combined-stream frame.
func klineFrame(symbol, interval string, closed bool, openTime, closeTime int64) []byte {
	payload := map[string]any{
		"stream": fmt.Sprintf("%s@kline_%s", symbol, interval),
		"data": map[string]any{
			"s": symbol,
			"k": map[string]any{
				"t": openTime, "T": closeTime, "i": interval,
				"o": "100.5", "h": "101.5", "l": "99.5", "c": "100.75", "v": "1234.5",
				"x": closed,
			},
		},
	}
	encoded, _ := json.Marshal(payload)
	return encoded
}

// An open candle repaints. Letting one through would make trend states flicker between
// closes, and Binance sends roughly two updates a second per stream with only one of them
// per candle carrying x:true.
func TestParseCandleCloseMessageIgnoresInProgressCandles(t *testing.T) {
	if _, ok := binance.ParseCandleCloseMessage(klineFrame("BTCUSDT", "1h", false, 1000, 2000)); ok {
		t.Error("an in-progress candle was accepted")
	}

	event, ok := binance.ParseCandleCloseMessage(klineFrame("BTCUSDT", "1h", true, 1000, 2000))
	if !ok {
		t.Fatal("a closed candle was rejected")
	}
	if event.Symbol != "BTCUSDT" || event.Timeframe != indicators.TF1h {
		t.Errorf("event = %+v", event)
	}
	if event.Candle.Open != 100.5 || event.Candle.Close != 100.75 || event.Candle.Volume != 1234.5 {
		t.Errorf("quoted fields did not parse: %+v", event.Candle)
	}
	if event.Candle.OpenTime != 1000 || event.Candle.CloseTime != 2000 {
		t.Errorf("times did not parse: %+v", event.Candle)
	}
}

func TestParseCandleCloseMessageRejectsJunk(t *testing.T) {
	cases := map[string][]byte{
		"not json":             []byte("{not json"),
		"no data":              []byte(`{"stream":"x"}`),
		"no kline":             []byte(`{"stream":"x","data":{"s":"BTCUSDT"}}`),
		"unsupported interval": klineFrame("BTCUSDT", "3m", true, 1, 2),
		"unparseable price": []byte(
			`{"data":{"s":"BTCUSDT","k":{"t":1,"T":2,"i":"1h","o":"x","h":"1","l":"1","c":"1","v":"1","x":true}}}`),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := binance.ParseCandleCloseMessage(payload); ok {
				t.Error("junk frame was accepted")
			}
		})
	}
}

func TestReconnectDelayIsCapped(t *testing.T) {
	if got := binance.ReconnectDelay(0); got != time.Second {
		t.Errorf("attempt 0 = %s, want 1s", got)
	}
	if got := binance.ReconnectDelay(3); got != 8*time.Second {
		t.Errorf("attempt 3 = %s, want 8s", got)
	}
	for _, attempt := range []int{6, 20, 100, 1000} {
		if got := binance.ReconnectDelay(attempt); got != binance.WSMaxBackoff {
			t.Errorf("attempt %d = %s, want the %s cap", attempt, got, binance.WSMaxBackoff)
		}
	}
	// A large attempt count must not overflow into a negative delay, which would read as
	// "reconnect immediately" and turn an outage into a hot loop.
	if got := binance.ReconnectDelay(64); got <= 0 {
		t.Errorf("attempt 64 = %s, want a positive capped delay", got)
	}
}

// fakeConn is a scripted websocket connection.
type fakeConn struct {
	mu          sync.Mutex
	frames      chan []byte
	writes      []binance.ControlFrame
	control     []int
	pingHandler func(string) error
	closed      bool
	failRead    error
}

func newFakeConn() *fakeConn {
	return &fakeConn{frames: make(chan []byte, 64)}
}

func (c *fakeConn) ReadMessage() (int, []byte, error) {
	payload, ok := <-c.frames
	if !ok {
		c.mu.Lock()
		err := c.failRead
		c.mu.Unlock()
		if err == nil {
			err = errors.New("connection closed")
		}
		return 0, nil, err
	}
	return 1, payload, nil
}

func (c *fakeConn) WriteJSON(v any) error {
	encoded, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var frame binance.ControlFrame
	if err := json.Unmarshal(encoded, &frame); err != nil {
		return err
	}
	c.mu.Lock()
	c.writes = append(c.writes, frame)
	c.mu.Unlock()
	return nil
}

// WriteControl records pongs so a test can assert the connection replies to pings — the
// omission that made Binance close every real connection with a policy violation.
func (c *fakeConn) WriteControl(messageType int, data []byte, _ time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.control = append(c.control, messageType)
	return nil
}

func (c *fakeConn) pongCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, m := range c.control {
		if m == websocket.PongMessage {
			n++
		}
	}
	return n
}

func (c *fakeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *fakeConn) SetWriteDeadline(time.Time) error { return nil }
func (c *fakeConn) SetPingHandler(h func(string) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pingHandler = h
}

// ping invokes the installed handler the way gorilla would on an inbound ping frame.
func (c *fakeConn) ping(appData string) error {
	c.mu.Lock()
	h := c.pingHandler
	c.mu.Unlock()
	if h == nil {
		return nil
	}
	return h(appData)
}

func (c *fakeConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.frames)
	}
	return nil
}

func (c *fakeConn) controlFrames() []binance.ControlFrame {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]binance.ControlFrame, len(c.writes))
	copy(out, c.writes)
	return out
}

// drop closes the connection so the shard's read loop sees it die.
func (c *fakeConn) drop(err error) {
	c.mu.Lock()
	c.failRead = err
	c.mu.Unlock()
	_ = c.Close()
}

// connRecorder hands out fake connections and records every dial.
type connRecorder struct {
	mu    sync.Mutex
	conns []*fakeConn
	dials int
}

func (r *connRecorder) dial(context.Context, string) (*fakeConn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	conn := newFakeConn()
	r.conns = append(r.conns, conn)
	r.dials++
	return conn, nil
}

func (r *connRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dials
}

func (r *connRecorder) at(i int) *fakeConn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.conns) {
		return nil
	}
	return r.conns[i]
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// newTestStream uses a single shard so the assertions are about behaviour rather than
// which shard a name hashed onto.
func newTestStream(t *testing.T, recorder *connRecorder, opts binance.StreamOptions) *binance.Stream {
	t.Helper()
	opts.ShardCount = 1
	opts.Dial = func(ctx context.Context, url string) (binance.WSConn, error) {
		return recorder.dial(ctx, url)
	}
	return binance.NewStream(opts)
}

func TestSubscribesOnConnectAndDeliversClosedCandles(t *testing.T) {
	recorder := &connRecorder{}
	var mu sync.Mutex
	var received []binance.CandleCloseEvent

	stream := newTestStream(t, recorder, binance.StreamOptions{
		OnCandleClose: func(e binance.CandleCloseEvent) {
			mu.Lock()
			received = append(received, e)
			mu.Unlock()
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	if err := stream.Reconcile(ctx, []binance.Subscription{
		{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
		{Symbol: "ETHUSDT", Timeframe: indicators.TF4h},
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	waitFor(t, "the shard to connect", func() bool { return recorder.count() >= 1 })
	conn := recorder.at(0)
	waitFor(t, "the SUBSCRIBE frame", func() bool { return len(conn.controlFrames()) >= 1 })

	frames := conn.controlFrames()
	if frames[0].Method != "SUBSCRIBE" {
		t.Fatalf("first frame = %s, want SUBSCRIBE", frames[0].Method)
	}
	assertStreams(t, frames[0].Params, []string{"btcusdt@kline_1h", "ethusdt@kline_4h"})

	conn.frames <- klineFrame("BTCUSDT", "1h", false, 1, 2) // ignored
	conn.frames <- klineFrame("BTCUSDT", "1h", true, 10, 20)

	waitFor(t, "a closed candle", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) == 1
	})

	mu.Lock()
	defer mu.Unlock()
	if received[0].Candle.OpenTime != 10 {
		t.Errorf("delivered the wrong candle: %+v", received[0])
	}
}

// Reconciling with control frames rather than a reconnect is the whole point: watchlists
// change continuously, and reconnecting per change would drop in-flight candle closes.
func TestReconcileDiffsWithoutReconnecting(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	_ = stream.Reconcile(ctx, []binance.Subscription{
		{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
		{Symbol: "ETHUSDT", Timeframe: indicators.TF1h},
	})
	waitFor(t, "the initial subscribe", func() bool {
		c := recorder.at(0)
		return c != nil && len(c.controlFrames()) >= 1
	})

	// Drop ETH, add SOL.
	_ = stream.Reconcile(ctx, []binance.Subscription{
		{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
		{Symbol: "SOLUSDT", Timeframe: indicators.TF1h},
	})

	conn := recorder.at(0)
	waitFor(t, "the diff frames", func() bool { return len(conn.controlFrames()) >= 3 })

	frames := conn.controlFrames()
	if frames[1].Method != "UNSUBSCRIBE" {
		t.Errorf("frame 1 = %s, want UNSUBSCRIBE", frames[1].Method)
	}
	assertStreams(t, frames[1].Params, []string{"ethusdt@kline_1h"})

	if frames[2].Method != "SUBSCRIBE" {
		t.Errorf("frame 2 = %s, want SUBSCRIBE", frames[2].Method)
	}
	assertStreams(t, frames[2].Params, []string{"solusdt@kline_1h"})

	// BTCUSDT was in both sets and must not have been touched.
	for _, frame := range frames[1:] {
		for _, name := range frame.Params {
			if name == "btcusdt@kline_1h" {
				t.Errorf("an unchanged subscription was re-sent in a %s frame", frame.Method)
			}
		}
	}

	if recorder.count() != 1 {
		t.Errorf("dialed %d times, want 1 — reconciliation must not reconnect", recorder.count())
	}
}

// After a reconnect the shard must resubscribe everything and report the downtime, or the
// caller never learns it has a gap to backfill.
func TestReconnectResubscribesAndReportsDowntime(t *testing.T) {
	recorder := &connRecorder{}

	var mu sync.Mutex
	var downtimes []time.Duration
	var backfilled [][]binance.Subscription

	// A real clock here on purpose: downtime is measured between the drop and the next
	// successful connect, and a frozen clock would report zero however long the gap was.
	stream := newTestStream(t, recorder, binance.StreamOptions{
		OnReconnect: func(_ int, downtime time.Duration, subs []binance.Subscription) {
			mu.Lock()
			downtimes = append(downtimes, downtime)
			backfilled = append(backfilled, subs)
			mu.Unlock()
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	_ = stream.Reconcile(ctx, []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}})
	waitFor(t, "the first connection", func() bool { return recorder.count() >= 1 })
	waitFor(t, "the first subscribe", func() bool { return len(recorder.at(0).controlFrames()) >= 1 })

	recorder.at(0).drop(errors.New("connection reset"))

	waitFor(t, "the reconnect", func() bool { return recorder.count() >= 2 })
	waitFor(t, "the resubscribe", func() bool {
		c := recorder.at(1)
		return c != nil && len(c.controlFrames()) >= 1
	})

	frames := recorder.at(1).controlFrames()
	if frames[0].Method != "SUBSCRIBE" {
		t.Fatalf("after reconnect the first frame = %s, want SUBSCRIBE", frames[0].Method)
	}
	assertStreams(t, frames[0].Params, []string{"btcusdt@kline_1h"})

	waitFor(t, "the downtime report", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(downtimes) >= 1
	})

	mu.Lock()
	defer mu.Unlock()
	if downtimes[0] <= 0 {
		t.Errorf("downtime = %s, want a positive gap to backfill", downtimes[0])
	}
	if len(backfilled[0]) != 1 || backfilled[0][0].Symbol != "BTCUSDT" {
		t.Errorf("backfill set = %v, want the shard's subscriptions", backfilled[0])
	}
}

// Backoff must reset once a connection actually comes up. Without that, a shard whose
// connection drops periodically — Binance closes every connection after 24 hours — would
// creep to the 30s cap and stay there for the life of the process, so every future
// reconnect waits the maximum.
func TestBackoffResetsAfterASuccessfulConnection(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	_ = stream.Reconcile(ctx, []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}})

	// Three drop-and-reconnect cycles. Each connection is established, so each reconnect
	// must start from the 1s floor rather than doubling.
	for cycle := 1; cycle <= 3; cycle++ {
		waitFor(t, fmt.Sprintf("connection %d", cycle), func() bool { return recorder.count() >= cycle })
		conn := recorder.at(cycle - 1)
		waitFor(t, fmt.Sprintf("subscribe %d", cycle), func() bool { return len(conn.controlFrames()) >= 1 })

		start := time.Now()
		conn.drop(errors.New("connection reset"))
		waitFor(t, fmt.Sprintf("reconnect %d", cycle), func() bool { return recorder.count() >= cycle+1 })
		elapsed := time.Since(start)

		// Growing backoff would put the third cycle at 4s; a reset keeps every cycle near
		// the 1s floor.
		if elapsed > 2500*time.Millisecond {
			t.Fatalf("cycle %d waited %s before reconnecting; backoff did not reset", cycle, elapsed)
		}
	}
}

// A shard that cannot reach Binance retries indefinitely. One line per attempt across every
// shard is a steady stream describing a single condition, so the repeats are coalesced into
// one line carrying the count.
func TestRepeatedReconnectAttemptsAreCoalescedIntoOneLine(t *testing.T) {
	var logs bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelDebug, Writer: &logs,
	})

	var dials atomic.Int32
	stream := binance.NewStream(binance.StreamOptions{
		ShardCount: 1,
		Logger:     logger,
		Dial: func(context.Context, string) (binance.WSConn, error) {
			dials.Add(1)
			return nil, errors.New("dial tcp: connection refused")
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	_ = stream.Reconcile(ctx, []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}})

	// The backoff floor is one second, so a second attempt lands about a second in.
	waitFor(t, "two failed dials", func() bool { return dials.Load() >= 2 })
	cancel()

	var reported int
	decoder := json.NewDecoder(bytes.NewReader(logs.Bytes()))
	for decoder.More() {
		var line map[string]any
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode log line: %v", err)
		}
		if line["msg"] != "kline stream disconnected, reconnecting" {
			continue
		}
		reported++
		if line["level"] != "WARN" {
			t.Errorf("level = %v, want WARN — a dropped connection is expected operationally",
				line["level"])
		}
	}

	if reported != 1 {
		t.Errorf("emitted %d reconnect lines for %d failed dials, want 1",
			reported, dials.Load())
	}
}

// Binance closes a connection with a 1008 policy violation if the pong does not come back.
//
// gorilla's DEFAULT ping handler sends that pong; installing a custom handler replaces it.
// An earlier version here only refreshed the read deadline, which silently removed the pong
// and made Binance drop every connection roughly once a minute — a failure no fake could
// surface, because a fake never pings.
func TestPingIsAnsweredWithAPong(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	_ = stream.Reconcile(ctx, []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}})
	waitFor(t, "the connection", func() bool { return recorder.count() >= 1 })

	conn := recorder.at(0)
	waitFor(t, "the ping handler to be installed", func() bool {
		conn.mu.Lock()
		defer conn.mu.Unlock()
		return conn.pingHandler != nil
	})

	if err := conn.ping("keepalive"); err != nil {
		t.Fatalf("ping handler returned %v", err)
	}

	if got := conn.pongCount(); got != 1 {
		t.Fatalf("pongs sent = %d, want 1 — Binance closes the connection without one", got)
	}
}

// A rejected SUBSCRIBE must not leave the shard believing the subscription exists.
//
// Without this, a shard carries a stream that delivers nothing while reporting itself
// healthy — indistinguishable from a quiet market. Rolling the optimistic bookkeeping back
// makes the next reconciliation ask again, so the failure is self-healing rather than
// permanent.
func TestRejectedSubscribeIsRetriedOnTheNextReconcile(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	_ = stream.Reconcile(ctx, []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}})

	waitFor(t, "the connection", func() bool { return recorder.count() >= 1 })
	conn := recorder.at(0)
	waitFor(t, "the SUBSCRIBE", func() bool { return len(conn.controlFrames()) >= 1 })

	subscribeID := conn.controlFrames()[0].ID

	// Binance rejects it.
	conn.frames <- []byte(fmt.Sprintf(
		`{"error":{"code":-1121,"msg":"Invalid symbol."},"id":%d}`, subscribeID))

	// The next reconciliation with an unchanged desired set must re-send it, because the
	// shard no longer believes it is subscribed.
	waitFor(t, "the retry", func() bool {
		_ = stream.Reconcile(ctx, []binance.Subscription{
			{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
		})
		frames := conn.controlFrames()
		for _, frame := range frames[1:] {
			if frame.Method == "SUBSCRIBE" {
				for _, name := range frame.Params {
					if name == "btcusdt@kline_1h" {
						return true
					}
				}
			}
		}
		return false
	})
}

// An acknowledged SUBSCRIBE must not be re-sent, or every reconciliation would resubscribe
// everything and burn through the control-message rate limit.
func TestAcknowledgedSubscribeIsNotResent(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	desired := []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}}
	_ = stream.Reconcile(ctx, desired)

	waitFor(t, "the connection", func() bool { return recorder.count() >= 1 })
	conn := recorder.at(0)
	waitFor(t, "the SUBSCRIBE", func() bool { return len(conn.controlFrames()) >= 1 })

	conn.frames <- []byte(fmt.Sprintf(`{"result":null,"id":%d}`, conn.controlFrames()[0].ID))

	// Give the acknowledgement time to land, then reconcile repeatedly with no change.
	waitFor(t, "the acknowledgement to be processed", func() bool {
		return len(stream.Subscriptions()) == 1
	})
	for i := 0; i < 5; i++ {
		_ = stream.Reconcile(ctx, desired)
	}
	time.Sleep(50 * time.Millisecond)

	if got := len(conn.controlFrames()); got != 1 {
		t.Errorf("control frames = %d, want 1 — an acknowledged subscription was re-sent", got)
	}
}

// A rejected UNSUBSCRIBE means the stream is still live upstream, so the shard must keep
// believing it is subscribed and try again — otherwise it silently keeps receiving a stream
// nobody wants.
func TestRejectedUnsubscribeIsRetried(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	_ = stream.Reconcile(ctx, []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}})
	waitFor(t, "the connection", func() bool { return recorder.count() >= 1 })
	conn := recorder.at(0)
	waitFor(t, "the SUBSCRIBE", func() bool { return len(conn.controlFrames()) >= 1 })
	conn.frames <- []byte(fmt.Sprintf(`{"result":null,"id":%d}`, conn.controlFrames()[0].ID))

	// Now drop it, and have Binance reject the removal.
	waitFor(t, "the UNSUBSCRIBE", func() bool {
		_ = stream.Reconcile(ctx, nil)
		for _, frame := range conn.controlFrames() {
			if frame.Method == "UNSUBSCRIBE" {
				return true
			}
		}
		return false
	})

	var unsubscribeID int64
	for _, frame := range conn.controlFrames() {
		if frame.Method == "UNSUBSCRIBE" {
			unsubscribeID = frame.ID
		}
	}
	conn.frames <- []byte(fmt.Sprintf(
		`{"error":{"code":-1121,"msg":"Invalid symbol."},"id":%d}`, unsubscribeID))

	waitFor(t, "the UNSUBSCRIBE retry", func() bool {
		_ = stream.Reconcile(ctx, nil)
		count := 0
		for _, frame := range conn.controlFrames() {
			if frame.Method == "UNSUBSCRIBE" {
				count++
			}
		}
		return count >= 2
	})
}

// A shard with nothing to carry must not hold an idle connection open.
func TestEmptySubscriptionSetHoldsNoConnection(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	time.Sleep(50 * time.Millisecond)
	if recorder.count() != 0 {
		t.Errorf("dialed %d times with no subscriptions, want 0", recorder.count())
	}

	_ = stream.Reconcile(ctx, []binance.Subscription{{Symbol: "BTCUSDT", Timeframe: indicators.TF1h}})
	waitFor(t, "a connection once there is work", func() bool { return recorder.count() == 1 })
}

func TestUnsupportedTimeframeIsSkippedNotFatal(t *testing.T) {
	recorder := &connRecorder{}
	stream := newTestStream(t, recorder, binance.StreamOptions{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go stream.Run(ctx)

	if err := stream.Reconcile(ctx, []binance.Subscription{
		{Symbol: "BADUSDT", Timeframe: indicators.Timeframe("3m")},
		{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	waitFor(t, "the subscribe", func() bool {
		c := recorder.at(0)
		return c != nil && len(c.controlFrames()) >= 1
	})
	assertStreams(t, recorder.at(0).controlFrames()[0].Params, []string{"btcusdt@kline_1h"})
}

// Streams must stay on the same shard across reconciliations. An order-based assignment
// would remap most of them whenever one symbol left the set, turning a one-symbol change
// into a full resubscribe across every connection.
func TestShardAssignmentIsStableAcrossReconciliations(t *testing.T) {
	recorder := &connRecorder{}
	stream := binance.NewStream(binance.StreamOptions{
		ShardCount: 4,
		Dial: func(ctx context.Context, url string) (binance.WSConn, error) {
			return recorder.dial(ctx, url)
		},
	})

	first := stream.ShardIndexFor("btcusdt@kline_1h")
	for i := 0; i < 100; i++ {
		if got := stream.ShardIndexFor("btcusdt@kline_1h"); got != first {
			t.Fatalf("shard for the same stream moved from %d to %d", first, got)
		}
	}
	_ = stream
}

func assertStreams(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("streams = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("streams = %v, want %v", got, want)
		}
	}
}
