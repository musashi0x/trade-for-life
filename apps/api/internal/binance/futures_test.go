package binance_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// readFixture loads a trimmed live capture from testdata/futures (2026-10-07).
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join("testdata", "futures", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return payload
}

func TestBuildFuturesUniverseKeepsOnlyUSDTPerpetualsTrading(t *testing.T) {
	var info struct {
		Symbols []binance.RawFuturesSymbol `json:"symbols"`
	}
	if err := json.Unmarshal(readFixture(t, "exchangeinfo.json"), &info); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(info.Symbols) != 5 {
		t.Fatalf("fixture has %d symbols, want 5", len(info.Symbols))
	}

	// The fixture holds one symbol of each kind the filter must drop: a TRADIFI_PERPETUAL, a
	// SETTLING perpetual, a quarterly, and a USDC-margined perpetual.
	universe := binance.BuildFuturesUniverse(info.Symbols)
	if len(universe) != 1 || universe[0].Symbol != "BTCUSDT" {
		t.Fatalf("universe = %+v, want only BTCUSDT", universe)
	}

	f := universe[0].Filters
	if !f.Complete() {
		t.Fatalf("BTCUSDT filters incomplete: %+v", f)
	}
	checks := map[string]struct{ got, want string }{
		"tick":         {f.TickSize.Decimal.String(), "0.1"},
		"step":         {f.StepSize.Decimal.String(), "0.001"},
		"max qty":      {f.MaxQty.Decimal.String(), "1000"},
		"market max":   {f.MarketMaxQty.Decimal.String(), "120"},
		"min notional": {f.MinNotional.Decimal.String(), "50"},
	}
	for name, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", name, c.got, c.want)
		}
	}
}

func TestParseFuturesFilters(t *testing.T) {
	raw := binance.RawFuturesSymbol{Filters: []json.RawMessage{
		json.RawMessage(`{"filterType":"PRICE_FILTER","tickSize":"0","minPrice":"1","maxPrice":"9"}`),
		json.RawMessage(`{"filterType":"LOT_SIZE","stepSize":"0.01","minQty":"0.01","maxQty":"10"}`),
		json.RawMessage(`{"filterType":"LOT_SIZE","stepSize":"5","minQty":"5","maxQty":"50"}`),
		json.RawMessage(`{"filterType":"MIN_NOTIONAL","notional":5}`),
		json.RawMessage(`not json`),
	}}
	f := binance.ParseFuturesFilters(raw)
	if f.TickSize.Valid {
		t.Error("a zero tick size must be invalid, not a rule that divides by zero")
	}
	if got := f.StepSize.Decimal.String(); got != "0.01" {
		t.Errorf("step = %s, want the first LOT_SIZE's 0.01", got)
	}
	if f.MinNotional.Valid {
		t.Error("a numeric notional is not the string Binance sends and must not parse")
	}
	if f.Complete() {
		t.Error("filters with no tick, market lot or notional must not be complete")
	}
}

func TestParseFuturesFrameMarkPrice(t *testing.T) {
	frame, err := binance.ParseFuturesFrame(readFixture(t, "markprice_arr.json"))
	if err != nil {
		t.Fatalf("ParseFuturesFrame: %v", err)
	}
	if len(frame.Marks) != 3 || len(frame.Prices) != 0 || frame.Skipped != 0 {
		t.Fatalf("frame = %d marks, %d prices, %d skipped; want 3, 0, 0",
			len(frame.Marks), len(frame.Prices), frame.Skipped)
	}

	var btc binance.MarkSample
	for _, m := range frame.Marks {
		if m.Symbol == "BTCUSDT" {
			btc = m
		}
	}
	// `p` is the mark and `P` the estimated settle price; exact key matching must not mix
	// them up (the capture has p=83809.14382609, P=83865.69569155).
	if got := btc.MarkPrice.String(); got != "83809.14382609" {
		t.Errorf("mark = %s, want 83809.14382609 from key p", got)
	}
	if got := btc.IndexPrice.Decimal.String(); got != "83859.21804348" {
		t.Errorf("index = %s, want 83859.21804348", got)
	}
	if got := btc.FundingRate.Decimal.String(); got != "-0.00003359" {
		t.Errorf("rate = %s, want -0.00003359", got)
	}
	if btc.NextFundingTime != 1791360000000 || btc.EventTime != 1791341623000 {
		t.Errorf("times = T %d, E %d", btc.NextFundingTime, btc.EventTime)
	}
}

func TestParseFuturesFrameMiniTicker(t *testing.T) {
	frame, err := binance.ParseFuturesFrame(readFixture(t, "miniticker_arr.json"))
	if err != nil {
		t.Fatalf("ParseFuturesFrame: %v", err)
	}
	if len(frame.Prices) != 3 || len(frame.Marks) != 0 {
		t.Fatalf("frame = %d prices, %d marks; want 3, 0", len(frame.Prices), len(frame.Marks))
	}
	if got := frame.Prices[0].Price.String(); got != "83794.2" {
		t.Errorf("BTCUSDT last = %s, want 83794.2", got)
	}
	stats := frame.Prices[0].Stats
	if stats == nil {
		t.Fatal("futures samples must keep the 24h window for tfl:ft24")
	}
	for name, tt := range map[string]struct{ got, want string }{
		"open":        {stats.Open.String(), "85525.2"},
		"high":        {stats.High.String(), "86664.9"},
		"low":         {stats.Low.String(), "83500"},
		"volume":      {stats.Volume.String(), "139605.861"},
		"quoteVolume": {stats.QuoteVolume.String(), "11922719918.25"},
	} {
		if tt.got != tt.want {
			t.Errorf("BTCUSDT %s = %s, want %s", name, tt.got, tt.want)
		}
	}
}

func TestParseFuturesFrameSkipsBadEntriesAndRejectsUnknownStreams(t *testing.T) {
	frame, err := binance.ParseFuturesFrame([]byte(`{"stream":"!markPrice@arr@1s","data":[
		{"e":"markPriceUpdate","E":1,"s":"AUSDT","p":"0","r":"0.0001","T":5},
		{"e":"markPriceUpdate","E":1,"s":"BUSDT","p":"2","r":"junk"},
		{"E":"late","s":"CUSDT","p":"3"},
		7
	]}`))
	if err != nil {
		t.Fatalf("ParseFuturesFrame: %v", err)
	}
	if len(frame.Marks) != 1 || frame.Marks[0].Symbol != "BUSDT" || frame.Skipped != 3 {
		t.Fatalf("frame = %+v, want only BUSDT with three skipped", frame)
	}
	if frame.Marks[0].FundingRate.Valid {
		t.Error("an unparseable funding rate must be invalid, not zero")
	}

	for _, payload := range []string{
		`[{"s":"BTCUSDT"}]`,
		`{"stream":"btcusdt@aggTrade","data":[]}`,
		`{"stream":"!markPrice@arr@1s"}`,
		`null`,
	} {
		if _, err := binance.ParseFuturesFrame([]byte(payload)); !errors.Is(err, binance.ErrUnknownFuturesStream) {
			t.Errorf("ParseFuturesFrame(%s) = %v, want ErrUnknownFuturesStream", payload, err)
		}
	}
}

func TestParseFundingRates(t *testing.T) {
	rates, err := binance.ParseFundingRates(readFixture(t, "fundingrate.json"))
	if err != nil {
		t.Fatalf("ParseFundingRates: %v", err)
	}
	if len(rates) != 3 {
		t.Fatalf("got %d rates, want 3", len(rates))
	}
	// Binance stamps settlements a few ms after the announced time.
	if rates[0].FundingTime != 1791273600001 || rates[0].Rate.String() != "-0.00001592" {
		t.Errorf("first = %+v", rates[0])
	}
	if !rates[0].MarkPrice.Valid || rates[0].MarkPrice.Decimal.String() != "85514.00007496" {
		t.Errorf("first mark = %v, want 85514.00007496", rates[0].MarkPrice)
	}
}

func TestParseBrackets(t *testing.T) {
	brackets, skipped, err := binance.ParseBrackets(readFixture(t, "brackets.json"))
	if err != nil {
		t.Fatalf("ParseBrackets: %v", err)
	}
	if skipped != 0 || len(brackets) != 2 {
		t.Fatalf("got %d symbols, %d skipped; want 2, 0", len(brackets), skipped)
	}
	var btc binance.SymbolBrackets
	for _, b := range brackets {
		if b.Symbol == "BTCUSDT" {
			btc = b
		}
	}
	if len(btc.Tiers) != 12 {
		t.Fatalf("BTCUSDT has %d tiers, want 12", len(btc.Tiers))
	}
	first, last := btc.Tiers[0], btc.Tiers[11]
	// JSON floats decoded through json.Number keep their literal: 0.004, not 0.00400000000001.
	if first.MaintMarginRate.String() != "0.004" || first.NotionalCap.String() != "300000" || first.MaxLeverage != 150 {
		t.Errorf("first tier = %+v", first)
	}
	if last.MaintAmount.String() != "421482000" || last.MaxLeverage != 1 {
		t.Errorf("last tier = %+v", last)
	}
}

func TestParseBracketsRejectsAChangedEnvelope(t *testing.T) {
	for _, payload := range []string{
		`{"code":"000002","message":"illegal parameter","data":null}`,
		`{"code":"000000","data":null}`,
		`[]`,
	} {
		if _, _, err := binance.ParseBrackets([]byte(payload)); err == nil {
			t.Errorf("ParseBrackets(%s) = nil error, want a refusal", payload)
		}
	}

	brackets, skipped, err := binance.ParseBrackets([]byte(`{"code":"000000","data":{"brackets":[
		{"symbol":"AUSDT","riskBrackets":[]},
		{"symbol":"BUSDT","riskBrackets":[{"bracketNotionalFloor":0,"bracketNotionalCap":"x","bracketMaintenanceMarginRate":0.01,"cumFastMaintenanceAmount":0,"maxOpenPosLeverage":20}]},
		{"symbol":"CUSDT","riskBrackets":[{"bracketNotionalFloor":0,"bracketNotionalCap":5000,"bracketMaintenanceMarginRate":0.01,"cumFastMaintenanceAmount":0,"maxOpenPosLeverage":20}]}
	]}}`))
	if err != nil {
		t.Fatalf("ParseBrackets: %v", err)
	}
	if len(brackets) != 1 || brackets[0].Symbol != "CUSDT" || skipped != 2 {
		t.Fatalf("got %+v with %d skipped, want only CUSDT and two skipped", brackets, skipped)
	}
}

func TestFetchBracketsReportsHTTPFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	_, _, err := binance.FetchBrackets(context.Background(), server.Client(), server.URL)
	var httpErr *binance.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusNotFound {
		t.Fatalf("FetchBrackets = %v, want an HTTPError with 404", err)
	}
}

func TestFuturesBudgetDoesNotShareSpotWeight(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.Unix(1_700_000_000, 0)}

	spot := newBudget(t, client, clock, 10)
	futures := binance.NewBudget(client, binance.BudgetOptions{
		KeyPrefix: binance.FuturesBudgetKeyPrefix,
		Ceiling:   10,
		Now:       clock.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			clock.Advance(d)
			return ctx.Err()
		},
	})

	ctx := context.Background()
	release, err := spot.Acquire(ctx, 10)
	if err != nil {
		t.Fatalf("spot Acquire: %v", err)
	}
	release()

	// The spot window is full; the futures one must still have its whole ceiling.
	before := clock.Now()
	release, err = futures.Acquire(ctx, 10)
	if err != nil {
		t.Fatalf("futures Acquire: %v", err)
	}
	release()
	if waited := clock.Now().Sub(before); waited != 0 {
		t.Errorf("futures waited %s behind the spot budget, want no wait", waited)
	}
}

func TestFuturesFeedDeliversMarksAndPrices(t *testing.T) {
	marks := readFixture(t, "markprice_arr.json")
	minis := readFixture(t, "miniticker_arr.json")

	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" || !strings.Contains(r.URL.RawQuery, binance.FuturesMarkPriceStream) {
			http.Error(w, "unexpected "+r.URL.String(), http.StatusNotFound)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, marks)
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"stream":"other","data":[]}`))
		_ = conn.WriteMessage(websocket.TextMessage, minis)
		drain(conn)
	}))
	t.Cleanup(server.Close)

	frames := make(chan binance.FuturesFrame, 4)
	feed := binance.NewFuturesFeed(binance.FuturesFeedOptions{
		BaseURL: "ws" + strings.TrimPrefix(server.URL, "http"),
		Logger:  quietLogger(),
		OnFrame: func(_ context.Context, frame binance.FuturesFrame) { frames <- frame },
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- feed.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	var gotMarks, gotPrices int
	timeout := time.After(5 * time.Second)
	for gotMarks == 0 || gotPrices == 0 {
		select {
		case frame := <-frames:
			gotMarks += len(frame.Marks)
			gotPrices += len(frame.Prices)
		case <-timeout:
			t.Fatalf("got %d marks and %d prices before the timeout", gotMarks, gotPrices)
		}
	}
	if gotMarks != 3 || gotPrices != 3 {
		t.Errorf("got %d marks and %d prices, want 3 and 3", gotMarks, gotPrices)
	}
	if feed.LastMarkAt().IsZero() {
		t.Error("LastMarkAt is zero after a mark frame")
	}
}

func TestFuturesKlineWeightFollowsTheLimitBrackets(t *testing.T) {
	tests := []struct {
		limit, want int
	}{
		{1, 1}, {99, 1}, {100, 2}, {499, 2}, {500, 5}, {1000, 5}, {1001, 10}, {1500, 10},
	}
	for _, tt := range tests {
		if got := binance.FuturesKlineWeight(tt.limit); got != tt.want {
			t.Errorf("FuturesKlineWeight(%d) = %d, want %d", tt.limit, got, tt.want)
		}
	}
}

// The futures client asks /fapi/v1/klines for the spot client's candle count and returns the
// same closed-candle series, dropping the forming last candle.
func TestFuturesFetchKlinesUsesTheFapiPath(t *testing.T) {
	const hour = int64(60 * 60 * 1000)
	now := time.UnixMilli(1_700_000_000_000)
	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		closed := now.UnixMilli() - hour
		_, _ = fmt.Fprintf(w, `[[%d,"84100.00","84120.50","84010.00","84049.60","512.338",%d,"0",1,"0","0","0"],`+
			`[%d,"84049.60","84060.00","84000.00","84010.00","12.5",%d,"0",1,"0","0","0"]]`,
			closed-hour+1, closed, closed+1, closed+hour)
	}))
	t.Cleanup(server.Close)

	client := binance.NewFuturesClient(binance.ClientOptions{
		BaseURL: server.URL,
		Now:     func() time.Time { return now },
	})
	candles, err := client.FetchKlines(context.Background(), "BTCUSDT", indicators.TF1h)
	if err != nil {
		t.Fatalf("FetchKlines: %v", err)
	}
	if gotPath != "/fapi/v1/klines" {
		t.Errorf("path = %q, want /fapi/v1/klines", gotPath)
	}
	if gotQuery != "interval=1h&limit=500&symbol=BTCUSDT" {
		t.Errorf("query = %q", gotQuery)
	}
	if len(candles) != 1 || candles[0].Close != 84049.6 {
		t.Errorf("candles = %+v, want the one closed candle", candles)
	}
}

func TestFuturesFetchMarkKlinesSendsTheRange(t *testing.T) {
	const quarter = int64(15 * 60 * 1000)
	now := time.UnixMilli(1_700_000_000_000)
	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		open := now.UnixMilli() - 2*quarter
		// Mark-price rows carry "0" volumes; the second candle is still forming.
		_, _ = fmt.Fprintf(w, `[[%d,"100.5","101","100","100.75","0",%d,"0",900,"0","0","0"],`+
			`[%d,"100.75","100.9","100.6","100.8","0",%d,"0",900,"0","0","0"]]`,
			open, open+quarter-1, open+quarter*2, open+quarter*3-1)
	}))
	t.Cleanup(server.Close)

	client := binance.NewFuturesClient(binance.ClientOptions{
		BaseURL: server.URL,
		Now:     func() time.Time { return now },
	})
	candles, err := client.FetchMarkKlines(context.Background(), "ETHUSDT", "15m", 1000, 2000, 499)
	if err != nil {
		t.Fatalf("FetchMarkKlines: %v", err)
	}
	if gotPath != "/fapi/v1/markPriceKlines" {
		t.Errorf("path = %q, want /fapi/v1/markPriceKlines", gotPath)
	}
	if gotQuery != "endTime=2000&interval=15m&limit=499&startTime=1000&symbol=ETHUSDT" {
		t.Errorf("query = %q", gotQuery)
	}
	if len(candles) != 1 || candles[0].Low != 100 || candles[0].Close != 100.75 {
		t.Errorf("candles = %+v, want the one closed candle", candles)
	}
}
