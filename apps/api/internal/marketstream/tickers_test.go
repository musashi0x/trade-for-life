package marketstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

type fakeTickerSource struct {
	tickers map[string]prices.Ticker
	err     error
}

func (f fakeTickerSource) AllTickers(context.Context) (map[string]prices.Ticker, error) {
	return f.tickers, f.err
}

func window(open, last, quoteVolume string) prices.Ticker {
	return prices.Ticker{
		Open:        decimal.RequireFromString(open),
		High:        decimal.RequireFromString(last),
		Low:         decimal.RequireFromString(open),
		Close:       decimal.RequireFromString(last),
		Volume:      decimal.RequireFromString("1"),
		QuoteVolume: decimal.RequireFromString(quoteVolume),
		EventTime:   1700,
	}
}

func serveTickers(t *testing.T, source marketstream.TickerSource, query string) *httptest.ResponseRecorder {
	t.Helper()
	e := httpx.NewEcho(quietLogger())
	marketstream.NewTickersHandler(source).Register(httpx.V1(e))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/market/tickers"+query, nil))
	return rec
}

func TestTickersHandler_List(t *testing.T) {
	source := fakeTickerSource{tickers: map[string]prices.Ticker{
		"ETHUSDT":  window("2400", "2500", "5000"),
		"BTCUSDT":  window("100", "98", "9000"),
		"AAAUSDT":  window("1", "1", "100"),
		"ZZZUSDT":  window("1", "1", "100"),
		"DUSTUSDT": window("0", "1", "1"),
		"USDCUSDT": window("1", "1.0001", "99999"),
		"EURUSDT":  window("1.12", "1.123", "99998"),
	}}

	tests := []struct {
		name        string
		source      marketstream.TickerSource
		query       string
		wantStatus  int
		wantSymbols []string
	}{
		{
			name:        "busiest first, ties by symbol, pegs left out",
			source:      source,
			wantStatus:  http.StatusOK,
			wantSymbols: []string{"BTCUSDT", "ETHUSDT", "AAAUSDT", "ZZZUSDT", "DUSTUSDT"},
		},
		{
			name:        "limit trims the tail",
			source:      source,
			query:       "?limit=2",
			wantStatus:  http.StatusOK,
			wantSymbols: []string{"BTCUSDT", "ETHUSDT"},
		},
		{
			name:        "empty hash serves an empty list",
			source:      fakeTickerSource{tickers: map[string]prices.Ticker{}},
			wantStatus:  http.StatusOK,
			wantSymbols: []string{},
		},
		{name: "limit zero refused", source: source, query: "?limit=0", wantStatus: http.StatusBadRequest},
		{name: "limit above max refused", source: source, query: "?limit=51", wantStatus: http.StatusBadRequest},
		{name: "non-numeric limit refused", source: source, query: "?limit=ten", wantStatus: http.StatusBadRequest},
		{
			name:       "read failure is a 500",
			source:     fakeTickerSource{err: errors.New("redis down")},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := serveTickers(t, tt.source, tt.query)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantSymbols == nil {
				return
			}

			var body struct {
				Tickers []marketstream.Ticker `json:"tickers"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Tickers == nil {
				t.Fatalf("tickers is null, want a list: %s", rec.Body.String())
			}
			got := make([]string, 0, len(body.Tickers))
			for _, ticker := range body.Tickers {
				got = append(got, ticker.Symbol)
			}
			if len(got) != len(tt.wantSymbols) {
				t.Fatalf("symbols = %v, want %v", got, tt.wantSymbols)
			}
			for i := range got {
				if got[i] != tt.wantSymbols[i] {
					t.Fatalf("symbols = %v, want %v", got, tt.wantSymbols)
				}
			}
		})
	}
}

func TestTickersHandler_ListDerivesTheChange(t *testing.T) {
	t.Parallel()
	rec := serveTickers(t, fakeTickerSource{tickers: map[string]prices.Ticker{
		"BTCUSDT": window("100", "98", "9000"),
		"NEWUSDT": window("0", "5", "1"),
	}}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body marketstream.TickersResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := body.Tickers[0]; got.Last != "98" || got.ChangePercent != "-2.00" {
		t.Errorf("BTCUSDT last=%q changePercent=%q, want 98 and -2.00", got.Last, got.ChangePercent)
	}
	if got := body.Tickers[1]; got.ChangePercent != "0.00" {
		t.Errorf("zero-open changePercent = %q, want 0.00", got.ChangePercent)
	}
}
