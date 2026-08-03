package scanloop

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
)

// refreshScanSet re-derives which symbols are scanned.
//
// The set is the eligible universe above the volume floor, highest volume first, truncated
// to the configured maximum. Truncating by volume rather than arbitrarily means a capped
// deployment keeps the pairs anyone is watching; truncation is recorded so the API can say
// the screener is not showing everything rather than quietly showing less.
func (l *Loop) refreshScanSet(ctx context.Context) error {
	limit := l.maxSymbols
	// One over the cap, so "we hit the cap" can be told from "the market is exactly this
	// size" without a second count.
	if limit > 0 {
		limit++
	}

	symbols, err := l.store.ScanSymbols(ctx, l.minQuoteVolume, limit)
	if err != nil {
		return err
	}

	truncated := false
	if l.maxSymbols > 0 && len(symbols) > l.maxSymbols {
		symbols = symbols[:l.maxSymbols]
		truncated = true
	}

	info, err := l.store.UniverseInfo(ctx, symbols)
	if err != nil {
		return err
	}

	l.mu.Lock()
	previous := len(l.scanSet)
	l.scanSet = symbols
	l.info = info
	l.truncated = truncated
	l.mu.Unlock()

	if previous != len(symbols) {
		l.logger.Info("scan set refreshed",
			slog.Int("symbols", len(symbols)),
			slog.Int("previous_symbols", previous),
			slog.Bool("truncated", truncated),
		)
	}

	// A pair that left the universe stops being scanned, so its row would otherwise sit in
	// the screener frozen at whatever it last said.
	if err := l.store.PruneScanResults(ctx, symbols); err != nil {
		l.logger.Warn("could not drop scan results for symbols outside the set",
			slog.String("error", err.Error()))
	}
	return nil
}

// cycle runs one full sweep.
func (l *Loop) cycle(ctx context.Context) {
	cycleID := newCycleID()
	// Every line this cycle emits carries the identifier, which is what makes a persisted
	// result traceable back to the run that produced it.
	logger := l.logger.With(slog.String("cycle_id", cycleID))
	ctx = logging.WithLogger(ctx, logger)

	start := l.now()
	weightAtStart := int64(0)
	if l.budget != nil {
		weightAtStart = l.budget.Consumed()
	}

	if err := l.refreshScanSet(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		// Not fatal: a stale scan set still scans something, and the next cycle retries.
		logger.Warn("scan set refresh failed, sweeping the previous set",
			slog.String("error", err.Error()))
	}

	l.mu.Lock()
	symbols := append([]string(nil), l.scanSet...)
	info := l.info
	l.mu.Unlock()

	var scanned, errored atomic.Int64
	l.sweep(ctx, symbols, info, cycleID, &scanned, &errored)

	if ctx.Err() != nil {
		return
	}

	l.mu.Lock()
	l.lastCycle = l.now()
	truncated := l.truncated
	l.mu.Unlock()

	attrs := []any{
		slog.Int64("scan_duration_ms", l.now().Sub(start).Milliseconds()),
		slog.Int64("symbols_scanned", scanned.Load()),
		slog.Int64("symbols_errored", errored.Load()),
		// Alerts are raised by the evaluator that arrives with its own group. Emitted now
		// rather than added later so the summary's shape does not change under a query
		// someone has already written.
		slog.Int("alerts_raised", 0),
		slog.Bool("truncated", truncated),
	}
	if l.budget != nil {
		attrs = append(attrs,
			slog.Int64("weight_consumed", l.budget.Consumed()-weightAtStart),
			slog.Int("weight_ceiling", l.budget.Ceiling()),
		)
	}

	// One line per cycle. A per-symbol line across a few hundred symbols would bury
	// everything else and outrun retention within hours.
	logger.Info("scan cycle complete", attrs...)
}

// sweep analyses every symbol in the set, bounded by the configured concurrency.
func (l *Loop) sweep(
	ctx context.Context,
	symbols []string,
	info map[string]scanner.SymbolInfo,
	cycleID string,
	scanned, errored *atomic.Int64,
) {
	if len(symbols) == 0 {
		return
	}

	work := make(chan string)
	var wg sync.WaitGroup

	workers := l.concurrency
	if workers > len(symbols) {
		workers = len(symbols)
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for symbol := range work {
				if ctx.Err() != nil {
					return
				}
				if l.analyzeAndStore(ctx, symbol, info[symbol], cycleID) {
					scanned.Add(1)
				} else {
					errored.Add(1)
				}
			}
		}()
	}

	for _, symbol := range symbols {
		select {
		case <-ctx.Done():
			close(work)
			wg.Wait()
			return
		case work <- symbol:
		}
	}
	close(work)
	wg.Wait()
}

// recompute re-analyses one symbol after a candle closed on it.
//
// It carries no cycle identifier of its own: the row records which cycle last swept it, and
// inventing an identifier per candle close would produce thousands of them that name no
// cycle anyone can look up.
func (l *Loop) recompute(ctx context.Context, symbol string) {
	l.mu.Lock()
	symbolInfo, known := l.info[symbol]
	l.mu.Unlock()

	// A symbol outside the scan set still streams — watchlists subscribe to symbols the
	// scan set may not include — but it has no screener row to update.
	if !known {
		return
	}

	l.analyzeAndStore(ctx, symbol, symbolInfo, "")
}

// analyzeAndStore evaluates one symbol and persists the row. It reports whether the symbol
// was analysed successfully.
func (l *Loop) analyzeAndStore(
	ctx context.Context,
	symbol string,
	info scanner.SymbolInfo,
	cycleID string,
) bool {
	series := make(map[indicators.Timeframe][]indicators.Candle, len(l.settings.EnabledTimeframes))
	newest := make(map[indicators.Timeframe]int64, len(l.settings.EnabledTimeframes))

	for _, timeframe := range l.settings.EnabledTimeframes {
		candles, err := l.candles.Series(ctx, symbol, timeframe)
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			// One failing symbol must not abort the cycle. Debug rather than warn: the
			// client already reports upstream failures with an occurrence count, and a
			// second line per symbol here is exactly the volume the summary exists to
			// avoid.
			logging.FromContext(ctx).Debug("could not load a series for the scan",
				slog.String("symbol", symbol),
				slog.String("timeframe", string(timeframe)),
				slog.String("error", err.Error()),
			)
			return false
		}
		if len(candles) == 0 {
			continue
		}
		series[timeframe] = candles
		newest[timeframe] = candles[len(candles)-1].OpenTime
	}

	if len(series) == 0 {
		return false
	}

	analysis, err := scanner.AnalyzeSymbol(series, l.settings, 0)
	if err != nil {
		// A classification failure is a bad settings/series combination rather than a
		// transient fault, so it is worth an operator's attention — but still only for this
		// symbol, and the cycle continues.
		logging.FromContext(ctx).Error("could not classify a symbol",
			slog.String("symbol", symbol),
			slog.String("error", err.Error()),
		)
		return false
	}

	row := scanner.BuildScanResult(info, analysis.Analyses, l.now().UnixMilli(), analysis.Mtf)

	if err := l.store.SaveScanResult(ctx, Result{
		Row:                  row,
		NewestCandleOpenTime: newest,
		CycleID:              cycleID,
	}); err != nil {
		if ctx.Err() != nil {
			return false
		}
		logging.FromContext(ctx).Error("could not persist a scan result",
			slog.String("symbol", symbol),
			slog.String("error", err.Error()),
		)
		return false
	}

	return true
}
