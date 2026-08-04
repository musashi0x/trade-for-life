// Package scanapi serves the shared scan results.
//
// Results are computed once by the worker and read here. A caller's enabled timeframes are
// applied as a filter over the shared rows rather than triggering a rescan: two accounts
// watching different timeframes are reading the same numbers, and recomputing per request
// would multiply the work by the reader count for identical output.
package scanapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// StaleCandleMultiple is how many candle durations may pass before a timeframe's result
// counts as stale.
//
// Two rather than one: a result computed just before a candle closes is one candle behind
// the instant it closes, which is the normal state of affairs rather than a problem.
const StaleCandleMultiple = 2

// Store is the read surface these endpoints need.
type Store interface {
	ScanResults(ctx context.Context) ([]store.StoredResult, error)
}

// Options configures the handlers.
type Options struct {
	Store  Store
	Logger *slog.Logger
	Now    func() time.Time
}

// Handlers serves the scan-result endpoints.
type Handlers struct {
	store  Store
	logger *slog.Logger
	now    func() time.Time
}

// New builds the handlers.
func New(opts Options) *Handlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Handlers{store: opts.Store, logger: opts.Logger, now: opts.Now}
}

// Register mounts the endpoints.
func (h *Handlers) Register(g *echo.Group) {
	g.GET("/scan", h.Scan)
}

// Row is one screener row as served, with the freshness the client needs to qualify it.
type Row struct {
	scanner.ScanResult
	// StaleTimeframes are the enabled timeframes whose newest consumed candle is far enough
	// behind that the row should not be read as current for them.
	StaleTimeframes []indicators.Timeframe `json:"staleTimeframes"`
	// Stale is true when every enabled timeframe is stale, which is the case a client shows
	// as "this row is not being updated" rather than annotating per timeframe.
	Stale      bool      `json:"stale"`
	ComputedAt time.Time `json:"computedAt"`
	// CycleID identifies the scan cycle that produced the row, so a support question
	// resolves to that cycle's log lines.
	CycleID string `json:"cycleId,omitempty"`
}

// ScanResponse is the shape of GET /v1/scan.
type ScanResponse struct {
	Results []Row `json:"results"`
	Count   int   `json:"count"`
	// Timeframes echoes the filter that was applied, so a client can tell a filtered
	// response from the unfiltered default.
	Timeframes []indicators.Timeframe `json:"timeframes"`
	ServerAt   time.Time              `json:"serverAt"`
}

// Scan serves the screener.
//
// `timeframes` selects which of the shared results' timeframes are returned. It is a filter
// and nothing more: no rescan happens, and a caller asking for a timeframe the worker does
// not scan simply gets nothing for it rather than triggering work.
func (h *Handlers) Scan(c echo.Context) error {
	ctx := c.Request().Context()

	timeframes, err := timeframesParam(c)
	if err != nil {
		return err
	}

	stored, err := h.store.ScanResults(ctx)
	if err != nil {
		return httpx.Internal(err)
	}

	now := h.now()
	rows := make([]Row, 0, len(stored))

	for _, result := range stored {
		row := filterRow(result, timeframes, now)
		// A row with nothing left after the filter is dropped: it says nothing about any
		// timeframe the caller asked for.
		if len(row.Analyses) == 0 {
			continue
		}
		rows = append(rows, row)
	}

	return c.JSON(http.StatusOK, ScanResponse{
		Results:    rows,
		Count:      len(rows),
		Timeframes: timeframes,
		ServerAt:   now,
	})
}

// filterRow narrows one stored row to the requested timeframes and marks staleness.
func filterRow(
	result store.StoredResult,
	timeframes []indicators.Timeframe,
	now time.Time,
) Row {
	wanted := make(map[indicators.Timeframe]struct{}, len(timeframes))
	for _, timeframe := range timeframes {
		wanted[timeframe] = struct{}{}
	}

	row := result.Row
	analyses := make(map[indicators.Timeframe]indicators.TimeframeAnalysis, len(wanted))
	for timeframe, analysis := range result.Row.Analyses {
		if _, ok := wanted[timeframe]; ok {
			analyses[timeframe] = analysis
		}
	}
	row.Analyses = analyses

	forming := make([]indicators.Timeframe, 0, len(row.FormingTimeframes))
	for _, timeframe := range result.Row.FormingTimeframes {
		if _, ok := wanted[timeframe]; ok {
			forming = append(forming, timeframe)
		}
	}
	row.FormingTimeframes = forming

	// The alignment age belongs to the freshest forming timeframe; once the filter removes
	// that one, the stored value describes a timeframe the caller cannot see.
	if len(forming) == 0 {
		row.FreshestCandlesSinceAlignment = nil
	} else if freshest, ok := analyses[forming[0]]; ok {
		// FormingTimeframes is stored freshest-alignment-first, so the surviving head is the
		// freshest of what the caller can see.
		age := freshest.Alignment.CandlesSinceAlignment
		row.FreshestCandlesSinceAlignment = &age
	}

	// The confirmation was evaluated over the worker's full timeframe set. Reporting it
	// under a narrower filter would claim agreement across timeframes the caller did not
	// ask about, so it is dropped unless every confirming timeframe survived the filter.
	if row.Mtf != nil && !allWanted(row.Mtf.Timeframes, wanted) {
		row.Mtf = nil
	}

	stale := staleTimeframes(result.NewestCandleOpenTime, analyses, now)

	return Row{
		ScanResult:      row,
		StaleTimeframes: stale,
		Stale:           len(analyses) > 0 && len(stale) == len(analyses),
		ComputedAt:      result.ComputedAt,
		CycleID:         result.CycleID,
	}
}

// staleTimeframes reports which timeframes have not been recomputed recently enough.
//
// Measured against the candle clock rather than wall-clock age, because "old" means
// something different on a 5m series than on a 1d one: a daily result computed an hour ago
// is perfectly current, and a five-minute one is not.
func staleTimeframes(
	newest map[indicators.Timeframe]int64,
	analyses map[indicators.Timeframe]indicators.TimeframeAnalysis,
	now time.Time,
) []indicators.Timeframe {
	var stale []indicators.Timeframe

	// The canonical order rather than the map's, so the list is stable between requests.
	for _, timeframe := range indicators.TimeframeOrder {
		if _, present := analyses[timeframe]; !present {
			continue
		}

		duration := timeframe.DurationMs()
		if duration <= 0 {
			continue
		}

		openTime, ok := newest[timeframe]
		if !ok {
			// Nothing recorded means nothing consumed, which is as stale as it gets.
			stale = append(stale, timeframe)
			continue
		}

		if now.UnixMilli()-openTime > int64(StaleCandleMultiple)*duration {
			stale = append(stale, timeframe)
		}
	}

	return stale
}

func allWanted(timeframes []indicators.Timeframe, wanted map[indicators.Timeframe]struct{}) bool {
	for _, timeframe := range timeframes {
		if _, ok := wanted[timeframe]; !ok {
			return false
		}
	}
	return len(timeframes) > 0
}

// timeframesParam reads the comma-separated filter, defaulting to every timeframe.
func timeframesParam(c echo.Context) ([]indicators.Timeframe, error) {
	raw := c.QueryParam("timeframes")
	if raw == "" {
		return indicators.TimeframeOrder, nil
	}

	seen := make(map[indicators.Timeframe]struct{})
	var timeframes []indicators.Timeframe

	for _, part := range splitComma(raw) {
		if !indicators.IsTimeframe(part) {
			return nil, httpx.NewError(http.StatusBadRequest, httpx.CodeInvalidTimeframe,
				(&indicators.UnsupportedTimeframeError{Value: part}).Error()).
				WithDetail("field", "timeframes")
		}
		timeframe := indicators.Timeframe(part)
		if _, duplicate := seen[timeframe]; duplicate {
			continue
		}
		seen[timeframe] = struct{}{}
		timeframes = append(timeframes, timeframe)
	}

	if len(timeframes) == 0 {
		return nil, httpx.BadRequest("at least one timeframe is required").
			WithDetail("field", "timeframes")
	}
	return timeframes, nil
}

func splitComma(raw string) []string {
	var parts []string
	current := ""
	for _, r := range raw {
		if r == ',' {
			if current != "" {
				parts = append(parts, current)
			}
			current = ""
			continue
		}
		if r != ' ' {
			current += string(r)
		}
	}
	if current != "" {
		parts = append(parts, current)
	}
	return parts
}
