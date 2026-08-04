package indicators_test

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// The Go half of the cross-language parity check.
//
// These vectors are the same JSON the Vitest suite asserts against. A failure here means
// the Go and TypeScript implementations are about to disagree about identical input, which
// is the one thing the two-implementation design cannot tolerate.
//
// The vectors are generated from the TypeScript implementation and frozen. Never edit them
// to make a test here pass — see packages/fixtures/README.md.

// tolerance matches the TypeScript suite. Identical arithmetic in a different order can
// differ in the last bits, and a parity check that fails on that is noise rather than
// signal.
const tolerance = 1e-8

// jsonFloat decodes a float that may arrive as a non-finite sentinel string.
//
// JSON.stringify renders Infinity and NaN as null, and a plain float64 target would then
// decode a silent 0 — an implementation returning zero where the reference returns
// infinity would pass. The generator writes them as strings instead; this undoes that.
type jsonFloat float64

func (f *jsonFloat) UnmarshalJSON(b []byte) error {
	text := string(b)
	if strings.HasPrefix(text, `"`) {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		switch s {
		case "Infinity":
			*f = jsonFloat(math.Inf(1))
		case "-Infinity":
			*f = jsonFloat(math.Inf(-1))
		case "NaN":
			*f = jsonFloat(math.NaN())
		default:
			return fmt.Errorf("unrecognised non-finite sentinel %q", s)
		}
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = jsonFloat(v)
	return nil
}

// optFloat decodes an EMA value that may be null, marking an index before the average has
// seeded.
type optFloat struct {
	Value   float64
	Defined bool
}

func (o *optFloat) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		o.Defined = false
		return nil
	}
	var f jsonFloat
	if err := f.UnmarshalJSON(b); err != nil {
		return err
	}
	o.Value, o.Defined = float64(f), true
	return nil
}

type seriesVector struct {
	Description string    `json:"description"`
	StepMs      int64     `json:"stepMs"`
	Closes      []float64 `json:"closes"`
}

type emaVector struct {
	Name             string     `json:"name"`
	Series           *string    `json:"series"`
	Closes           []float64  `json:"closes"`
	Period           int        `json:"period"`
	InsufficientData bool       `json:"insufficientData"`
	Values           []optFloat `json:"values"`
}

type trendVectorConfig struct {
	EmaPeriods        []int   `json:"emaPeriods"`
	FormationWindow   int     `json:"formationWindow"`
	TouchThreshold    float64 `json:"touchThreshold"`
	AlignmentLookback int     `json:"alignmentLookback"`
}

type expectedAlignment struct {
	Direction             indicators.TrendDirection `json:"direction"`
	CandlesSinceAlignment int                       `json:"candlesSinceAlignment"`
	AlignedSinceCloseTime *int64                    `json:"alignedSinceCloseTime"`
	Saturated             bool                      `json:"saturated"`
}

type expectedCross struct {
	Index             int                       `json:"index"`
	Direction         indicators.TrendDirection `json:"direction"`
	CandlesSinceCross int                       `json:"candlesSinceCross"`
	CrossCloseTime    int64                     `json:"crossCloseTime"`
}

type expectedAnalysis struct {
	Timeframe           indicators.Timeframe  `json:"timeframe"`
	State               indicators.TrendState `json:"state"`
	EmaValues           []jsonFloat           `json:"emaValues"`
	Alignment           expectedAlignment     `json:"alignment"`
	Cross               *expectedCross        `json:"cross"`
	CrossedOnLastCandle bool                  `json:"crossedOnLastCandle"`
	EmaDistance         jsonFloat             `json:"emaDistance"`
	InTouchBand         bool                  `json:"inTouchBand"`
	LastClose           jsonFloat             `json:"lastClose"`
	LastCandleOpenTime  int64                 `json:"lastCandleOpenTime"`
	InsufficientHistory bool                  `json:"insufficientHistory"`
}

type trendVector struct {
	Name      string               `json:"name"`
	Series    string               `json:"series"`
	Timeframe indicators.Timeframe `json:"timeframe"`
	Config    trendVectorConfig    `json:"config"`
	Expected  expectedAnalysis     `json:"expected"`
}

type crossVector struct {
	Name       string         `json:"name"`
	Series     string         `json:"series"`
	FastPeriod int            `json:"fastPeriod"`
	SlowPeriod int            `json:"slowPeriod"`
	Expected   *expectedCross `json:"expected"`
}

type mtfSettingsVector struct {
	EnabledTimeframes    []indicators.Timeframe `json:"enabledTimeframes"`
	MinAlignedTimeframes int                    `json:"minAlignedTimeframes"`
	AnchorTimeframe      indicators.Timeframe   `json:"anchorTimeframe"`
}

type expectedConfirmation struct {
	Direction                     indicators.TrendDirection `json:"direction"`
	Timeframes                    []indicators.Timeframe    `json:"timeframes"`
	FreshestCandlesSinceAlignment int                       `json:"freshestCandlesSinceAlignment"`
}

type mtfVector struct {
	Name     string                                    `json:"name"`
	Analyses map[indicators.Timeframe]expectedAnalysis `json:"analyses"`
	Settings mtfSettingsVector                         `json:"settings"`
	Expected *expectedConfirmation                     `json:"expected"`
}

type vectorsMeta struct {
	GeneratedFrom string `json:"generatedFrom"`
	Counts        struct {
		Series int `json:"series"`
		Ema    int `json:"ema"`
		Trend  int `json:"trend"`
		Cross  int `json:"cross"`
		Mtf    int `json:"mtf"`
	} `json:"counts"`
}

// vectorsDir walks up from the working directory to find the shared fixtures, so this test
// does not depend on how deep the package sits.
func vectorsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		candidate := filepath.Join(dir, "packages", "fixtures", "vectors")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate packages/fixtures/vectors above the working directory")
		}
		dir = parent
	}
}

func load[T any](t *testing.T, file string) T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(vectorsDir(t), file))
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	return out
}

func loadSeries(t *testing.T) map[string]seriesVector {
	return load[map[string]seriesVector](t, "series.json")
}

// makeCandles is the canonical closes-to-candles expansion, matching `makeCandles` in
// packages/fixtures. A difference here would surface as an unexplained trend mismatch.
func makeCandles(closes []float64, stepMs int64) []indicators.Candle {
	candles := make([]indicators.Candle, len(closes))
	for i, close := range closes {
		openTime := int64(i) * stepMs
		open := close
		if i > 0 {
			open = closes[i-1]
		}
		candles[i] = indicators.Candle{
			OpenTime:  openTime,
			Open:      open,
			High:      math.Max(open, close) * 1.001,
			Low:       math.Min(open, close) * 0.999,
			Close:     close,
			Volume:    1000,
			CloseTime: openTime + stepMs - 1,
		}
	}
	return candles
}

func closeEnough(got, want float64) bool {
	if math.IsInf(want, 0) || math.IsInf(got, 0) {
		return math.IsInf(got, 1) == math.IsInf(want, 1) && math.IsInf(got, -1) == math.IsInf(want, -1)
	}
	if math.IsNaN(want) || math.IsNaN(got) {
		return math.IsNaN(got) && math.IsNaN(want)
	}
	return math.Abs(got-want) <= tolerance
}

func TestGoldenEmaVectors(t *testing.T) {
	series := loadSeries(t)
	vectors := load[[]emaVector](t, "ema.json")
	if len(vectors) == 0 {
		t.Fatal("no ema vectors loaded")
	}

	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			closes := vector.Closes
			if vector.Series != nil {
				source, ok := series[*vector.Series]
				if !ok {
					t.Fatalf("unknown series %q", *vector.Series)
				}
				closes = source.Closes
			}

			result, err := indicators.Ema(closes, vector.Period)
			if err != nil {
				t.Fatalf("Ema: %v", err)
			}

			if result.InsufficientData != vector.InsufficientData {
				t.Fatalf("InsufficientData = %v, want %v", result.InsufficientData, vector.InsufficientData)
			}
			if result.Values.Len() != len(vector.Values) {
				t.Fatalf("length = %d, want %d", result.Values.Len(), len(vector.Values))
			}

			for i, want := range vector.Values {
				got, defined := result.Values.At(i)
				if want.Defined != defined {
					t.Fatalf("index %d: defined = %v, want %v", i, defined, want.Defined)
				}
				if defined && !closeEnough(got, want.Value) {
					t.Fatalf("index %d: %.17g, want %.17g", i, got, want.Value)
				}
			}
		})
	}
}

func TestGoldenTrendVectors(t *testing.T) {
	series := loadSeries(t)
	vectors := load[[]trendVector](t, "trend.json")
	if len(vectors) == 0 {
		t.Fatal("no trend vectors loaded")
	}

	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			source, ok := series[vector.Series]
			if !ok {
				t.Fatalf("unknown series %q", vector.Series)
			}

			got, err := indicators.ClassifyTrend(
				makeCandles(source.Closes, source.StepMs),
				vector.Timeframe,
				indicators.TrendConfig{
					EmaPeriods:        vector.Config.EmaPeriods,
					FormationWindow:   vector.Config.FormationWindow,
					TouchThreshold:    vector.Config.TouchThreshold,
					AlignmentLookback: vector.Config.AlignmentLookback,
				},
			)
			if err != nil {
				t.Fatalf("ClassifyTrend: %v", err)
			}
			want := vector.Expected

			if got.State != want.State {
				t.Errorf("State = %q, want %q", got.State, want.State)
			}
			if got.Timeframe != want.Timeframe {
				t.Errorf("Timeframe = %q, want %q", got.Timeframe, want.Timeframe)
			}
			if got.InsufficientHistory != want.InsufficientHistory {
				t.Errorf("InsufficientHistory = %v, want %v", got.InsufficientHistory, want.InsufficientHistory)
			}
			if got.CrossedOnLastCandle != want.CrossedOnLastCandle {
				t.Errorf("CrossedOnLastCandle = %v, want %v", got.CrossedOnLastCandle, want.CrossedOnLastCandle)
			}
			if got.InTouchBand != want.InTouchBand {
				t.Errorf("InTouchBand = %v, want %v", got.InTouchBand, want.InTouchBand)
			}
			if got.LastCandleOpenTime != want.LastCandleOpenTime {
				t.Errorf("LastCandleOpenTime = %d, want %d", got.LastCandleOpenTime, want.LastCandleOpenTime)
			}
			if !closeEnough(got.LastClose, float64(want.LastClose)) {
				t.Errorf("LastClose = %.17g, want %.17g", got.LastClose, float64(want.LastClose))
			}
			// The Infinity path is the one a naive JSON round-trip turns into a silent 0.
			if !closeEnough(got.EmaDistance, float64(want.EmaDistance)) {
				t.Errorf("EmaDistance = %.17g, want %.17g", got.EmaDistance, float64(want.EmaDistance))
			}

			// Alignment fields are where a subtle change drifts without altering the state.
			if got.Alignment.Direction != want.Alignment.Direction {
				t.Errorf("Alignment.Direction = %q, want %q", got.Alignment.Direction, want.Alignment.Direction)
			}
			if got.Alignment.CandlesSinceAlignment != want.Alignment.CandlesSinceAlignment {
				t.Errorf("Alignment.CandlesSinceAlignment = %d, want %d",
					got.Alignment.CandlesSinceAlignment, want.Alignment.CandlesSinceAlignment)
			}
			if got.Alignment.Saturated != want.Alignment.Saturated {
				t.Errorf("Alignment.Saturated = %v, want %v", got.Alignment.Saturated, want.Alignment.Saturated)
			}
			switch {
			case got.Alignment.AlignedSinceCloseTime == nil && want.Alignment.AlignedSinceCloseTime != nil:
				t.Errorf("Alignment.AlignedSinceCloseTime = nil, want %d", *want.Alignment.AlignedSinceCloseTime)
			case got.Alignment.AlignedSinceCloseTime != nil && want.Alignment.AlignedSinceCloseTime == nil:
				t.Errorf("Alignment.AlignedSinceCloseTime = %d, want nil", *got.Alignment.AlignedSinceCloseTime)
			case got.Alignment.AlignedSinceCloseTime != nil &&
				*got.Alignment.AlignedSinceCloseTime != *want.Alignment.AlignedSinceCloseTime:
				t.Errorf("Alignment.AlignedSinceCloseTime = %d, want %d",
					*got.Alignment.AlignedSinceCloseTime, *want.Alignment.AlignedSinceCloseTime)
			}

			assertCross(t, got.Cross, want.Cross)

			if len(got.EmaValues) != len(want.EmaValues) {
				t.Fatalf("EmaValues length = %d, want %d", len(got.EmaValues), len(want.EmaValues))
			}
			for i, wantValue := range want.EmaValues {
				if !closeEnough(got.EmaValues[i], float64(wantValue)) {
					t.Errorf("EmaValues[%d] = %.17g, want %.17g", i, got.EmaValues[i], float64(wantValue))
				}
			}
		})
	}
}

func assertCross(t *testing.T, got *indicators.CrossInfo, want *expectedCross) {
	t.Helper()
	switch {
	case got == nil && want == nil:
		return
	case got == nil:
		t.Fatalf("Cross = nil, want %+v", *want)
	case want == nil:
		t.Fatalf("Cross = %+v, want nil", *got)
	}
	if got.Index != want.Index {
		t.Errorf("Cross.Index = %d, want %d", got.Index, want.Index)
	}
	if got.Direction != want.Direction {
		t.Errorf("Cross.Direction = %q, want %q", got.Direction, want.Direction)
	}
	if got.CandlesSinceCross != want.CandlesSinceCross {
		t.Errorf("Cross.CandlesSinceCross = %d, want %d", got.CandlesSinceCross, want.CandlesSinceCross)
	}
	if got.CrossCloseTime != want.CrossCloseTime {
		t.Errorf("Cross.CrossCloseTime = %d, want %d", got.CrossCloseTime, want.CrossCloseTime)
	}
}

func TestGoldenCrossVectors(t *testing.T) {
	series := loadSeries(t)
	vectors := load[[]crossVector](t, "cross.json")
	if len(vectors) == 0 {
		t.Fatal("no cross vectors loaded")
	}

	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			source, ok := series[vector.Series]
			if !ok {
				t.Fatalf("unknown series %q", vector.Series)
			}

			fast, err := indicators.Ema(source.Closes, vector.FastPeriod)
			if err != nil {
				t.Fatalf("Ema(fast): %v", err)
			}
			slow, err := indicators.Ema(source.Closes, vector.SlowPeriod)
			if err != nil {
				t.Fatalf("Ema(slow): %v", err)
			}

			got := indicators.FindLastCross(fast.Values, slow.Values,
				makeCandles(source.Closes, source.StepMs))
			assertCross(t, got, vector.Expected)
		})
	}
}

func TestGoldenMtfVectors(t *testing.T) {
	vectors := load[[]mtfVector](t, "mtf.json")
	if len(vectors) == 0 {
		t.Fatal("no mtf vectors loaded")
	}

	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			analyses := make(map[indicators.Timeframe]indicators.TimeframeAnalysis, len(vector.Analyses))
			for timeframe, a := range vector.Analyses {
				emaValues := make([]float64, len(a.EmaValues))
				for i, v := range a.EmaValues {
					emaValues[i] = float64(v)
				}
				analyses[timeframe] = indicators.TimeframeAnalysis{
					Timeframe: a.Timeframe,
					State:     a.State,
					EmaValues: emaValues,
					Alignment: indicators.RibbonAlignment{
						Direction:             a.Alignment.Direction,
						CandlesSinceAlignment: a.Alignment.CandlesSinceAlignment,
						AlignedSinceCloseTime: a.Alignment.AlignedSinceCloseTime,
						Saturated:             a.Alignment.Saturated,
					},
					CrossedOnLastCandle: a.CrossedOnLastCandle,
					EmaDistance:         float64(a.EmaDistance),
					InTouchBand:         a.InTouchBand,
					LastClose:           float64(a.LastClose),
					LastCandleOpenTime:  a.LastCandleOpenTime,
					InsufficientHistory: a.InsufficientHistory,
				}
			}

			got := indicators.EvaluateMtf(analyses, indicators.MtfSettings{
				EnabledTimeframes:    vector.Settings.EnabledTimeframes,
				MinAlignedTimeframes: vector.Settings.MinAlignedTimeframes,
				AnchorTimeframe:      vector.Settings.AnchorTimeframe,
			})

			want := vector.Expected
			switch {
			case got == nil && want == nil:
				return
			case got == nil:
				t.Fatalf("EvaluateMtf = nil, want %+v", *want)
			case want == nil:
				t.Fatalf("EvaluateMtf = %+v, want nil", *got)
			}

			if got.Direction != want.Direction {
				t.Errorf("Direction = %q, want %q", got.Direction, want.Direction)
			}
			if got.FreshestCandlesSinceAlignment != want.FreshestCandlesSinceAlignment {
				t.Errorf("FreshestCandlesSinceAlignment = %d, want %d",
					got.FreshestCandlesSinceAlignment, want.FreshestCandlesSinceAlignment)
			}
			if len(got.Timeframes) != len(want.Timeframes) {
				t.Fatalf("Timeframes = %v, want %v", got.Timeframes, want.Timeframes)
			}
			for i := range want.Timeframes {
				if got.Timeframes[i] != want.Timeframes[i] {
					t.Fatalf("Timeframes = %v, want %v", got.Timeframes, want.Timeframes)
				}
			}
		})
	}
}

// A silently truncated vector file would make every other test in this file pass while
// asserting nothing, so the counts recorded at generation time are checked too.
func TestGoldenVectorCountsMatchMeta(t *testing.T) {
	meta := load[vectorsMeta](t, "meta.json")

	got := map[string]int{
		"series": len(load[map[string]seriesVector](t, "series.json")),
		"ema":    len(load[[]emaVector](t, "ema.json")),
		"trend":  len(load[[]trendVector](t, "trend.json")),
		"cross":  len(load[[]crossVector](t, "cross.json")),
		"mtf":    len(load[[]mtfVector](t, "mtf.json")),
	}
	want := map[string]int{
		"series": meta.Counts.Series,
		"ema":    meta.Counts.Ema,
		"trend":  meta.Counts.Trend,
		"cross":  meta.Counts.Cross,
		"mtf":    meta.Counts.Mtf,
	}

	for kind, wantCount := range want {
		if got[kind] != wantCount {
			t.Errorf("%s vectors: %d on disk, %d recorded in meta.json", kind, got[kind], wantCount)
		}
	}
}
