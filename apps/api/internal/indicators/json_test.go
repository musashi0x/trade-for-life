package indicators_test

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// JSON has no infinity, so encoding one fails outright — which silently dropped every
// symbol with a short series from anything that persisted or served these.
func TestAnalysisWithInfiniteDistanceEncodes(t *testing.T) {
	analysis := indicators.TimeframeAnalysis{
		Timeframe:           indicators.TF1h,
		State:               indicators.Neutral,
		EmaDistance:         math.Inf(1),
		InsufficientHistory: true,
	}

	encoded, err := json.Marshal(analysis)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(encoded, &raw); err != nil {
		t.Fatalf("unmarshal into a map: %v", err)
	}
	// Null is also what JSON.stringify produces for Infinity in the browser, so both
	// implementations put the same thing on the wire.
	if value, present := raw["emaDistance"]; !present || value != nil {
		t.Errorf("emaDistance = %#v, want null", value)
	}
}

// A round trip through storage must preserve "no measurable distance" rather than turning
// it into zero, which would read as touching.
func TestInfiniteDistanceSurvivesARoundTrip(t *testing.T) {
	original := indicators.TimeframeAnalysis{
		Timeframe:   indicators.TF1h,
		EmaDistance: math.Inf(1),
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded indicators.TimeframeAnalysis
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if !math.IsInf(decoded.EmaDistance, 1) {
		t.Errorf("emaDistance = %v after a round trip, want +Inf", decoded.EmaDistance)
	}
}

func TestFiniteDistanceIsUnchanged(t *testing.T) {
	original := indicators.TimeframeAnalysis{
		Timeframe:   indicators.TF1h,
		EmaDistance: 0.0042,
		InTouchBand: true,
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded indicators.TimeframeAnalysis
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded.EmaDistance != 0.0042 || !decoded.InTouchBand {
		t.Errorf("round trip changed the analysis: %+v", decoded)
	}
}
