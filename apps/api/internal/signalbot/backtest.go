package signalbot

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// A backtest replays stored crossovers through the bot's rules on 15-minute mark-price
// candles. The candles come in fixed pages aligned to the epoch, so a page is the same for
// every run and can be cached.
const (
	BacktestInterval    = "15m"
	BacktestCandleMs    = int64(15 * 60 * 1000)
	BacktestPageCandles = 499
	BacktestPageMs      = BacktestPageCandles * BacktestCandleMs
)

// Close kinds of a backtest trade.
const (
	CloseStopLoss   = "STOP_LOSS"
	CloseTakeProfit = "TAKE_PROFIT"
	CloseReversal   = "REVERSAL"
	// CloseSignal is a position closed by an opposite signal that opened nothing in its place.
	CloseSignal = "SIGNAL_CLOSE"
	CloseOpen   = "OPEN"
)

// maxBacktestTrades bounds the trade list; the summary covers every trade.
const maxBacktestTrades = 1000

// ErrBacktestBudget is a run that needs more uncached candles than one run may fetch.
var ErrBacktestBudget = errors.New("backtest needs more upstream candles than one run may fetch")

// BacktestPage is the page holding the candle that opens at ms.
func BacktestPage(ms int64) int64 { return ms / BacktestPageMs }

// MarkCandles serves one page of a symbol's closed 15-minute mark-price candles, oldest first.
type MarkCandles interface {
	Page(ctx context.Context, symbol string, page int64) ([]indicators.Candle, error)
}

// RuleSource returns a symbol's current futures rules; false when it is not listed.
type RuleSource interface {
	SymbolRules(ctx context.Context, symbol string) (store.FuturesSymbolRules, bool, error)
}

// BacktestInput is one backtest. Signals must be one timeframe's crossovers, ordered by
// confirmation candle and then seq. Every candle opening before Until counts.
type BacktestInput struct {
	Config          Config
	StartingBalance decimal.Decimal
	Fees            paperfutures.FeeSchedule
	Until           time.Time
	Signals         []store.MarketSignal
	Rules           RuleSource
	Candles         MarkCandles
}

// BacktestTrade is one simulated position. A trade still open at the end has CloseKind OPEN,
// no ExitTime, and is marked at the last candle's close.
type BacktestTrade struct {
	Symbol     string
	Direction  string
	Leverage   int
	Quantity   decimal.Decimal
	EntryTime  time.Time
	EntryPrice decimal.Decimal
	ExitTime   *time.Time
	ExitPrice  decimal.Decimal
	CloseKind  string
	Fees       decimal.Decimal
	NetPnL     decimal.Decimal
}

// BacktestSummary totals a run. Trades, wins, losses and win rate count closed trades only;
// open ones are in OpenPositions, UnrealizedPnL and EndingEquity.
type BacktestSummary struct {
	Signals       int
	Trades        int
	Wins          int
	Losses        int
	WinRate       decimal.Decimal
	NetPnL        decimal.Decimal
	Fees          decimal.Decimal
	GrossProfit   decimal.Decimal
	GrossLoss     decimal.Decimal
	MaxDrawdown   decimal.Decimal
	ReturnPct     decimal.Decimal
	EndingEquity  decimal.Decimal
	OpenPositions int
	UnrealizedPnL decimal.Decimal
}

// BacktestResult is a finished run.
type BacktestResult struct {
	Summary BacktestSummary
	Skips   map[string]int
	Trades  []BacktestTrade
}

// btPosition is one open backtest position.
type btPosition struct {
	trade    BacktestTrade
	pos      paperfutures.Position
	tick     decimal.Decimal
	stop     decimal.Decimal
	tp       decimal.Decimal
	entryFee decimal.Decimal
	// next is the open time of the next candle to examine; mark is the last close seen.
	next int64
	mark decimal.Decimal
}

type backtest struct {
	in        BacktestInput
	until     int64
	balance   decimal.Decimal
	open      map[string]*btPosition
	closed    []BacktestTrade
	skips     map[string]int
	rules     map[string]*store.FuturesSymbolRules
	pages     map[string][]indicators.Candle
	pageOwner map[string]int64
}

// Backtest replays the signals through the live bot's rules and returns what the
// configuration would have earned. It writes nothing; the only I/O is through the input's
// rule and candle sources.
func Backtest(ctx context.Context, in BacktestInput) (BacktestResult, error) {
	b := &backtest{
		in: in, until: in.Until.UnixMilli(), balance: in.StartingBalance,
		open: map[string]*btPosition{}, skips: map[string]int{}, rules: map[string]*store.FuturesSymbolRules{},
		pages: map[string][]indicators.Candle{}, pageOwner: map[string]int64{},
	}
	for _, sig := range in.Signals {
		t, err := confirmClose(sig)
		if err != nil {
			return BacktestResult{}, err
		}
		if t >= b.until {
			continue
		}
		if err := b.advanceAll(ctx, t); err != nil {
			return BacktestResult{}, err
		}
		if err := b.handle(ctx, sig, t); err != nil {
			return BacktestResult{}, err
		}
	}
	if err := b.advanceAll(ctx, b.until); err != nil {
		return BacktestResult{}, err
	}
	return b.result(), nil
}

// confirmClose is when the backtest trades a signal: the close of its confirmation candle,
// rounded up to the next mark candle open.
//
// shortcut: a 5m confirm that closes inside a 15-minute mark candle waits up to 10 minutes for
// the next one; fetch 5m mark candles for 5m backtests if that delay skews results.
func confirmClose(sig store.MarketSignal) (int64, error) {
	meta, err := indicators.Meta(sig.Timeframe)
	if err != nil {
		return 0, fmt.Errorf("signal %s: %w", sig.EventID, err)
	}
	t := sig.CandleOpenTime.UnixMilli() + meta.DurationMs
	return (t + BacktestCandleMs - 1) / BacktestCandleMs * BacktestCandleMs, nil
}

// handle decides one signal, in the live executor's order of checks.
func (b *backtest) handle(ctx context.Context, sig store.MarketSignal, t int64) error {
	cfg := b.in.Config
	st := SymbolState{}
	held := b.open[sig.Symbol]
	if held != nil {
		st.BotSide = held.pos.Side
	}
	action, reason := Decide(sig.Direction, EntryFilter(sig, cfg) != "", st, cfg)
	if action == ActionSkip || action == ActionHold {
		b.skips[reason]++
		return nil
	}
	if action == ActionClose {
		candle, ok, err := b.candleAt(ctx, sig.Symbol, t)
		if err != nil {
			return err
		}
		if !ok {
			b.skips[ReasonPriceUnavailable]++
			return nil
		}
		ref := decimal.NewFromFloat(candle.Open)
		return b.close(held, paperfutures.TakerPrice(paperfutures.ClosePositionSide(held.pos), ref, held.tick, b.in.Fees), t, CloseSignal)
	}
	rules, err := b.rulesFor(ctx, sig.Symbol)
	if err != nil {
		return err
	}
	if rules == nil {
		b.skips[ReasonNotPerpetual]++
		return nil
	}
	if action == ActionOpen && len(b.open) >= cfg.MaxPositions {
		b.skips[ReasonMaxPositions]++
		return nil
	}
	candle, ok, err := b.candleAt(ctx, sig.Symbol, t)
	if err != nil {
		return err
	}
	if !ok {
		b.skips[ReasonPriceUnavailable]++
		return nil
	}
	ref := decimal.NewFromFloat(candle.Open)
	maintPct := fallbackMaintPct
	if len(rules.Brackets.Tiers) > 0 {
		maintPct = rules.Brackets.Tiers[0].MaintMarginRate.Mul(hundred)
	}
	if !cfg.StopLossPct.LessThan(LiquidationLimitPct(cfg.Leverage, maintPct)) {
		b.skips[ReasonStopBeyondLiquidation]++
		return nil
	}
	qty, ok := Quantity(cfg.MarginUSDT, cfg.Leverage, ref, rules.Filters)
	if !ok {
		b.skips[ReasonBelowMinNotional]++
		return nil
	}
	tick := rules.Filters.TickSize
	if action == ActionReverse {
		// As live: the close goes first, so a refused entry below still leaves it closed.
		price := paperfutures.TakerPrice(paperfutures.ClosePositionSide(held.pos), ref, held.tick, b.in.Fees)
		if err := b.close(held, price, t, CloseReversal); err != nil {
			return err
		}
	}

	price := paperfutures.TakerPrice(EntrySide(sig.Direction), ref, tick, b.in.Fees)
	plan, err := paperfutures.PlanFill(paperfutures.FillInput{
		Side: EntrySide(sig.Direction), Quantity: qty, Price: price, FeeRate: b.in.Fees.Taker,
		Leverage: cfg.Leverage, Brackets: rules.Brackets, Balance: b.balance,
	})
	if err != nil {
		var r *papertrade.Error
		if !errors.As(err, &r) {
			return fmt.Errorf("entry for %s: %w", sig.EventID, err)
		}
		if r.Code == paperfutures.ErrInsufficientMargin.Code {
			b.skips[ReasonWalletUnfunded]++
		} else {
			b.skips[ReasonRejected]++
		}
		return nil
	}
	b.balance = plan.Balance
	stop, tp := ExitPrices(plan.Position.Side, plan.Position.EntryPrice, cfg.StopLossPct, cfg.TakeProfitPct, tick)
	b.open[sig.Symbol] = &btPosition{
		trade: BacktestTrade{
			Symbol: sig.Symbol, Direction: sig.Direction, Leverage: cfg.Leverage, Quantity: qty,
			EntryTime: time.UnixMilli(t).UTC(), EntryPrice: plan.Position.EntryPrice,
		},
		pos: plan.Position, tick: tick, stop: stop, tp: tp, entryFee: plan.Fee,
		next: t, mark: ref,
	}
	return nil
}

// close fills a position's whole quantity at price and records the trade.
func (b *backtest) close(p *btPosition, price decimal.Decimal, at int64, kind string) error {
	plan, err := paperfutures.PlanFill(paperfutures.FillInput{
		Position: p.pos, Side: paperfutures.ClosePositionSide(p.pos), Quantity: p.pos.Quantity, Price: price,
		FeeRate: b.in.Fees.Taker, Leverage: p.pos.Leverage, ReduceOnly: true, Balance: b.balance,
	})
	if err != nil {
		return fmt.Errorf("close %s: %w", p.trade.Symbol, err)
	}
	b.balance = plan.Balance
	exit := time.UnixMilli(at).UTC()
	tr := p.trade
	tr.ExitTime, tr.ExitPrice, tr.CloseKind = &exit, price, kind
	tr.Fees = p.entryFee.Add(plan.Fee)
	tr.NetPnL = plan.RealizedPnL.Sub(tr.Fees)
	b.closed = append(b.closed, tr)
	delete(b.open, p.trade.Symbol)
	return nil
}

// advanceAll runs every open position through its candles opening before until.
func (b *backtest) advanceAll(ctx context.Context, until int64) error {
	symbols := make([]string, 0, len(b.open))
	for s := range b.open {
		symbols = append(symbols, s)
	}
	sort.Strings(symbols) // map order would make page fetches, and so budget stops, vary per run
	for _, s := range symbols {
		if err := b.advance(ctx, b.open[s], until); err != nil {
			return err
		}
	}
	return nil
}

// advance checks a position's exits on each candle in [p.next, until). On a candle that
// touches both exits the stop wins, since the candle hides which came first.
func (b *backtest) advance(ctx context.Context, p *btPosition, until int64) error {
	long := p.pos.Side == paperfutures.Long
	for p.next < until {
		page := BacktestPage(p.next)
		candles, err := b.page(ctx, p.trade.Symbol, page)
		if err != nil {
			return err
		}
		for _, c := range candles {
			if c.OpenTime < p.next {
				continue
			}
			if c.OpenTime >= until {
				return nil
			}
			p.next = c.OpenTime + BacktestCandleMs
			open, high, low := decimal.NewFromFloat(c.Open), decimal.NewFromFloat(c.High), decimal.NewFromFloat(c.Low)
			p.mark = decimal.NewFromFloat(c.Close)
			stopHit := (long && low.LessThanOrEqual(p.stop)) || (!long && high.GreaterThanOrEqual(p.stop))
			tpHit := (long && high.GreaterThanOrEqual(p.tp)) || (!long && low.LessThanOrEqual(p.tp))
			if !stopHit && !tpHit {
				continue
			}
			ref, kind := p.tp, CloseTakeProfit
			if stopHit {
				ref, kind = p.stop, CloseStopLoss
				// A candle that opens past the stop fills there, not at the better stop price.
				if (long && open.LessThan(p.stop)) || (!long && open.GreaterThan(p.stop)) {
					ref = open
				}
			}
			price := paperfutures.TakerPrice(paperfutures.ClosePositionSide(p.pos), ref, p.tick, b.in.Fees)
			return b.close(p, price, c.OpenTime, kind)
		}
		if next := (page + 1) * BacktestPageMs; p.next < next {
			p.next = next
		}
	}
	return nil
}

// candleAt is the candle opening exactly at t.
func (b *backtest) candleAt(ctx context.Context, symbol string, t int64) (indicators.Candle, bool, error) {
	candles, err := b.page(ctx, symbol, BacktestPage(t))
	if err != nil {
		return indicators.Candle{}, false, err
	}
	i := sort.Search(len(candles), func(i int) bool { return candles[i].OpenTime >= t })
	if i < len(candles) && candles[i].OpenTime == t {
		return candles[i], true, nil
	}
	return indicators.Candle{}, false, nil
}

// page keeps the last page read per symbol, since a position reads one page many times.
func (b *backtest) page(ctx context.Context, symbol string, page int64) ([]indicators.Candle, error) {
	if owner, ok := b.pageOwner[symbol]; ok && owner == page {
		return b.pages[symbol], nil
	}
	candles, err := b.in.Candles.Page(ctx, symbol, page)
	if err != nil {
		return nil, err
	}
	b.pages[symbol], b.pageOwner[symbol] = candles, page
	return candles, nil
}

// rulesFor is the symbol's rules, nil when it is not a tradable perpetual today.
func (b *backtest) rulesFor(ctx context.Context, symbol string) (*store.FuturesSymbolRules, error) {
	if r, ok := b.rules[symbol]; ok {
		return r, nil
	}
	r, ok, err := b.in.Rules.SymbolRules(ctx, symbol)
	if err != nil {
		return nil, err
	}
	var out *store.FuturesSymbolRules
	if ok && r.Eligible && r.Filters.Tradable {
		out = &r
	}
	b.rules[symbol] = out
	return out, nil
}

func (b *backtest) result() BacktestResult {
	start := b.in.StartingBalance
	s := BacktestSummary{
		Signals: len(b.in.Signals), Trades: len(b.closed), WinRate: decimal.Zero, NetPnL: decimal.Zero, Fees: decimal.Zero,
		GrossProfit: decimal.Zero, GrossLoss: decimal.Zero, MaxDrawdown: decimal.Zero, UnrealizedPnL: decimal.Zero,
	}

	// Drawdown follows realized equity in the order trades closed.
	byExit := append([]BacktestTrade(nil), b.closed...)
	sort.SliceStable(byExit, func(i, j int) bool { return byExit[i].ExitTime.Before(*byExit[j].ExitTime) })
	equity, peak := start, start
	for _, tr := range byExit {
		s.NetPnL, s.Fees = s.NetPnL.Add(tr.NetPnL), s.Fees.Add(tr.Fees)
		if tr.NetPnL.IsPositive() {
			s.Wins++
			s.GrossProfit = s.GrossProfit.Add(tr.NetPnL)
		} else {
			s.GrossLoss = s.GrossLoss.Add(tr.NetPnL.Neg())
		}
		equity = equity.Add(tr.NetPnL)
		peak = decimal.Max(peak, equity)
		s.MaxDrawdown = decimal.Max(s.MaxDrawdown, peak.Sub(equity))
	}
	s.Losses = s.Trades - s.Wins
	if s.Trades > 0 {
		s.WinRate = decimal.NewFromInt(int64(s.Wins)).Mul(hundred).Div(decimal.NewFromInt(int64(s.Trades))).Round(2)
	}

	trades := append([]BacktestTrade(nil), b.closed...)
	ending := b.balance
	for _, p := range b.open {
		unrealized := paperfutures.Unrealized(p.pos, p.mark)
		s.OpenPositions++
		s.UnrealizedPnL = s.UnrealizedPnL.Add(unrealized)
		// An isolated position is worth its margin plus PnL, never less than nothing.
		ending = ending.Add(decimal.Max(decimal.Zero, p.pos.IsolatedMargin.Add(unrealized)))
		tr := p.trade
		tr.ExitPrice, tr.CloseKind, tr.Fees, tr.NetPnL = p.mark, CloseOpen, p.entryFee, unrealized.Sub(p.entryFee)
		trades = append(trades, tr)
	}
	s.EndingEquity = ending
	if start.IsPositive() {
		s.ReturnPct = ending.Sub(start).Mul(hundred).Div(start).Round(2)
	}

	sort.SliceStable(trades, func(i, j int) bool {
		if !trades[i].EntryTime.Equal(trades[j].EntryTime) {
			return trades[i].EntryTime.Before(trades[j].EntryTime)
		}
		return trades[i].Symbol < trades[j].Symbol
	})
	if len(trades) > maxBacktestTrades {
		trades = trades[len(trades)-maxBacktestTrades:]
	}
	return BacktestResult{Summary: s, Skips: b.skips, Trades: trades}
}
