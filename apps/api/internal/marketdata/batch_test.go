package marketdata_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketdata"
)

// batchURL builds a batch request with one repeated `symbol` parameter per symbol.
func batchURL(timeframe string, symbols ...string) string {
	query := url.Values{}
	if timeframe != "" {
		query.Set("timeframe", timeframe)
	}
	for _, symbol := range symbols {
		query.Add("symbol", symbol)
	}
	return "/v1/klines/batch?" + query.Encode()
}

func seriesSymbols(body marketdata.KlinesBatchResponse) []string {
	symbols := make([]string, len(body.Series))
	for i, series := range body.Series {
		symbols[i] = series.Symbol
	}
	return symbols
}

func TestKlinesBatchServesMissesUpstreamThenFromCache(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{
		"BTCUSDT": true, "ETHUSDT": true, "SOLUSDT": true,
	}})
	target := batchURL("1h", "BTCUSDT", "ETHUSDT", "SOLUSDT")

	first := h.get(target)
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", first.Code, first.Body.String())
	}
	body := decode[marketdata.KlinesBatchResponse](t, first)
	if got := strings.Join(seriesSymbols(body), ","); got != "BTCUSDT,ETHUSDT,SOLUSDT" {
		t.Fatalf("series = %s, want every symbol in request order", got)
	}
	for _, series := range body.Series {
		if series.Cached || len(series.Candles) != 3 {
			t.Errorf("%s: cached=%v candles=%d, want a 3-candle upstream series",
				series.Symbol, series.Cached, len(series.Candles))
		}
	}
	if calls := h.stub.calls.Load(); calls != 3 {
		t.Fatalf("cold batch issued %d upstream requests, want 3", calls)
	}

	second := decode[marketdata.KlinesBatchResponse](t, h.get(target))
	for _, series := range second.Series {
		if !series.Cached {
			t.Errorf("%s was not served from cache on the second read", series.Symbol)
		}
	}
	if calls := h.stub.calls.Load(); calls != 3 {
		t.Errorf("a warm batch issued upstream requests: %d total, want 3", calls)
	}
}

// One symbol outside the universe must neither cost upstream weight nor sink the batch.
func TestKlinesBatchReportsAnIneligibleSymbolPerItem(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	recorder := h.get(batchURL("1h", "BTCUSDT", "NOTAPAIR"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}
	body := decode[marketdata.KlinesBatchResponse](t, recorder)

	if got := strings.Join(seriesSymbols(body), ","); got != "BTCUSDT" {
		t.Errorf("series = %q, want BTCUSDT only", got)
	}
	if len(body.Errors) != 1 || body.Errors[0].Symbol != "NOTAPAIR" ||
		body.Errors[0].Code != httpx.CodeNotFound {
		t.Errorf("errors = %+v, want one not_found for NOTAPAIR", body.Errors)
	}
	if calls := h.stub.calls.Load(); calls != 1 {
		t.Errorf("issued %d upstream requests, want 1 (none for the ineligible symbol)", calls)
	}
}

func TestKlinesBatchReportsAnUpstreamFailurePerItem(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true, "BADUSDT": true}})

	// BTCUSDT is cached first so the only upstream request in the batch is the failing one.
	if recorder := h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h"); recorder.Code != http.StatusOK {
		t.Fatalf("priming status = %d (%s)", recorder.Code, recorder.Body.String())
	}
	h.stub.fail = map[string]bool{"BADUSDT": true}

	recorder := h.get(batchURL("1h", "BTCUSDT", "BADUSDT"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 despite one failing symbol (%s)",
			recorder.Code, recorder.Body.String())
	}
	body := decode[marketdata.KlinesBatchResponse](t, recorder)

	if len(body.Series) != 1 || body.Series[0].Symbol != "BTCUSDT" || !body.Series[0].Cached {
		t.Errorf("series = %+v, want the cached BTCUSDT series", body.Series)
	}
	if len(body.Errors) != 1 || body.Errors[0].Symbol != "BADUSDT" ||
		body.Errors[0].Code != httpx.CodeUnavailable {
		t.Errorf("errors = %+v, want one %s for BADUSDT", body.Errors, httpx.CodeUnavailable)
	}
}

func TestKlinesBatchRejectsRequestLevelFaults(t *testing.T) {
	tooMany := make([]string, marketdata.MaxBatchSymbols+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("S%02dUSDT", i)
	}

	cases := []struct {
		name     string
		target   string
		wantCode string
	}{
		{"no symbols", batchURL("1h"), httpx.CodeBadRequest},
		{"missing timeframe", batchURL("", "BTCUSDT"), httpx.CodeBadRequest},
		{"unsupported timeframe", batchURL("3m", "BTCUSDT"), httpx.CodeInvalidTimeframe},
		{"malformed symbol", batchURL("1h", "BTCUSDT", "BTC USDT"), httpx.CodeBadRequest},
		{"too many distinct symbols", batchURL("1h", tooMany...), httpx.CodeBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

			recorder := h.get(tc.target)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (%s)", recorder.Code, recorder.Body.String())
			}
			if body := decode[httpx.ErrorResponse](t, recorder); body.Error.Code != tc.wantCode {
				t.Errorf("error code = %q, want %q", body.Error.Code, tc.wantCode)
			}
			if calls := h.stub.calls.Load(); calls != 0 {
				t.Errorf("a rejected request reached Binance (%d calls)", calls)
			}
		})
	}
}

// Duplicates count once toward the cap and appear once in the response.
func TestKlinesBatchCollapsesDuplicateSymbols(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	symbols := make([]string, marketdata.MaxBatchSymbols+10)
	for i := range symbols {
		symbols[i] = "BTCUSDT"
	}
	recorder := h.get(batchURL("1h", symbols...))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}
	body := decode[marketdata.KlinesBatchResponse](t, recorder)
	if len(body.Series) != 1 || len(body.Errors) != 0 {
		t.Errorf("series=%d errors=%d, want one series", len(body.Series), len(body.Errors))
	}
	if calls := h.stub.calls.Load(); calls != 1 {
		t.Errorf("issued %d upstream requests for one distinct symbol, want 1", calls)
	}
}

// Clients iterate both lists without a null check, so neither may ever be null.
func TestKlinesBatchListsAreNeverNull(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	onlyErrors := h.get(batchURL("1h", "NOTAPAIR")).Body.String()
	if !strings.Contains(onlyErrors, `"series":[]`) {
		t.Errorf("series was not an empty array: %s", onlyErrors)
	}
	onlySeries := h.get(batchURL("1h", "BTCUSDT")).Body.String()
	if !strings.Contains(onlySeries, `"errors":[]`) {
		t.Errorf("errors was not an empty array: %s", onlySeries)
	}
}

// A batch and a single read of the same uncached series must still cost one upstream call.
func TestKlinesBatchSharesUpstreamFetchesWithSingleReads(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})
	h.stub.release = make(chan struct{})

	var wg sync.WaitGroup
	var batchCode, singleCode int
	wg.Add(2)
	go func() {
		defer wg.Done()
		batchCode = h.get(batchURL("1h", "BTCUSDT")).Code
	}()

	// Wait for the batch's fetch to be in flight before the single read arrives.
	deadline := time.Now().Add(2 * time.Second)
	for h.stub.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	go func() {
		defer wg.Done()
		singleCode = h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h").Code
	}()

	time.Sleep(100 * time.Millisecond)
	close(h.stub.release)
	wg.Wait()

	if batchCode != http.StatusOK || singleCode != http.StatusOK {
		t.Fatalf("batch status = %d, single status = %d, want 200 for both", batchCode, singleCode)
	}
	if calls := h.stub.calls.Load(); calls != 1 {
		t.Errorf("issued %d upstream requests for one series read two ways, want 1", calls)
	}
}

func TestKlinesBatchIsGzipped(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	request := httptest.NewRequest(http.MethodGet, batchURL("1h", "BTCUSDT"), nil)
	request.Header.Set("Accept-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	h.echo.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", got)
	}
}

func TestRequestCostChargesOneTokenPerTenDistinctSymbols(t *testing.T) {
	symbols := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("S%03dUSDT", i)
		}
		return out
	}

	cases := []struct {
		name   string
		target string
		want   int
	}{
		{"no symbol parameter", "/v1/universe", 1},
		{"single-series read", "/v1/klines?symbol=BTCUSDT&timeframe=1h", 1},
		{"ten symbols", batchURL("1h", symbols(10)...), 1},
		{"eleven symbols", batchURL("1h", symbols(11)...), 2},
		{"full batch", batchURL("1h", symbols(marketdata.MaxBatchSymbols)...), 5},
		{"over the cap", batchURL("1h", symbols(200)...), 5},
		{"duplicates count once", batchURL("1h", "BTCUSDT", "BTCUSDT", "BTCUSDT"), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := echo.New().NewContext(
				httptest.NewRequest(http.MethodGet, tc.target, nil), httptest.NewRecorder())
			if got := marketdata.RequestCost(c); got != tc.want {
				t.Errorf("RequestCost = %d, want %d", got, tc.want)
			}
		})
	}
}
