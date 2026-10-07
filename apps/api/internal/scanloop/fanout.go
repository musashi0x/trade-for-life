package scanloop

import (
	"context"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// fanOutSink forwards every series to each of its sinks, and the cycle report to each sink
// that keeps counters.
type fanOutSink struct {
	sinks []CrossSink
}

// NewFanOutSink combines sinks into one CrossSink. Each sees the identical series. Nil sinks
// are skipped, and with exactly one sink left that sink is returned as is, so the loop's
// CrossCycleReporter check still sees the sink itself.
//
// The sinks must be independent of one another: they run one after another on the sweep's
// goroutine, share no state, and a slow one delays the rest.
func NewFanOutSink(sinks ...CrossSink) CrossSink {
	kept := make([]CrossSink, 0, len(sinks))
	for _, sink := range sinks {
		if sink != nil {
			kept = append(kept, sink)
		}
	}
	switch len(kept) {
	case 0:
		return nopCrossSink{}
	case 1:
		return kept[0]
	}
	return fanOutSink{sinks: kept}
}

func (f fanOutSink) Cross(
	ctx context.Context, symbol string, timeframe indicators.Timeframe, candles []indicators.Candle,
) {
	for _, sink := range f.sinks {
		sink.Cross(ctx, symbol, timeframe, candles)
	}
}

func (f fanOutSink) ReportCycle(ctx context.Context) {
	for _, sink := range f.sinks {
		if reporter, ok := sink.(CrossCycleReporter); ok {
			reporter.ReportCycle(ctx)
		}
	}
}
