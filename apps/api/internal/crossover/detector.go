// Package crossover watches the (EMA7, EMA25) pair for a confirmed cross and
// emits one CROSSOVER_CONFIRMED event per cross.
//
// The detector runs inside cmd/worker, in the same per-timeframe scan cycle
// that already produces the EMA series. It is intentionally tiny: the EMA
// values are computed here from the candle series, the detector keeps one
// bit of state per (symbol, timeframe) pair in Redis, and the event payload
// it returns is the exact shape the dispatcher consumes.
//
// The cross+confirm rule is described in detail in
// openspec/changes/telegram-alerts-ema-ribbon/specs/crossover-confirmation/spec.md.
// The short version: a cross detected on candle C-1 is held in state and
// confirmed on the next closed candle C, where the close of C must be on the
// correct side of EMA7. A cross that appears for the first time on the most
// recent closed candle does not fire (single-candle fakeout filter).
package crossover

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// ChannelName is the Redis pub/sub channel the detector publishes to. The
// dispatcher subscribes to it; a future in-app card consumer could subscribe
// the same way.
const ChannelName = "tfl.alerts.cross"

// SupportedTimeframes is the set of timeframes the detector emits for. Other
// timeframes' EMAs are still produced by the scan cycle for classification
// but do not produce crossover events.
var SupportedTimeframes = []string{"1h", "4h", "1d"}

// Direction is the cross direction, also the direction string the dispatcher
// logs in the Telegram message.
type Direction string

const (
	DirUp   Direction = "UP"
	DirDown Direction = "DOWN"
)

// Event is the CROSSOVER_CONFIRMED payload. Field names are JSON tags so the
// dispatcher can publish with json.Marshal without an extra struct.
//
// EventID is the idempotency key the dispatcher's per-user SETNX uses. It is
// sha256(symbol + ":" + timeframe + ":" + confirmOpenTime) so two distinct
// confirm candles for the same symbol/timeframe produce two distinct IDs.
type Event struct {
	EventID               string  `json:"eventId"`
	Symbol                string  `json:"symbol"`
	Timeframe             string  `json:"timeframe"`
	Direction             string  `json:"direction"`
	ConfirmClose          float64 `json:"confirmClose"`
	ConfirmCandleOpenTime string  `json:"confirmCandleOpenTime"`
	CrossCandleOpenTime   string  `json:"crossCandleOpenTime"`
	Ema7AtConfirm         float64 `json:"ema7AtConfirm"`
	Ema25AtConfirm        float64 `json:"ema25AtConfirm"`
	DetectedAt            string  `json:"detectedAt"`
}

// state is the per-(symbol, timeframe) detector state persisted in Redis.
// It holds the most recent cross so the next closed candle can confirm it.
type state struct {
	LastSign              int    `json:"lastSign"`
	LastCrossDirection    string `json:"lastCrossDirection"`
	LastCrossCandleOpen   int64  `json:"lastCrossCandleOpen"`
	LastConfirmCandleOpen int64  `json:"lastConfirmCandleOpen"`
	// LastEvaluatedCandleOpen is the open time of the most recent candle
	// this pair was evaluated against. It makes evaluation idempotent per
	// candle, which the scan loop needs: it evaluates a symbol on a timer
	// and again whenever any candle closes on it, so the same closed candle
	// reaches the detector many times.
	//
	// State written before this field existed unmarshals with zero, which
	// reads as "never evaluated" and lets the next evaluation proceed.
	LastEvaluatedCandleOpen int64 `json:"lastEvaluatedCandleOpen"`
}

// Detector is the per-timeframe cross+confirm detector. It is stateless
// beyond what is in Redis; a worker restart rehydrates by reading the state
// keys for every (symbol, timeframe) it will evaluate.
type Detector struct {
	redis *redis.Client
	now   func() time.Time
	logf  func(msg string, args ...any)
	slog  *slog.Logger
}

// Options configures a Detector. Logger, Slog and Now are optional.
//
// Logger is the lightweight callback the publisher hooks to tally detections. Slog, when
// set, additionally receives the state-transition lines at debug level.
type Options struct {
	Redis  *redis.Client
	Now    func() time.Time
	Logger func(msg string, args ...any)
	Slog   *slog.Logger
}

// New builds a detector.
func New(opts Options) *Detector {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logf := opts.Logger
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Detector{redis: opts.Redis, now: now, logf: logf, slog: opts.Slog}
}

// IsSupportedTimeframe reports whether the detector will emit events for the
// given timeframe. Exposed for the scan loop's filter.
func IsSupportedTimeframe(tf string) bool {
	for _, s := range SupportedTimeframes {
		if s == tf {
			return true
		}
	}
	return false
}

// OnClosedCandle evaluates the cross+confirm rule for one (symbol, timeframe)
// pair on the most recent closed candle. It returns a non-nil event when a
// cross was just confirmed on this candle, nil otherwise.
//
// The series must end with the most recently closed candle; older history is
// consulted only to detect the sign-change on C-1.
//
// The detector persists state under tfl:cross:state:<symbol>:<timeframe> on
// every transition so a worker restart rehydrates with the same in-flight
// cross visible.
func (d *Detector) OnClosedCandle(ctx context.Context, symbol, timeframe string, candles []indicators.Candle) (*Event, error) {
	if !IsSupportedTimeframe(timeframe) {
		return nil, nil
	}
	if len(candles) < 2 {
		return nil, nil
	}

	n := len(candles)
	last := candles[n-1]
	prev := candles[n-2]

	st, err := d.loadState(ctx, symbol, timeframe)
	if err != nil {
		return nil, err
	}

	// Idempotency guard. The caller is free to hand the same closed candle
	// over as often as it likes; only the first evaluation of a candle
	// moves the state machine. Without it, the second evaluation of a
	// candle holding a pending cross would fall into the confirm branch
	// below and confirm the cross on the cross candle itself — exactly
	// what the confirmation rule exists to prevent.
	//
	// The comparison is <= rather than == so an older series (a cache read
	// that returns a shorter window than the previous call) is dropped too:
	// the newer evaluation already happened.
	if st != nil && last.OpenTime <= st.LastEvaluatedCandleOpen {
		return nil, nil
	}

	// The EMA pass is deliberately after the guard: the repeat path is the
	// common one and it should cost a Redis read and nothing else.
	series, err := computeEMASeries(candles)
	if err != nil {
		return nil, err
	}
	curSign := sign(series.ema7[n-1] - series.ema25[n-1])
	prevSign := sign(series.ema7[n-2] - series.ema25[n-2])

	// Case 1: a cross exists from the previous step and we are on the next
	// closed candle. Confirm if the close of the latest candle is on the
	// correct side of EMA7.
	//
	// The open-time comparison is the second half of the fakeout filter and
	// is deliberately independent of the guard above: state persisted before
	// LastEvaluatedCandleOpen existed carries a zero marker, so the guard
	// waves it through, and only this check keeps a pending cross from
	// confirming against its own candle.
	if st != nil && st.LastCrossDirection != "" && st.LastConfirmCandleOpen == 0 &&
		last.OpenTime > st.LastCrossCandleOpen {
		confirmDir := Direction(st.LastCrossDirection)
		ema7Now := series.ema7[n-1]
		ema25Now := series.ema25[n-1]
		confirmed := false
		switch confirmDir {
		case DirUp:
			confirmed = curSign == 1 && last.Close > ema7Now
		case DirDown:
			confirmed = curSign == -1 && last.Close < ema7Now
		}
		if confirmed {
			ev := buildEvent(symbol, timeframe, confirmDir, last, prev, ema7Now, ema25Now, d.now())
			st.LastConfirmCandleOpen = last.OpenTime
			if err := d.saveEvaluated(ctx, symbol, timeframe, st, last.OpenTime); err != nil {
				return nil, err
			}
			d.logf("crossover.confirmed", "symbol", symbol, "timeframe", timeframe, "direction", string(confirmDir), "event_id", ev.EventID)
			return ev, nil
		}
		// Did not confirm: drop the pending cross and reset.
		st.LastCrossDirection = ""
		st.LastCrossCandleOpen = 0
		st.LastSign = curSign
		if err := d.saveEvaluated(ctx, symbol, timeframe, st, last.OpenTime); err != nil {
			return nil, err
		}
		return nil, nil
	}

	// Case 2: no pending cross. Check for a fresh sign change on this
	// candle. The single-candle-fakeout filter is the prevSign check: a
	// cross must have a prior divergent sign. If prevSign == 0 (the EMAs
	// were equal on C-1) or curSign == 0 (they are equal on C) the rule
	// does not fire.
	if curSign != 0 && prevSign != 0 && curSign != prevSign {
		newState := &state{
			LastSign:              curSign,
			LastCrossDirection:    signToDirection(curSign),
			LastCrossCandleOpen:   last.OpenTime,
			LastConfirmCandleOpen: 0,
		}
		if err := d.saveEvaluated(ctx, symbol, timeframe, newState, last.OpenTime); err != nil {
			return nil, err
		}
		d.logf("crossover.detected", "symbol", symbol, "timeframe", timeframe, "direction", newState.LastCrossDirection)
		return nil, nil
	}

	// No cross and no confirmation: update the running sign.
	if st == nil {
		st = &state{}
	}
	st.LastSign = curSign
	if err := d.saveEvaluated(ctx, symbol, timeframe, st, last.OpenTime); err != nil {
		return nil, err
	}
	return nil, nil
}

// buildEvent constructs the event payload from the cross+confirm context.
// EventID is sha256(symbol + ":" + timeframe + ":" + confirmOpenTime).
func buildEvent(symbol, timeframe string, dir Direction, last, prev indicators.Candle, ema7, ema25 float64, now time.Time) *Event {
	return &Event{
		EventID:               EventID(symbol, timeframe, last.OpenTime),
		Symbol:                symbol,
		Timeframe:             timeframe,
		Direction:             string(dir),
		ConfirmClose:          last.Close,
		ConfirmCandleOpenTime: millisToISO(last.OpenTime),
		CrossCandleOpenTime:   millisToISO(prev.OpenTime),
		Ema7AtConfirm:         ema7,
		Ema25AtConfirm:        ema25,
		DetectedAt:            now.UTC().Format(time.RFC3339Nano),
	}
}

// EventID is the public form of the idempotency key.
func EventID(symbol, timeframe string, confirmOpenMillis int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%s", symbol, timeframe, strconv.FormatInt(confirmOpenMillis, 10))))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// millisToISO formats an epoch-millisecond value as RFC 3339 with seconds
// resolution, the resolution the spec asks for.
func millisToISO(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// stateKey returns the Redis key for a (symbol, timeframe) state row.
func stateKey(symbol, timeframe string) string {
	return "tfl:cross:state:" + symbol + ":" + timeframe
}

func (d *Detector) loadState(ctx context.Context, symbol, timeframe string) (*state, error) {
	raw, err := d.redis.Get(ctx, stateKey(symbol, timeframe)).Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// saveEvaluated stamps the evaluated-candle marker and persists the state.
// Every path out of OnClosedCandle that writes state goes through it, so a
// new branch cannot forget the marker and silently reopen the double-confirm
// hole the guard closes.
func (d *Detector) saveEvaluated(ctx context.Context, symbol, timeframe string, st *state, evaluatedOpen int64) error {
	st.LastEvaluatedCandleOpen = evaluatedOpen
	return d.saveState(ctx, symbol, timeframe, st)
}

func (d *Detector) saveState(ctx context.Context, symbol, timeframe string, st *state) error {
	// Only writes are logged, not reads. A load happens for every symbol on every
	// timeframe of every cycle and would be pure volume; a save marks an actual move of
	// the state machine, which is the thing worth being able to replay.
	EmitStateTransition(d.slog, "save", symbol, timeframe, st)

	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// 30-day TTL: a worker that has not run for 30 days starts fresh,
	// which is the right behaviour since every cross in that window is too
	// old to be confirmed anyway.
	return d.redis.Set(ctx, stateKey(symbol, timeframe), b, 30*24*time.Hour).Err()
}

// emaSeries is the EMA7 and EMA25 values across the whole candle history.
type emaSeries struct {
	ema7  []float64
	ema25 []float64
}

// computeEMASeries returns index-aligned EMA7 and EMA25 series. Values
// before the EMA is seeded are left as zero; the detector only reads the
// last two entries, so the prefix does not matter.
func computeEMASeries(candles []indicators.Candle) (*emaSeries, error) {
	closes := make([]float64, len(candles))
	for i, c := range candles {
		closes[i] = c.Close
	}
	ema7Res, err := indicators.Ema(closes, 7)
	if err != nil {
		return nil, err
	}
	ema25Res, err := indicators.Ema(closes, 25)
	if err != nil {
		return nil, err
	}
	ema7 := make([]float64, len(candles))
	ema25 := make([]float64, len(candles))
	if !ema7Res.InsufficientData && !ema7Res.Values.IsEmpty() {
		first := ema7Res.Values.FirstDefined()
		for i := first; i < len(candles); i++ {
			v, _ := ema7Res.Values.At(i)
			ema7[i] = v
		}
	}
	if !ema25Res.InsufficientData && !ema25Res.Values.IsEmpty() {
		first := ema25Res.Values.FirstDefined()
		for i := first; i < len(candles); i++ {
			v, _ := ema25Res.Values.At(i)
			ema25[i] = v
		}
	}
	return &emaSeries{ema7: ema7, ema25: ema25}, nil
}

func sign(x float64) int {
	switch {
	case x > 0:
		return 1
	case x < 0:
		return -1
	default:
		return 0
	}
}

func signToDirection(s int) string {
	if s > 0 {
		return string(DirUp)
	}
	return string(DirDown)
}
