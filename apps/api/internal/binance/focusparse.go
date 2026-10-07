package binance

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Focus stream names. Every focused symbol carries one of each, plus a kline stream per
// supported timeframe.
const (
	// depthStreamSuffix is Binance's partial book stream: the top 20 levels each side, as a
	// full snapshot every 100ms. A full snapshot per frame means no REST snapshot and no
	// diff-sync bookkeeping, at the cost of more bytes per frame.
	depthStreamSuffix    = "@depth20@100ms"
	aggTradeStreamSuffix = "@aggTrade"
	klineStreamInfix     = "@kline_"

	// DepthLevels is how many levels each side a depth frame carries at most.
	DepthLevels = 20
)

// StreamsPerFocusedSymbol is how many streams one focused symbol costs on a connection that
// carries all of them (spot).
var StreamsPerFocusedSymbol = 2 + len(indicators.TimeframeOrder)

// FocusStreamNames lists the combined-stream names one focused symbol subscribes to: the
// book, the trades, and the candle of every supported timeframe.
func FocusStreamNames(symbol string) []string {
	names := make([]string, 0, StreamsPerFocusedSymbol)
	names = append(names, FocusDepthStreamNames(symbol)...)
	return append(names, FocusMarketStreamNames(symbol)...)
}

// FocusDepthStreamNames is the book stream alone. USDⓈ-M futures serves depth only on its
// public path (wss://fstream.binance.com/public), so the futures book has a socket of its own.
func FocusDepthStreamNames(symbol string) []string {
	return []string{strings.ToLower(symbol) + depthStreamSuffix}
}

// FocusMarketStreamNames is the trades and every candle: what USDⓈ-M futures serves on its
// market path (wss://fstream.binance.com/market), len(TimeframeOrder)+1 streams a symbol.
func FocusMarketStreamNames(symbol string) []string {
	lower := strings.ToLower(symbol)
	names := make([]string, 0, 1+len(indicators.TimeframeOrder))
	names = append(names, lower+aggTradeStreamSuffix)
	for _, timeframe := range indicators.TimeframeOrder {
		// Meta cannot fail for an entry of TimeframeOrder.
		meta, _ := indicators.Meta(string(timeframe))
		names = append(names, lower+klineStreamInfix+meta.Interval)
	}
	return names
}

// BookLevel is one price level of the order book. Both fields are Binance's decimal strings,
// passed through verbatim.
type BookLevel struct {
	Price    string
	Quantity string
}

// DepthEvent is one top-of-book snapshot.
type DepthEvent struct {
	// Symbol comes from the stream name: the partial book payload does not carry one.
	Symbol       string
	LastUpdateID int64
	// Bids are best (highest) first, asks best (lowest) first, as Binance orders them.
	Bids []BookLevel
	Asks []BookLevel
}

// AggTradeEvent is one aggregate trade: fills of one taker order at one price.
type AggTradeEvent struct {
	Symbol string
	// ID is Binance's aggregate trade id, increasing per symbol; consumers deduplicate on it.
	ID       int64
	Price    string
	Quantity string
	// TradeTime and EventTime are Binance's clock, in epoch milliseconds.
	TradeTime int64
	EventTime int64
	// BuyerMaker is true when the buyer's order was resting, which makes the taker a seller:
	// the trade prints as a sell.
	BuyerMaker bool
}

// KlineFrame is one kline update, forming or closed.
//
// Unlike CandleCloseEvent it keeps in-progress frames — the live chart draws the candle
// still forming — and keeps Binance's strings rather than floats, because these go to a
// browser and never into indicator math.
type KlineFrame struct {
	Symbol    string
	Timeframe indicators.Timeframe
	OpenTime  int64
	CloseTime int64
	Open      string
	High      string
	Low       string
	Close     string
	Volume    string
	// QuoteVolume is empty when the frame did not carry a readable one.
	QuoteVolume string
	Closed      bool
	EventTime   int64
}

// focusFrameKind distinguishes what one focus-connection frame turned out to be.
type focusFrameKind int

const (
	frameUnknown focusFrameKind = iota
	frameControl
	frameDepth
	frameTrade
	frameKline
)

// focusFrame is a decoded frame. Exactly the field matching kind is set.
type focusFrame struct {
	kind    focusFrameKind
	control ControlResponse
	depth   DepthEvent
	trade   AggTradeEvent
	kline   KlineFrame
}

// rawCombinedFrame is the combined-stream envelope, or a control reply sharing the socket.
// None of these keys collide by case, so tag-based decoding is exact here.
type rawCombinedFrame struct {
	Stream string          `json:"stream"`
	Data   json.RawMessage `json:"data"`
	ID     *int64          `json:"id"`
	Error  *ControlError   `json:"error"`
}

// errUnknownStream reports a data frame for a stream the focus connection never asks for.
var errUnknownStream = errors.New("frame is for an unrecognised stream")

// parseFocusFrame decodes one frame from the focus connection: a control reply, or a depth,
// aggTrade, or kline data frame, dispatched on the combined envelope's stream name.
func parseFocusFrame(payload []byte) (focusFrame, error) {
	var envelope rawCombinedFrame
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return focusFrame{}, fmt.Errorf("decode frame: %w", err)
	}
	if envelope.Stream == "" {
		if envelope.ID == nil {
			return focusFrame{}, errors.New("frame has neither a stream nor a request id")
		}
		return focusFrame{
			kind:    frameControl,
			control: ControlResponse{ID: *envelope.ID, Error: envelope.Error},
		}, nil
	}
	if len(envelope.Data) == 0 {
		return focusFrame{}, fmt.Errorf("frame for %s carries no data", envelope.Stream)
	}

	at := strings.IndexByte(envelope.Stream, '@')
	if at <= 0 {
		return focusFrame{}, fmt.Errorf("%w: %q", errUnknownStream, envelope.Stream)
	}
	symbol := strings.ToUpper(envelope.Stream[:at])
	if !IsSafeSymbol(symbol) {
		return focusFrame{}, fmt.Errorf("%w: %q", errUnknownStream, envelope.Stream)
	}
	suffix := envelope.Stream[at:]

	switch {
	case suffix == depthStreamSuffix:
		depth, err := parseDepthData(symbol, envelope.Data)
		if err != nil {
			return focusFrame{}, err
		}
		return focusFrame{kind: frameDepth, depth: depth}, nil

	case suffix == aggTradeStreamSuffix:
		trade, err := parseAggTradeData(symbol, envelope.Data)
		if err != nil {
			return focusFrame{}, err
		}
		return focusFrame{kind: frameTrade, trade: trade}, nil

	case strings.HasPrefix(suffix, klineStreamInfix):
		kline, err := parseKlineFrameData(symbol, envelope.Data)
		if err != nil {
			return focusFrame{}, err
		}
		return focusFrame{kind: frameKline, kline: kline}, nil
	}
	return focusFrame{}, fmt.Errorf("%w: %q", errUnknownStream, envelope.Stream)
}

// ParseDepthMessage converts a `<symbol>@depth20@100ms` combined-stream frame.
func ParseDepthMessage(payload []byte) (DepthEvent, bool) {
	frame, err := parseFocusFrame(payload)
	if err != nil || frame.kind != frameDepth {
		return DepthEvent{}, false
	}
	return frame.depth, true
}

// ParseAggTradeMessage converts a `<symbol>@aggTrade` combined-stream frame.
func ParseAggTradeMessage(payload []byte) (AggTradeEvent, bool) {
	frame, err := parseFocusFrame(payload)
	if err != nil || frame.kind != frameTrade {
		return AggTradeEvent{}, false
	}
	return frame.trade, true
}

// ParseKlineFrameMessage converts a `<symbol>@kline_<interval>` combined-stream frame,
// forming or closed. ParseCandleCloseMessage remains the only path into indicator math.
func ParseKlineFrameMessage(payload []byte) (KlineFrame, bool) {
	frame, err := parseFocusFrame(payload)
	if err != nil || frame.kind != frameKline {
		return KlineFrame{}, false
	}
	return frame.kline, true
}

// parseDepthData decodes a partial book payload. Spot sends
// `{"lastUpdateId":N,"bids":[[p,q]…],"asks":[…]}`; USDⓈ-M futures sends a depthUpdate event,
// `{"e":"depthUpdate","E":…,"T":…,"s":…,"U":…,"u":N,"pu":…,"b":[[p,q]…],"a":[…]}`, whose
// final update id `u` plays lastUpdateId's part. Keys are matched exactly: `b`/`B` and
// `a`/`A` must never be confused, and the futures form is recognised only when it carries
// none of the spot keys.
func parseDepthData(symbol string, data json.RawMessage) (DepthEvent, error) {
	fields, err := exactFields(data)
	if err != nil {
		return DepthEvent{}, fmt.Errorf("depth %s: %w", symbol, err)
	}
	idKey, bidsKey, asksKey := "lastUpdateId", "bids", "asks"
	if !fields.has(idKey) && !fields.has(bidsKey) && !fields.has(asksKey) &&
		fields.has("u") && fields.has("b") && fields.has("a") {
		idKey, bidsKey, asksKey = "u", "b", "a"
	}
	if !fields.has(idKey) || !fields.has(bidsKey) || !fields.has(asksKey) {
		return DepthEvent{}, fmt.Errorf("depth %s: missing lastUpdateId, bids, or asks", symbol)
	}

	event := DepthEvent{Symbol: symbol}
	if err := fields.get(idKey, &event.LastUpdateID); err != nil {
		return DepthEvent{}, fmt.Errorf("depth %s last update id: %w", symbol, err)
	}
	if event.Bids, err = parseBookSide(fields, bidsKey); err != nil {
		return DepthEvent{}, fmt.Errorf("depth %s: %w", symbol, err)
	}
	if event.Asks, err = parseBookSide(fields, asksKey); err != nil {
		return DepthEvent{}, fmt.Errorf("depth %s: %w", symbol, err)
	}
	return event, nil
}

// parseBookSide reads one side of the book. Any malformed level rejects the frame: a book
// with a hole in it would show a wrong spread, and the next snapshot is 100ms away.
func parseBookSide(fields jsonFields, key string) ([]BookLevel, error) {
	var raw [][]string
	if err := fields.get(key, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	if len(raw) > DepthLevels {
		raw = raw[:DepthLevels]
	}
	levels := make([]BookLevel, 0, len(raw))
	for i, level := range raw {
		if len(level) != 2 || !isDecimalString(level[0]) || !isDecimalString(level[1]) {
			return nil, fmt.Errorf("%s level %d is not a [price, quantity] pair", key, i)
		}
		levels = append(levels, BookLevel{Price: level[0], Quantity: level[1]})
	}
	return levels, nil
}

// parseAggTradeData decodes an aggregate trade payload with exact keys.
//
// `m` (buyer is maker, the field that colours the trade) and `M` (an ignored flag) are both
// booleans, so a case-insensitive decode does not even fail — it silently takes whichever
// key comes last, and half the tape prints on the wrong side. `e`/`E` collide the same way
// as on the mini-ticker.
func parseAggTradeData(symbol string, data json.RawMessage) (AggTradeEvent, error) {
	fields, err := exactFields(data)
	if err != nil {
		return AggTradeEvent{}, fmt.Errorf("aggTrade %s: %w", symbol, err)
	}
	for _, key := range []string{"a", "p", "q", "T", "m"} {
		if !fields.has(key) {
			return AggTradeEvent{}, fmt.Errorf("aggTrade %s: missing %q", symbol, key)
		}
	}

	event := AggTradeEvent{Symbol: symbol}
	for _, field := range []struct {
		key    string
		target any
	}{
		{"a", &event.ID},
		{"p", &event.Price},
		{"q", &event.Quantity},
		{"T", &event.TradeTime},
		{"E", &event.EventTime},
		{"m", &event.BuyerMaker},
	} {
		if err := fields.get(field.key, field.target); err != nil {
			return AggTradeEvent{}, fmt.Errorf("aggTrade %s %q: %w", symbol, field.key, err)
		}
	}
	if !isDecimalString(event.Price) || !isDecimalString(event.Quantity) {
		return AggTradeEvent{}, fmt.Errorf("aggTrade %s: price or quantity is not a decimal", symbol)
	}
	if event.TradeTime <= 0 || event.ID < 0 {
		return AggTradeEvent{}, fmt.Errorf("aggTrade %s: missing trade time or id", symbol)
	}
	return event, nil
}

// parseKlineFrameData decodes a kline payload, `{"e":"kline","E":N,"s":…,"k":{…}}`, keeping
// in-progress frames.
func parseKlineFrameData(symbol string, data json.RawMessage) (KlineFrame, error) {
	fields, err := exactFields(data)
	if err != nil {
		return KlineFrame{}, fmt.Errorf("kline %s: %w", symbol, err)
	}
	var eventTime int64
	if err := fields.get("E", &eventTime); err != nil {
		return KlineFrame{}, fmt.Errorf("kline %s event time: %w", symbol, err)
	}
	var kline *rawKline
	if err := fields.get("k", &kline); err != nil {
		return KlineFrame{}, fmt.Errorf("kline %s: %w", symbol, err)
	}
	if kline == nil {
		return KlineFrame{}, fmt.Errorf("kline %s: missing k", symbol)
	}
	if !indicators.IsTimeframe(kline.Interval) {
		return KlineFrame{}, fmt.Errorf("kline %s: unsupported interval %q", symbol, kline.Interval)
	}
	for _, value := range []string{kline.Open, kline.High, kline.Low, kline.Close, kline.Volume} {
		if !isDecimalString(value) {
			return KlineFrame{}, fmt.Errorf("kline %s: OHLCV value %q is not a decimal", symbol, value)
		}
	}
	if kline.OpenTime <= 0 || kline.CloseTime <= kline.OpenTime {
		return KlineFrame{}, fmt.Errorf("kline %s: bad open/close time", symbol)
	}

	frame := KlineFrame{
		Symbol:    symbol,
		Timeframe: indicators.Timeframe(kline.Interval),
		OpenTime:  kline.OpenTime,
		CloseTime: kline.CloseTime,
		Open:      kline.Open,
		High:      kline.High,
		Low:       kline.Low,
		Close:     kline.Close,
		Volume:    kline.Volume,
		Closed:    kline.IsClosed,
		EventTime: eventTime,
	}
	if isDecimalString(kline.QuoteVolume) {
		frame.QuoteVolume = kline.QuoteVolume
	}
	return frame, nil
}
