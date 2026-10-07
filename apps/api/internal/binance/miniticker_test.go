package binance_test

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// documentedMiniTickerArray is the `!miniTicker@arr` frame as Binance documents it on the
// raw `/ws/` endpoint: a bare array, one object per symbol that changed in the last second.
// It carries both `e` and `E`, which is the case-insensitive decoding trap the parser has to
// survive.
const documentedMiniTickerArray = `[
  {"e":"24hrMiniTicker","E":1672515782136,"s":"BTCUSDT","c":"63250.01000000","o":"62000.00000000","h":"64000.00000000","l":"61000.00000000","v":"10000.00000000","q":"630000000.00000000"},
  {"e":"24hrMiniTicker","E":1672515782137,"s":"ETHUSDT","c":"2400.50000000","o":"2380.00000000","h":"2450.00000000","l":"2350.00000000","v":"200000.00000000","q":"480000000.00000000"}
]`

func TestParseMiniTickerArray(t *testing.T) {
	type want struct {
		symbol    string
		price     string
		eventTime int64
	}

	tests := []struct {
		name    string
		payload string
		want    []want
		wantErr bool
	}{
		{
			name:    "documented payload",
			payload: documentedMiniTickerArray,
			want: []want{
				{"BTCUSDT", "63250.01", 1672515782136},
				{"ETHUSDT", "2400.5", 1672515782137},
			},
		},
		{
			name:    "empty array",
			payload: `[]`,
			want:    []want{},
		},
		{
			name: "unparseable price is skipped, the rest kept",
			payload: `[
				{"e":"24hrMiniTicker","E":1,"s":"BADUSDT","c":"not-a-price"},
				{"e":"24hrMiniTicker","E":2,"s":"BTCUSDT","c":"63250.01"}
			]`,
			want: []want{{"BTCUSDT", "63250.01", 2}},
		},
		{
			name: "zero, negative and missing prices are skipped",
			payload: `[
				{"e":"24hrMiniTicker","E":1,"s":"ZEROUSDT","c":"0.00000000"},
				{"e":"24hrMiniTicker","E":1,"s":"NEGUSDT","c":"-1"},
				{"e":"24hrMiniTicker","E":1,"s":"NOPRICEUSDT"},
				{"e":"24hrMiniTicker","E":3,"s":"ETHUSDT","c":"2400.5"}
			]`,
			want: []want{{"ETHUSDT", "2400.5", 3}},
		},
		{
			name: "entries without a symbol or event time are skipped",
			payload: `[
				{"e":"24hrMiniTicker","E":1,"c":"1.0"},
				{"e":"24hrMiniTicker","s":"NOTIMEUSDT","c":"1.0"},
				{"e":"24hrMiniTicker","E":4,"s":"BTCUSDT","c":"1.0"}
			]`,
			want: []want{{"BTCUSDT", "1", 4}},
		},
		{
			name: "an entry with a mistyped field is skipped, not fatal",
			payload: `[
				{"e":"24hrMiniTicker","E":"soon","s":"BADUSDT","c":"1.0"},
				{"e":"24hrMiniTicker","E":5,"s":"BTCUSDT","c":1.0},
				"not an object",
				{"e":"24hrMiniTicker","E":6,"s":"ETHUSDT","c":"2.0"}
			]`,
			want: []want{{"ETHUSDT", "2", 6}},
		},
		{
			// The combined-stream endpoint wraps the array. The feed connects to the raw
			// endpoint, so an envelope here means it is connected to the wrong place.
			name:    "combined-stream envelope is rejected",
			payload: `{"stream":"!miniTicker@arr","data":[{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1"}]}`,
			wantErr: true,
		},
		{
			name:    "control reply is rejected",
			payload: `{"result":null,"id":1}`,
			wantErr: true,
		},
		{
			name:    "null is rejected",
			payload: `null`,
			wantErr: true,
		},
		{
			name:    "junk is rejected",
			payload: `not json`,
			wantErr: true,
		},
		{
			name:    "truncated array is rejected",
			payload: `[{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1"}`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := binance.ParseMiniTickerArray([]byte(tt.payload))
			if tt.wantErr {
				if !errors.Is(err, binance.ErrNotMiniTickerArray) {
					t.Fatalf("err = %v, want ErrNotMiniTickerArray", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("samples = %+v, want %d", got, len(tt.want))
			}
			for i, w := range tt.want {
				if got[i].Symbol != w.symbol || got[i].EventTime != w.eventTime {
					t.Errorf("sample %d = %s@%d, want %s@%d",
						i, got[i].Symbol, got[i].EventTime, w.symbol, w.eventTime)
				}
				// By value: "63250.01000000" and "63250.01" are the same decimal.
				if !got[i].Price.Equal(decimal.RequireFromString(w.price)) {
					t.Errorf("sample %d price = %s, want %s", i, got[i].Price, w.price)
				}
			}
		})
	}
}

// The price is the exact string Binance sent, not a float round-trip: a value with more
// significant digits than float64 holds must survive unchanged.
func TestParseMiniTickerArrayKeepsExactDecimals(t *testing.T) {
	payload := `[{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"12345678.12345678"}]`
	got, err := binance.ParseMiniTickerArray([]byte(payload))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got[0].Price.String() != "12345678.12345678" {
		t.Errorf("price = %s, want 12345678.12345678", got[0].Price)
	}
}

// The 24h window rides on the same entry as the price. It is parsed exactly, and a bad
// figure costs only the stats — never the price paper fills depend on.
func TestParseMiniTickerArrayCarriesThe24hWindow(t *testing.T) {
	got, err := binance.ParseMiniTickerArray([]byte(documentedMiniTickerArray))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	stats := got[0].Stats
	if stats == nil {
		t.Fatal("Stats = nil for a documented entry")
	}
	checks := []struct {
		name string
		got  decimal.Decimal
		want string
	}{
		{"open", stats.Open, "62000"},
		{"high", stats.High, "64000"},
		{"low", stats.Low, "61000"},
		{"volume", stats.Volume, "10000"},
		{"quote volume", stats.QuoteVolume, "630000000"},
	}
	for _, c := range checks {
		if !c.got.Equal(decimal.RequireFromString(c.want)) {
			t.Errorf("%s = %s, want %s", c.name, c.got, c.want)
		}
	}
}

func TestParseMiniTickerArrayKeepsThePriceWhenStatsAreBad(t *testing.T) {
	tests := []struct {
		name  string
		entry string
	}{
		{"missing stats", `{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1.5"}`},
		{"mistyped open", `{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1.5","o":1,"h":"2","l":"1","v":"3","q":"4"}`},
		{"unparseable high", `{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1.5","o":"1","h":"x","l":"1","v":"3","q":"4"}`},
		{"zero low", `{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1.5","o":"1","h":"2","l":"0","v":"3","q":"4"}`},
		{"negative volume", `{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1.5","o":"1","h":"2","l":"1","v":"-3","q":"4"}`},
		{"quote volume missing", `{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"1.5","o":"1","h":"2","l":"1","v":"3"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := binance.ParseMiniTickerArray([]byte("[" + tt.entry + "]"))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("samples = %d, want the price kept", len(got))
			}
			if !got[0].Price.Equal(decimal.RequireFromString("1.5")) {
				t.Errorf("price = %s, want 1.5", got[0].Price)
			}
			if got[0].Stats != nil {
				t.Errorf("Stats = %+v, want nil for a bad window", got[0].Stats)
			}
		})
	}
}

// A pair that has not traded for a day reports zero volume. That is a real figure, not a
// malformed one.
func TestParseMiniTickerArrayAcceptsZeroVolume(t *testing.T) {
	payload := `[{"e":"24hrMiniTicker","E":1,"s":"QUIETUSDT","c":"2","o":"2","h":"2","l":"2","v":"0.00000000","q":"0.00000000"}]`
	got, err := binance.ParseMiniTickerArray([]byte(payload))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got[0].Stats == nil || !got[0].Stats.Volume.IsZero() {
		t.Errorf("Stats = %+v, want a zero-volume window", got[0].Stats)
	}
}
