package indicators

// MinCandlesForAnalysis is the floor below which a symbol/timeframe is treated as having
// insufficient history.
const MinCandlesForAnalysis = 250

// EmaSettlingMargin is the candles required beyond the longest EMA period before a
// classification is trusted.
//
// A freshly seeded EMA still carries its SMA seed, and reading alignment off it would
// report a spurious formation on the first candle where the line becomes defined.
const EmaSettlingMargin = 50

// RequiredCandles is how many closed candles a symbol/timeframe needs before it can be
// classified.
func RequiredCandles(periods []int) int {
	longest := 0
	for _, p := range periods {
		if p > longest {
			longest = p
		}
	}
	if required := longest + EmaSettlingMargin; required > MinCandlesForAnalysis {
		return required
	}
	return MinCandlesForAnalysis
}
