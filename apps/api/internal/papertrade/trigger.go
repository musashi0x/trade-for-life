package papertrade

import "github.com/shopspring/decimal"

// Stop and trailing triggers.
//
// A stop order waits for its trigger and then works as the limit order it carries. Limits
// follow "miss rather than invent" (strict trade-through); triggers deliberately do not. For a
// protective stop, missing the trigger is the harmful error, so every trigger comparison here
// is inclusive, as Binance's is. The 1s price samples still miss wicks between samples, so a
// stop can fail to trigger where Binance's would have; that limitation is documented for users.

// StopConditionMet reports whether price meets a stop type's trigger condition:
//
//	STOP_LOSS_LIMIT   SELL: price <= stop   BUY: price >= stop
//	TAKE_PROFIT_LIMIT SELL: price >= stop   BUY: price <= stop
//
// Equality meets it. Any other type never does. It is the placement check ("would trigger
// immediately"), the stop trigger, and the activation rule of a trailing order with a stopPrice.
func StopConditionMet(t OrderType, side Side, stop, price decimal.Decimal) bool {
	switch {
	case t == TypeStopLossLimit && side == SideSell, t == TypeTakeProfitLimit && side == SideBuy:
		return price.LessThanOrEqual(stop)
	case t == TypeStopLossLimit && side == SideBuy, t == TypeTakeProfitLimit && side == SideSell:
		return price.GreaterThanOrEqual(stop)
	}
	return false
}

// StopTriggers reports whether a sample triggers a (non-trailing) stop order. Like Triggers it
// only counts samples newer, by Binance event time, than acceptedPriceTime, so a price from
// before the order existed cannot trigger it.
func StopTriggers(t OrderType, side Side, stop decimal.Decimal, acceptedPriceTime int64, s PriceSample) bool {
	if s.EventTime <= acceptedPriceTime || !s.Price.IsPositive() || !stop.IsPositive() {
		return false
	}
	return StopConditionMet(t, side, stop, s.Price)
}

// TrailingStop is a trailing order as the tracking rules see it. StopPrice is the activation
// price, zero when tracking starts with the first sample after acceptance; Delta is the
// trailing distance in basis points.
type TrailingStop struct {
	Type              OrderType
	Side              Side
	StopPrice         decimal.Decimal
	Delta             int32
	AcceptedPriceTime int64
}

// TrailingState is how far tracking has got. The zero value means tracking has not started.
// ActivatedAt is the event time of the sample that started it (Binance's trailingTime);
// Extreme is the highest price seen since then for a SELL and the lowest for a BUY, and
// ExtremeTime is the event time of the sample that set it.
type TrailingState struct {
	ActivatedAt int64
	Extreme     decimal.Decimal
	ExtremeTime int64
}

// Active reports whether tracking has started.
func (s TrailingState) Active() bool { return s.ActivatedAt > 0 && s.Extreme.IsPositive() }

// MoreExtreme reports whether a is strictly further from the market than b in the direction
// side trails: higher for a SELL, lower for a BUY. An inactive b is beaten by any active a.
func (t TrailingStop) MoreExtreme(a, b TrailingState) bool {
	switch {
	case !a.Active():
		return false
	case !b.Active():
		return true
	case t.Side == SideSell:
		return a.Extreme.GreaterThan(b.Extreme)
	default:
		return a.Extreme.LessThan(b.Extreme)
	}
}

// Track folds one sample into the tracking state and reports whether that sample triggers
// the order. The rules, from Binance's trailing-stop FAQ:
//
//   - Only samples newer than acceptance count.
//   - Without a StopPrice, the first such sample starts tracking. With one, the first sample
//     that meets the type's stop condition (StopConditionMet) starts it. Either way that sample
//     seeds the extreme with its own price, and it never triggers the order itself.
//   - A SELL tracks the highest price H and triggers when a later sample is <= H*(1-delta);
//     a BUY tracks the lowest price L and triggers when a later sample is >= L*(1+delta).
//
// A sample no newer than the current extreme is ignored, so a replayed or out-of-order sample
// can neither move the extreme back nor trigger on the price that set it.
func (t TrailingStop) Track(st TrailingState, s PriceSample) (TrailingState, bool) {
	if s.EventTime <= t.AcceptedPriceTime || !s.Price.IsPositive() {
		return st, false
	}
	if !st.Active() {
		if t.StopPrice.IsPositive() && !StopConditionMet(t.Type, t.Side, t.StopPrice, s.Price) {
			return st, false
		}
		return TrailingState{ActivatedAt: s.EventTime, Extreme: s.Price, ExtremeTime: s.EventTime}, false
	}
	if s.EventTime <= st.ExtremeTime {
		return st, false
	}
	if t.Triggers(st, s) {
		return st, true
	}
	if (t.Side == SideSell && s.Price.GreaterThan(st.Extreme)) || (t.Side == SideBuy && s.Price.LessThan(st.Extreme)) {
		st.Extreme, st.ExtremeTime = s.Price, s.EventTime
	}
	return st, false
}

// Triggers reports whether a sample triggers the order given a tracking state, without
// updating it. The store uses it to re-check a trigger the worker reported, from the extreme it
// accepted; the sample must be newer than acceptance and than the extreme, so the sample that
// set the extreme can never be the one that triggers.
func (t TrailingStop) Triggers(st TrailingState, s PriceSample) bool {
	if !st.Active() || t.Delta <= 0 || !s.Price.IsPositive() ||
		s.EventTime <= t.AcceptedPriceTime || s.EventTime <= st.ExtremeTime {
		return false
	}
	threshold := t.Threshold(st.Extreme)
	if t.Side == SideSell {
		return s.Price.LessThanOrEqual(threshold)
	}
	return s.Price.GreaterThanOrEqual(threshold)
}

// Threshold is the trigger price for a tracked extreme: H*(1-delta) for a SELL, L*(1+delta)
// for a BUY. It is exact; nothing is rounded, so an inclusive comparison against it is exact.
func (t TrailingStop) Threshold(extreme decimal.Decimal) decimal.Decimal {
	frac := decimal.New(int64(t.Delta), -4)
	one := decimal.NewFromInt(1)
	if t.Side == SideSell {
		return extreme.Mul(one.Sub(frac))
	}
	return extreme.Mul(one.Add(frac))
}
