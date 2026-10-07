package scanloop

import (
	"context"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

type fanOutProbe struct {
	series  [][]indicators.Candle
	symbols []string
	reports int
}

func (r *fanOutProbe) Cross(_ context.Context, symbol string, _ indicators.Timeframe, candles []indicators.Candle) {
	r.symbols = append(r.symbols, symbol)
	r.series = append(r.series, candles)
}

// fanOutReportingProbe adds the optional cycle report.
type fanOutReportingProbe struct{ fanOutProbe }

func (r *fanOutReportingProbe) ReportCycle(context.Context) { r.reports++ }

func TestFanOutSink_BothSinksSeeTheIdenticalSeriesAndAreReported(t *testing.T) {
	a, b := &fanOutReportingProbe{}, &fanOutReportingProbe{}
	sink := NewFanOutSink(a, b)
	candles := []indicators.Candle{{OpenTime: 1}, {OpenTime: 2}}

	sink.Cross(context.Background(), "BTCUSDT", indicators.TF1h, candles)
	sink.(CrossCycleReporter).ReportCycle(context.Background())

	for name, s := range map[string]*fanOutReportingProbe{"first": a, "second": b} {
		if len(s.series) != 1 || s.symbols[0] != "BTCUSDT" || &s.series[0][0] != &candles[0] {
			t.Errorf("%s sink did not receive the identical series: %+v", name, s.series)
		}
		if s.reports != 1 {
			t.Errorf("%s sink reported %d times, want 1", name, s.reports)
		}
	}
}

func TestFanOutSink_OnlyReportsSinksThatKeepCounters(t *testing.T) {
	plain, reporting := &fanOutProbe{}, &fanOutReportingProbe{}
	sink := NewFanOutSink(plain, reporting)
	sink.(CrossCycleReporter).ReportCycle(context.Background())
	if reporting.reports != 1 {
		t.Errorf("reporting sink reported %d times, want 1", reporting.reports)
	}
}

func TestNewFanOutSink_CollapsesToTheSingleSink(t *testing.T) {
	only := &fanOutReportingProbe{}
	if got := NewFanOutSink(nil, only); got != CrossSink(only) {
		t.Errorf("one non-nil sink was wrapped: %T", got)
	}
	got := NewFanOutSink()
	got.Cross(context.Background(), "X", indicators.TF1h, nil) // a no-op sink must not panic
}
