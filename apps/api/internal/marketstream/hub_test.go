package marketstream_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testRedis(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, mr
}

// startHub runs a hub until the test ends.
func startHub(t *testing.T, client *redis.Client, opts marketstream.HubOptions) *marketstream.Hub {
	t.Helper()
	opts.Redis = client
	opts.Logger = quietLogger()
	if opts.PollInterval == 0 {
		opts.PollInterval = 10 * time.Millisecond
	}
	hub := marketstream.NewHub(opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("hub did not stop")
		}
	})
	return hub
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func publish(t *testing.T, client *redis.Client, symbol, kind, interval string, data any) {
	t.Helper()
	payload, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	envelope, _ := json.Marshal(marketstream.Envelope{Kind: kind, Interval: interval, Data: payload})
	if err := client.Publish(context.Background(), marketstream.Channel(symbol), envelope).Err(); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

// waitSubscribed waits for the hub's Redis subscription to be live, so a publish is not
// sent into a channel nobody is listening on yet.
func waitSubscribed(t *testing.T, mr *miniredis.Miniredis, symbol string, want int) {
	t.Helper()
	eventually(t, "the channel subscription", func() bool {
		return mr.PubSubNumSub(marketstream.Channel(symbol))[marketstream.Channel(symbol)] == want
	})
}

func receive(t *testing.T, ch <-chan marketstream.Event) marketstream.Event {
	t.Helper()
	select {
	case event := <-ch:
		return event
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
		return marketstream.Event{}
	}
}

func TestHubDeliversLiveEventsAndAnnouncesInterest(t *testing.T) {
	client, mr := testRedis(t)
	now := time.UnixMilli(1_000_000)
	hub := startHub(t, client, marketstream.HubOptions{Now: func() time.Time { return now }})

	sub, err := hub.Subscribe(context.Background(), "BTCUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	// The worker learns of the viewer at once, with the linger expiry.
	score, err := mr.ZScore(marketstream.InterestKey, "BTCUSDT")
	if err != nil || int64(score) != now.Add(marketstream.InterestTTL).UnixMilli() {
		t.Errorf("interest score = %v (err %v), want now+%v", score, err, marketstream.InterestTTL)
	}

	waitSubscribed(t, mr, "BTCUSDT", 1)
	publish(t, client, "BTCUSDT", marketstream.KindTrades, "",
		marketstream.Trades{Symbol: "BTCUSDT", Trades: []marketstream.Trade{{ID: 1, Price: "1", Quantity: "2", Time: 3}}})

	// The first data announces the stream live, then the event itself follows.
	status := receive(t, sub.Events())
	if status.Kind != marketstream.KindStatus || !strings.Contains(string(status.Data), `"state":"live"`) {
		t.Errorf("first event = %s %s, want a live status", status.Kind, status.Data)
	}
	trades := receive(t, sub.Events())
	if trades.Kind != marketstream.KindTrades || !strings.Contains(string(trades.Data), `"price":"1"`) {
		t.Errorf("event = %s %s", trades.Kind, trades.Data)
	}
	if got, ok := hub.Status("BTCUSDT"); !ok || !strings.Contains(string(got.Data), "live") {
		t.Errorf("Status = %s (ok=%v), want live", got.Data, ok)
	}
}

// A slow client never holds the hub back: the book is latest-wins, so three books published
// to a client that read none leave exactly the newest waiting.
func TestHubBookIsLatestWinsPerClient(t *testing.T) {
	client, mr := testRedis(t)
	hub := startHub(t, client, marketstream.HubOptions{})
	sub, err := hub.Subscribe(context.Background(), "ETHUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()
	waitSubscribed(t, mr, "ETHUSDT", 1)

	for id := int64(1); id <= 3; id++ {
		publish(t, client, "ETHUSDT", marketstream.KindDepth, "", marketstream.Depth{Symbol: "ETHUSDT", LastUpdateID: id})
	}
	eventually(t, "the last book to arrive", func() bool {
		select {
		case event := <-sub.Depth():
			if strings.Contains(string(event.Data), `"lastUpdateId":3`) {
				return true
			}
			t.Logf("older book still queued: %s", event.Data)
			return false
		default:
			return false
		}
	})
}

// A client stuck past its buffer is told to go, rather than the hub queueing without bound
// or silently losing trades from the middle of its tape.
func TestHubCutsOffAClientThatFallsBehind(t *testing.T) {
	client, mr := testRedis(t)
	hub := startHub(t, client, marketstream.HubOptions{ClientBuffer: 2})
	slow, err := hub.Subscribe(context.Background(), "BTCUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer slow.Close()
	fast, err := hub.Subscribe(context.Background(), "BTCUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer fast.Close()
	waitSubscribed(t, mr, "BTCUSDT", 1)

	var received int
	var mu sync.Mutex
	stopFast := make(chan struct{})
	go func() {
		for {
			select {
			case <-fast.Events():
				mu.Lock()
				received++
				mu.Unlock()
			case <-stopFast:
				return
			}
		}
	}()
	defer close(stopFast)

	// Publish one kline at a time and let the fast client read it before the next, so it
	// keeps up by construction. A burst could overrun its 2-slot buffer on a slow runner
	// (-race in CI) and cut it off too, which is the behaviour under test, not a bug.
	for id := range 5 {
		publish(t, client, "BTCUSDT", marketstream.KindKline, "1h", marketstream.Kline{Symbol: "BTCUSDT", OpenTime: int64(id)})
		want := id + 2 // the live status arrives with the first kline
		eventually(t, "the fast client to read each event", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return received == want
		})
	}
	select {
	case <-slow.Lagged():
	case <-time.After(3 * time.Second):
		t.Fatal("the stuck client was not marked lagged")
	}
	select {
	case <-fast.Lagged():
		t.Error("the client that kept up was cut off")
	default:
	}
}

// One Redis subscription per symbol per replica, released only by the last client.
func TestHubRefCountsTheChannelSubscription(t *testing.T) {
	client, mr := testRedis(t)
	hub := startHub(t, client, marketstream.HubOptions{})

	first, err := hub.Subscribe(context.Background(), "SOLUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	second, err := hub.Subscribe(context.Background(), "SOLUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	waitSubscribed(t, mr, "SOLUSDT", 1)
	if symbols, clients := hub.Counts(); symbols != 1 || clients != 2 {
		t.Errorf("counts = %d symbols / %d clients, want 1/2", symbols, clients)
	}

	first.Close()
	first.Close() // Idempotent.
	time.Sleep(50 * time.Millisecond)
	waitSubscribed(t, mr, "SOLUSDT", 1)

	second.Close()
	waitSubscribed(t, mr, "SOLUSDT", 0)
	if symbols, clients := hub.Counts(); symbols != 0 || clients != 0 {
		t.Errorf("counts = %d/%d after every client left, want 0/0", symbols, clients)
	}
	// Interest is left to linger rather than withdrawn.
	if _, err := mr.ZScore(marketstream.InterestKey, "SOLUSDT"); err != nil {
		t.Error("interest was withdrawn on unsubscribe; the linger window keeps it")
	}
}

// Concurrent arrivals and departures for one symbol must end subscribed exactly when a
// client remains — the unsubscribe of one must never land after the subscribe of the next.
func TestHubSubscribeAndCloseRaceSafely(t *testing.T) {
	client, mr := testRedis(t)
	hub := startHub(t, client, marketstream.HubOptions{})

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			sub, err := hub.Subscribe(context.Background(), "BNBUSDT")
			if err != nil {
				t.Errorf("Subscribe: %v", err)
				return
			}
			sub.Close()
		})
	}
	wg.Wait()
	keeper, err := hub.Subscribe(context.Background(), "BNBUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer keeper.Close()
	waitSubscribed(t, mr, "BNBUSDT", 1)
}

func TestHubPollsTheTickerAndSendsItOncePerUpdate(t *testing.T) {
	client, mr := testRedis(t)
	hub := startHub(t, client, marketstream.HubOptions{StaleAfter: time.Hour})
	sub, err := hub.Subscribe(context.Background(), "BTCUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	mr.HSet(prices.TickerHashKey, "BTCUSDT", "60000|66000|59000|63000|10.5|650000|1700")
	event := receive(t, sub.Events())
	var ticker marketstream.Ticker
	if err := json.Unmarshal(event.Data, &ticker); err != nil || event.Kind != marketstream.KindTicker {
		t.Fatalf("event = %s %s (err %v)", event.Kind, event.Data, err)
	}
	want := marketstream.Ticker{
		Symbol: "BTCUSDT", Open: "60000", High: "66000", Low: "59000", Last: "63000",
		Volume: "10.5", QuoteVolume: "650000", Change: "3000", ChangePercent: "5.00", EventTime: 1700,
	}
	if ticker != want {
		t.Errorf("ticker = %+v\nwant     %+v", ticker, want)
	}

	// Unchanged event time: nothing new to say.
	time.Sleep(50 * time.Millisecond)
	select {
	case extra := <-sub.Events():
		t.Errorf("unchanged ticker re-sent: %s", extra.Data)
	default:
	}
}

func TestTickerEventGuardsAZeroOpen(t *testing.T) {
	event, err := marketstream.TickerEvent("NEWUSDT", prices.Ticker{
		Close: decimal.RequireFromString("1.5"), EventTime: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(event.Data), `"changePercent":"0.00"`) {
		t.Errorf("ticker = %s, want a zero percentage rather than a division by zero", event.Data)
	}
}

// A symbol that goes quiet is reported stale after the threshold, and live again when data
// resumes — the whole point of the status event for a worker outage.
func TestHubReportsStaleAndLive(t *testing.T) {
	client, mr := testRedis(t)
	hub := startHub(t, client, marketstream.HubOptions{StaleAfter: 60 * time.Millisecond})
	sub, err := hub.Subscribe(context.Background(), "BTCUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	if _, known := hub.Status("BTCUSDT"); known {
		t.Error("a symbol just subscribed reports a state; it is still connecting")
	}

	stale := receive(t, sub.Events())
	if !strings.Contains(string(stale.Data), `"state":"stale"`) || !strings.Contains(string(stale.Data), `"lastUpdate":null`) {
		t.Errorf("event = %s, want stale with no last update", stale.Data)
	}

	waitSubscribed(t, mr, "BTCUSDT", 1)
	publish(t, client, "BTCUSDT", marketstream.KindDepth, "", marketstream.Depth{Symbol: "BTCUSDT"})
	live := receive(t, sub.Events())
	if !strings.Contains(string(live.Data), `"state":"live"`) {
		t.Errorf("event = %s, want live once data resumes", live.Data)
	}
}

func TestHubHeartbeatKeepsInterestAlive(t *testing.T) {
	client, mr := testRedis(t)
	var mu sync.Mutex
	now := time.UnixMilli(1_000_000)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	hub := startHub(t, client, marketstream.HubOptions{Now: clock, HeartbeatInterval: 10 * time.Millisecond})
	sub, err := hub.Subscribe(context.Background(), "BTCUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	mu.Lock()
	now = now.Add(20 * time.Second)
	mu.Unlock()
	want := float64(time.UnixMilli(1_000_000).Add(20*time.Second + marketstream.InterestTTL).UnixMilli())
	eventually(t, "the heartbeat to raise the expiry", func() bool {
		score, err := mr.ZScore(marketstream.InterestKey, "BTCUSDT")
		return err == nil && score == want
	})
}

func TestHubSnapshot(t *testing.T) {
	client, mr := testRedis(t)
	hub := startHub(t, client, marketstream.HubOptions{})

	empty, err := hub.Snapshot(context.Background(), "BTCUSDT", "1h")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if empty.Depth != nil || empty.Kline != nil || empty.Ticker != nil {
		t.Errorf("empty snapshot = %+v, want nothing recorded", empty)
	}
	if string(empty.Trades) != `{"symbol":"BTCUSDT","snapshot":true,"trades":[]}` {
		t.Errorf("empty trades = %s, want an explicit empty list", empty.Trades)
	}

	_ = mr.Set(marketstream.DepthKey("BTCUSDT"), `{"symbol":"BTCUSDT","lastUpdateId":9}`)
	_ = mr.Set(marketstream.KlineKey("BTCUSDT", "1h"), `{"symbol":"BTCUSDT","interval":"1h"}`)
	_ = mr.Set(marketstream.KlineKey("BTCUSDT", "5m"), `{"symbol":"BTCUSDT","interval":"5m"}`)
	_, _ = mr.Lpush(marketstream.TradesKey("BTCUSDT"), `{"id":1}`)
	_, _ = mr.Lpush(marketstream.TradesKey("BTCUSDT"), `{"id":2}`)
	mr.HSet(prices.TickerHashKey, "BTCUSDT", "1|2|1|2|3|4|5")

	full, err := hub.Snapshot(context.Background(), "BTCUSDT", "1h")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if string(full.Depth) != `{"symbol":"BTCUSDT","lastUpdateId":9}` {
		t.Errorf("depth = %s", full.Depth)
	}
	if !strings.Contains(string(full.Kline), `"1h"`) {
		t.Errorf("kline = %s, want the requested interval", full.Kline)
	}
	if string(full.Trades) != `{"symbol":"BTCUSDT","snapshot":true,"trades":[{"id":2},{"id":1}]}` {
		t.Errorf("trades = %s, want newest first", full.Trades)
	}
	if !strings.Contains(string(full.Ticker), `"changePercent":"100.00"`) {
		t.Errorf("ticker = %s", full.Ticker)
	}
}

func TestHubRefusesSubscribersOnceStopped(t *testing.T) {
	client, _ := testRedis(t)
	hub := marketstream.NewHub(marketstream.HubOptions{Redis: client, Logger: quietLogger()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx) }()

	sub, err := hub.Subscribe(context.Background(), "BTCUSDT")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	cancel()
	<-done

	select {
	case <-sub.Done():
	default:
		t.Error("a client of a stopped hub is not told so")
	}
	sub.Close()
	if _, err := hub.Subscribe(context.Background(), "ETHUSDT"); err != marketstream.ErrHubClosed {
		t.Errorf("Subscribe after stop = %v, want ErrHubClosed", err)
	}
}
