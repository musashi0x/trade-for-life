package binance_test

import (
	"strings"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// A verbatim closed-candle frame captured from live Binance.
//
// Hand-written fixtures cannot catch what this does. Binance's kline object uses
// single-letter keys where the two cases carry different values and different types —
// "l" low vs "L" last trade id, "v" volume vs "V" taker buy volume — and Go's encoding/json
// falls back to case-insensitive matching. Struct-tag decoding bound "L" to the low field
// and rejected every frame; where both keys were strings it silently took the wrong one.
//
// Only a real payload has both cases present, which is why this is captured rather than
// composed.
const liveClosedFrame = `{"stream":"btcusdt@kline_1m","data":{"e":"kline","E":1785734280023,` +
	`"s":"BTCUSDT","k":{"t":1785734220000,"T":1785734279999,"s":"BTCUSDT","i":"1m",` +
	`"f":6552677762,"L":6552678163,"o":"62820.01000000","c":"62809.41000000",` +
	`"h":"62820.01000000","l":"62809.40000000","v":"2.11724000","n":402,"x":true,` +
	`"q":"132987.24210560","V":"1.44527000","Q":"90778.05889430","B":"0"}}}`

func TestParsesARealCapturedFrame(t *testing.T) {
	// The capture is 1m, which this build does not support; swapping the interval keeps the
	// test about parsing rather than about the timeframe registry.
	frame := strings.Replace(liveClosedFrame, `"i":"1m"`, `"i":"5m"`, 1)

	event, ok := binance.ParseCandleCloseMessage([]byte(frame))
	if !ok {
		t.Fatal("a real closed frame from Binance was rejected")
	}

	if event.Symbol != "BTCUSDT" {
		t.Errorf("Symbol = %q, want BTCUSDT", event.Symbol)
	}
	if event.Candle.OpenTime != 1785734220000 || event.Candle.CloseTime != 1785734279999 {
		t.Errorf("times = %d/%d", event.Candle.OpenTime, event.Candle.CloseTime)
	}
	if event.Candle.Open != 62820.01 || event.Candle.Close != 62809.41 {
		t.Errorf("open/close = %v/%v", event.Candle.Open, event.Candle.Close)
	}
	if event.Candle.High != 62820.01 {
		t.Errorf("High = %v, want 62820.01", event.Candle.High)
	}

	// "l" is 62809.40; "L" is the last trade id 6552678163. Case-insensitive matching binds
	// the wrong one.
	if event.Candle.Low != 62809.40 {
		t.Errorf("Low = %v, want 62809.40 — the uppercase \"L\" key was matched instead", event.Candle.Low)
	}

	// "v" is 2.11724; "V" (taker buy volume) is 1.44527. This one produced no error at all
	// when it went wrong, just a volume roughly a third off.
	if event.Candle.Volume != 2.11724 {
		t.Errorf("Volume = %v, want 2.11724 — the uppercase \"V\" key was matched instead", event.Candle.Volume)
	}
}

func TestCapturedFrameWithAnUnsupportedIntervalIsDropped(t *testing.T) {
	// The capture is 1m, which this build does not support.
	if _, ok := binance.ParseCandleCloseMessage([]byte(liveClosedFrame)); ok {
		t.Error("a 1m frame was accepted but 1m is not a supported timeframe")
	}
}

// The success reply, captured verbatim from a live SUBSCRIBE.
const liveControlAck = `{"result":null,"id":1}`

func TestParseControlResponse(t *testing.T) {
	t.Run("acknowledgement", func(t *testing.T) {
		response, ok := binance.ParseControlResponse([]byte(liveControlAck))
		if !ok {
			t.Fatal("a real acknowledgement was not recognised as a control response")
		}
		if response.ID != 1 {
			t.Errorf("ID = %d, want 1", response.ID)
		}
		if response.Error != nil {
			t.Errorf("Error = %v, want nil on a success reply", response.Error)
		}
	})

	t.Run("rejection", func(t *testing.T) {
		response, ok := binance.ParseControlResponse(
			[]byte(`{"error":{"code":-1121,"msg":"Invalid symbol."},"id":7}`))
		if !ok {
			t.Fatal("a rejection was not recognised as a control response")
		}
		if response.ID != 7 {
			t.Errorf("ID = %d, want 7", response.ID)
		}
		if response.Error == nil {
			t.Fatal("Error = nil on a rejection")
		}
		if response.Error.Code != -1121 || response.Error.Msg != "Invalid symbol." {
			t.Errorf("Error = %+v", response.Error)
		}
	})

	// A data frame must not be mistaken for a control reply, or every candle close would
	// be swallowed by the control path instead of delivered.
	t.Run("data frame is not a control response", func(t *testing.T) {
		if _, ok := binance.ParseControlResponse([]byte(liveClosedFrame)); ok {
			t.Error("a kline data frame was treated as a control response")
		}
	})

	t.Run("junk", func(t *testing.T) {
		for _, payload := range []string{`{not json`, `{"stream":"x","data":{}}`, `{}`} {
			if _, ok := binance.ParseControlResponse([]byte(payload)); ok {
				t.Errorf("%s was treated as a control response", payload)
			}
		}
	})
}
