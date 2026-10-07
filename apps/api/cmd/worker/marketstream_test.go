package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

func testRedis(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, mr
}

// subscribe collects every envelope published on a symbol's channel.
type envelopeLog struct {
	mu        sync.Mutex
	envelopes []marketstream.Envelope
}

func (l *envelopeLog) all() []marketstream.Envelope {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]marketstream.Envelope(nil), l.envelopes...)
}

func subscribe(t *testing.T, client *redis.Client, symbol string) *envelopeLog {
	t.Helper()
	ps := client.Subscribe(context.Background(), marketstream.Channel(symbol))
	if _, err := ps.Receive(context.Background()); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	log := &envelopeLog{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for msg := range ps.Channel() {
			var envelope marketstream.Envelope
			if err := json.Unmarshal([]byte(msg.Payload), &envelope); err != nil {
				t.Errorf("undecodable envelope %q: %v", msg.Payload, err)
				continue
			}
			log.mu.Lock()
			log.envelopes = append(log.envelopes, envelope)
			log.mu.Unlock()
		}
	}()
	t.Cleanup(func() { _ = ps.Close(); <-done })
	return log
}

func testPublisher(t *testing.T) (*marketPublisher, *redis.Client, *miniredis.Miniredis) {
	t.Helper()
	client, mr := testRedis(t)
	logger, _ := testLogger()
	return newMarketPublisher(marketPublisherOptions{
		Redis:  client,
		Logger: logger,
		Now:    func() time.Time { return time.UnixMilli(1_700_000_000_000) },
	}), client, mr
}

func depthEvent(symbol string, updateID int64) marketEvent {
	return marketEvent{kind: marketDepth, receivedAt: 1_700_000_000_000, depth: binance.DepthEvent{
		Symbol: symbol, LastUpdateID: updateID,
		Bids: []binance.BookLevel{{Price: "100.10", Quantity: "1.5"}},
		Asks: []binance.BookLevel{{Price: "100.20", Quantity: "2.0"}},
	}}
}

func tradeEvent(symbol string, id int64) marketEvent {
	return marketEvent{kind: marketTrade, trade: binance.AggTradeEvent{
		Symbol: symbol, ID: id, Price: "100.15", Quantity: "0.5", TradeTime: 1000 + id, BuyerMaker: id%2 == 0,
	}}
}

func klineEvent(symbol string, tf indicators.Timeframe, closePrice string, closed bool) marketEvent {
	return marketEvent{kind: marketKline, kline: binance.KlineFrame{
		Symbol: symbol, Timeframe: tf, OpenTime: 1000, CloseTime: 2000,
		Open: "100", High: "101", Low: "99", Close: closePrice, Volume: "10", QuoteVolume: "1000",
		Closed: closed, EventTime: 1500,
	}}
}

// The book is throttled latest-wins: however many snapshots arrive within a window, one is
// published — the newest — and it becomes the snapshot a new viewer starts from.
func TestMarketPublisherPublishesTheNewestBookPerWindow(t *testing.T) {
	publisher, client, mr := testPublisher(t)
	published := subscribe(t, client, "BTCUSDT")

	for id := int64(1); id <= 3; id++ {
		publisher.add(depthEvent("BTCUSDT", id))
	}
	publisher.flush(context.Background(), true, false)

	eventually(t, "the book to be published", func() bool { return len(published.all()) == 1 })
	envelope := published.all()[0]
	if envelope.Kind != marketstream.KindDepth {
		t.Fatalf("kind = %q", envelope.Kind)
	}
	var depth marketstream.Depth
	if err := json.Unmarshal(envelope.Data, &depth); err != nil {
		t.Fatalf("decode depth: %v", err)
	}
	if depth.LastUpdateID != 3 || depth.Bids[0] != [2]string{"100.10", "1.5"} || depth.Time != 1_700_000_000_000 {
		t.Errorf("depth = %+v, want update 3 with its levels", depth)
	}

	snapshot, err := mr.Get(marketstream.DepthKey("BTCUSDT"))
	if err != nil || snapshot != string(envelope.Data) {
		t.Errorf("snapshot = %q (err %v), want the published payload", snapshot, err)
	}
	if ttl := mr.TTL(marketstream.DepthKey("BTCUSDT")); ttl != marketstream.DepthTTL {
		t.Errorf("depth TTL = %v, want %v", ttl, marketstream.DepthTTL)
	}
	if last, _ := mr.Get(marketstream.LastKey); last != "1700000000000" {
		t.Errorf("last publish = %q", last)
	}

	// The window is spent: a trade flush publishes no book.
	publisher.flush(context.Background(), false, true)
	time.Sleep(50 * time.Millisecond)
	if n := len(published.all()); n != 1 {
		t.Errorf("published = %d after an empty flush, want 1", n)
	}
}

// Trades go out as one batch per window, newest first and capped, and the snapshot list keeps
// the newest fifty with the newest at the head.
func TestMarketPublisherBatchesTradesNewestFirst(t *testing.T) {
	publisher, client, mr := testPublisher(t)
	published := subscribe(t, client, "ETHUSDT")

	for id := int64(1); id <= 60; id++ {
		publisher.add(tradeEvent("ETHUSDT", id))
	}
	publisher.flush(context.Background(), false, true)

	eventually(t, "the batch to be published", func() bool { return len(published.all()) == 1 })
	var batch marketstream.Trades
	if err := json.Unmarshal(published.all()[0].Data, &batch); err != nil {
		t.Fatalf("decode trades: %v", err)
	}
	if len(batch.Trades) != marketstream.MaxTrades || batch.Snapshot {
		t.Fatalf("batch = %d trades (snapshot=%v), want %d live", len(batch.Trades), batch.Snapshot, marketstream.MaxTrades)
	}
	if batch.Trades[0].ID != 60 || batch.Trades[len(batch.Trades)-1].ID != 11 {
		t.Errorf("batch runs %d..%d, want 60..11 newest first", batch.Trades[0].ID, batch.Trades[len(batch.Trades)-1].ID)
	}

	publisher.add(tradeEvent("ETHUSDT", 61))
	publisher.flush(context.Background(), false, true)

	key := marketstream.TradesKey("ETHUSDT")
	list, err := mr.List(key)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != marketstream.MaxTrades {
		t.Fatalf("snapshot list = %d entries, want %d", len(list), marketstream.MaxTrades)
	}
	var head, tail marketstream.Trade
	_ = json.Unmarshal([]byte(list[0]), &head)
	_ = json.Unmarshal([]byte(list[len(list)-1]), &tail)
	if head.ID != 61 || tail.ID != 12 {
		t.Errorf("snapshot list runs %d..%d, want 61..12", head.ID, tail.ID)
	}
	if ttl := mr.TTL(key); ttl != marketstream.TradesTTL {
		t.Errorf("trades TTL = %v, want %v", ttl, marketstream.TradesTTL)
	}
}

// Every kline frame is published, in order, carrying its interval for routing; the snapshot
// key per interval keeps the newest.
func TestMarketPublisherPublishesEveryKlineFrame(t *testing.T) {
	publisher, client, mr := testPublisher(t)
	published := subscribe(t, client, "BTCUSDT")

	publisher.add(klineEvent("BTCUSDT", indicators.TF1h, "100.5", false))
	publisher.add(klineEvent("BTCUSDT", indicators.TF1h, "100.7", true))
	publisher.add(klineEvent("BTCUSDT", indicators.TF5m, "100.6", false))
	publisher.flush(context.Background(), true, false)

	eventually(t, "three frames", func() bool { return len(published.all()) == 3 })
	envelopes := published.all()
	wantIntervals := []string{"1h", "1h", "5m"}
	for i, envelope := range envelopes {
		if envelope.Kind != marketstream.KindKline || envelope.Interval != wantIntervals[i] {
			t.Errorf("envelope %d = %s/%s, want kline/%s", i, envelope.Kind, envelope.Interval, wantIntervals[i])
		}
	}

	raw, _ := mr.Get(marketstream.KlineKey("BTCUSDT", "1h"))
	var kline marketstream.Kline
	if err := json.Unmarshal([]byte(raw), &kline); err != nil {
		t.Fatalf("decode kline snapshot %q: %v", raw, err)
	}
	if kline.Close != "100.7" || !kline.Closed || kline.QuoteVolume != "1000" {
		t.Errorf("1h snapshot = %+v, want the newest (closed) frame", kline)
	}
	if ttl := mr.TTL(marketstream.KlineKey("BTCUSDT", "1h")); ttl != marketstream.KlineTTL {
		t.Errorf("kline TTL = %v, want %v", ttl, marketstream.KlineTTL)
	}
}

func TestMarketPublisherWritesNothingWhenThereIsNothingToPublish(t *testing.T) {
	publisher, _, mr := testPublisher(t)
	publisher.flush(context.Background(), true, true)
	if mr.Exists(marketstream.LastKey) {
		t.Error("an empty flush advanced the publish heartbeat")
	}
}

// The focus stream's read goroutine must never wait on Redis.
func TestMarketPublisherDropsRatherThanBlocksWhenTheQueueIsFull(t *testing.T) {
	logger, _ := testLogger()
	publisher := newMarketPublisher(marketPublisherOptions{Logger: logger, QueueSize: 2})

	done := make(chan struct{})
	go func() {
		defer close(done)
		for id := range int64(10) {
			publisher.OfferTrade(binance.AggTradeEvent{Symbol: "BTCUSDT", ID: id})
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Offer blocked on a full queue")
	}
	if publisher.dropped.Load() != 8 || publisher.received.Load() != 10 {
		t.Errorf("received/dropped = %d/%d, want 10/8", publisher.received.Load(), publisher.dropped.Load())
	}
}

func TestMarketPublisherRunFlushesOnItsTickers(t *testing.T) {
	client, _ := testRedis(t)
	logger, _ := testLogger()
	publisher := newMarketPublisher(marketPublisherOptions{
		Redis: client, Logger: logger, DepthInterval: 10 * time.Millisecond, TradeInterval: 10 * time.Millisecond,
	})
	published := subscribe(t, client, "BTCUSDT")
	runInBackground(t, publisher.Run)

	publisher.OfferDepth(depthEvent("BTCUSDT", 7).depth)
	publisher.OfferTrade(tradeEvent("BTCUSDT", 1).trade)
	eventually(t, "a book and a trade batch", func() bool { return len(published.all()) == 2 })
}

type recordingFocus struct {
	mu   sync.Mutex
	sets [][]string
}

func (f *recordingFocus) SetSymbols(symbols []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, append([]string{}, symbols...))
}

func (f *recordingFocus) last() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) == 0 {
		return nil
	}
	return f.sets[len(f.sets)-1]
}

func testPoller(t *testing.T, eligible []string, max int) (*interestPoller, *recordingFocus, *redis.Client, *miniredis.Miniredis) {
	t.Helper()
	client, mr := testRedis(t)
	logger, _ := testLogger()
	set := &prices.EligibleSet{}
	set.Replace(eligible)
	focus := &recordingFocus{}
	return newInterestPoller(interestPollerOptions{
		Redis: client, Eligible: set, Focus: focus, MaxSymbols: max, Logger: logger,
		Now: func() time.Time { return time.UnixMilli(10_000) },
	}), focus, client, mr
}

func TestInterestPollerFocusesTheNewestEligibleUnexpiredSymbols(t *testing.T) {
	poller, focus, client, mr := testPoller(t, []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "BNBUSDT"}, 2)
	ctx := context.Background()
	client.ZAdd(ctx, marketstream.InterestKey,
		redis.Z{Score: 9_000, Member: "OLDUSDT"},    // expired
		redis.Z{Score: 10_000, Member: "EDGEUSDT"},  // expires now: still in
		redis.Z{Score: 50_000, Member: "BTCUSDT"},   // newest
		redis.Z{Score: 40_000, Member: "DELISTUSD"}, // not eligible
		redis.Z{Score: 30_000, Member: "ETHUSDT"},
		redis.Z{Score: 20_000, Member: "SOLUSDT"}, // over the cap
	)

	if err := poller.poll(ctx); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if got := strings.Join(focus.last(), ","); got != "BTCUSDT,ETHUSDT" {
		t.Errorf("focused = %s, want the two newest eligible", got)
	}
	members, _ := mr.ZMembers(marketstream.InterestKey)
	remaining := strings.Join(members, ",")
	if strings.Contains(remaining, "OLDUSDT") {
		t.Errorf("an expired member was not pruned: %s", remaining)
	}
	if !strings.Contains(remaining, "EDGEUSDT") {
		t.Errorf("a member expiring exactly now was pruned early: %s", remaining)
	}
	// Something is focused, so the heartbeat is the publisher's to write.
	if mr.Exists(marketstream.LastKey) {
		t.Error("the poller wrote the heartbeat while symbols are focused")
	}
}

func TestInterestPollerHeartbeatsWhenNothingIsViewed(t *testing.T) {
	poller, focus, _, mr := testPoller(t, []string{"BTCUSDT"}, 25)
	if err := poller.poll(context.Background()); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if len(focus.sets) != 1 || len(focus.last()) != 0 {
		t.Errorf("SetSymbols calls = %v, want one with an empty set", focus.sets)
	}
	if last, _ := mr.Get(marketstream.LastKey); last != "10000" {
		t.Errorf("idle heartbeat = %q, want 10000", last)
	}
}

// A Redis failure leaves the focused set alone rather than unsubscribing every viewer.
func TestInterestPollerKeepsTheFocusedSetWhenRedisFails(t *testing.T) {
	poller, focus, _, mr := testPoller(t, []string{"BTCUSDT"}, 25)
	mr.SetError("LOADING")
	if err := poller.poll(context.Background()); err == nil {
		t.Fatal("poll succeeded against a failing Redis")
	}
	if len(focus.sets) != 0 {
		t.Errorf("SetSymbols called %d times on a failed poll, want 0", len(focus.sets))
	}
}

// The worker path end to end: a viewer's interest focuses the symbol, the focus connection
// subscribes it, and Binance's frames come out as published events and snapshot keys.
func TestMarketStreamPipelineFocusesViewedSymbolsAndPublishes(t *testing.T) {
	var (
		subscribeMu sync.Mutex
		subscribed  []string
	)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" {
			http.NotFound(w, r)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var frame binance.ControlFrame
			if err := conn.ReadJSON(&frame); err != nil {
				return
			}
			subscribeMu.Lock()
			subscribed = append(subscribed, frame.Params...)
			subscribeMu.Unlock()
			_ = conn.WriteJSON(map[string]any{"result": nil, "id": frame.ID})
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":42,"bids":[["100.1","1"]],"asks":[["100.2","1"]]}}`))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"stream":"btcusdt@aggTrade","data":{"e":"aggTrade","E":5,"s":"BTCUSDT","a":9,"p":"100.15","q":"0.5","T":4,"m":true,"M":true}}`))
		}
	}))
	t.Cleanup(server.Close)

	client, mr := testRedis(t)
	logger, _ := testLogger()
	eligible := &prices.EligibleSet{}
	eligible.Replace([]string{"BTCUSDT"})
	client.ZAdd(context.Background(), marketstream.InterestKey,
		redis.Z{Score: float64(time.Now().Add(time.Minute).UnixMilli()), Member: "BTCUSDT"})

	pipeline := newMarketStreamPipeline(marketStreamPipelineOptions{
		Redis: client, Eligible: eligible, MaxSymbols: 25, Logger: logger,
		Focus: binance.FocusStreamOptions{BaseURL: "ws" + strings.TrimPrefix(server.URL, "http")},
	})
	runInBackground(t, pipeline.Run)

	eventually(t, "the book snapshot", func() bool { return mr.Exists(marketstream.DepthKey("BTCUSDT")) })
	eventually(t, "the trade snapshot", func() bool { return mr.Exists(marketstream.TradesKey("BTCUSDT")) })
	if !mr.Exists(marketstream.LastKey) {
		t.Error("publishing did not advance the heartbeat")
	}
	subscribeMu.Lock()
	defer subscribeMu.Unlock()
	if len(subscribed) != binance.StreamsPerFocusedSymbol {
		t.Errorf("subscribed %v, want BTCUSDT's %d streams", subscribed, binance.StreamsPerFocusedSymbol)
	}
}

// fakeFstream is one fstream path: it records what each connection subscribes and answers
// every SUBSCRIBE with the frames it was given.
func fakeFstream(t *testing.T, frames ...string) (url string, subscribed func() []string) {
	t.Helper()
	var (
		mu  sync.Mutex
		got []string
	)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" {
			http.NotFound(w, r)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var frame binance.ControlFrame
			if err := conn.ReadJSON(&frame); err != nil {
				return
			}
			mu.Lock()
			got = append(got, frame.Params...)
			mu.Unlock()
			_ = conn.WriteJSON(map[string]any{"result": nil, "id": frame.ID})
			for _, payload := range frames {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(payload))
			}
		}
	}))
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http"), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// The futures pipeline: one interest set drives two sockets, the public one carrying only the
// book and the market one only trades and candles, and everything lands in the futures
// namespace with the spot keys untouched.
func TestFuturesMarketStreamPipelineSplitsSocketsAndNamespaces(t *testing.T) {
	publicURL, publicSubscribed := fakeFstream(t,
		`{"stream":"btcusdt@depth20@100ms","data":{"e":"depthUpdate","E":1791341633281,"T":1791341633275,"s":"BTCUSDT","ps":"BTCUSDT","U":8812837421,"u":8812837560,"pu":8812837400,"b":[["84054.00","9.562"]],"a":[["84054.10","2.118"]]}}`)
	marketURL, marketSubscribed := fakeFstream(t,
		`{"stream":"btcusdt@aggTrade","data":{"e":"aggTrade","E":1791341633290,"a":2873310444,"s":"BTCUSDT","p":"84049.60","q":"0.010","nq":"0.010","f":1,"l":2,"T":1791341633288,"m":true,"st":1}}`,
		`{"stream":"btcusdt@kline_1h","data":{"e":"kline","E":1791341633300,"s":"BTCUSDT","k":{"t":1791338400000,"T":1791341999999,"s":"BTCUSDT","i":"1h","o":"84100.00","c":"84049.60","h":"84120.50","l":"84010.00","v":"512.338","x":false,"q":"43080123.45"}}}`)

	client, mr := testRedis(t)
	logger, _ := testLogger()
	eligible := &prices.EligibleSet{}
	eligible.Replace([]string{"BTCUSDT"})
	keys := marketstream.FuturesKeys
	client.ZAdd(context.Background(), keys.InterestKey,
		redis.Z{Score: float64(time.Now().Add(time.Minute).UnixMilli()), Member: "BTCUSDT"})

	focuses := futuresFocusOptions()
	focuses[0].BaseURL, focuses[1].BaseURL = publicURL, marketURL
	pipeline := newMarketStreamPipeline(marketStreamPipelineOptions{
		Redis: client, Keys: keys, Eligible: eligible, MaxSymbols: 25, Logger: logger, Focuses: focuses,
	})
	runInBackground(t, pipeline.Run)

	eventually(t, "the futures book", func() bool { return mr.Exists(keys.DepthKey("BTCUSDT")) })
	eventually(t, "the futures trades", func() bool { return mr.Exists(keys.TradesKey("BTCUSDT")) })
	eventually(t, "the futures candle", func() bool { return mr.Exists(keys.KlineKey("BTCUSDT", "1h")) })

	book, _ := mr.Get(keys.DepthKey("BTCUSDT"))
	var depth marketstream.Depth
	if err := json.Unmarshal([]byte(book), &depth); err != nil || depth.LastUpdateID != 8812837560 ||
		len(depth.Bids) != 1 || depth.Bids[0] != [2]string{"84054.00", "9.562"} {
		t.Errorf("futures book = %s (%v)", book, err)
	}
	if !mr.Exists(keys.LastKey) {
		t.Error("publishing did not advance the futures heartbeat")
	}
	for _, spotKey := range []string{
		marketstream.SpotKeys.LastKey, marketstream.SpotKeys.DepthKey("BTCUSDT"), marketstream.SpotKeys.TradesKey("BTCUSDT"),
	} {
		if mr.Exists(spotKey) {
			t.Errorf("the futures pipeline wrote spot key %s", spotKey)
		}
	}

	if got := publicSubscribed(); !reflect.DeepEqual(got, []string{"btcusdt@depth20@100ms"}) {
		t.Errorf("public socket subscribed %v, want only the book", got)
	}
	wantMarket := binance.FocusMarketStreamNames("BTCUSDT")
	sort.Strings(wantMarket)
	if got := marketSubscribed(); !reflect.DeepEqual(got, wantMarket) {
		t.Errorf("market socket subscribed %v, want %v", got, wantMarket)
	}
	if got := pipeline.focus.LiveStreams(); got != binance.StreamsPerFocusedSymbol {
		t.Errorf("live streams across both sockets = %d, want %d", got, binance.StreamsPerFocusedSymbol)
	}
}
