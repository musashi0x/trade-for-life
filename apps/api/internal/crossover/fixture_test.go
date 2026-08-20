package crossover

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Vector mirrors the JSON shape in
// packages/fixtures/vectors/crossover-confirmation.json. The Go and TS
// tests both load the same file so the cross+confirm rule has the same
// numeric answer on both sides.
type Vector struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Closes      []float64 `json:"closes"`
	Expected    *struct {
		Direction             string  `json:"direction"`
		ConfirmClose          float64 `json:"confirmClose"`
		ConfirmCandleOpenTime  string  `json:"confirmCandleOpenTime"`
		CrossCandleOpenTime    string  `json:"crossCandleOpenTime"`
	} `json:"expected"`
}

// Fixture is the wrapper around the array of vectors in the JSON file.
type Fixture struct {
	Description string   `json:"description"`
	StepMs      int64    `json:"stepMs"`
	Vectors     []Vector `json:"vectors"`
}

// loadFixture reads packages/fixtures/vectors/crossover-confirmation.json
// relative to the repo root. The path is computed from the test file's
// location so the test works whether invoked from the apps/api dir or the
// repo root.
func loadFixture(t *testing.T) Fixture {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "..")
	path := filepath.Join(repoRoot, "packages", "fixtures", "vectors", "crossover-confirmation.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	var fx Fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return fx
}

// candlesFromCloses builds Candle structs from a close-price sequence using
// the stepMs from the fixture as the candle interval.
func candlesFromCloses(closes []float64, stepMs int64) []indicators.Candle {
	out := make([]indicators.Candle, len(closes))
	var t int64 = 1_700_000_000_000 // arbitrary anchor; only deltas matter
	for i, c := range closes {
		out[i] = indicators.Candle{
			OpenTime:  t,
			Open:      c,
			High:      c,
			Low:       c,
			Close:     c,
			Volume:    1,
			CloseTime: t + stepMs,
		}
		t += stepMs
	}
	return out
}

// TestFixtureParity runs every vector in the shared fixture file through
// the detector and asserts the expected outcome. The TS suite runs the
// same fixture, so the two implementations stay numerically identical.
func TestFixtureParity(t *testing.T) {
	fx := loadFixture(t)
	if len(fx.Vectors) == 0 {
		t.Fatal("fixture has no vectors")
	}

	for _, vec := range fx.Vectors {
		t.Run(vec.Name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			defer rdb.Close()
			d := New(Options{Redis: rdb})

			candles := candlesFromCloses(vec.Closes, fx.StepMs)
			if len(candles) < 2 {
				t.Fatalf("vector %q has fewer than 2 candles", vec.Name)
			}

			// First call: detector sees the cross candle as the most
			// recent. No event should fire on the cross candle itself.
			_, err := d.OnClosedCandle(context.Background(), "VECTOR", "4h", candles[:len(candles)-1])
			if err != nil {
				t.Fatalf("cross candle: %v", err)
			}

			// Second call: detector sees the confirmation candle.
			ev, err := d.OnClosedCandle(context.Background(), "VECTOR", "4h", candles)
			if err != nil {
				t.Fatalf("confirm candle: %v", err)
			}

			if vec.Expected == nil {
				if ev != nil {
					t.Fatalf("expected no event, got %+v", ev)
				}
				return
			}
			if ev == nil {
				t.Fatalf("expected event %+v, got nil", vec.Expected)
			}
			if ev.Direction != vec.Expected.Direction {
				t.Errorf("direction: want %s, got %s", vec.Expected.Direction, ev.Direction)
			}
			if ev.ConfirmClose != vec.Expected.ConfirmClose {
				t.Errorf("confirm close: want %f, got %f", vec.Expected.ConfirmClose, ev.ConfirmClose)
			}
		})
	}
}
