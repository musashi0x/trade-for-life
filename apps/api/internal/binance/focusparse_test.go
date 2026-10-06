package binance_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Frames as the combined-stream endpoint delivers them, shaped after Binance's documented
// payloads. The partial book carries no symbol and no event time; the symbol is only in
// the envelope's stream name.
const (
	depthFixture = `{"stream":"ethusdt@depth20@100ms","data":{
		"lastUpdateId":160,
		"bids":[["2400.50000000","1.25000000"],["2400.49000000","0.10000000"]],
		"asks":[["2400.51000000","3.00000000"]]}}`

	// `m` and `M` are both booleans: a case-insensitive decode takes whichever comes last.
	// Here `M` follows `m` and disagrees with it, so only an exact-key decoder gets `true`.
	aggTradeFixture = `{"stream":"btcusdt@aggTrade","data":{
		"e":"aggTrade","E":1672515782136,"s":"BTCUSDT","a":26129,"p":"63250.01000000",
		"q":"0.00150000","f":100,"l":105,"T":1672515782134,"m":true,"M":false}}`

	formingKlineFixture = `{"stream":"ethusdt@kline_1h","data":{
		"e":"kline","E":1672515782136,"s":"ETHUSDT","k":{
			"t":1672513200000,"T":1672516799999,"s":"ETHUSDT","i":"1h","f":100,"L":200,
			"o":"2380.00000000","c":"2400.50000000","h":"2410.00000000","l":"2375.10000000",
			"v":"1500.25000000","n":100,"x":false,"q":"3600000.00000000","V":"700.00000000",
			"Q":"1680000.00000000","B":"0"}}}`
)

func TestFocusStreamNamesCoverBookTradesAndEveryTimeframe(t *testing.T) {
	got := binance.FocusStreamNames("ETHUSDT")
	want := []string{
		"ethusdt@depth20@100ms", "ethusdt@aggTrade",
		"ethusdt@kline_5m", "ethusdt@kline_15m", "ethusdt@kline_1h", "ethusdt@kline_4h", "ethusdt@kline_1d",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FocusStreamNames = %v, want %v", got, want)
	}
	if binance.StreamsPerFocusedSymbol != len(want) {
		t.Errorf("StreamsPerFocusedSymbol = %d, want %d", binance.StreamsPerFocusedSymbol, len(want))
	}
}

func TestParseDepthMessage(t *testing.T) {
	event, ok := binance.ParseDepthMessage([]byte(depthFixture))
	if !ok {
		t.Fatal("documented depth frame was rejected")
	}
	if event.Symbol != "ETHUSDT" {
		t.Errorf("Symbol = %q, want ETHUSDT from the stream name", event.Symbol)
	}
	if event.LastUpdateID != 160 {
		t.Errorf("LastUpdateID = %d, want 160", event.LastUpdateID)
	}
	// Verbatim: trailing zeros are Binance's precision and survive untouched.
	wantBids := []binance.BookLevel{{"2400.50000000", "1.25000000"}, {"2400.49000000", "0.10000000"}}
	wantAsks := []binance.BookLevel{{"2400.51000000", "3.00000000"}}
	if !reflect.DeepEqual(event.Bids, wantBids) || !reflect.DeepEqual(event.Asks, wantAsks) {
		t.Errorf("book = %+v / %+v", event.Bids, event.Asks)
	}
}

func TestParseDepthMessageKeepsAnEmptySide(t *testing.T) {
	event, ok := binance.ParseDepthMessage([]byte(
		`{"stream":"thinusdt@depth20@100ms","data":{"lastUpdateId":1,"bids":[],"asks":[["1.0","2"]]}}`))
	if !ok {
		t.Fatal("a book with no bids was rejected")
	}
	if len(event.Bids) != 0 || len(event.Asks) != 1 {
		t.Errorf("book = %+v / %+v", event.Bids, event.Asks)
	}
}

func TestParseDepthMessageCapsTheLevels(t *testing.T) {
	levels := make([]string, 25)
	for i := range levels {
		levels[i] = `["1.0","1.0"]`
	}
	payload := `{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":1,"bids":[` +
		strings.Join(levels, ",") + `],"asks":[]}}`
	event, ok := binance.ParseDepthMessage([]byte(payload))
	if !ok {
		t.Fatal("rejected")
	}
	if len(event.Bids) != binance.DepthLevels {
		t.Errorf("bids = %d, want capped at %d", len(event.Bids), binance.DepthLevels)
	}
}

func TestParseDepthMessageRejectsJunk(t *testing.T) {
	cases := map[string]string{
		"not json":          `{not json`,
		"control reply":     `{"result":null,"id":1}`,
		"another stream":    aggTradeFixture,
		"no data":           `{"stream":"btcusdt@depth20@100ms"}`,
		"null data":         `{"stream":"btcusdt@depth20@100ms","data":null}`,
		"missing asks":      `{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":1,"bids":[]}}`,
		"level not a pair":  `{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":1,"bids":[["1.0"]],"asks":[]}}`,
		"numeric level":     `{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":1,"bids":[[1.0,2.0]],"asks":[]}}`,
		"non-decimal price": `{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":1,"bids":[["1e5","1"]],"asks":[]}}`,
		"negative quantity": `{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":1,"bids":[["1","-1"]],"asks":[]}}`,
		"mistyped update":   `{"stream":"btcusdt@depth20@100ms","data":{"lastUpdateId":"1","bids":[],"asks":[]}}`,
		"no symbol":         `{"stream":"@depth20@100ms","data":{"lastUpdateId":1,"bids":[],"asks":[]}}`,
		"other depth speed": `{"stream":"btcusdt@depth20@1000ms","data":{"lastUpdateId":1,"bids":[],"asks":[]}}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := binance.ParseDepthMessage([]byte(payload)); ok {
				t.Error("junk frame was accepted")
			}
		})
	}
}

func TestParseAggTradeMessageDecodesExactKeys(t *testing.T) {
	event, ok := binance.ParseAggTradeMessage([]byte(aggTradeFixture))
	if !ok {
		t.Fatal("documented aggTrade frame was rejected")
	}
	want := binance.AggTradeEvent{
		Symbol: "BTCUSDT", ID: 26129, Price: "63250.01000000", Quantity: "0.00150000",
		TradeTime: 1672515782134, EventTime: 1672515782136, BuyerMaker: true,
	}
	if event != want {
		t.Errorf("event = %+v\nwant    %+v", event, want)
	}

	// The same trade with `M` first and `m` false: the side must follow `m` whatever the
	// key order.
	swapped := strings.Replace(strings.Replace(aggTradeFixture,
		`"m":true,"M":false`, `"M":true,"m":false`, 1), "\n", "", -1)
	event, ok = binance.ParseAggTradeMessage([]byte(swapped))
	if !ok {
		t.Fatal("swapped frame was rejected")
	}
	if event.BuyerMaker {
		t.Error("BuyerMaker = true; the decoder read M instead of m")
	}
}

func TestParseAggTradeMessageRejectsJunk(t *testing.T) {
	base := `"e":"aggTrade","E":1,"s":"BTCUSDT","a":1,"p":"1.0","q":"2.0","T":1,"m":false`
	frame := func(data string) string { return `{"stream":"btcusdt@aggTrade","data":{` + data + `}}` }
	cases := map[string]string{
		"missing id":           frame(strings.Replace(base, `"a":1,`, "", 1)),
		"missing side":         frame(strings.Replace(base, `,"m":false`, "", 1)),
		"missing trade time":   frame(strings.Replace(base, `"T":1,`, "", 1)),
		"numeric price":        frame(strings.Replace(base, `"p":"1.0"`, `"p":1.0`, 1)),
		"non-decimal quantity": frame(strings.Replace(base, `"q":"2.0"`, `"q":"two"`, 1)),
		"side as a string":     frame(strings.Replace(base, `"m":false`, `"m":"false"`, 1)),
		"zero trade time":      frame(strings.Replace(base, `"T":1`, `"T":0`, 1)),
		"depth frame":          depthFixture,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := binance.ParseAggTradeMessage([]byte(payload)); ok {
				t.Error("junk frame was accepted")
			}
		})
	}
}

// The existing candle-close parser drops forming candles on purpose. The live chart needs
// exactly those, so this parser keeps them.
func TestParseKlineFrameMessageKeepsFormingCandles(t *testing.T) {
	if _, ok := binance.ParseCandleCloseMessage([]byte(formingKlineFixture)); ok {
		t.Fatal("precondition: the closed-candle parser must still drop forming frames")
	}

	frame, ok := binance.ParseKlineFrameMessage([]byte(formingKlineFixture))
	if !ok {
		t.Fatal("forming kline frame was rejected")
	}
	want := binance.KlineFrame{
		Symbol: "ETHUSDT", Timeframe: indicators.TF1h,
		OpenTime: 1672513200000, CloseTime: 1672516799999,
		Open: "2380.00000000", High: "2410.00000000", Low: "2375.10000000", Close: "2400.50000000",
		// `v` and `q`, not the taker-buy `V` and `Q` that a case-insensitive decode would
		// let overwrite them.
		Volume: "1500.25000000", QuoteVolume: "3600000.00000000",
		Closed: false, EventTime: 1672515782136,
	}
	if frame != want {
		t.Errorf("frame = %+v\nwant    %+v", frame, want)
	}

	closed, ok := binance.ParseKlineFrameMessage([]byte(strings.Replace(formingKlineFixture, `"x":false`, `"x":true`, 1)))
	if !ok || !closed.Closed {
		t.Errorf("closed frame = %+v (ok=%v), want Closed", closed, ok)
	}
}

func TestParseKlineFrameMessageToleratesAMissingQuoteVolume(t *testing.T) {
	frame, ok := binance.ParseKlineFrameMessage([]byte(strings.Replace(formingKlineFixture, `"q":"3600000.00000000",`, "", 1)))
	if !ok {
		t.Fatal("a frame without q was rejected")
	}
	if frame.QuoteVolume != "" {
		t.Errorf("QuoteVolume = %q, want empty", frame.QuoteVolume)
	}
}

func TestParseKlineFrameMessageRejectsJunk(t *testing.T) {
	cases := map[string]string{
		"unsupported interval": strings.Replace(strings.Replace(formingKlineFixture, `"i":"1h"`, `"i":"1m"`, 1), "kline_1h", "kline_1m", 1),
		"bad open":             strings.Replace(formingKlineFixture, `"o":"2380.00000000"`, `"o":"x"`, 1),
		"numeric close":        strings.Replace(formingKlineFixture, `"c":"2400.50000000"`, `"c":2400.5`, 1),
		"close before open":    strings.Replace(formingKlineFixture, `"T":1672516799999`, `"T":1`, 1),
		"no kline object":      `{"stream":"ethusdt@kline_1h","data":{"e":"kline","E":1,"s":"ETHUSDT"}}`,
		"trade frame":          aggTradeFixture,
		"unknown stream":       `{"stream":"ethusdt@bookTicker","data":{"u":1}}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := binance.ParseKlineFrameMessage([]byte(payload)); ok {
				t.Error("junk frame was accepted")
			}
		})
	}
}
