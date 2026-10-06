package binance

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// DefaultWSBaseURL is Binance's public combined-stream host.
const DefaultWSBaseURL = "wss://stream.binance.com:9443"

// WSMaxBackoff caps reconnect backoff, so a long outage still retries every 30 seconds
// rather than drifting into hours.
const WSMaxBackoff = 30 * time.Second

// Subscription is one symbol/timeframe stream.
type Subscription struct {
	Symbol    string
	Timeframe indicators.Timeframe
}

// StreamName is Binance's combined-stream identifier, which is lower-cased by protocol.
func StreamName(symbol string, timeframe indicators.Timeframe) (string, error) {
	meta, err := indicators.Meta(string(timeframe))
	if err != nil {
		return "", err
	}
	return strings.ToLower(symbol) + "@kline_" + meta.Interval, nil
}

// CandleCloseEvent is a candle that has finished.
type CandleCloseEvent struct {
	Symbol    string
	Timeframe indicators.Timeframe
	Candle    indicators.Candle
}

// rawKlineMessage is the combined-stream envelope. Only the read fields are declared.
type rawKlineMessage struct {
	Stream string `json:"stream"`
	Data   *struct {
		Symbol string    `json:"s"`
		Kline  *rawKline `json:"k"`
	} `json:"data"`
}

// rawKline is Binance's kline object.
//
// It is decoded key by key rather than by struct tags, because encoding/json falls back to
// CASE-INSENSITIVE field matching and Binance's kline uses single-letter keys where the
// two cases mean different things:
//
//	"l" low (string)      vs "L" last trade id (number)
//	"v" base volume       vs "V" taker buy base volume
//	"q" quote volume      vs "Q" taker buy quote volume
//	"t" open time         vs "T" close time
//
// With tag-based decoding, `L` binds to the `Low` field and fails with "cannot unmarshal
// number into ... of type string", which rejects every frame. Worse, where both keys are
// strings the later one silently overwrites the earlier: volume came back holding the
// taker-buy figure, wrong by roughly a factor of two, with no error at all.
type rawKline struct {
	OpenTime  int64
	CloseTime int64
	Interval  string
	Open      string
	High      string
	Low       string
	Close     string
	Volume    string
	// QuoteVolume is read for the live market stream's forming candle; the closed-candle
	// path does not use it.
	QuoteVolume string
	// IsClosed is true only once the candle has finished.
	IsClosed bool
}

// UnmarshalJSON decodes the kline with exact, case-sensitive key lookup.
func (k *rawKline) UnmarshalJSON(payload []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return err
	}

	get := func(key string, target any) error {
		raw, ok := fields[key]
		if !ok {
			return nil
		}
		return json.Unmarshal(raw, target)
	}

	if err := get("t", &k.OpenTime); err != nil {
		return fmt.Errorf("kline open time: %w", err)
	}
	if err := get("T", &k.CloseTime); err != nil {
		return fmt.Errorf("kline close time: %w", err)
	}
	if err := get("i", &k.Interval); err != nil {
		return fmt.Errorf("kline interval: %w", err)
	}
	if err := get("o", &k.Open); err != nil {
		return fmt.Errorf("kline open: %w", err)
	}
	if err := get("h", &k.High); err != nil {
		return fmt.Errorf("kline high: %w", err)
	}
	if err := get("l", &k.Low); err != nil {
		return fmt.Errorf("kline low: %w", err)
	}
	if err := get("c", &k.Close); err != nil {
		return fmt.Errorf("kline close: %w", err)
	}
	if err := get("v", &k.Volume); err != nil {
		return fmt.Errorf("kline volume: %w", err)
	}
	if err := get("q", &k.QuoteVolume); err != nil {
		return fmt.Errorf("kline quote volume: %w", err)
	}
	if err := get("x", &k.IsClosed); err != nil {
		return fmt.Errorf("kline closed flag: %w", err)
	}
	return nil
}

// ParseCandleCloseMessage converts a closed-candle frame.
//
// It returns false for in-progress updates, which must never reach the indicator layer: an
// open candle repaints, and classifying on it would make trend states flicker between
// closes. Binance sends an update roughly twice a second per stream and only one of them
// per candle carries `x: true`, so this filter is doing almost all of the work.
func ParseCandleCloseMessage(payload []byte) (CandleCloseEvent, bool) {
	var message rawKlineMessage
	if err := json.Unmarshal(payload, &message); err != nil {
		return CandleCloseEvent{}, false
	}
	if message.Data == nil || message.Data.Kline == nil || !message.Data.Kline.IsClosed {
		return CandleCloseEvent{}, false
	}

	kline := message.Data.Kline

	// An interval outside the supported set would break the timeframe registry contract
	// downstream, so it is dropped here rather than propagated.
	if !indicators.IsTimeframe(kline.Interval) {
		return CandleCloseEvent{}, false
	}

	open, err1 := strconv.ParseFloat(kline.Open, 64)
	high, err2 := strconv.ParseFloat(kline.High, 64)
	low, err3 := strconv.ParseFloat(kline.Low, 64)
	closePrice, err4 := strconv.ParseFloat(kline.Close, 64)
	volume, err5 := strconv.ParseFloat(kline.Volume, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
		return CandleCloseEvent{}, false
	}

	return CandleCloseEvent{
		Symbol:    message.Data.Symbol,
		Timeframe: indicators.Timeframe(kline.Interval),
		Candle: indicators.Candle{
			OpenTime:  kline.OpenTime,
			Open:      open,
			High:      high,
			Low:       low,
			Close:     closePrice,
			Volume:    volume,
			CloseTime: kline.CloseTime,
		},
	}, true
}

// ReconnectDelay is exponential backoff capped at WSMaxBackoff: 1s, 2s, 4s … 30s.
func ReconnectDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	// Bounded before shifting: 1<<attempt overflows past ~63 and would wrap to a negative
	// delay, which reads as "reconnect immediately" and turns an outage into a hot loop.
	if attempt > 16 {
		return WSMaxBackoff
	}
	delay := time.Duration(1<<attempt) * time.Second
	if delay > WSMaxBackoff {
		return WSMaxBackoff
	}
	return delay
}

// ControlFrame is Binance's live subscription control message.
//
// Reconciling with SUBSCRIBE/UNSUBSCRIBE rather than by reconnecting with a new URL matters
// on the server: watchlists change continuously across all accounts, and tearing down a
// connection per change would both lose in-flight candle closes and burn through Binance's
// connection-attempt limit.
type ControlFrame struct {
	Method string   `json:"method"`
	Params []string `json:"params"`
	ID     int64    `json:"id"`
}

func newControlFrame(method string, streams []string, id int64) ControlFrame {
	return ControlFrame{Method: method, Params: streams, ID: id}
}

// ControlError is the failure Binance reports for a rejected control frame.
type ControlError struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

func (e *ControlError) Error() string {
	return fmt.Sprintf("binance rejected the request: %s (code %d)", e.Msg, e.Code)
}

// ControlResponse is Binance's reply to a SUBSCRIBE or UNSUBSCRIBE.
//
// Success is `{"result":null,"id":N}` and failure is `{"error":{...},"id":N}`. Both arrive
// on the same socket as the data frames.
type ControlResponse struct {
	ID    int64
	Error *ControlError
}

// controlResponseEnvelope distinguishes a control reply from a data frame.
type controlResponseEnvelope struct {
	// Stream is present on data frames and absent on control replies, which is what
	// separates the two.
	Stream string          `json:"stream"`
	ID     *int64          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *ControlError   `json:"error"`
}

// ParseControlResponse reports whether a frame is a reply to a control request.
//
// Discarding these was a real gap: a rejected subscription looks exactly like a stream that
// happens to be quiet, so a whole shard could carry nothing and report itself healthy.
func ParseControlResponse(payload []byte) (ControlResponse, bool) {
	var envelope controlResponseEnvelope
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return ControlResponse{}, false
	}
	// A data frame carries a stream name; a control reply carries an id and no stream.
	if envelope.Stream != "" || envelope.ID == nil {
		return ControlResponse{}, false
	}
	return ControlResponse{ID: *envelope.ID, Error: envelope.Error}, true
}

func (s Subscription) String() string {
	return fmt.Sprintf("%s@%s", s.Symbol, s.Timeframe)
}
