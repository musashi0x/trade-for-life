package crossover

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/redis/go-redis/v9"
)

// CycleSummary is the per-cycle log line for the cross+confirm
// detector. It is emitted once per scan cycle (per timeframe) with
// the counts that a SRE would want to see at a glance: how many
// symbols were evaluated, how many crosses were detected, how many
// were confirmed.
type CycleSummary struct {
	Timeframe string `json:"timeframe"`
	// SymbolsScanned counts evaluations, not distinct symbols, so it runs slightly ahead
	// of the scan cycle's own symbols_scanned: the loop also evaluates a symbol whenever a
	// candle closes on it, and those repeats reach the detector's idempotency guard and
	// return without doing anything. A number a little above the sweep's is healthy.
	SymbolsScanned   int `json:"symbols_scanned"`
	CrossesDetected  int `json:"crosses_detected"`
	CrossesConfirmed int `json:"crosses_confirmed"`
	// PublishFailures counts crosses that were confirmed but never reached the channel,
	// plus detector faults. A non-zero value means alerts were lost: pub/sub has no
	// persistence, and the detector's state has already advanced past the confirm candle.
	PublishFailures int `json:"publish_failures"`
	// RecordFailures counts confirmed crosses the Recorder failed to store, so they are
	// missing from the signals feed. Counted apart from PublishFailures: the two outputs
	// fail independently, and a non-zero value here says nothing about Telegram.
	RecordFailures int `json:"record_failures"`
}

// EmitCycleSummary writes the per-cycle summary as a single JSON log
// line. Numeric fields are JSON numbers, not stringified, so a
// metrics scraper can aggregate them without parsing.
//
// This is the integration point the spec requires: cmd/worker calls
// it after running the detector over every symbol in the timeframe.
// The detector itself is stateless across symbols; the summary is
// built up by the caller.
func EmitCycleSummary(logger *slog.Logger, summary CycleSummary) {
	if logger == nil {
		return
	}
	logger.Info("telegram.cross.cycle",
		slog.String("timeframe", summary.Timeframe),
		slog.Int("symbols_scanned", summary.SymbolsScanned),
		slog.Int("crosses_detected", summary.CrossesDetected),
		slog.Int("crosses_confirmed", summary.CrossesConfirmed),
		slog.Int("publish_failures", summary.PublishFailures),
		slog.Int("record_failures", summary.RecordFailures),
	)
}

// StateTransitionLog is the debug-level log line emitted when the
// detector reads or writes its per-(symbol, timeframe) state. The
// line is at debug level so it does not pollute prod logs; the
// LOG_LEVEL=debug flag is the switch.
type StateTransitionLog struct {
	Op        string `json:"op"` // "load" or "save"
	Symbol    string `json:"symbol"`
	Timeframe string `json:"timeframe"`
	State     *state `json:"state,omitempty"`
}

// EmitStateTransition logs a state load/save. The op tag is "load"
// on every Detector construction (via loadState) and "save" on every
// saveState call. Persisting the tag in the JSON field rather than
// the log message keeps the log line scannable for grep patterns.
func EmitStateTransition(logger *slog.Logger, op, symbol, timeframe string, st *state) {
	if logger == nil {
		return
	}
	logger.Debug("crossover.detector.state_transition",
		slog.String("op", op),
		slog.String("symbol", symbol),
		slog.String("timeframe", timeframe),
		slog.Any("state", st),
	)
}

// PublishStats is the per-cycle counter the dispatcher logs once per
// event. The metric is kept here (rather than in the dispatcher
// package) so a future metrics middleware can register it once at
// startup without the dispatcher importing observability directly.
type PublishStats struct {
	Channel         string `json:"channel"`
	EventsPublished int    `json:"events_published"`
	EventsFailed    int    `json:"events_failed"`
}

// Publish writes the event to the Redis pub/sub channel. The detector
// uses this from cmd/worker to emit the CROSSOVER_CONFIRMED event;
// the dispatcher subscribes to it.
//
// Returns the publish error so the caller can decide whether to log
// it as warn or fail the cycle. The function does not log itself
// so the caller's structured log carries the cycle context.
func Publish(ctx context.Context, rdb *redis.Client, ev *Event) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return rdb.Publish(ctx, ChannelName, b).Err()
}
