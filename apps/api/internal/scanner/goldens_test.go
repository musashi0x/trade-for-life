package scanner_test

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
)

// The Go half of the cross-language parity check for screener-row assembly.
//
// The tests in results_test.go and their Vitest counterparts each assert against their own
// expectations, which leaves the two implementations free to drift: a different
// formingTimeframes order or a different sort tie-break would keep both suites green while
// reordering a user's screener depending on which side rendered it. These vectors are the
// same JSON the Vitest suite reads, so a divergence fails here.
//
// The vectors are generated from the TypeScript implementation and frozen. Never edit them
// to make a test here pass — see packages/fixtures/README.md.

// goldenFloat decodes a float that may arrive as a non-finite sentinel string.
//
// JSON has no infinity, and a plain float64 target would decode the JSON null that
// JSON.stringify produces into a silent 0 — which for emaDistance reads as "touching"
// rather than "unmeasurable". The generator writes the sentinel instead; this undoes it.
type goldenFloat float64

func (f *goldenFloat) UnmarshalJSON(b []byte) error {
	text := string(b)
	if strings.HasPrefix(text, `"`) {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		switch s {
		case "Infinity":
			*f = goldenFloat(math.Inf(1))
		case "-Infinity":
			*f = goldenFloat(math.Inf(-1))
		case "NaN":
			*f = goldenFloat(math.NaN())
		default:
			return fmt.Errorf("unrecognised non-finite sentinel %q", s)
		}
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = goldenFloat(v)
	return nil
}

type goldenAlignment struct {
	Direction             indicators.TrendDirection `json:"direction"`
	CandlesSinceAlignment int                       `json:"candlesSinceAlignment"`
	AlignedSinceCloseTime *int64                    `json:"alignedSinceCloseTime"`
	Saturated             bool                      `json:"saturated"`
}

// goldenAnalysis mirrors indicators.TimeframeAnalysis with the non-finite fields decodable.
// It cannot decode into the real type directly: that type's UnmarshalJSON expects the wire
// format, where a non-finite distance is null, whereas the vectors use a sentinel string.
type goldenAnalysis struct {
	Timeframe           indicators.Timeframe  `json:"timeframe"`
	State               indicators.TrendState `json:"state"`
	EmaValues           []goldenFloat         `json:"emaValues"`
	Alignment           goldenAlignment       `json:"alignment"`
	Cross               *indicators.CrossInfo `json:"cross"`
	CrossedOnLastCandle bool                  `json:"crossedOnLastCandle"`
	EmaDistance         goldenFloat           `json:"emaDistance"`
	InTouchBand         bool                  `json:"inTouchBand"`
	LastClose           goldenFloat           `json:"lastClose"`
	LastCandleOpenTime  int64                 `json:"lastCandleOpenTime"`
	InsufficientHistory bool                  `json:"insufficientHistory"`
}

func (a goldenAnalysis) toAnalysis() indicators.TimeframeAnalysis {
	emaValues := make([]float64, len(a.EmaValues))
	for i, v := range a.EmaValues {
		emaValues[i] = float64(v)
	}
	return indicators.TimeframeAnalysis{
		Timeframe: a.Timeframe,
		State:     a.State,
		EmaValues: emaValues,
		Alignment: indicators.RibbonAlignment{
			Direction:             a.Alignment.Direction,
			CandlesSinceAlignment: a.Alignment.CandlesSinceAlignment,
			AlignedSinceCloseTime: a.Alignment.AlignedSinceCloseTime,
			Saturated:             a.Alignment.Saturated,
		},
		Cross:               a.Cross,
		CrossedOnLastCandle: a.CrossedOnLastCandle,
		EmaDistance:         float64(a.EmaDistance),
		InTouchBand:         a.InTouchBand,
		LastClose:           float64(a.LastClose),
		LastCandleOpenTime:  a.LastCandleOpenTime,
		InsufficientHistory: a.InsufficientHistory,
	}
}

// goldenRowInput is one BuildScanResult call, stored as its arguments so that a change to
// the assembly cannot quietly rewrite what the sort vectors are handed.
type goldenRowInput struct {
	Info      scanner.SymbolInfo                      `json:"info"`
	Analyses  map[indicators.Timeframe]goldenAnalysis `json:"analyses"`
	UpdatedAt int64                                   `json:"updatedAt"`
	Mtf       *indicators.MtfConfirmation             `json:"mtf"`
}

func (r goldenRowInput) analyses() map[indicators.Timeframe]indicators.TimeframeAnalysis {
	out := make(map[indicators.Timeframe]indicators.TimeframeAnalysis, len(r.Analyses))
	for timeframe, a := range r.Analyses {
		out[timeframe] = a.toAnalysis()
	}
	return out
}

func (r goldenRowInput) build() scanner.ScanResult {
	return scanner.BuildScanResult(r.Info, r.analyses(), r.UpdatedAt, r.Mtf)
}

type goldenRowExpectation struct {
	FormingTimeframes             []indicators.Timeframe `json:"formingTimeframes"`
	FreshestCandlesSinceAlignment *int                   `json:"freshestCandlesSinceAlignment"`
	HasFormingTimeframe           bool                   `json:"hasFormingTimeframe"`
	AllInsufficientHistory        bool                   `json:"allInsufficientHistory"`
}

type goldenRowVector struct {
	goldenRowInput
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Expected    goldenRowExpectation `json:"expected"`
}

type goldenSortVector struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Key         scanner.SortKey  `json:"key"`
	Rows        []goldenRowInput `json:"rows"`
	Expected    []string         `json:"expected"`
}

type goldenScreenerVectors struct {
	Rows  []goldenRowVector  `json:"rows"`
	Sorts []goldenSortVector `json:"sorts"`
}

type goldenScreenerMeta struct {
	Screener struct {
		Rows  int `json:"rows"`
		Sorts int `json:"sorts"`
	} `json:"screener"`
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

func loadGolden[T any](t *testing.T, file string) T {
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

func loadScreenerVectors(t *testing.T) goldenScreenerVectors {
	t.Helper()
	vectors := loadGolden[goldenScreenerVectors](t, "screener.json")
	if len(vectors.Rows) == 0 || len(vectors.Sorts) == 0 {
		t.Fatal("no screener vectors loaded")
	}
	return vectors
}

func TestGoldenScreenerRowVectors(t *testing.T) {
	for _, vector := range loadScreenerVectors(t).Rows {
		t.Run(vector.Name, func(t *testing.T) {
			row := vector.build()

			assertTimeframes(t, row.FormingTimeframes, vector.Expected.FormingTimeframes)

			switch want := vector.Expected.FreshestCandlesSinceAlignment; {
			case row.FreshestCandlesSinceAlignment == nil && want != nil:
				t.Errorf("FreshestCandlesSinceAlignment = nil, want %d", *want)
			case row.FreshestCandlesSinceAlignment != nil && want == nil:
				t.Errorf("FreshestCandlesSinceAlignment = %d, want nil", *row.FreshestCandlesSinceAlignment)
			case want != nil && *row.FreshestCandlesSinceAlignment != *want:
				t.Errorf("FreshestCandlesSinceAlignment = %d, want %d",
					*row.FreshestCandlesSinceAlignment, *want)
			}

			if got := scanner.HasFormingTimeframe(row); got != vector.Expected.HasFormingTimeframe {
				t.Errorf("HasFormingTimeframe = %v, want %v", got, vector.Expected.HasFormingTimeframe)
			}
			got := scanner.IsAllInsufficientHistory(vector.analyses())
			if got != vector.Expected.AllInsufficientHistory {
				t.Errorf("IsAllInsufficientHistory = %v, want %v", got,
					vector.Expected.AllInsufficientHistory)
			}
		})
	}
}

func TestGoldenScreenerSortVectors(t *testing.T) {
	for _, vector := range loadScreenerVectors(t).Sorts {
		t.Run(vector.Name, func(t *testing.T) {
			rows := make([]scanner.ScanResult, len(vector.Rows))
			for i, input := range vector.Rows {
				rows[i] = input.build()
			}
			assertOrder(t, scanner.SortResults(rows, vector.Key), vector.Expected)
		})
	}
}

// A silently truncated vector file would make every screener test above pass while
// asserting nothing, so the counts recorded at generation time are checked too.
func TestGoldenScreenerCountsMatchMeta(t *testing.T) {
	meta := loadGolden[goldenScreenerMeta](t, "meta.json")
	vectors := loadScreenerVectors(t)

	if len(vectors.Rows) != meta.Screener.Rows {
		t.Errorf("screener row vectors: %d on disk, %d recorded in meta.json",
			len(vectors.Rows), meta.Screener.Rows)
	}
	if len(vectors.Sorts) != meta.Screener.Sorts {
		t.Errorf("screener sort vectors: %d on disk, %d recorded in meta.json",
			len(vectors.Sorts), meta.Screener.Sorts)
	}
}

// An insufficient-history analysis carries an EmaDistance of +Inf, which encoding/json
// refuses to marshal outright. Losing this makes an entire row unserializable, and every
// short-history symbol then disappears from whatever was persisting or serving it.
func TestGoldenInsufficientHistoryRowSurvivesTheWire(t *testing.T) {
	rows := loadScreenerVectors(t).Rows

	var vector *goldenRowVector
	for i := range rows {
		if rows[i].Expected.AllInsufficientHistory {
			vector = &rows[i]
			break
		}
	}
	if vector == nil {
		t.Fatal("no all-insufficient-history row vector; the Infinity path is untested")
	}

	for timeframe, analysis := range vector.analyses() {
		if !math.IsInf(analysis.EmaDistance, 1) {
			t.Fatalf("%s: EmaDistance = %v, want +Inf; the sentinel decoding is broken",
				timeframe, analysis.EmaDistance)
		}
	}

	encoded, err := json.Marshal(vector.build())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Null is also what JSON.stringify produces for Infinity, so both sides put the same
	// bytes on the wire.
	if !strings.Contains(string(encoded), `"emaDistance":null`) {
		t.Fatalf("encoded row does not carry a null emaDistance: %s", encoded)
	}

	var decoded scanner.ScanResult
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for timeframe, analysis := range decoded.Analyses {
		if !math.IsInf(analysis.EmaDistance, 1) {
			t.Errorf("%s: EmaDistance = %v after a round trip, want +Inf", timeframe, analysis.EmaDistance)
		}
	}
}
