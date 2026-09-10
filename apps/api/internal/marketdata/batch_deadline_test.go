package marketdata_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketdata"
)

// waitForCached polls until every symbol's series is in the cache, failing the test if the
// background fetches never land.
func waitForCached(t *testing.T, h *harness, symbols ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		missing := 0
		for _, symbol := range symbols {
			if _, ok := h.cache.Get(context.Background(), symbol, indicators.TF1h); !ok {
				missing++
			}
		}
		if missing == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d background fetches never landed in the cache", missing, len(symbols))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A cold cache can queue a batch's misses behind the weight budget for minutes; in
// production requests ran to two minutes. The batch answers after its wait with the
// unfinished series marked pending, and the fetches it started still fill the cache.
func TestKlinesBatchStopsWaitingAndReportsPendingSeries(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true, "ETHUSDT": true}},
		func(o *marketdata.Options) { o.BatchMissWait = 50 * time.Millisecond })
	h.stub.release = make(chan struct{})

	start := time.Now()
	rec := h.get(batchURL("1h", "BTCUSDT", "ETHUSDT"))
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("batch took %s with upstream held, want it to stop waiting after 50ms", elapsed)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	body := decode[marketdata.KlinesBatchResponse](t, rec)
	if len(body.Series) != 0 || len(body.Errors) != 2 {
		t.Fatalf("series=%d errors=%d, want both symbols reported pending", len(body.Series), len(body.Errors))
	}
	for _, item := range body.Errors {
		if item.Code != httpx.CodeUnavailable {
			t.Errorf("%s: code = %q, want %q", item.Symbol, item.Code, httpx.CodeUnavailable)
		}
		if item.Details["retry_after_seconds"] != float64(2) {
			t.Errorf("%s: retry_after_seconds = %v, want 2", item.Symbol, item.Details["retry_after_seconds"])
		}
	}

	close(h.stub.release)
	waitForCached(t, h, "BTCUSDT", "ETHUSDT")

	second := decode[marketdata.KlinesBatchResponse](t, h.get(batchURL("1h", "BTCUSDT", "ETHUSDT")))
	if len(second.Series) != 2 {
		t.Fatalf("follow-up batch served %d series, want both from the cache", len(second.Series))
	}
	for _, series := range second.Series {
		if !series.Cached {
			t.Errorf("%s: follow-up read was not a cache hit", series.Symbol)
		}
	}
	if calls := h.stub.calls.Load(); calls != 2 {
		t.Errorf("upstream calls = %d, want 2: the abandoned fetches must not be repeated", calls)
	}
}

// A client that disconnects while its batch waits on upstream is answered as 499 and does
// not mark the cache degraded; the fetches it started still complete.
func TestKlinesBatchClientDisconnectIsNotAFailure(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})
	h.stub.release = make(chan struct{})

	req := httptest.NewRequest(http.MethodGet, batchURL("1h", "BTCUSDT"), nil)
	ctx, cancel := context.WithCancel(req.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	defer cancel()

	rec := httptest.NewRecorder()
	h.echo.ServeHTTP(rec, req.WithContext(ctx))

	if rec.Code != httpx.StatusClientClosedRequest {
		t.Errorf("status = %d, want %d", rec.Code, httpx.StatusClientClosedRequest)
	}
	if h.cache.Degraded() {
		t.Error("a client disconnect marked the cache degraded")
	}

	close(h.stub.release)
	waitForCached(t, h, "BTCUSDT")
}
