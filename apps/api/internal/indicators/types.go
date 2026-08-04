// Package indicators is the canonical implementation of the EMA ribbon, trend
// classification, and multi-timeframe confirmation.
//
// A TypeScript implementation of the same algorithms lives in apps/web for optimistic
// client-side recomputation. The two are held together by the golden vectors in
// packages/fixtures: both suites assert against the same JSON, and CI fails if either
// diverges. Any intentional behaviour change goes into the fixtures first.
package indicators

import (
	"encoding/json"
	"math"
)

// Candle is one closed candlestick. Times are epoch milliseconds.
type Candle struct {
	OpenTime  int64   `json:"openTime"`
	Open      float64 `json:"open"`
	High      float64 `json:"high"`
	Low       float64 `json:"low"`
	Close     float64 `json:"close"`
	Volume    float64 `json:"volume"`
	CloseTime int64   `json:"closeTime"`
}

// TrendState is the classification of one symbol on one timeframe.
//
// FORMING_* means the ribbon became aligned recently enough to still count as forming;
// ESTABLISHED_* is the same alignment held for longer.
type TrendState string

const (
	FormingUp       TrendState = "FORMING_UP"
	FormingDown     TrendState = "FORMING_DOWN"
	EstablishedUp   TrendState = "ESTABLISHED_UP"
	EstablishedDown TrendState = "ESTABLISHED_DOWN"
	Neutral         TrendState = "NEUTRAL"
)

// TrendDirection is the direction of a trend or a crossover.
type TrendDirection string

const (
	DirectionUp   TrendDirection = "UP"
	DirectionDown TrendDirection = "DOWN"
)

// CrossInfo records where the trigger EMA last crossed the signal EMA.
//
// Crossovers do not decide the trend state — that is the whole ribbon's job — but they
// drive the watchlist crossover alert.
type CrossInfo struct {
	// Index into the candle series at which the cross completed.
	Index     int            `json:"index"`
	Direction TrendDirection `json:"direction"`
	// Closed candles between the cross and the newest closed candle.
	CandlesSinceCross int   `json:"candlesSinceCross"`
	CrossCloseTime    int64 `json:"crossCloseTime"`
}

// RibbonAlignment is the ordering of the whole ribbon on the newest closed candle, and
// how long that ordering has held. This is what defines a trend.
type RibbonAlignment struct {
	// Direction is empty when the ribbon is tangled.
	Direction TrendDirection `json:"direction"`
	// CandlesSinceAlignment is how long Direction has held continuously, minus one.
	CandlesSinceAlignment int `json:"candlesSinceAlignment"`
	// AlignedSinceCloseTime is nil when there is no alignment.
	AlignedSinceCloseTime *int64 `json:"alignedSinceCloseTime"`
	// Saturated is true when the alignment ran past the searchable window, which makes
	// CandlesSinceAlignment a lower bound rather than an exact age.
	Saturated bool `json:"saturated"`
}

// TimeframeAnalysis is the result of classifying one symbol on one timeframe.
type TimeframeAnalysis struct {
	Timeframe Timeframe  `json:"timeframe"`
	State     TrendState `json:"state"`
	// EmaValues holds the EMA of each configured period on the newest closed candle,
	// index-aligned with the periods. Empty when history was insufficient.
	EmaValues []float64       `json:"emaValues"`
	Alignment RibbonAlignment `json:"alignment"`
	// Cross is nil when the trigger pair never swaps order anywhere in the history.
	Cross               *CrossInfo `json:"cross,omitempty"`
	CrossedOnLastCandle bool       `json:"crossedOnLastCandle"`
	// EmaDistance is abs(trigger-signal)/abs(signal) on the newest closed candle. It is
	// +Inf when history was insufficient — not zero, which would read as "touching".
	EmaDistance        float64 `json:"emaDistance"`
	InTouchBand        bool    `json:"inTouchBand"`
	LastClose          float64 `json:"lastClose"`
	LastCandleOpenTime int64   `json:"lastCandleOpenTime"`
	// InsufficientHistory is true when the series was too short to classify; State is
	// then NEUTRAL.
	InsufficientHistory bool `json:"insufficientHistory"`
}

// MtfConfirmation is a symbol's multi-timeframe agreement.
type MtfConfirmation struct {
	Direction TrendDirection `json:"direction"`
	// Timeframes are the confirming timeframes, shortest interval first.
	Timeframes []Timeframe `json:"timeframes"`
	// FreshestCandlesSinceAlignment is the smallest CandlesSinceAlignment among them.
	FreshestCandlesSinceAlignment int `json:"freshestCandlesSinceAlignment"`
}

// Series is one EMA line.
//
// The TypeScript implementation represents not-yet-seeded entries as `undefined` in a
// sparse array. Go has no equivalent, and the obvious substitutes are both traps: NaN
// compares false against everything silently, and []*float64 would allocate a pointer per
// candle per period per symbol.
//
// An EMA is undefined only for a contiguous prefix — it seeds at index period-1 and is
// defined from there on — so one boundary index captures the whole notion exactly.
type Series struct {
	values       []float64
	firstDefined int
}

// NewSeries builds a Series whose values are defined from firstDefined onward.
func NewSeries(values []float64, firstDefined int) Series {
	return Series{values: values, firstDefined: firstDefined}
}

// Len is the length of the underlying series, including the undefined prefix.
func (s Series) Len() int { return len(s.values) }

// At returns the value at i and whether it is defined.
func (s Series) At(i int) (float64, bool) {
	if i < s.firstDefined || i < 0 || i >= len(s.values) {
		return 0, false
	}
	return s.values[i], true
}

// FirstDefined is the lowest index at which the series has a value.
func (s Series) FirstDefined() int { return s.firstDefined }

// IsEmpty reports whether the series carries no values at all.
func (s Series) IsEmpty() bool { return len(s.values) == 0 }

// NoAlignment is the zero alignment, returned wherever the ribbon has no readable order.
var NoAlignment = RibbonAlignment{
	Direction:             "",
	CandlesSinceAlignment: 0,
	AlignedSinceCloseTime: nil,
	Saturated:             false,
}

// infinity is the EmaDistance of an unclassifiable timeframe.
var infinity = math.Inf(1)

// jsonAnalysis mirrors TimeframeAnalysis with the non-finite field made encodable.
//
// EmaDistance is +Inf when history was insufficient, which is deliberate — zero would read
// as "touching" — but JSON has no infinity, so encoding one fails outright. That failure is
// not cosmetic: it silently drops every symbol with a short series from anything that
// persists or serves these.
type jsonAnalysis struct {
	Timeframe           Timeframe       `json:"timeframe"`
	State               TrendState      `json:"state"`
	EmaValues           []float64       `json:"emaValues"`
	Alignment           RibbonAlignment `json:"alignment"`
	Cross               *CrossInfo      `json:"cross,omitempty"`
	CrossedOnLastCandle bool            `json:"crossedOnLastCandle"`
	// Null rather than a sentinel number, and null is also what JSON.stringify produces for
	// Infinity in the browser — so both implementations put the same thing on the wire.
	EmaDistance         *float64 `json:"emaDistance"`
	InTouchBand         bool     `json:"inTouchBand"`
	LastClose           float64  `json:"lastClose"`
	LastCandleOpenTime  int64    `json:"lastCandleOpenTime"`
	InsufficientHistory bool     `json:"insufficientHistory"`
}

// MarshalJSON encodes the analysis, mapping a non-finite EMA distance to null.
func (a TimeframeAnalysis) MarshalJSON() ([]byte, error) {
	out := jsonAnalysis{
		Timeframe:           a.Timeframe,
		State:               a.State,
		EmaValues:           a.EmaValues,
		Alignment:           a.Alignment,
		Cross:               a.Cross,
		CrossedOnLastCandle: a.CrossedOnLastCandle,
		InTouchBand:         a.InTouchBand,
		LastClose:           a.LastClose,
		LastCandleOpenTime:  a.LastCandleOpenTime,
		InsufficientHistory: a.InsufficientHistory,
	}
	if !math.IsInf(a.EmaDistance, 0) && !math.IsNaN(a.EmaDistance) {
		distance := a.EmaDistance
		out.EmaDistance = &distance
	}
	return json.Marshal(out)
}

// UnmarshalJSON decodes the analysis, restoring +Inf from a null distance so a round trip
// through storage preserves "no measurable distance" rather than turning it into zero.
func (a *TimeframeAnalysis) UnmarshalJSON(data []byte) error {
	var in jsonAnalysis
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}

	*a = TimeframeAnalysis{
		Timeframe:           in.Timeframe,
		State:               in.State,
		EmaValues:           in.EmaValues,
		Alignment:           in.Alignment,
		Cross:               in.Cross,
		CrossedOnLastCandle: in.CrossedOnLastCandle,
		EmaDistance:         math.Inf(1),
		InTouchBand:         in.InTouchBand,
		LastClose:           in.LastClose,
		LastCandleOpenTime:  in.LastCandleOpenTime,
		InsufficientHistory: in.InsufficientHistory,
	}
	if in.EmaDistance != nil {
		a.EmaDistance = *in.EmaDistance
	}
	return nil
}
