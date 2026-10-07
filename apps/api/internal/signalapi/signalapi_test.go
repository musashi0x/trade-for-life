package signalapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

type fakeStore struct {
	signals    []store.MarketSignal
	nextBefore int64
	err        error
	got        *store.SignalFilter
}

func (s *fakeStore) ListSignals(_ context.Context, filter store.SignalFilter) ([]store.MarketSignal, int64, error) {
	s.got = &filter
	return s.signals, s.nextBefore, s.err
}

func newServer(t *testing.T, fake *fakeStore) *echo.Echo {
	t.Helper()
	logger := logging.New(logging.Options{Service: "test", Level: slog.LevelError, Writer: io.Discard})
	e := httpx.NewEcho(logger)
	signalapi.New(signalapi.Options{Store: fake, Logger: logger}).Register(httpx.V1(e))
	return e
}

func get(e *echo.Echo, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

type errorEnvelope struct {
	Error struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

func TestList_FilterParsing(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  store.SignalFilter
	}{
		{name: "defaults", query: "", want: store.SignalFilter{Limit: 50}},
		{
			name:  "every filter",
			query: "?timeframe=4h&direction=down&symbol=btcusdt,%20ETHUSDT,BTCUSDT&before=120&limit=10",
			want: store.SignalFilter{
				Timeframe: "4h", Direction: "DOWN", Symbols: []string{"BTCUSDT", "ETHUSDT"},
				Before: 120, Limit: 10,
			},
		},
		{name: "kind, normalised", query: "?kind=rvol_spike", want: store.SignalFilter{Kind: "RVOL_SPIKE", Limit: 50}},
		{
			name:  "kind combines with the other filters",
			query: "?kind=DONCHIAN_BREAKOUT&timeframe=4h&direction=DOWN&symbol=BTCUSDT,ETHUSDT",
			want: store.SignalFilter{
				Kind: "DONCHIAN_BREAKOUT", Timeframe: "4h", Direction: "DOWN",
				Symbols: []string{"BTCUSDT", "ETHUSDT"}, Limit: 50,
			},
		},
		{name: "empty entries in the symbol list are skipped", query: "?symbol=SOLUSDT,,",
			want: store.SignalFilter{Symbols: []string{"SOLUSDT"}, Limit: 50}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeStore{}
			rec := get(newServer(t, fake), "/v1/signals"+tt.query)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
			if fake.got == nil {
				t.Fatal("store was not called")
			}
			if !reflect.DeepEqual(*fake.got, tt.want) {
				t.Errorf("filter = %+v, want %+v", *fake.got, tt.want)
			}
		})
	}
}

func TestList_RejectsBadInput(t *testing.T) {
	tooMany := make([]string, 51)
	for i := range tooMany {
		tooMany[i] = "C" + strings.Repeat("X", i%5) + string(rune('A'+i%26)) + string(rune('A'+i/26)) + "USDT"
	}
	tests := []struct {
		name      string
		query     string
		wantField string
	}{
		{name: "unknown kind", query: "?kind=MOON_SHOT", wantField: "kind"},
		{name: "unsupported timeframe", query: "?timeframe=15m", wantField: "timeframe"},
		{name: "unknown direction", query: "?direction=SIDEWAYS", wantField: "direction"},
		{name: "non-USDT symbol", query: "?symbol=BTCEUR", wantField: "symbol"},
		{name: "bare quote asset", query: "?symbol=USDT", wantField: "symbol"},
		{name: "symbol with punctuation", query: "?symbol=BTC-USDT", wantField: "symbol"},
		{name: "too many symbols", query: "?symbol=" + strings.Join(tooMany, ","), wantField: "symbol"},
		{name: "negative cursor", query: "?before=-1", wantField: "before"},
		{name: "cursor not a number", query: "?before=abc", wantField: "before"},
		{name: "limit zero", query: "?limit=0", wantField: "limit"},
		{name: "limit too large", query: "?limit=101", wantField: "limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeStore{}
			rec := get(newServer(t, fake), "/v1/signals"+tt.query)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
			}
			var body errorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := body.Error.Details["field"]; got != tt.wantField {
				t.Errorf("field = %v, want %s", got, tt.wantField)
			}
			if fake.got != nil {
				t.Error("store was called for an invalid request")
			}
		})
	}
}

func TestList_ResponseShape(t *testing.T) {
	at := time.Date(2026, 8, 20, 9, 0, 0, 0, time.UTC)
	crossOpen := at.Add(-4 * time.Hour)
	fake := &fakeStore{
		signals: []store.MarketSignal{{
			Seq: 7, EventID: "ev1", Kind: store.SignalKindCrossoverConfirmed, Symbol: "BTCUSDT",
			Timeframe: "4h", Direction: "UP",
			Price:          decimal.RequireFromString("67432.100000000000000000"),
			EmaFast:        decimal.NullDecimal{Decimal: decimal.RequireFromString("67280"), Valid: true},
			EmaSlow:        decimal.NullDecimal{Decimal: decimal.RequireFromString("67200"), Valid: true},
			CandleOpenTime: at, CrossOpenTime: &crossOpen, DetectedAt: at.Add(time.Second),
		}},
		nextBefore: 7,
	}
	rec := get(newServer(t, fake), "/v1/signals")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["nextBefore"] != "7" {
		t.Errorf("nextBefore = %v, want the string 7", body["nextBefore"])
	}
	signal := body["signals"].([]any)[0].(map[string]any)
	if signal["price"] != "67432.1" {
		t.Errorf("price = %v, want the decimal string 67432.1", signal["price"])
	}
	if signal["candleOpenTime"] != "2026-08-20T09:00:00Z" {
		t.Errorf("candleOpenTime = %v", signal["candleOpenTime"])
	}
	if _, ok := signal["seq"]; ok {
		t.Error("seq leaked into the response; the cursor is nextBefore")
	}

	// The crossover keeps its shape: decimal-string EMAs and an empty details object.
	if signal["emaFast"] != "67280" || signal["emaSlow"] != "67200" {
		t.Errorf("ema = %v/%v, want the decimal strings 67280/67200", signal["emaFast"], signal["emaSlow"])
	}
	if signal["crossOpenTime"] != "2026-08-20T05:00:00Z" {
		t.Errorf("crossOpenTime = %v", signal["crossOpenTime"])
	}
	if d, ok := signal["details"].(map[string]any); !ok || len(d) != 0 {
		t.Errorf("details = %#v, want an empty object for a crossover", signal["details"])
	}
	if signal["kind"] != "CROSSOVER_CONFIRMED" {
		t.Errorf("kind = %v", signal["kind"])
	}
}

func TestList_NewKindShape(t *testing.T) {
	at := time.Date(2026, 8, 21, 10, 0, 0, 0, time.UTC)
	fake := &fakeStore{
		signals: []store.MarketSignal{{
			Seq: 9, EventID: "ev2", Kind: store.SignalKindDonchianBreakout, Symbol: "SOLUSDT",
			Timeframe: "1h", Direction: "UP", Price: decimal.RequireFromString("101"),
			CandleOpenTime: at, DetectedAt: at.Add(time.Second),
			Details: json.RawMessage(`{"level": "100", "period": 20, "rvol": 2.5, "volumeConfirmed": true}`),
		}},
	}
	rec := get(newServer(t, fake), "/v1/signals")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}

	var body struct {
		Signals []map[string]any `json:"signals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	signal := body.Signals[0]
	for _, key := range []string{"emaFast", "emaSlow", "crossOpenTime"} {
		value, present := signal[key]
		if !present || value != nil {
			t.Errorf("%s = %#v (present %v), want an explicit null for a non-crossover", key, value, present)
		}
	}
	details, ok := signal["details"].(map[string]any)
	if !ok {
		t.Fatalf("details = %#v, want an object", signal["details"])
	}
	if details["level"] != "100" || details["rvol"] != 2.5 || details["volumeConfirmed"] != true {
		t.Errorf("details = %#v, passed through unchanged", details)
	}
}

func TestList_MissingDetailsServeAsEmptyObject(t *testing.T) {
	at := time.Date(2026, 8, 21, 10, 0, 0, 0, time.UTC)
	for name, details := range map[string]json.RawMessage{"nil": nil, "json null": json.RawMessage("null")} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeStore{signals: []store.MarketSignal{{
				Kind: store.SignalKindRVOLSpike, Symbol: "SOLUSDT", Timeframe: "1h", Direction: "UP",
				CandleOpenTime: at, DetectedAt: at, Details: details,
			}}}
			rec := get(newServer(t, fake), "/v1/signals")
			if !strings.Contains(rec.Body.String(), `"details":{}`) {
				t.Errorf("body = %s, want details as an empty object", rec.Body.String())
			}
		})
	}
}

func TestList_LastPageHasNullCursor(t *testing.T) {
	rec := get(newServer(t, &fakeStore{}), "/v1/signals")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"nextBefore":null`) {
		t.Errorf("body = %s, want nextBefore null", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"signals":[]`) {
		t.Errorf("body = %s, want an empty array rather than null", rec.Body.String())
	}
}

func TestList_StoreFailureIsInternal(t *testing.T) {
	rec := get(newServer(t, &fakeStore{err: errors.New("db down")}), "/v1/signals")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "db down") {
		t.Error("the internal cause leaked to the client")
	}
}
