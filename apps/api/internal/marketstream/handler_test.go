package marketstream_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
)

type fakeEligibility map[string]bool

func (f fakeEligibility) IsEligible(_ context.Context, symbol string) (bool, error) {
	if symbol == "BROKENUSDT" {
		return false, errors.New("database unavailable")
	}
	return f[symbol], nil
}

type streamEnv struct {
	path    string
	server  *httptest.Server
	handler *marketstream.Handler
	hub     *marketstream.Hub
	client  *redis.Client
	mr      *miniredis.Miniredis
}

// newStreamEnv serves the endpoint the way cmd/api does — httpx's Echo, the /v1 group — on
// a real server whose write and read timeouts are far shorter than any stream, so a test
// that outlives them proves the stream clears them.
func newStreamEnv(t *testing.T, hubOpts marketstream.HubOptions, opts marketstream.HandlerOptions) *streamEnv {
	t.Helper()
	client, mr := testRedis(t)
	hub := startHub(t, client, hubOpts)

	opts.Hub = hub
	if opts.Eligibility == nil {
		opts.Eligibility = fakeEligibility{"BTCUSDT": true, "ETHUSDT": true}
	}
	opts.Logger = quietLogger()
	handler := marketstream.NewHandler(opts)

	e := httpx.NewEcho(quietLogger())
	handler.Register(httpx.V1(e))

	server := httptest.NewUnstartedServer(e)
	server.Config.WriteTimeout = 300 * time.Millisecond
	server.Config.ReadTimeout = 300 * time.Millisecond
	server.Config.RegisterOnShutdown(handler.Shutdown)
	server.Start()
	t.Cleanup(server.Close)

	path := "/v1/market/stream"
	if opts.Path != "" {
		path = "/v1" + opts.Path
	}
	return &streamEnv{path: path, server: server, handler: handler, hub: hub, client: client, mr: mr}
}

type sseEvent struct {
	name    string
	data    string
	comment string
}

// sseReader parses the stream on the client side, the way a browser would.
type sseReader struct {
	events chan sseEvent
	resp   *http.Response
	cancel context.CancelFunc
}

func (env *streamEnv) open(t *testing.T, query string) *sseReader {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, env.server.URL+env.path+"?"+query, nil)
	resp, err := env.server.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatalf("open stream: %v", err)
	}
	r := &sseReader{events: make(chan sseEvent, 64), resp: resp, cancel: cancel}
	t.Cleanup(func() { cancel(); _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		return r
	}
	go func() {
		defer close(r.events)
		scanner := bufio.NewScanner(resp.Body)
		var current sseEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if current != (sseEvent{}) {
					r.events <- current
				}
				current = sseEvent{}
			case strings.HasPrefix(line, ": "):
				current.comment = strings.TrimPrefix(line, ": ")
			case strings.HasPrefix(line, "event: "):
				current.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				current.data += strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return r
}

func (r *sseReader) next(t *testing.T) sseEvent {
	t.Helper()
	select {
	case event, ok := <-r.events:
		if !ok {
			t.Fatal("stream ended")
		}
		return event
	case <-time.After(3 * time.Second):
		t.Fatal("no event within 3s")
		return sseEvent{}
	}
}

// nextNamed skips pings and status changes the test is not about.
func (r *sseReader) nextNamed(t *testing.T, name string) sseEvent {
	t.Helper()
	for {
		event := r.next(t)
		if event.name == name {
			return event
		}
	}
}

func (r *sseReader) ended(t *testing.T) bool {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-r.events:
			if !ok {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

func decodeError(t *testing.T, resp *http.Response) httpx.ErrorBody {
	t.Helper()
	var body httpx.ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	return body.Error
}

func TestStreamRejectsBadRequestsWithTheEnvelope(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{}, marketstream.HandlerOptions{})
	tests := []struct {
		name   string
		query  string
		status int
		code   string
	}{
		{"missing symbol", "interval=1h", http.StatusBadRequest, httpx.CodeBadRequest},
		{"malformed symbol", "symbol=BTC%0AUSDT&interval=1h", http.StatusBadRequest, httpx.CodeBadRequest},
		{"missing interval", "symbol=BTCUSDT", http.StatusBadRequest, httpx.CodeBadRequest},
		{"unsupported interval", "symbol=BTCUSDT&interval=1m", http.StatusBadRequest, httpx.CodeInvalidTimeframe},
		{"ineligible symbol", "symbol=DELISTEDUSDT&interval=1h", http.StatusBadRequest, httpx.CodeBadRequest},
		{"eligibility unknown", "symbol=BROKENUSDT&interval=1h", http.StatusInternalServerError, httpx.CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := env.open(t, tt.query)
			if r.resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", r.resp.StatusCode, tt.status)
			}
			if body := decodeError(t, r.resp); body.Code != tt.code {
				t.Errorf("code = %q, want %q", body.Code, tt.code)
			}
		})
	}
	// Nothing invalid reached the worker's interest set.
	if env.mr.Exists(marketstream.InterestKey) {
		t.Error("a rejected request announced interest")
	}
}

func TestStreamSendsTheSnapshotThenLiveEvents(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{StaleAfter: time.Hour}, marketstream.HandlerOptions{})
	_ = env.mr.Set(marketstream.DepthKey("ETHUSDT"), `{"symbol":"ETHUSDT","lastUpdateId":7}`)
	_, _ = env.mr.Lpush(marketstream.TradesKey("ETHUSDT"), `{"id":1}`)
	_ = env.mr.Set(marketstream.KlineKey("ETHUSDT", "1h"), `{"symbol":"ETHUSDT","interval":"1h","closed":false}`)
	env.mr.HSet("tfl:t24", "ETHUSDT", "2000|2100|1900|2100|5|10000|99")

	r := env.open(t, "symbol=ETHUSDT&interval=1h")
	if r.resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", r.resp.StatusCode)
	}
	for header, want := range map[string]string{
		"Content-Type":      "text/event-stream",
		"Cache-Control":     "no-cache",
		"X-Accel-Buffering": "no",
	} {
		if got := r.resp.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if enc := r.resp.Header.Get("Content-Encoding"); enc != "" {
		t.Errorf("Content-Encoding = %q, want none", enc)
	}

	// The documented order: ticker, book, trades, candle.
	for _, want := range []struct{ name, contains string }{
		{"ticker", `"changePercent":"5.00"`},
		{"depth", `"lastUpdateId":7`},
		{"trades", `"snapshot":true,"trades":[{"id":1}]`},
		{"kline", `"interval":"1h"`},
	} {
		event := r.next(t)
		if event.name != want.name || !strings.Contains(event.data, want.contains) {
			t.Fatalf("snapshot event = %s %s, want %s containing %s", event.name, event.data, want.name, want.contains)
		}
	}

	waitSubscribed(t, env.mr, "ETHUSDT", 1)
	// Another interval's candle is not this stream's business; this one's is.
	publish(t, env.client, "ETHUSDT", marketstream.KindKline, "5m", marketstream.Kline{Symbol: "ETHUSDT", Interval: "5m"})
	publish(t, env.client, "ETHUSDT", marketstream.KindKline, "1h", marketstream.Kline{Symbol: "ETHUSDT", Interval: "1h", Close: "2101"})

	if status := r.next(t); status.name != "status" || !strings.Contains(status.data, `"live"`) {
		t.Errorf("event = %s %s, want the live status", status.name, status.data)
	}
	kline := r.next(t)
	if kline.name != "kline" || !strings.Contains(kline.data, `"close":"2101"`) {
		t.Errorf("event = %s %s, want only the 1h candle", kline.name, kline.data)
	}
}

// The server's WriteTimeout (300ms here, 60s in production) must not cut a stream, and a
// quiet stream must still carry heartbeats.
func TestStreamOutlivesTheServerTimeoutsAndSendsPings(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{StaleAfter: time.Hour},
		marketstream.HandlerOptions{PingInterval: 100 * time.Millisecond})
	r := env.open(t, "symbol=BTCUSDT&interval=5m")

	r.nextNamed(t, "trades") // The snapshot's empty trade list.
	pings := 0
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if event := r.next(t); event.comment == "ping" {
			pings++
		}
	}
	if pings < 5 {
		t.Errorf("pings in 1s = %d, want a steady heartbeat", pings)
	}

	waitSubscribed(t, env.mr, "BTCUSDT", 1)
	publish(t, env.client, "BTCUSDT", marketstream.KindDepth, "", marketstream.Depth{Symbol: "BTCUSDT", LastUpdateID: 11})
	if depth := r.nextNamed(t, "depth"); !strings.Contains(depth.data, `"lastUpdateId":11`) {
		t.Errorf("depth = %s, want a live event after the server timeouts passed", depth.data)
	}
}

func TestStreamCapsConcurrentStreamsPerCaller(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{}, marketstream.HandlerOptions{MaxPerCaller: 2, MaxStreams: 100})
	first := env.open(t, "symbol=BTCUSDT&interval=1h")
	second := env.open(t, "symbol=ETHUSDT&interval=1h")
	if first.resp.StatusCode != http.StatusOK || second.resp.StatusCode != http.StatusOK {
		t.Fatalf("statuses = %d, %d", first.resp.StatusCode, second.resp.StatusCode)
	}

	third := env.open(t, "symbol=BTCUSDT&interval=5m")
	if third.resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", third.resp.StatusCode)
	}
	body := decodeError(t, third.resp)
	if body.Code != httpx.CodeRateLimited || body.Details["limit"] != float64(2) {
		t.Errorf("error = %+v", body)
	}

	// Closing one frees its slot.
	first.cancel()
	if !first.ended(t) {
		t.Fatal("cancelled stream did not end")
	}
	eventually(t, "the slot to be released", func() bool {
		r := env.open(t, "symbol=BTCUSDT&interval=5m")
		return r.resp.StatusCode == http.StatusOK
	})
}

func TestStreamCapsConcurrentStreamsPerReplica(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{}, marketstream.HandlerOptions{MaxPerCaller: 10, MaxStreams: 1})
	if r := env.open(t, "symbol=BTCUSDT&interval=1h"); r.resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", r.resp.StatusCode)
	}
	if r := env.open(t, "symbol=ETHUSDT&interval=1h"); r.resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429 past the replica ceiling", r.resp.StatusCode)
	}
}

// A deploy must not wait out the 20s grace period for streams that never end on their own.
func TestStreamEndsOnServerShutdown(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{}, marketstream.HandlerOptions{})
	r := env.open(t, "symbol=BTCUSDT&interval=1h")
	r.nextNamed(t, "trades")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := env.server.Config.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("shutdown took %s; streams held it open", elapsed)
	}
	if !r.ended(t) {
		t.Error("the stream did not end on shutdown")
	}
}

func TestStreamIsUnavailableWhenTheHubHasStopped(t *testing.T) {
	client, _ := testRedis(t)
	hub := marketstream.NewHub(marketstream.HubOptions{Redis: client, Logger: quietLogger()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx) }()
	cancel()
	<-done

	handler := marketstream.NewHandler(marketstream.HandlerOptions{
		Hub: hub, Eligibility: fakeEligibility{"BTCUSDT": true}, MaxPerCaller: 4, MaxStreams: 10, Logger: quietLogger(),
	})
	e := httpx.NewEcho(quietLogger())
	handler.Register(httpx.V1(e))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/market/stream?symbol=BTCUSDT&interval=1h", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", rec.Code)
	}

	// The refused stream gave its slot back.
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/market/stream?symbol=BTCUSDT&interval=1h", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("second status = %d, want 503 again rather than 429", rec.Code)
	}
}

// A client that stops reading must not pin the handler: once the socket buffers fill, the
// rolling write deadline fails the write and the stream ends. (The hub's own cut-off for a
// client that falls behind is covered in the hub tests.)
func TestStreamEndsForAClientThatStopsReading(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{StaleAfter: time.Hour},
		marketstream.HandlerOptions{WriteTimeout: 200 * time.Millisecond})
	r := env.open(t, "symbol=BTCUSDT&interval=1h")
	r.nextNamed(t, "trades")
	waitSubscribed(t, env.mr, "BTCUSDT", 1)

	// From here the test reads nothing: the reader's queue fills, then the socket buffers.
	filler := strings.Repeat("x", 16<<10)
	pipe := env.client.Pipeline()
	for i := range 1000 {
		payload, _ := json.Marshal(marketstream.Kline{Symbol: "BTCUSDT", Interval: "1h", OpenTime: int64(i), Open: filler})
		envelope, _ := json.Marshal(marketstream.Envelope{Kind: marketstream.KindKline, Interval: "1h", Data: payload})
		pipe.Publish(context.Background(), marketstream.Channel("BTCUSDT"), envelope)
	}
	if _, err := pipe.Exec(context.Background()); err != nil {
		t.Fatalf("publish: %v", err)
	}
	eventually(t, "the handler to give up on the stuck client", func() bool {
		_, clients := env.hub.Counts()
		return clients == 0
	})
	if !r.ended(t) {
		t.Error("the stream of a client that stopped reading did not end")
	}
}

func TestStreamReportsStaleAfterSilence(t *testing.T) {
	env := newStreamEnv(t, marketstream.HubOptions{StaleAfter: 100 * time.Millisecond}, marketstream.HandlerOptions{})
	r := env.open(t, "symbol=BTCUSDT&interval=1h")
	status := r.nextNamed(t, "status")
	if !strings.Contains(status.data, `"state":"stale"`) {
		t.Errorf("status = %s, want stale after silence", status.data)
	}
}

// The futures stream serves the same events from its own namespace: snapshot keys, ticker
// hash, channel and interest all under tfl:fmd / tfl.fmd / tfl:ft24, and nothing from spot
// even for a symbol listed on both markets.
func TestFuturesStreamReadsOnlyTheFuturesNamespace(t *testing.T) {
	keys := marketstream.FuturesKeys
	env := newStreamEnv(t, marketstream.HubOptions{StaleAfter: time.Hour, Keys: keys},
		marketstream.HandlerOptions{Path: "/futures/market/stream"})

	// Spot state for the same symbol, which must never show.
	_ = env.mr.Set(marketstream.DepthKey("BTCUSDT"), `{"symbol":"BTCUSDT","lastUpdateId":1}`)
	env.mr.HSet("tfl:t24", "BTCUSDT", "1|1|1|1|1|1|1")
	// Futures state.
	_ = env.mr.Set(keys.DepthKey("BTCUSDT"), `{"symbol":"BTCUSDT","lastUpdateId":8812837560}`)
	_, _ = env.mr.Lpush(keys.TradesKey("BTCUSDT"), `{"id":2873310444}`)
	_ = env.mr.Set(keys.KlineKey("BTCUSDT", "1h"), `{"symbol":"BTCUSDT","interval":"1h","close":"84049.6"}`)
	env.mr.HSet("tfl:ft24", "BTCUSDT", "80000|86000|79000|84000|10|840000|1791341633281")

	r := env.open(t, "symbol=BTCUSDT&interval=1h")
	if r.resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", r.resp.StatusCode)
	}
	for _, want := range []struct{ name, contains string }{
		{"ticker", `"changePercent":"5.00"`},
		{"depth", `"lastUpdateId":8812837560`},
		{"trades", `"trades":[{"id":2873310444}]`},
		{"kline", `"close":"84049.6"`},
	} {
		event := r.next(t)
		if event.name != want.name || !strings.Contains(event.data, want.contains) {
			t.Fatalf("snapshot event = %s %s, want %s containing %s", event.name, event.data, want.name, want.contains)
		}
	}

	if _, err := env.mr.ZScore(keys.InterestKey, "BTCUSDT"); err != nil {
		t.Errorf("no futures interest announced: %v", err)
	}
	if env.mr.Exists(marketstream.InterestKey) {
		t.Error("the futures hub announced spot interest")
	}
	eventually(t, "the futures channel subscription", func() bool {
		return env.mr.PubSubNumSub(keys.Channel("BTCUSDT"))[keys.Channel("BTCUSDT")] == 1
	})

	// A spot publish for the same symbol is not this stream's; the futures one is.
	publish(t, env.client, "BTCUSDT", marketstream.KindKline, "1h", marketstream.Kline{Symbol: "BTCUSDT", Interval: "1h", Close: "1"})
	envelope, _ := json.Marshal(marketstream.Envelope{Kind: marketstream.KindKline, Interval: "1h",
		Data: json.RawMessage(`{"symbol":"BTCUSDT","interval":"1h","close":"84100"}`)})
	if err := env.client.Publish(context.Background(), keys.Channel("BTCUSDT"), envelope).Err(); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if kline := r.nextNamed(t, "kline"); !strings.Contains(kline.data, `"close":"84100"`) {
		t.Errorf("kline = %s, want the futures candle only", kline.data)
	}

	// The spot path is not mounted by a futures handler.
	resp, err := env.server.Client().Get(env.server.URL + "/v1/market/stream?symbol=BTCUSDT&interval=1h")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("spot path on a futures handler = %d, want 404", resp.StatusCode)
	}
}
