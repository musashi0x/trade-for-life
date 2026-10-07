package binance_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// focusHarness runs a FocusStream against scripted connections inside a synctest bubble, so
// the one-second control tick runs on a fake clock and assertions see exact frame counts.
type focusHarness struct {
	t        *testing.T
	stream   *binance.FocusStream
	recorder *connRecorder
	cancel   context.CancelFunc
	done     chan struct{}

	mu     sync.Mutex
	depth  []binance.DepthEvent
	trades []binance.AggTradeEvent
	klines []binance.KlineFrame
}

func newFocusHarness(t *testing.T, opts binance.FocusStreamOptions) *focusHarness {
	t.Helper()
	h := &focusHarness{t: t, recorder: &connRecorder{}, done: make(chan struct{})}
	opts.Dial = func(ctx context.Context, url string) (binance.WSConn, error) {
		if !strings.HasSuffix(url, "/stream") {
			return nil, fmt.Errorf("dialled %q, want the combined-stream endpoint", url)
		}
		return h.recorder.dial(ctx, url)
	}
	opts.Logger = quietLogger()
	opts.OnDepth = func(e binance.DepthEvent) { h.mu.Lock(); h.depth = append(h.depth, e); h.mu.Unlock() }
	opts.OnTrade = func(e binance.AggTradeEvent) { h.mu.Lock(); h.trades = append(h.trades, e); h.mu.Unlock() }
	opts.OnKline = func(e binance.KlineFrame) { h.mu.Lock(); h.klines = append(h.klines, e); h.mu.Unlock() }
	if opts.Backoff == nil {
		opts.Backoff = func(int) time.Duration { return 100 * time.Millisecond }
	}
	h.stream = binance.NewFocusStream(opts)
	return h
}

func (h *focusHarness) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		defer close(h.done)
		_ = h.stream.Run(ctx)
	}()
	synctest.Wait()
}

// stop cancels Run and waits for it, which every bubble needs before it can end.
func (h *focusHarness) stop() {
	h.cancel()
	<-h.done
}

// tick advances the fake clock by one control interval and lets everything settle.
func (h *focusHarness) tick() {
	time.Sleep(binance.DefaultFocusControlInterval)
	synctest.Wait()
}

// streamsOf is the sorted stream list a control frame carries for the given symbols.
func streamsOf(symbols ...string) []string {
	var out []string
	for _, s := range symbols {
		out = append(out, binance.FocusStreamNames(s)...)
	}
	sort.Strings(out)
	return out
}

func assertFrame(t *testing.T, frame binance.ControlFrame, method string, streams []string) {
	t.Helper()
	if frame.Method != method {
		t.Errorf("method = %s, want %s", frame.Method, method)
	}
	assertStreams(t, frame.Params, streams)
}

func TestFocusStreamSubscribesEverySymbolInOneFrameAndDeliversEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{})
		h.stream.SetSymbols([]string{"ETHUSDT", "BTCUSDT", "ETHUSDT", ""})
		h.start()
		defer h.stop()

		conn := h.recorder.at(0)
		if conn == nil {
			t.Fatal("no connection was dialled")
		}
		frames := conn.controlFrames()
		if len(frames) != 1 {
			t.Fatalf("control frames = %d, want 1", len(frames))
		}
		assertFrame(t, frames[0], "SUBSCRIBE", streamsOf("BTCUSDT", "ETHUSDT"))
		if got := h.stream.Symbols(); strings.Join(got, ",") != "BTCUSDT,ETHUSDT" {
			t.Errorf("Symbols = %v", got)
		}

		conn.frames <- []byte(fmt.Sprintf(`{"result":null,"id":%d}`, frames[0].ID))
		conn.frames <- []byte(depthFixture)
		conn.frames <- []byte(aggTradeFixture)
		conn.frames <- []byte(formingKlineFixture)
		synctest.Wait()

		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.depth) != 1 || h.depth[0].Symbol != "ETHUSDT" {
			t.Errorf("depth = %+v", h.depth)
		}
		if len(h.trades) != 1 || !h.trades[0].BuyerMaker {
			t.Errorf("trades = %+v", h.trades)
		}
		if len(h.klines) != 1 || h.klines[0].Closed {
			t.Errorf("klines = %+v", h.klines)
		}
		if !h.stream.Connected() || h.stream.LastMessageAt().IsZero() {
			t.Error("a connection that is receiving frames reports otherwise")
		}
	})
}

// A futures connection subscribes only the streams its path serves: the public socket the
// book alone, so one symbol costs one stream there and six on the market socket.
func TestFocusStreamSubscribesOnlyItsStreamNames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{StreamNames: binance.FocusDepthStreamNames, Label: "futures_public"})
		h.stream.SetSymbols([]string{"BTCUSDT", "ETHUSDT"})
		h.start()
		defer h.stop()

		conn := h.recorder.at(0)
		if conn == nil {
			t.Fatal("no connection was dialled")
		}
		frames := conn.controlFrames()
		if len(frames) != 1 {
			t.Fatalf("control frames = %d, want 1", len(frames))
		}
		assertFrame(t, frames[0], "SUBSCRIBE", []string{"btcusdt@depth20@100ms", "ethusdt@depth20@100ms"})
		if got := h.stream.LiveStreams(); got != 2 {
			t.Errorf("LiveStreams = %d, want 2", got)
		}

		conn.frames <- []byte(fmt.Sprintf(`{"result":null,"id":%d}`, frames[0].ID))
		conn.frames <- []byte(futuresDepthFixture)
		synctest.Wait()
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.depth) != 1 || h.depth[0].LastUpdateID != 8812837560 {
			t.Errorf("depth = %+v", h.depth)
		}
	})
}

// The 5 msgs/s limit: however many times the set changes within a tick, the tick sends at
// most one UNSUBSCRIBE and one SUBSCRIBE, and nothing at all between ticks.
func TestFocusStreamCoalescesChangesIntoOneFramePerMethodPerTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{})
		h.stream.SetSymbols([]string{"BTCUSDT"})
		h.start()
		defer h.stop()
		conn := h.recorder.at(0)

		// A burst of page views within one tick.
		h.stream.SetSymbols([]string{"ETHUSDT"})
		h.stream.SetSymbols([]string{"ETHUSDT", "SOLUSDT"})
		h.stream.SetSymbols([]string{"SOLUSDT", "BNBUSDT"})
		synctest.Wait()
		if n := len(conn.controlFrames()); n != 1 {
			t.Fatalf("frames before the tick = %d, want only the connect-time SUBSCRIBE", n)
		}

		h.tick()
		frames := conn.controlFrames()[1:]
		if len(frames) != 2 {
			t.Fatalf("frames on the tick = %d (%+v), want one UNSUBSCRIBE and one SUBSCRIBE", len(frames), frames)
		}
		assertFrame(t, frames[0], "UNSUBSCRIBE", streamsOf("BTCUSDT"))
		assertFrame(t, frames[1], "SUBSCRIBE", streamsOf("BNBUSDT", "SOLUSDT"))

		// An unchanged set sends nothing on later ticks.
		h.tick()
		h.tick()
		if n := len(conn.controlFrames()); n != 3 {
			t.Errorf("frames after idle ticks = %d, want 3", n)
		}

		// Sustained churn: a change every 100ms. Each one-second window holds exactly one
		// tick (offset by 50ms so no window edge lands on one) and so at most two frames.
		symbols := []string{"AAAUSDT", "BBBUSDT", "CCCUSDT"}
		time.Sleep(50 * time.Millisecond)
		before := len(conn.controlFrames())
		for window := range 3 {
			for i := range 10 {
				h.stream.SetSymbols([]string{symbols[(window*10+i)%len(symbols)]})
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
			}
			now := len(conn.controlFrames())
			if sent := now - before; sent == 0 || sent > 2 {
				t.Errorf("window %d sent %d control frames, want 1 or 2", window, sent)
			}
			before = now
		}
	})
}

func TestFocusStreamResubscribesTheDesiredSetAfterReconnecting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{})
		h.stream.SetSymbols([]string{"BTCUSDT"})
		h.start()
		defer h.stop()

		// The set changes while the connection is down.
		h.recorder.at(0).drop(errors.New("connection reset by peer"))
		h.stream.SetSymbols([]string{"BTCUSDT", "ETHUSDT"})
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()

		second := h.recorder.at(1)
		if second == nil {
			t.Fatal("did not reconnect")
		}
		frames := second.controlFrames()
		if len(frames) != 1 {
			t.Fatalf("frames on the new connection = %d, want 1", len(frames))
		}
		assertFrame(t, frames[0], "SUBSCRIBE", streamsOf("BTCUSDT", "ETHUSDT"))
	})
}

// Nobody viewing anything means no connection: not an idle one, and not an UNSUBSCRIBE
// either — closing does the same job.
func TestFocusStreamHoldsNoConnectionWhileNothingIsFocused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{})
		h.start()
		defer h.stop()

		h.tick()
		if h.recorder.count() != 0 {
			t.Fatal("dialled with nothing focused")
		}

		h.stream.SetSymbols([]string{"BTCUSDT"})
		synctest.Wait()
		if h.recorder.count() != 1 {
			t.Fatalf("dials = %d after focusing a symbol, want 1", h.recorder.count())
		}
		conn := h.recorder.at(0)

		h.stream.SetSymbols(nil)
		h.tick()
		if h.stream.Connected() {
			t.Error("still connected with nothing focused")
		}
		if n := len(conn.controlFrames()); n != 1 {
			t.Errorf("frames = %d, want the SUBSCRIBE only (closing needs no UNSUBSCRIBE)", n)
		}
		h.tick()
		if h.recorder.count() != 1 {
			t.Error("reconnected with nothing focused")
		}

		// The next viewer connects at once: closing for idleness earns no backoff.
		h.stream.SetSymbols([]string{"ETHUSDT"})
		synctest.Wait()
		if h.recorder.count() != 2 {
			t.Fatalf("dials = %d after a new viewer, want 2", h.recorder.count())
		}
		assertFrame(t, h.recorder.at(1).controlFrames()[0], "SUBSCRIBE", streamsOf("ETHUSDT"))
	})
}

func TestFocusStreamRetriesARejectedSubscribeOnTheNextTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{})
		h.stream.SetSymbols([]string{"BTCUSDT"})
		h.start()
		defer h.stop()
		conn := h.recorder.at(0)

		first := conn.controlFrames()[0]
		conn.frames <- []byte(fmt.Sprintf(`{"error":{"code":2,"msg":"Invalid request"},"id":%d}`, first.ID))
		synctest.Wait()
		if h.stream.LiveStreams() != 0 {
			t.Errorf("live = %d after a rejection, want 0", h.stream.LiveStreams())
		}

		h.tick()
		frames := conn.controlFrames()
		if len(frames) != 2 {
			t.Fatalf("frames = %d, want the rejected SUBSCRIBE retried once", len(frames))
		}
		assertFrame(t, frames[1], "SUBSCRIBE", streamsOf("BTCUSDT"))

		// Acknowledged, it is not sent again.
		conn.frames <- []byte(fmt.Sprintf(`{"result":null,"id":%d}`, frames[1].ID))
		h.tick()
		if n := len(conn.controlFrames()); n != 2 {
			t.Errorf("frames = %d after the acknowledgement, want 2", n)
		}
		if h.stream.LiveStreams() != binance.StreamsPerFocusedSymbol {
			t.Errorf("live = %d, want %d", h.stream.LiveStreams(), binance.StreamsPerFocusedSymbol)
		}
	})
}

func TestFocusStreamAnswersPingsAndSurvivesBadFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{})
		h.stream.SetSymbols([]string{"BTCUSDT"})
		h.start()
		defer h.stop()
		conn := h.recorder.at(0)

		if err := conn.ping("keepalive"); err != nil {
			t.Fatalf("ping handler: %v", err)
		}
		if conn.pongCount() != 1 {
			t.Errorf("pongs = %d, want 1", conn.pongCount())
		}

		conn.frames <- []byte(`not json`)
		conn.frames <- []byte(`{"stream":"btcusdt@bookTicker","data":{}}`)
		conn.frames <- []byte(aggTradeFixture)
		synctest.Wait()

		if h.stream.BadFrames() != 2 {
			t.Errorf("BadFrames = %d, want 2", h.stream.BadFrames())
		}
		h.mu.Lock()
		trades := len(h.trades)
		h.mu.Unlock()
		if trades != 1 {
			t.Errorf("trades = %d, want the good frame delivered after the bad ones", trades)
		}
		if h.recorder.count() != 1 {
			t.Error("a bad frame cost the connection")
		}
	})
}

// A failed connection is redialled with backoff, and a connection that drops straight away
// does not reset it.
func TestFocusStreamReconnectsWhenTheConnectionFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFocusHarness(t, binance.FocusStreamOptions{
			Backoff: func(attempt int) time.Duration { return time.Duration(attempt+1) * time.Second },
		})
		h.stream.SetSymbols([]string{"BTCUSDT"})
		h.start()
		defer h.stop()

		h.recorder.at(0).drop(errors.New("i/o timeout"))
		synctest.Wait()
		if h.stream.Connected() {
			t.Error("reports connected after the connection failed")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if h.recorder.count() != 2 {
			t.Fatalf("dials = %d after the first backoff, want 2", h.recorder.count())
		}
		// A connection that drops at once does not reset the backoff, so the next wait grows.
		h.recorder.at(1).drop(errors.New("i/o timeout"))
		time.Sleep(time.Second)
		synctest.Wait()
		if h.recorder.count() != 2 {
			t.Error("reconnected before the grown backoff elapsed")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if h.recorder.count() != 3 {
			t.Errorf("dials = %d after the second backoff, want 3", h.recorder.count())
		}
	})
}
