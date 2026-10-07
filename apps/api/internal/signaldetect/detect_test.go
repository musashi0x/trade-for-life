package signaldetect

import (
	"slices"

	"fmt"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"math"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

const hourMs = int64(3_600_000)

// flat returns n candles around price p with volume v: open p, close p, high p+1, low p-1.
// Candle i opens at i hours, so open times are distinct and ascending.
func flat(n int, p, v float64) []indicators.Candle {
	out := make([]indicators.Candle, n)
	for i := range out {
		out[i] = indicators.Candle{
			OpenTime: int64(i) * hourMs, Open: p, High: p + 1, Low: p - 1, Close: p, Volume: v,
			CloseTime: int64(i+1)*hourMs - 1,
		}
	}
	return out
}

// withLast appends one candle after the series, opening where the series ends.
func withLast(candles []indicators.Candle, open, high, low, close, volume float64) []indicators.Candle {
	i := len(candles)
	return append(candles, indicators.Candle{
		OpenTime: int64(i) * hourMs, Open: open, High: high, Low: low, Close: close, Volume: volume,
		CloseTime: int64(i+1)*hourMs - 1,
	})
}

func detail[T any](t *testing.T, s Signal, key string) T {
	t.Helper()
	v, ok := s.Details[key].(T)
	if !ok {
		t.Fatalf("details[%q] = %#v, want a %T", key, s.Details[key], *new(T))
	}
	return v
}

func TestRVOLSpike(t *testing.T) {
	// 20 baseline candles at volume 1000 and close 100: average quote volume 100,000.
	base := func() []indicators.Candle { return flat(20, 100, 1000) }

	tests := []struct {
		name      string
		candles   []indicators.Candle
		want      bool
		direction string
		rvol      float64
	}{
		{"spike on a green candle", withLast(base(), 100, 104, 99, 103, 4200), true, "UP", 4.2},
		{"spike on a red candle", withLast(base(), 100, 101, 96, 97, 4200), true, "DOWN", 4.2},
		{"below the threshold", withLast(base(), 100, 104, 99, 103, 2900), false, "", 0},
		{"exactly the threshold", withLast(base(), 100, 104, 99, 103, 3000), true, "UP", 3.0},
		{"doji", withLast(base(), 100, 104, 96, 100, 4200), false, "", 0},
		{"thin pair", withLast(flat(20, 100, 100), 100, 104, 99, 103, 500), false, "", 0},
		{"zero baseline volume", withLast(flat(20, 100, 0), 100, 104, 99, 103, 500), false, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RVOLSpike("SOLUSDT", "1h", tc.candles)
			if ok != tc.want {
				t.Fatalf("emitted = %v, want %v (%+v)", ok, tc.want, got)
			}
			if !ok {
				return
			}
			if got.Kind != KindRVOLSpike || got.Symbol != "SOLUSDT" || got.Timeframe != "1h" {
				t.Errorf("identity = %s/%s/%s", got.Kind, got.Symbol, got.Timeframe)
			}
			if got.Direction != tc.direction {
				t.Errorf("direction = %s, want %s", got.Direction, tc.direction)
			}
			if r := detail[float64](t, got, "rvol"); math.Abs(r-tc.rvol) > 1e-9 {
				t.Errorf("rvol = %v, want %v", r, tc.rvol)
			}
			if avg := detail[float64](t, got, "avgVolume"); avg != 1000 {
				t.Errorf("avgVolume = %v, want 1000", avg)
			}
			last := tc.candles[len(tc.candles)-1]
			if detail[float64](t, got, "volume") != last.Volume || got.Price != last.Close ||
				got.CandleOpenTime != last.OpenTime {
				t.Errorf("evaluated candle fields wrong: %+v", got)
			}
		})
	}
}

// The evaluated candle must not be part of its own baseline. With a 3x candle included the
// mean would be 1100 and the multiple 2.73, which would wrongly miss the signal.
func TestRVOLSpike_BaselineExcludesTheEvaluatedCandle(t *testing.T) {
	if _, ok := RVOLSpike("SOLUSDT", "1h", withLast(flat(20, 100, 1000), 100, 104, 99, 103, 3000)); !ok {
		t.Fatal("a candle at exactly 3x the prior mean did not fire")
	}
}

func TestDonchianBreakout(t *testing.T) {
	// 20 candles: high 101 and low 99 throughout, volume 1000.
	base := func() []indicators.Candle { return flat(20, 100, 1000) }

	tests := []struct {
		name      string
		candles   []indicators.Candle
		want      bool
		direction string
		level     string
		confirmed bool
	}{
		{"break of the high with volume", withLast(base(), 100, 103, 100, 102, 2000), true, "UP", "101", true},
		{"break of the low", withLast(base(), 100, 100, 96, 97, 1000), true, "DOWN", "99", false},
		{"wick through the high without a close", withLast(base(), 100, 105, 100, 100.5, 5000), false, "", "", false},
		{"close equal to the high", withLast(base(), 100, 102, 100, 101, 5000), false, "", "", false},
		{"close equal to the low", withLast(base(), 100, 100, 98, 99, 5000), false, "", "", false},
		{"break without volume", withLast(base(), 100, 103, 100, 102, 800), true, "UP", "101", false},
		{"volume exactly at the confirm line", withLast(base(), 100, 103, 100, 102, 1500), true, "UP", "101", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := DonchianBreakout("BTCUSDT", "4h", tc.candles)
			if ok != tc.want {
				t.Fatalf("emitted = %v, want %v (%+v)", ok, tc.want, got)
			}
			if !ok {
				return
			}
			if got.Kind != KindDonchianBreakout || got.Direction != tc.direction {
				t.Errorf("kind/direction = %s/%s, want %s/%s", got.Kind, got.Direction, KindDonchianBreakout, tc.direction)
			}
			if level := detail[string](t, got, "level"); level != tc.level {
				t.Errorf("level = %q, want %q", level, tc.level)
			}
			if period := detail[int](t, got, "period"); period != 20 {
				t.Errorf("period = %d, want 20", period)
			}
			if c := detail[bool](t, got, "volumeConfirmed"); c != tc.confirmed {
				t.Errorf("volumeConfirmed = %v, want %v", c, tc.confirmed)
			}
			_ = detail[float64](t, got, "rvol")
		})
	}
}

// A candle that broke the 20-candle high raises the channel for the next one. A next candle
// that closes above the breakout candle's close, but not above its high, is a continuing move
// and not a new breakout.
func TestDonchianBreakout_ContinuingMoveDoesNotRefire(t *testing.T) {
	series := withLast(flat(20, 100, 1000), 100, 104, 100, 103, 1000) // breaks 101, high 104
	if _, ok := DonchianBreakout("BTCUSDT", "1h", series); !ok {
		t.Fatal("setup: the breakout candle did not fire")
	}

	series = withLast(series, 103, 104, 103, 103.5, 1000) // closes above 103, not above 104
	if got, ok := DonchianBreakout("BTCUSDT", "1h", series); ok {
		t.Fatalf("a continuing move fired again: %+v", got)
	}

	series = withLast(series, 103.5, 106, 103.5, 105, 1000) // clears the new extreme
	if _, ok := DonchianBreakout("BTCUSDT", "1h", series); !ok {
		t.Fatal("a close above the raised channel did not fire")
	}
}

// squeezeSeries builds 140 candles ending on the candle to evaluate.
//
// Closes alternate 100 ± a. Candles 0..118 use a = 5 and candles 119..138 use a = 0.5, with
// the sign following the index parity (even is plus). The band width of a window of such
// closes is 4a / 100, so the width at index 138 (a window of only narrow closes) is 0.02 and
// every earlier width is larger: it is the narrowest of the 120 ending there, a percentile of
// 1/120. The candle at index 139 closes at the given price.
func squeezeSeries(lastClose float64) []indicators.Candle {
	candles := make([]indicators.Candle, 0, 140)
	for i := 0; i < 139; i++ {
		a := 5.0
		if i >= 119 {
			a = 0.5
		}
		c := 100 + a
		if i%2 == 1 {
			c = 100 - a
		}
		candles = append(candles, indicators.Candle{
			OpenTime: int64(i) * hourMs, Open: c, High: c + 0.1, Low: c - 0.1, Close: c, Volume: 1000,
		})
	}
	return withLast(candles, 100, math.Max(100, lastClose), math.Min(100, lastClose), lastClose, 2000)
}

func TestSqueezeBreakout(t *testing.T) {
	t.Run("break above after a squeeze", func(t *testing.T) {
		got, ok := SqueezeBreakout("ETHUSDT", "1d", squeezeSeries(103))
		if !ok {
			t.Fatal("no signal for a close above the bands after a squeeze")
		}
		if got.Kind != KindSqueezeBreakout || got.Direction != "UP" || got.Price != 103 {
			t.Errorf("signal = %+v", got)
		}

		// Hand computation. The previous candle's window is 20 narrow closes: ten at 100.5
		// and ten at 99.5, so mean 100, population std 0.5, width 4*0.5/100 = 0.02, and it
		// is the narrowest of the 120, so the percentile is 1/120.
		if w := detail[float64](t, got, "bandwidth"); math.Abs(w-0.02) > 1e-9 {
			t.Errorf("bandwidth = %v, want 0.02", w)
		}
		if p := detail[float64](t, got, "bandwidthPercentile"); math.Abs(p-1.0/120) > 1e-12 {
			t.Errorf("bandwidthPercentile = %v, want 1/120", p)
		}

		// The newest candle's window is closes 120..139: ten at 100.5 (even indices 120..138),
		// nine at 99.5 (odd 121..137) and 103. Deviations from 100 sum to 5 - 4.5 + 3 = 3.5,
		// so the mean is 100.175. Mean square deviation is (19*0.25 + 9)/20 = 0.6875, so the
		// variance is 0.6875 - 0.175^2 = 0.656875 and the upper band is mean + 2*sqrt(var).
		wantUpper := 100.175 + 2*math.Sqrt(0.656875)
		upper := detail[string](t, got, "upperBand")
		if v := mustParse(t, upper); math.Abs(v-wantUpper) > 1e-9 {
			t.Errorf("upperBand = %s, want %v", upper, wantUpper)
		}
		if _, has := got.Details["lowerBand"]; has {
			t.Error("an UP break also reported a lowerBand")
		}
		_ = detail[float64](t, got, "rvol")
	})

	t.Run("break below", func(t *testing.T) {
		got, ok := SqueezeBreakout("ETHUSDT", "1d", squeezeSeries(97))
		if !ok || got.Direction != "DOWN" {
			t.Fatalf("got %+v, %v; want a DOWN signal", got, ok)
		}
		lower := detail[string](t, got, "lowerBand")
		if v := mustParse(t, lower); v <= 97 {
			t.Errorf("lowerBand = %s, want it above the 97 close it was broken by", lower)
		}
		if _, has := got.Details["upperBand"]; has {
			t.Error("a DOWN break also reported an upperBand")
		}
	})

	t.Run("squeeze that has not resolved", func(t *testing.T) {
		if got, ok := SqueezeBreakout("ETHUSDT", "1d", squeezeSeries(100.2)); ok {
			t.Fatalf("a close inside the bands fired: %+v", got)
		}
	})

	t.Run("wide bands", func(t *testing.T) {
		// Every width equal: the previous width is at the top of its own history, a
		// percentile of 1.0, so a break is not from a squeeze.
		candles := make([]indicators.Candle, 0, 140)
		for i := 0; i < 139; i++ {
			c := 105.0
			if i%2 == 1 {
				c = 95
			}
			candles = append(candles, indicators.Candle{OpenTime: int64(i) * hourMs, Open: c, High: c, Low: c, Close: c, Volume: 1000})
		}
		candles = withLast(candles, 100, 130, 100, 130, 1000)
		if got, ok := SqueezeBreakout("ETHUSDT", "1d", candles); ok {
			t.Fatalf("a break out of wide bands fired: %+v", got)
		}
	})
}

func mustParse(t *testing.T, s string) float64 {
	t.Helper()
	var v float64
	if _, err := fmt.Sscan(s, &v); err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return v
}

func TestPercentileRank(t *testing.T) {
	widths := []float64{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1.0}
	tests := []struct {
		ref  float64
		want float64
	}{
		{0.1, 0.1}, // the narrowest scores 1/len, not zero
		{0.6, 0.6},
		{1.0, 1.0},
		{0.05, 0}, // below everything
		{0.6000001, 0.6},
	}
	for _, tc := range tests {
		if got := percentileRank(widths, tc.ref); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("percentileRank(ref=%v) = %v, want %v", tc.ref, got, tc.want)
		}
	}
}

func TestShortSeriesEmitNothing(t *testing.T) {
	tests := []struct {
		name     string
		detector Detector
		floor    int
		build    func(n int) []indicators.Candle
	}{
		{"RVOLSpike", RVOLSpike, 21, func(n int) []indicators.Candle { return spiking(n) }},
		{"DonchianBreakout", DonchianBreakout, 21, func(n int) []indicators.Candle { return breaking(n) }},
		{"SqueezeBreakout", SqueezeBreakout, 140, func(n int) []indicators.Candle {
			s := squeezeSeries(103)
			return s[len(s)-n:]
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := tc.detector("X", "1h", tc.build(tc.floor)); !ok {
				t.Fatalf("a series of exactly %d candles did not fire", tc.floor)
			}
			for _, n := range []int{0, 1, tc.floor - 1} {
				if got, ok := tc.detector("X", "1h", tc.build(max(n, 0))); ok {
					t.Errorf("a series of %d candles fired: %+v", n, got)
				}
			}
		})
	}
}

// spiking returns n candles ending on a qualifying volume spike. A short series is the tail.
func spiking(n int) []indicators.Candle {
	s := withLast(flat(40, 100, 1000), 100, 104, 99, 103, 4200)
	return s[len(s)-n:]
}

// breaking returns n candles ending on a Donchian breakout.
func breaking(n int) []indicators.Candle {
	s := withLast(flat(40, 100, 1000), 100, 103, 100, 102, 2000)
	return s[len(s)-n:]
}

func TestNonFiniteCandlesEmitNothing(t *testing.T) {
	for name, detector := range Detectors {
		t.Run(name, func(t *testing.T) {
			var series []indicators.Candle
			switch name {
			case KindSqueezeBreakout:
				series = squeezeSeries(103)
			case KindRVOLSpike:
				series = spiking(30)
			default:
				series = breaking(30)
			}
			series[len(series)-1].Close = math.NaN()
			if got, ok := detector("X", "1h", series); ok {
				t.Errorf("a NaN close fired: %+v", got)
			}
			series[len(series)-1].Close = math.Inf(1)
			if got, ok := detector("X", "1h", series); ok {
				t.Errorf("an infinite close fired: %+v", got)
			}
		})
	}
}

func TestEventID(t *testing.T) {
	a := EventID(KindRVOLSpike, "SOLUSDT", "1h", 1000)
	if a != EventID(KindRVOLSpike, "SOLUSDT", "1h", 1000) {
		t.Error("the same inputs gave different ids")
	}
	for name, other := range map[string]string{
		"candle":    EventID(KindRVOLSpike, "SOLUSDT", "1h", 2000),
		"kind":      EventID(KindDonchianBreakout, "SOLUSDT", "1h", 1000),
		"symbol":    EventID(KindRVOLSpike, "ETHUSDT", "1h", 1000),
		"timeframe": EventID(KindRVOLSpike, "SOLUSDT", "4h", 1000),
	} {
		if other == a {
			t.Errorf("a different %s gave the same id", name)
		}
	}
}

func TestEvaluatingTheSameCandleTwiceGivesTheSameID(t *testing.T) {
	series := spiking(30)
	first, ok1 := RVOLSpike("SOLUSDT", "1h", series)
	second, ok2 := RVOLSpike("SOLUSDT", "1h", series)
	if !ok1 || !ok2 || first.EventID() != second.EventID() {
		t.Fatalf("repeat evaluation changed the id: %q vs %q", first.EventID(), second.EventID())
	}

	// A second candle that also qualifies is a different signal.
	next := withLast(series, 103, 110, 102, 108, 9000)
	third, ok3 := RVOLSpike("SOLUSDT", "1h", next)
	if !ok3 || third.EventID() == first.EventID() {
		t.Fatalf("a later candle reused the id: %q", third.EventID())
	}
}

// config spells the SIGNAL_KINDS names out so it need not import the detectors. This is the
// check that the two lists name the same kinds.
func TestConfigKnowsEveryDetector(t *testing.T) {
	var detectors []string
	for kind := range Detectors {
		detectors = append(detectors, kind)
	}
	slices.Sort(detectors)
	known := slices.Sorted(slices.Values(config.KnownSignalKinds))
	if !slices.Equal(detectors, known) {
		t.Fatalf("config.KnownSignalKinds = %v, detectors = %v", known, detectors)
	}
}
