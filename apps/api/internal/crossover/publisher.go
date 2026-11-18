package crossover

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// Publisher runs the detector over the series the scan loop already loaded and publishes the
// confirmed crosses to ChannelName. It is the producer half of the Telegram alert path; the
// dispatcher is the consumer.
//
// It satisfies scanloop.CrossSink, which is why Cross returns nothing: a detector fault or a
// publish failure costs an alert, never the scan cycle that found it. Both are logged and
// counted instead, and the counts reach an operator through the per-cycle summary.
type Publisher struct {
	detector *Detector
	rdb      *redis.Client
	recorder Recorder
	logger   *slog.Logger

	mu       sync.Mutex
	counters map[string]*timeframeCounters
}

// Recorder stores confirmed crosses durably, for the signals feed. It is the second output
// of the publisher beside the pub/sub channel, and the two are independent: a failure of
// either one never skips the other.
type Recorder interface {
	Record(ctx context.Context, event *Event) error
}

// timeframeCounters is one timeframe's tally for the current cycle.
type timeframeCounters struct {
	symbolsScanned   int
	crossesDetected  int
	crossesConfirmed int
	publishFailures  int
	recordFailures   int
}

// PublisherOptions configures a Publisher. Logger and Recorder are optional; with no
// Recorder, confirmed crosses go to the channel only.
type PublisherOptions struct {
	Redis    *redis.Client
	Recorder Recorder
	Logger   *slog.Logger
}

// NewPublisher builds a publisher and the detector it drives.
//
// The detector is built here rather than injected so the publisher can hook its log callback
// and tally cross detections: the detector reports a confirmed cross through its return
// value, but a cross that is merely pending has nowhere else to surface, and "detected but
// not yet confirmed" is the number that tells an operator the rule is alive.
func NewPublisher(opts PublisherOptions) *Publisher {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	p := &Publisher{
		rdb:      opts.Redis,
		recorder: opts.Recorder,
		logger:   logger,
		counters: map[string]*timeframeCounters{},
	}
	p.detector = New(Options{Redis: opts.Redis, Logger: p.onDetectorEvent, Slog: logger})
	return p
}

// Cross evaluates one (symbol, timeframe) series and publishes each confirmed cross.
//
// The scan loop hands the same closed candle over repeatedly — it sweeps on a timer and
// recomputes on every candle close — so most calls reach the detector's idempotency guard and
// return without doing anything. That is the intended shape, not waste.
//
// A cold or gapped series can yield more than one confirm (the detector walks CatchUpWindow).
// Each event is published independently; one publish failure does not skip the rest.
func (p *Publisher) Cross(
	ctx context.Context, symbol string, timeframe indicators.Timeframe, candles []indicators.Candle,
) {
	tf := string(timeframe)
	p.tally(tf, func(c *timeframeCounters) { c.symbolsScanned++ })

	events, err := p.detector.OnClosedCandle(ctx, symbol, tf, candles)
	if err != nil {
		// A cancelled context is the worker shutting down, not a fault worth an
		// operator's attention.
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		p.logger.Warn("crossover.detector.failed",
			slog.String("symbol", symbol),
			slog.String("timeframe", tf),
			slog.String("error", err.Error()),
		)
		p.tally(tf, func(c *timeframeCounters) { c.publishFailures++ })
		return
	}

	for _, event := range events {
		if event == nil {
			continue
		}
		p.publishOne(ctx, symbol, tf, event)
	}
}

func (p *Publisher) publishOne(ctx context.Context, symbol, tf string, event *Event) {
	p.tally(tf, func(c *timeframeCounters) { c.crossesConfirmed++ })

	// Recorded before publishing so the durable write never queues behind a slow Redis. The
	// result does not gate the publish: a database outage must not cost a Telegram alert.
	p.recordOne(ctx, symbol, tf, event)
	if !IsAlertTimeframe(tf) {
		return
	}

	if err := Publish(ctx, p.rdb, event); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		// The detector's state has already advanced past this confirm candle, so the
		// alert is lost rather than retried. Redis pub/sub has no persistence to retry
		// into; a durable stream is the fix and is a separate change.
		p.logger.Warn("crossover.publish.failed",
			slog.String("symbol", symbol),
			slog.String("timeframe", tf),
			slog.String("event_id", event.EventID),
			slog.String("error", err.Error()),
		)
		p.tally(tf, func(c *timeframeCounters) { c.publishFailures++ })
		return
	}

	p.logger.Debug("crossover.published",
		slog.String("symbol", symbol),
		slog.String("timeframe", tf),
		slog.String("direction", event.Direction),
		slog.String("event_id", event.EventID),
	)
}

// recordOne stores one confirmed cross when a Recorder is configured. Like a publish
// failure, a record failure is logged and counted and never retried: the detector's state
// has already advanced past the confirm candle.
func (p *Publisher) recordOne(ctx context.Context, symbol, tf string, event *Event) {
	if p.recorder == nil {
		return
	}
	if err := p.recorder.Record(ctx, event); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return
		}
		p.logger.Warn("crossover.record.failed",
			slog.String("symbol", symbol),
			slog.String("timeframe", tf),
			slog.String("event_id", event.EventID),
			slog.String("error", err.Error()),
		)
		p.tally(tf, func(c *timeframeCounters) { c.recordFailures++ })
	}
}

// Snapshot returns one summary per timeframe touched since the last call and resets the
// counters. The loop calls it once per cycle; the summaries are what EmitCycleSummary logs.
//
// Timeframes are returned in SupportedTimeframes order so the log lines of successive cycles
// stay comparable.
func (p *Publisher) Snapshot() []CycleSummary {
	p.mu.Lock()
	counters := p.counters
	p.counters = map[string]*timeframeCounters{}
	p.mu.Unlock()

	out := make([]CycleSummary, 0, len(counters))
	for _, tf := range SupportedTimeframes {
		c, ok := counters[tf]
		if !ok {
			continue
		}
		out = append(out, CycleSummary{
			Timeframe:        tf,
			SymbolsScanned:   c.symbolsScanned,
			CrossesDetected:  c.crossesDetected,
			CrossesConfirmed: c.crossesConfirmed,
			PublishFailures:  c.publishFailures,
			RecordFailures:   c.recordFailures,
		})
	}
	return out
}

// ReportCycle emits one summary line per timeframe touched since the last call and resets the
// counters. It satisfies scanloop.CrossCycleReporter, which the loop calls once at the end of
// every cycle.
//
// A timeframe nobody scanned produces no line, so a cycle that touched only 1h does not
// imply that 4h and 1d are broken.
func (p *Publisher) ReportCycle(ctx context.Context) {
	// The loop puts a cycle-scoped logger in the context, and it is the one worth using:
	// it carries the cycle id that ties these counts back to the sweep that produced them.
	// This mirrors how the loop's own per-symbol paths log.
	logger := logging.FromContext(ctx)
	for _, summary := range p.Snapshot() {
		EmitCycleSummary(logger, summary)
	}
}

// onDetectorEvent is the detector's log callback. It forwards every line to the structured
// logger at debug level and tallies the ones the cycle summary reports on.
func (p *Publisher) onDetectorEvent(msg string, args ...any) {
	if msg == "crossover.detected" {
		if tf, ok := stringArg(args, "timeframe"); ok {
			p.tally(tf, func(c *timeframeCounters) { c.crossesDetected++ })
		}
	}
	p.logger.Debug(msg, args...)
}

// stringArg reads a value out of a slog-style alternating key/value list.
func stringArg(args []any, key string) (string, bool) {
	for i := 0; i+1 < len(args); i += 2 {
		k, ok := args[i].(string)
		if !ok || k != key {
			continue
		}
		v, ok := args[i+1].(string)
		return v, ok
	}
	return "", false
}

// tally applies a counter update for one timeframe. The sweep runs symbols concurrently, so
// every read and write of the map goes through the mutex; the critical section is a few
// integer increments and never spans I/O.
func (p *Publisher) tally(timeframe string, apply func(*timeframeCounters)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.counters[timeframe]
	if !ok {
		c = &timeframeCounters{}
		p.counters[timeframe] = c
	}
	apply(c)
}
