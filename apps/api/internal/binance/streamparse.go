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
		Symbol string `json:"s"`
		Kline  *struct {
			OpenTime  int64  `json:"t"`
			CloseTime int64  `json:"T"`
			Interval  string `json:"i"`
			Open      string `json:"o"`
			High      string `json:"h"`
			Low       string `json:"l"`
			Close     string `json:"c"`
			Volume    string `json:"v"`
			// IsClosed is true only once the candle has finished.
			IsClosed bool `json:"x"`
		} `json:"k"`
	} `json:"data"`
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

func (s Subscription) String() string {
	return fmt.Sprintf("%s@%s", s.Symbol, s.Timeframe)
}
