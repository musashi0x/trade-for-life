package scanapi_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

var now = time.UnixMilli(1_700_000_000_000)

type fakeStore struct {
	results []store.StoredResult
	err     error
}

func (s *fakeStore) ScanResults(context.Context) ([]store.StoredResult, error) {
	return s.results, s.err
}

func analysis(timeframe indicators.Timeframe, state indicators.TrendState, age int) indicators.TimeframeAnalysis {
	return indicators.TimeframeAnalysis{
		Timeframe: timeframe,
		State:     state,
		Alignment: indicators.RibbonAlignment{
			Direction:             indicators.DirectionUp,
			CandlesSinceAlignment: age,
		},
	}
}

// fresh builds a newest-candle map that is current for every given timeframe.
func fresh(timeframes ...indicators.Timeframe) map[indicators.Timeframe]int64 {
	out := map[indicators.Timeframe]int64{}
	for _, timeframe := range timeframes {
		out[timeframe] = now.UnixMilli() - timeframe.DurationMs()/2
	}
	return out
}

func newServer(t *testing.T, results []store.StoredResult) *echo.Echo {
	t.Helper()
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	e := httpx.NewEcho(logger)
	scanapi.New(scanapi.Options{
		Store:  &fakeStore{results: results},
		Logger: logger,
		Now:    func() time.Time { return now },
	}).Register(httpx.V1(e))
	return e
}

func get(e *echo.Echo, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

func decode[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var body T
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, recorder.Body.String())
	}
	return body
}

func multiTimeframeRow() store.StoredResult {
	age := 1
	return store.StoredResult{
		Row: scanner.ScanResult{
			Symbol: "BTCUSDT",
			Analyses: map[indicators.Timeframe]indicators.TimeframeAnalysis{
				indicators.TF5m: analysis(indicators.TF5m, indicators.FormingUp, 1),
				indicators.TF1h: analysis(indicators.TF1h, indicators.FormingUp, 3),
				indicators.TF1d: analysis(indicators.TF1d, indicators.EstablishedUp, 40),
			},
			FormingTimeframes:             []indicators.Timeframe{indicators.TF5m, indicators.TF1h},
			FreshestCandlesSinceAlignment: &age,
			Mtf: &indicators.MtfConfirmation{
				Direction:  indicators.DirectionUp,
				Timeframes: []indicators.Timeframe{indicators.TF5m, indicators.TF1h},
			},
		},
		NewestCandleOpenTime: fresh(indicators.TF5m, indicators.TF1h, indicators.TF1d),
		ComputedAt:           now,
		CycleID:              "abc123",
	}
}

func TestScanServesTheSharedResults(t *testing.T) {
	e := newServer(t, []store.StoredResult{multiTimeframeRow()})

	recorder := get(e, "/v1/scan")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	body := decode[scanapi.ScanResponse](t, recorder)
	if body.Count != 1 {
		t.Fatalf("count = %d, want 1", body.Count)
	}
	if len(body.Results[0].Analyses) != 3 {
		t.Errorf("returned %d timeframes unfiltered, want 3", len(body.Results[0].Analyses))
	}
	// The cycle that produced the row travels with it, so a support question resolves to
	// that cycle's log lines.
	if body.Results[0].CycleID != "abc123" {
		t.Errorf("cycleId = %q, want abc123", body.Results[0].CycleID)
	}
}

// The whole point of shared results: a caller's timeframes narrow what they see, they do
// not trigger a recomputation.
func TestTimeframesFilterTheSharedResultWithoutRescanning(t *testing.T) {
	e := newServer(t, []store.StoredResult{multiTimeframeRow()})

	body := decode[scanapi.ScanResponse](t, get(e, "/v1/scan?timeframes=1h,1d"))

	if body.Count != 1 {
		t.Fatalf("count = %d, want 1", body.Count)
	}
	row := body.Results[0]
	if len(row.Analyses) != 2 {
		t.Fatalf("returned %d timeframes, want 2", len(row.Analyses))
	}
	if _, present := row.Analyses[indicators.TF5m]; present {
		t.Error("a timeframe outside the filter was returned")
	}
	if len(row.FormingTimeframes) != 1 || row.FormingTimeframes[0] != indicators.TF1h {
		t.Errorf("formingTimeframes = %v, want [1h]", row.FormingTimeframes)
	}
	// The stored age belonged to 5m, which the filter removed.
	if row.FreshestCandlesSinceAlignment == nil || *row.FreshestCandlesSinceAlignment != 3 {
		t.Errorf("freshest alignment age = %v, want 3 — the filtered-out timeframe's age was kept",
			row.FreshestCandlesSinceAlignment)
	}
}

// Reporting a confirmation under a narrower filter would claim agreement across timeframes
// the caller did not ask about.
func TestConfirmationIsDroppedWhenTheFilterHidesPartOfIt(t *testing.T) {
	e := newServer(t, []store.StoredResult{multiTimeframeRow()})

	body := decode[scanapi.ScanResponse](t, get(e, "/v1/scan?timeframes=1h,1d"))
	if body.Results[0].Mtf != nil {
		t.Error("a confirmation spanning 5m was reported to a caller who excluded 5m")
	}

	body = decode[scanapi.ScanResponse](t, get(e, "/v1/scan?timeframes=5m,1h"))
	if body.Results[0].Mtf == nil {
		t.Error("a confirmation whose timeframes all survived the filter was dropped")
	}
}

func TestRowWithNothingLeftAfterTheFilterIsOmitted(t *testing.T) {
	e := newServer(t, []store.StoredResult{multiTimeframeRow()})

	body := decode[scanapi.ScanResponse](t, get(e, "/v1/scan?timeframes=4h"))

	if body.Count != 0 {
		t.Errorf("count = %d, want 0 — a row saying nothing about 4h was returned", body.Count)
	}
}

// Staleness is measured against the candle clock: a daily result computed an hour ago is
// current, a five-minute one is not.
func TestStalenessIsPerTimeframeAgainstTheCandleClock(t *testing.T) {
	row := multiTimeframeRow()
	// 5m is three candles behind; 1h and 1d are current.
	row.NewestCandleOpenTime[indicators.TF5m] = now.UnixMilli() - 3*indicators.TF5m.DurationMs()

	e := newServer(t, []store.StoredResult{row})
	body := decode[scanapi.ScanResponse](t, get(e, "/v1/scan"))

	stale := body.Results[0].StaleTimeframes
	if len(stale) != 1 || stale[0] != indicators.TF5m {
		t.Fatalf("staleTimeframes = %v, want [5m]", stale)
	}
	if body.Results[0].Stale {
		t.Error("the row was marked wholly stale while two timeframes were current")
	}
}

func TestRowIsWhollyStaleWhenEveryTimeframeIs(t *testing.T) {
	row := multiTimeframeRow()
	for timeframe := range row.NewestCandleOpenTime {
		row.NewestCandleOpenTime[timeframe] = now.UnixMilli() - 10*timeframe.DurationMs()
	}

	e := newServer(t, []store.StoredResult{row})
	body := decode[scanapi.ScanResponse](t, get(e, "/v1/scan"))

	if !body.Results[0].Stale {
		t.Error("every timeframe was stale but the row was not marked stale")
	}
}

// A result computed just before a close is one candle behind the moment it closes, which is
// normal rather than a problem.
func TestOneCandleBehindIsNotStale(t *testing.T) {
	row := multiTimeframeRow()
	row.NewestCandleOpenTime[indicators.TF5m] = now.UnixMilli() - indicators.TF5m.DurationMs()

	e := newServer(t, []store.StoredResult{row})
	body := decode[scanapi.ScanResponse](t, get(e, "/v1/scan"))

	for _, timeframe := range body.Results[0].StaleTimeframes {
		if timeframe == indicators.TF5m {
			t.Error("a result one candle behind was marked stale")
		}
	}
}

func TestUnknownTimeframeIsRejected(t *testing.T) {
	e := newServer(t, []store.StoredResult{multiTimeframeRow()})

	recorder := get(e, "/v1/scan?timeframes=1h,3m")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}

	body := decode[httpx.ErrorResponse](t, recorder)
	if body.Error.Code != httpx.CodeInvalidTimeframe {
		t.Errorf("code = %q, want %q", body.Error.Code, httpx.CodeInvalidTimeframe)
	}
	if body.Error.Details["field"] != "timeframes" {
		t.Errorf("details did not name the field: %+v", body.Error.Details)
	}
}

func TestMissingNewestCandleTimeCountsAsStale(t *testing.T) {
	row := multiTimeframeRow()
	// Nothing recorded for 1h means nothing was consumed for it.
	delete(row.NewestCandleOpenTime, indicators.TF1h)

	e := newServer(t, []store.StoredResult{row})
	body := decode[scanapi.ScanResponse](t, get(e, "/v1/scan"))

	var found bool
	for _, timeframe := range body.Results[0].StaleTimeframes {
		if timeframe == indicators.TF1h {
			found = true
		}
	}
	if !found {
		t.Error("a timeframe with no consumed candle was not marked stale")
	}
}
