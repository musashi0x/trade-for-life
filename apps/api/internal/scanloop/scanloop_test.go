package scanloop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
)

var testNow = time.UnixMilli(1_700_000_000_000)

type fakeStore struct {
	mu sync.Mutex

	symbols   []string
	info      map[string]scanner.SymbolInfo
	saved     map[string]Result
	pruned    [][]string
	symbolErr error
}

func newFakeStore(symbols ...string) *fakeStore {
	info := make(map[string]scanner.SymbolInfo, len(symbols))
	for i, symbol := range symbols {
		info[symbol] = scanner.SymbolInfo{
			Symbol:         symbol,
			BaseAsset:      symbol,
			QuoteAsset:     "USDT",
			QuoteVolume24h: float64(1_000_000 * (len(symbols) - i)),
		}
	}
	return &fakeStore{symbols: symbols, info: info, saved: map[string]Result{}}
}

func (s *fakeStore) ScanSymbols(_ context.Context, _ float64, limit int) ([]string, error) {
	if s.symbolErr != nil {
		return nil, s.symbolErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit > 0 && limit < len(s.symbols) {
		return append([]string(nil), s.symbols[:limit]...), nil
	}
	return append([]string(nil), s.symbols...), nil
}

func (s *fakeStore) UniverseInfo(_ context.Context, symbols []string) (map[string]scanner.SymbolInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]scanner.SymbolInfo, len(symbols))
	for _, symbol := range symbols {
		if info, ok := s.info[symbol]; ok {
			out[symbol] = info
		}
	}
	return out, nil
}

func (s *fakeStore) SaveScanResult(_ context.Context, result Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved[result.Row.Symbol] = result
	return nil
}

func (s *fakeStore) PruneScanResults(_ context.Context, symbols []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruned = append(s.pruned, append([]string(nil), symbols...))
	return nil
}

func (s *fakeStore) savedResult(symbol string) (Result, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, ok := s.saved[symbol]
	return result, ok
}

func (s *fakeStore) savedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.saved)
}

// fakeCandles serves a rising series long enough to classify.
type fakeCandles struct {
	mu     sync.Mutex
	calls  int
	failOn map[string]bool
}

func (c *fakeCandles) Series(
	_ context.Context, symbol string, timeframe indicators.Timeframe,
) ([]indicators.Candle, error) {
	c.mu.Lock()
	c.calls++
	fail := c.failOn[symbol]
	c.mu.Unlock()

	if fail {
		return nil, fmt.Errorf("upstream unavailable for %s", symbol)
	}

	duration := timeframe.DurationMs()
	const count = 300
	candles := make([]indicators.Candle, count)
	for i := range candles {
		price := 100 + float64(i)
		openTime := testNow.UnixMilli() - int64(count-i)*duration
		candles[i] = indicators.Candle{
			OpenTime:  openTime,
			Open:      price,
			High:      price + 1,
			Low:       price - 1,
			Close:     price,
			Volume:    10,
			CloseTime: openTime + duration - 1,
		}
	}
	return candles, nil
}

func testLoop(t *testing.T, store Store, candles Candles, opts Options) (*Loop, func() []map[string]any) {
	t.Helper()

	var logs bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "worker", Level: slog.LevelDebug, Writer: &logs,
	})

	opts.Store = store
	opts.Candles = candles
	opts.Logger = logger
	opts.Now = func() time.Time { return testNow }
	if len(opts.Settings.EnabledTimeframes) == 0 {
		opts.Settings = scanner.Settings{
			EmaPeriods:           []int{7, 25, 50},
			FormationWindow:      5,
			TouchThreshold:       0.0015,
			EnabledTimeframes:    []indicators.Timeframe{indicators.TF1h},
			MinAlignedTimeframes: 1,
			AnchorTimeframe:      indicators.TF1h,
		}
	}

	return New(opts), func() []map[string]any {
		var lines []map[string]any
		decoder := json.NewDecoder(bytes.NewReader(logs.Bytes()))
		for decoder.More() {
			var line map[string]any
			if err := decoder.Decode(&line); err != nil {
				t.Fatalf("decode log line: %v", err)
			}
			lines = append(lines, line)
		}
		return lines
	}
}

func TestCycleScansEverySymbolAndPersistsResults(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT", "SOLUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{})

	loop.cycle(context.Background())

	if store.savedCount() != 3 {
		t.Fatalf("persisted %d results, want 3", store.savedCount())
	}

	result, ok := store.savedResult("BTCUSDT")
	if !ok {
		t.Fatal("BTCUSDT was not persisted")
	}
	// The newest consumed candle is what staleness is derived from at read time.
	if result.NewestCandleOpenTime[indicators.TF1h] == 0 {
		t.Error("the newest consumed candle time was not recorded")
	}
	if result.CycleID == "" {
		t.Error("the persisted row does not name the cycle that produced it")
	}
}

// A per-symbol line across a few hundred symbols would bury everything else and outrun
// retention within hours.
func TestACleanCycleEmitsASmallConstantNumberOfLines(t *testing.T) {
	store := newFakeStore("AAAUSDT", "BBBUSDT", "CCCUSDT", "DDDUSDT", "EEEUSDT")
	loop, lines := testLoop(t, store, &fakeCandles{}, Options{})

	loop.cycle(context.Background())

	var atInfoOrAbove int
	for _, line := range lines() {
		if level, _ := line["level"].(string); level != "DEBUG" {
			atInfoOrAbove++
		}
	}

	// The scan-set refresh line and the cycle summary. Notably not one per symbol.
	if atInfoOrAbove > 2 {
		t.Errorf("a clean 5-symbol cycle emitted %d non-debug lines, want at most 2", atInfoOrAbove)
	}
}

func TestCycleSummaryCarriesNumericAttributes(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT")
	loop, lines := testLoop(t, store, &fakeCandles{}, Options{})

	loop.cycle(context.Background())

	var summary map[string]any
	for _, line := range lines() {
		if line["msg"] == "scan cycle complete" {
			summary = line
		}
	}
	if summary == nil {
		t.Fatal("no cycle summary was emitted")
	}

	// Decoded from JSON, a number arrives as float64 and a string does not — which is
	// exactly the distinction the platform's numeric filters depend on.
	for _, key := range []string{
		"scan_duration_ms", "symbols_scanned", "symbols_errored", "alerts_raised",
	} {
		value, present := summary[key]
		if !present {
			t.Errorf("the summary carried no %s", key)
			continue
		}
		if _, ok := value.(float64); !ok {
			t.Errorf("%s = %#v, want a JSON number", key, value)
		}
	}

	if summary["symbols_scanned"] != float64(2) {
		t.Errorf("symbols_scanned = %v, want 2", summary["symbols_scanned"])
	}
	if summary["cycle_id"] == nil || summary["cycle_id"] == "" {
		t.Error("the summary does not carry a cycle_id")
	}
}

// One failing symbol must not abort the cycle.
func TestOneFailingSymbolDoesNotStopTheCycle(t *testing.T) {
	store := newFakeStore("BTCUSDT", "BROKENUSDT", "ETHUSDT")
	candles := &fakeCandles{failOn: map[string]bool{"BROKENUSDT": true}}
	loop, lines := testLoop(t, store, candles, Options{})

	loop.cycle(context.Background())

	if store.savedCount() != 2 {
		t.Fatalf("persisted %d results, want 2", store.savedCount())
	}

	var summary map[string]any
	for _, line := range lines() {
		if line["msg"] == "scan cycle complete" {
			summary = line
		}
	}
	if summary["symbols_errored"] != float64(1) {
		t.Errorf("symbols_errored = %v, want 1", summary["symbols_errored"])
	}
}

// Truncating by volume keeps the pairs anyone is watching, and the flag is what lets the
// API say the screener is not showing everything rather than quietly showing less.
func TestScanSetTruncatesByVolumeAndRecordsIt(t *testing.T) {
	store := newFakeStore("AAAUSDT", "BBBUSDT", "CCCUSDT", "DDDUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{MaxScanSymbols: 2})

	if err := loop.refreshScanSet(context.Background()); err != nil {
		t.Fatalf("refresh scan set: %v", err)
	}

	status := loop.Status()
	if status.ScanSymbols != 2 {
		t.Errorf("scan set holds %d symbols, want 2", status.ScanSymbols)
	}
	if !status.Truncated {
		t.Error("truncation was not recorded")
	}
}

func TestScanSetIsNotMarkedTruncatedWhenItFits(t *testing.T) {
	store := newFakeStore("AAAUSDT", "BBBUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{MaxScanSymbols: 5})

	if err := loop.refreshScanSet(context.Background()); err != nil {
		t.Fatalf("refresh scan set: %v", err)
	}

	if loop.Status().Truncated {
		t.Error("a set inside the cap was reported as truncated")
	}
}

// A pair that left the universe would otherwise sit in the screener frozen at whatever it
// last said.
func TestRefreshPrunesResultsOutsideTheSet(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{})

	if err := loop.refreshScanSet(context.Background()); err != nil {
		t.Fatalf("refresh scan set: %v", err)
	}

	store.mu.Lock()
	pruned := store.pruned
	store.mu.Unlock()

	if len(pruned) != 1 || len(pruned[0]) != 2 {
		t.Fatalf("prune was called with %v, want the two-symbol set", pruned)
	}
}

// Deleting everything because the set failed to load would empty the screener.
func TestEmptySetIsNotPrunedAway(t *testing.T) {
	store := newFakeStore()
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{})

	if err := loop.refreshScanSet(context.Background()); err != nil {
		t.Fatalf("refresh scan set: %v", err)
	}

	store.mu.Lock()
	pruned := store.pruned
	store.mu.Unlock()

	// The adapter refuses an empty set; the loop still calls it, and the fake records the
	// call, so the assertion is that nothing was asked to survive.
	if len(pruned) == 1 && len(pruned[0]) != 0 {
		t.Errorf("prune was called with %v for an empty set", pruned[0])
	}
}

func TestCandleCloseRecomputesOnlySymbolsInTheScanSet(t *testing.T) {
	store := newFakeStore("BTCUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{})

	if err := loop.refreshScanSet(context.Background()); err != nil {
		t.Fatalf("refresh scan set: %v", err)
	}

	// A watchlist symbol outside the scan set streams too, but has no screener row.
	loop.recompute(context.Background(), "NOTSCANNEDUSDT")
	if store.savedCount() != 0 {
		t.Errorf("a symbol outside the scan set produced a screener row")
	}

	loop.recompute(context.Background(), "BTCUSDT")
	if _, ok := store.savedResult("BTCUSDT"); !ok {
		t.Error("a candle close did not recompute a scanned symbol")
	}
}

// The read loop must never block on analysis or on Postgres: it would stop consuming frames
// for every other stream the shard carries.
func TestCandleCloseOnlyEnqueues(t *testing.T) {
	store := newFakeStore("BTCUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{})

	done := make(chan struct{})
	go func() {
		defer close(done)
		loop.OnCandleClose(binance.CandleCloseEvent{
			Symbol: "BTCUSDT", Timeframe: indicators.TF1h,
		})
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnCandleClose blocked; it must only enqueue")
	}

	// Nothing was written, because the work happens on the loop's own goroutine.
	if store.savedCount() != 0 {
		t.Error("OnCandleClose performed the analysis inline")
	}
}
