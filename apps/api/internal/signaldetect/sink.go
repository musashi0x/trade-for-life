package signaldetect

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Recorder stores one signal durably. store.SignalStore implements it.
type Recorder interface {
	RecordSignal(ctx context.Context, record store.SignalRecord) error
}

// SinkOptions configures a Sink.
type SinkOptions struct {
	// Kinds are the kinds to run, each one of the Kind constants. Order is kept, so a
	// candle that fires two kinds records them in the order named.
	Kinds    []string
	Recorder Recorder
	Logger   *slog.Logger
	// Now is the detection clock, for tests. Defaults to time.Now.
	Now func() time.Time
}

// Sink runs the enabled detectors on every closed-candle series the scan loop hands it and
// records what fires. It satisfies scanloop.CrossSink and scanloop.CrossCycleReporter.
//
// The loop hands over the same closed candle many times: it sweeps on a timer and again on
// every candle close. The detectors are stateless, so the sink keeps a small in-process set of
// event ids it has recorded to keep those repeats away from Postgres. The set is only an
// optimisation. A restart empties it, and the unique event id in market_signals then absorbs
// the one repeat. A failed record is not added, so the next evaluation retries it.
//
// The sink never publishes: nothing it records reaches tfl.alerts.cross or Telegram.
type Sink struct {
	kinds     []string
	detectors []Detector
	recorder  Recorder
	logger    *slog.Logger
	now       func() time.Time

	mu       sync.Mutex
	recorded map[string]map[string]int64 // timeframe -> event id -> candle open time
	counters map[string]*cycleCounters
}

// cycleCounters is one timeframe's tally since the last report.
type cycleCounters struct {
	evaluated      int
	detected       map[string]int
	recorded       int
	recordFailures int
}

// CycleSummary is one timeframe's tally for the cycle just ended.
type CycleSummary struct {
	Timeframe string
	// Evaluated counts series handed to the sink, repeats included, so it runs ahead of the
	// scan cycle's own symbols_scanned.
	Evaluated int
	// Detected counts detections per kind that were not already recorded: a firing candle
	// counts once however many sweeps see it, and again on a retry after a failed record.
	Detected       map[string]int
	Recorded       int
	RecordFailures int
}

// NewSink builds a sink. An unknown kind panics: config validation refuses one long before
// the worker builds the sink, so reaching here with one is a programming error.
func NewSink(opts SinkOptions) *Sink {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	s := &Sink{
		recorder: opts.Recorder,
		logger:   logger,
		now:      now,
		recorded: map[string]map[string]int64{},
		counters: map[string]*cycleCounters{},
	}
	for _, kind := range opts.Kinds {
		detector, ok := Detectors[kind]
		if !ok {
			panic("signaldetect: unknown signal kind " + kind)
		}
		s.kinds = append(s.kinds, kind)
		s.detectors = append(s.detectors, detector)
	}
	return s
}

// Cross evaluates one (symbol, timeframe) series with every enabled detector.
func (s *Sink) Cross(
	ctx context.Context, symbol string, timeframe indicators.Timeframe, candles []indicators.Candle,
) {
	tf := string(timeframe)
	if !crossover.IsSupportedTimeframe(tf) {
		return
	}
	s.tally(tf, func(c *cycleCounters) { c.evaluated++ })

	for i, detect := range s.detectors {
		signal, ok := detect(symbol, timeframe, candles)
		if !ok {
			continue
		}
		s.handle(ctx, s.kinds[i], signal)
	}
}

// handle records one detection unless this process already did.
func (s *Sink) handle(ctx context.Context, kind string, signal Signal) {
	id := signal.EventID()
	if s.seen(signal.Timeframe, id) {
		return
	}
	s.tally(signal.Timeframe, func(c *cycleCounters) { c.detected[kind]++ })

	err := s.recorder.RecordSignal(ctx, store.SignalRecord{
		EventID:        id,
		Kind:           signal.Kind,
		Symbol:         signal.Symbol,
		Timeframe:      signal.Timeframe,
		Direction:      signal.Direction,
		Price:          signal.Price,
		CandleOpenTime: time.UnixMilli(signal.CandleOpenTime).UTC(),
		DetectedAt:     s.now().UTC(),
		Details:        signal.Details,
	})
	if err != nil {
		// A cancelled context is the worker shutting down, not a fault worth a warning.
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		s.logger.Warn("signaldetect.record.failed",
			slog.String("kind", kind),
			slog.String("symbol", signal.Symbol),
			slog.String("timeframe", signal.Timeframe),
			slog.String("event_id", id),
			slog.String("error", err.Error()),
		)
		s.tally(signal.Timeframe, func(c *cycleCounters) { c.recordFailures++ })
		return
	}

	s.remember(signal.Timeframe, id, signal.CandleOpenTime)
	s.tally(signal.Timeframe, func(c *cycleCounters) { c.recorded++ })
}

func (s *Sink) seen(timeframe, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.recorded[timeframe][id]
	return ok
}

// remember adds a recorded id and drops the timeframe's ids older than the previous candle.
//
// "Current and previous" is measured from the newest candle this timeframe has recorded, so
// the set holds at most the signals of two candle periods however long the worker runs. The
// sweep evaluates the newest closed candle, and the previous one is kept so a candle that
// closes between two evaluations of its predecessor is not recorded twice.
func (s *Sink) remember(timeframe, id string, candleOpenTime int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.recorded[timeframe]
	if ids == nil {
		ids = map[string]int64{}
		s.recorded[timeframe] = ids
	}
	ids[id] = candleOpenTime

	var newest int64
	for _, open := range ids {
		if open > newest {
			newest = open
		}
	}
	cutoff := newest - indicators.Timeframe(timeframe).DurationMs()
	for known, open := range ids {
		if open < cutoff {
			delete(ids, known)
		}
	}
}

func (s *Sink) tally(timeframe string, apply func(*cycleCounters)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.counters[timeframe]
	if !ok {
		c = &cycleCounters{detected: map[string]int{}}
		s.counters[timeframe] = c
	}
	apply(c)
}

// Snapshot returns one summary per timeframe touched since the last call and resets the
// counters, in the crossover producer's timeframe order so successive lines stay comparable.
func (s *Sink) Snapshot() []CycleSummary {
	s.mu.Lock()
	counters := s.counters
	s.counters = map[string]*cycleCounters{}
	s.mu.Unlock()

	out := make([]CycleSummary, 0, len(counters))
	for _, tf := range crossover.SupportedTimeframes {
		c, ok := counters[tf]
		if !ok {
			continue
		}
		out = append(out, CycleSummary{
			Timeframe:      tf,
			Evaluated:      c.evaluated,
			Detected:       c.detected,
			Recorded:       c.recorded,
			RecordFailures: c.recordFailures,
		})
	}
	return out
}

// ReportCycle logs one summary line per timeframe touched since the last call. Numeric fields
// are JSON numbers, so a metrics scraper can aggregate them without parsing. A kind that is
// not enabled reads zero.
func (s *Sink) ReportCycle(ctx context.Context) {
	logger := logging.FromContext(ctx)
	for _, summary := range s.Snapshot() {
		logger.Info("signals.detect.cycle",
			slog.String("timeframe", summary.Timeframe),
			slog.Int("evaluated", summary.Evaluated),
			slog.Int("rvol_spike", summary.Detected[KindRVOLSpike]),
			slog.Int("donchian_breakout", summary.Detected[KindDonchianBreakout]),
			slog.Int("squeeze_breakout", summary.Detected[KindSqueezeBreakout]),
			slog.Int("recorded", summary.Recorded),
			slog.Int("record_failures", summary.RecordFailures),
		)
	}
}

// recordedCount is the size of the in-process set, for tests.
func (s *Sink) recordedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	for _, ids := range s.recorded {
		n += len(ids)
	}
	return n
}
