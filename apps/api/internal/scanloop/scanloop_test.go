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

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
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

// fakeCandles serves a series that declined and has just turned up.
//
// A trend that has been running for three hundred candles classifies as established, and an
// established trend never confirms — the rules require a forming member so a pair aligned for
// weeks stops re-announcing itself. A freshly formed one is what makes an alert reachable at
// all in a test.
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
	const (
		count = 300
		// Ten rising candles put the alignment three candles back, inside the formation
		// window; more and the trend reads as established.
		rise = 10
	)

	candles := make([]indicators.Candle, count)
	for i := range candles {
		price := 200 - float64(i)*0.3
		if i >= count-rise {
			price = 200 - float64(count-rise)*0.3 + float64(i-(count-rise))*6
		}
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

type fakeAccounts struct {
	mu       sync.Mutex
	accounts []AlertAccount
	err      error
}

func (a *fakeAccounts) AlertAccounts(context.Context) ([]AlertAccount, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return nil, a.err
	}
	return append([]AlertAccount(nil), a.accounts...), nil
}

type sinkEntry struct {
	owner     string
	candidate alerts.Candidate
	decision  alerts.Decision
	cycleID   string
}

type recordingSink struct {
	mu      sync.Mutex
	entries []sinkEntry
}

func (s *recordingSink) Alert(
	_ context.Context,
	owner string,
	candidate alerts.Candidate,
	decision alerts.Decision,
	cycleID string,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, sinkEntry{
		owner: owner, candidate: candidate, decision: decision, cycleID: cycleID,
	})
}

func (s *recordingSink) delivered(owner string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var count int
	for _, entry := range s.entries {
		if entry.owner == owner && entry.decision.Deliver {
			count++
		}
	}
	return count
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// watchlistOnlyAccount alerts solely on the symbols it picked out by hand.
func watchlistOnlyAccount(owner string, symbols ...string) AlertAccount {
	settings := account.DefaultSettings()
	settings.AlertsWatchlistOnly = true
	return AlertAccount{Owner: owner, Settings: settings, Watchlist: symbols}
}

func everySymbolAccount(owner string) AlertAccount {
	return AlertAccount{Owner: owner, Settings: account.DefaultSettings()}
}

// testDeduper is the real deduper without Redis, which falls back to its in-process claim —
// the same code path, so the grace period and the duplicate rule are exercised rather than
// simulated.
func testDeduper() *alerts.Deduper {
	return alerts.NewDeduper(alerts.DeduperOptions{Now: func() time.Time { return testNow }})
}

func cycleSummary(t *testing.T, lines []map[string]any) map[string]any {
	t.Helper()
	var summary map[string]any
	for _, line := range lines {
		if line["msg"] == "scan cycle complete" {
			summary = line
		}
	}
	if summary == nil {
		t.Fatal("no cycle summary was emitted")
	}
	return summary
}

// The scan is shared and the evaluation is not: the same symbol update raises different
// alerts for two accounts with different settings and watchlists.
func TestTheSameSymbolRaisesDifferentAlertsForDifferentAccounts(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT", "SOLUSDT")
	accounts := &fakeAccounts{accounts: []AlertAccount{
		everySymbolAccount("user_everything"),
		watchlistOnlyAccount("user_watchlist", "BTCUSDT"),
	}}
	sink := &recordingSink{}
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: accounts, Deduper: testDeduper(), Sink: sink,
	})

	loop.cycle(context.Background())

	if got := sink.delivered("user_everything"); got != 3 {
		t.Errorf("the unrestricted account received %d alerts, want one per symbol", got)
	}
	if got := sink.delivered("user_watchlist"); got != 1 {
		t.Errorf("the watchlist-only account received %d alerts, want only its own symbol", got)
	}
}

// Every rule is transition-based, so a confirmation that merely persists must not re-raise.
func TestAStandingConfirmationIsNotRaisedTwice(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT")
	accounts := &fakeAccounts{accounts: []AlertAccount{everySymbolAccount("user_1")}}
	sink := &recordingSink{}
	loop, lines := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: accounts, Deduper: testDeduper(), Sink: sink,
	})

	loop.cycle(context.Background())
	first := sink.delivered("user_1")
	loop.cycle(context.Background())

	if first == 0 {
		t.Fatal("the first cycle raised nothing, so there is no transition to re-check")
	}
	if got := sink.delivered("user_1"); got != first {
		t.Errorf("a second cycle raised %d more alerts for an unchanged confirmation", got-first)
	}

	summary := cycleSummary(t, lines())
	if summary["alerts_raised"] != float64(0) {
		t.Errorf("alerts_raised = %v on the repeat cycle, want 0", summary["alerts_raised"])
	}
}

// A restart carries no previous state, so every standing confirmation reads as fresh. Without
// the grace period a user sees a burst of alerts for moves they already missed.
func TestTheStartupGracePeriodSuppressesTheFirstCycle(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT", "SOLUSDT")
	accounts := &fakeAccounts{accounts: []AlertAccount{everySymbolAccount("user_1")}}
	sink := &recordingSink{}
	loop, lines := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: accounts, Deduper: testDeduper(), Sink: sink,
	})

	loop.seedFirstCycle(context.Background())

	summary := cycleSummary(t, lines())
	if summary["alerts_raised"] != float64(0) {
		t.Errorf("alerts_raised = %v during the grace period, want 0", summary["alerts_raised"])
	}
	// A seeded alert describes market state from before the worker was watching, so recording
	// it would put something in a user's history that did not happen to them.
	if sink.count() != 0 {
		t.Errorf("%d seeded alerts reached the sink, want none", sink.count())
	}
}

// The same first cycle outside the grace period fires, which is what the grace period exists
// to prevent.
func TestWithoutTheGracePeriodTheFirstCycleFires(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT", "SOLUSDT")
	accounts := &fakeAccounts{accounts: []AlertAccount{everySymbolAccount("user_1")}}
	loop, lines := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: accounts, Deduper: testDeduper(), Sink: &recordingSink{},
	})

	loop.cycle(context.Background())

	summary := cycleSummary(t, lines())
	if summary["alerts_raised"] == float64(0) {
		t.Error("the first cycle raised nothing, so the grace period test proves nothing")
	}
}

// A cycle that returns early must not leave the worker silent forever.
func TestTheGracePeriodEndsWhenTheFirstCycleIsCancelled(t *testing.T) {
	store := newFakeStore("BTCUSDT")
	deduper := testDeduper()
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: &fakeAccounts{accounts: []AlertAccount{everySymbolAccount("user_1")}},
		Deduper:  deduper,
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	loop.seedFirstCycle(ctx)

	if deduper.Seeding() {
		t.Error("a cancelled first cycle left the grace period in force")
	}
}

// Cooldown and muted describe a real event the user was not shown; a duplicate and a seeded
// alert describe nothing that happened to them.
func TestOnlyDecisionsWorthKeepingReachTheSink(t *testing.T) {
	store := newFakeStore("BTCUSDT")
	muted := account.DefaultSettings()
	muted.Muted = true
	accounts := &fakeAccounts{accounts: []AlertAccount{
		{Owner: "user_muted", Settings: muted},
	}}
	sink := &recordingSink{}
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: accounts, Deduper: testDeduper(), Sink: sink,
	})

	loop.cycle(context.Background())

	sink.mu.Lock()
	entries := append([]sinkEntry(nil), sink.entries...)
	sink.mu.Unlock()

	if len(entries) != 1 {
		t.Fatalf("the sink received %d entries, want the one suppression worth recording", len(entries))
	}
	if entries[0].decision.Reason != alerts.ReasonMuted {
		t.Errorf("reason = %q, want %q", entries[0].decision.Reason, alerts.ReasonMuted)
	}
	// The identifier is what takes an alert in a user's history back to the logs of the cycle
	// that raised it.
	if entries[0].cycleID == "" {
		t.Error("the decision did not name the cycle that raised it")
	}
}

// The map would otherwise grow with every pair that ever passed the volume floor, and this
// process runs for weeks.
func TestPreviousStateIsDroppedForSymbolsThatLeaveTheScanSet(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: &fakeAccounts{accounts: []AlertAccount{everySymbolAccount("user_1")}},
		Deduper:  testDeduper(),
	})

	loop.cycle(context.Background())

	loop.stateMu.Lock()
	tracked := len(loop.states)
	loop.stateMu.Unlock()
	if tracked != 2 {
		t.Fatalf("tracked %d symbols after a cycle, want 2", tracked)
	}

	store.mu.Lock()
	store.symbols = []string{"BTCUSDT"}
	store.mu.Unlock()

	if err := loop.refreshScanSet(context.Background()); err != nil {
		t.Fatalf("refresh scan set: %v", err)
	}

	loop.stateMu.Lock()
	defer loop.stateMu.Unlock()
	if len(loop.states) != 1 {
		t.Errorf("tracked %d symbols after the set shrank, want 1", len(loop.states))
	}
	if _, kept := loop.states["ETHUSDT"]; kept {
		t.Error("state was kept for a symbol that left the scan set")
	}
}

// A failed read of the accounts must not take the screener down with it.
func TestAFailedAccountRefreshStillScans(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT")
	accounts := &fakeAccounts{err: fmt.Errorf("postgres unavailable")}
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: accounts, Deduper: testDeduper(),
	})

	loop.cycle(context.Background())

	if store.savedCount() != 2 {
		t.Errorf("persisted %d results, want the full set", store.savedCount())
	}
}

// A per-alert line at info across hundreds of symbols and many accounts would bury the
// summary that is meant to be the record.
func TestAlertEvaluationEmitsNoExtraLinesAtInfo(t *testing.T) {
	store := newFakeStore("AAAUSDT", "BBBUSDT", "CCCUSDT", "DDDUSDT", "EEEUSDT")
	accounts := &fakeAccounts{accounts: []AlertAccount{
		everySymbolAccount("user_1"), everySymbolAccount("user_2"),
	}}
	loop, lines := testLoop(t, store, &fakeCandles{}, Options{
		Accounts: accounts, Deduper: testDeduper(), Sink: &recordingSink{},
	})

	loop.cycle(context.Background())

	var atInfoOrAbove int
	for _, line := range lines() {
		if level, _ := line["level"].(string); level != "DEBUG" {
			atInfoOrAbove++
		}
	}

	// The scan-set refresh line and the cycle summary, whatever ten alerts were raised.
	if atInfoOrAbove > 2 {
		t.Errorf("a cycle raising ten alerts emitted %d non-debug lines, want at most 2", atInfoOrAbove)
	}
}

// recordingCrossSink captures what the loop hands the crossover producer.
type recordingCrossSink struct {
	mu    sync.Mutex
	calls []crossCall
}

type crossCall struct {
	symbol    string
	timeframe indicators.Timeframe
	lastOpen  int64
	length    int
}

func (s *recordingCrossSink) Cross(
	_ context.Context, symbol string, timeframe indicators.Timeframe, candles []indicators.Candle,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := crossCall{symbol: symbol, timeframe: timeframe, length: len(candles)}
	if len(candles) > 0 {
		call.lastOpen = candles[len(candles)-1].OpenTime
	}
	s.calls = append(s.calls, call)
}

func (s *recordingCrossSink) snapshot() []crossCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]crossCall(nil), s.calls...)
}

// TestCrossSinkReceivesOnlySupportedTimeframes pins the filter at the call site: 5m and 15m
// are scanned for classification but can never produce a crossover alert, and handing them
// over would cost a Redis round trip per symbol per cycle for nothing.
func TestCrossSinkReceivesOnlySupportedTimeframes(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT")
	sink := &recordingCrossSink{}
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{
		CrossSink: sink,
		Settings: scanner.Settings{
			EmaPeriods:           []int{7, 25, 50},
			FormationWindow:      5,
			TouchThreshold:       0.0015,
			EnabledTimeframes:    []indicators.Timeframe{indicators.TF15m, indicators.TF1h, indicators.TF4h},
			MinAlignedTimeframes: 1,
			AnchorTimeframe:      indicators.TF1h,
		},
	})

	loop.cycle(context.Background())

	got := map[string]map[indicators.Timeframe]int{}
	for _, call := range sink.snapshot() {
		if got[call.symbol] == nil {
			got[call.symbol] = map[indicators.Timeframe]int{}
		}
		got[call.symbol][call.timeframe]++
	}

	for _, symbol := range []string{"BTCUSDT", "ETHUSDT"} {
		per := got[symbol]
		if per[indicators.TF15m] != 0 {
			t.Errorf("%s: 15m was handed to the cross sink %d times, want 0", symbol, per[indicators.TF15m])
		}
		if per[indicators.TF1h] != 1 {
			t.Errorf("%s: 1h reached the cross sink %d times, want 1", symbol, per[indicators.TF1h])
		}
		if per[indicators.TF4h] != 1 {
			t.Errorf("%s: 4h reached the cross sink %d times, want 1", symbol, per[indicators.TF4h])
		}
	}
}

// TestCrossSinkReceivesTheAnalysedSeries asserts the producer sees the same candles the
// classifier did, rather than a second, possibly divergent load.
func TestCrossSinkReceivesTheAnalysedSeries(t *testing.T) {
	store := newFakeStore("BTCUSDT")
	sink := &recordingCrossSink{}
	candles := &fakeCandles{}
	loop, _ := testLoop(t, store, candles, Options{CrossSink: sink})

	loop.cycle(context.Background())

	calls := sink.snapshot()
	if len(calls) != 1 {
		t.Fatalf("cross sink called %d times, want 1", len(calls))
	}
	want, err := candles.Series(context.Background(), "BTCUSDT", indicators.TF1h)
	if err != nil {
		t.Fatalf("reference series: %v", err)
	}
	if calls[0].length != len(want) {
		t.Errorf("series length = %d, want %d", calls[0].length, len(want))
	}
	if calls[0].lastOpen != want[len(want)-1].OpenTime {
		t.Errorf("newest candle = %d, want %d", calls[0].lastOpen, want[len(want)-1].OpenTime)
	}

	result, ok := store.savedResult("BTCUSDT")
	if !ok {
		t.Fatal("the scan result was not persisted")
	}
	if result.NewestCandleOpenTime[indicators.TF1h] != calls[0].lastOpen {
		t.Errorf(
			"the producer and the persisted row disagree on the newest candle: %d vs %d",
			calls[0].lastOpen, result.NewestCandleOpenTime[indicators.TF1h],
		)
	}
}

// TestLoopWithoutACrossSinkStillScans is the default-path guard: a worker with the producer
// disabled passes no sink, and the loop must behave exactly as it did before the seam.
func TestLoopWithoutACrossSinkStillScans(t *testing.T) {
	store := newFakeStore("BTCUSDT", "ETHUSDT", "SOLUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{})

	loop.cycle(context.Background())

	if store.savedCount() != 3 {
		t.Fatalf("persisted %d results, want 3", store.savedCount())
	}
}

// reportingCrossSink counts ReportCycle calls alongside the per-symbol ones.
type reportingCrossSink struct {
	recordingCrossSink
	reports int
}

func (s *reportingCrossSink) ReportCycle(context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reports++
}

func (s *reportingCrossSink) reportCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reports
}

// TestCrossCycleReporterFiresOncePerCycle pins the summary's cadence. A line per symbol
// across a few hundred symbols would bury everything else, which is the same reason the scan
// loop's own summary is one line per cycle.
func TestCrossCycleReporterFiresOncePerCycle(t *testing.T) {
	store := newFakeStore("AAAUSDT", "BBBUSDT", "CCCUSDT", "DDDUSDT")
	sink := &reportingCrossSink{}
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{CrossSink: sink})

	loop.cycle(context.Background())

	if got := sink.reportCount(); got != 1 {
		t.Fatalf("ReportCycle fired %d times for one cycle, want 1", got)
	}
	if got := len(sink.snapshot()); got != 4 {
		t.Fatalf("cross sink saw %d symbols, want 4", got)
	}

	loop.cycle(context.Background())

	if got := sink.reportCount(); got != 2 {
		t.Fatalf("ReportCycle fired %d times for two cycles, want 2", got)
	}
}

// TestCrossCycleReporterIsOptional keeps the plain-sink path working: a producer that keeps
// no counters must not be required to implement the reporter.
func TestCrossCycleReporterIsOptional(t *testing.T) {
	store := newFakeStore("AAAUSDT")
	loop, _ := testLoop(t, store, &fakeCandles{}, Options{CrossSink: &recordingCrossSink{}})

	loop.cycle(context.Background())

	if store.savedCount() != 1 {
		t.Fatalf("persisted %d results, want 1", store.savedCount())
	}
}
