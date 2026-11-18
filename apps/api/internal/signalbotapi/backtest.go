package signalbotapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const (
	maxBacktestRange = 90 * 24 * time.Hour
	// backtestTimeout leaves room inside the server's 60 s write timeout for the response.
	backtestTimeout = 50 * time.Second
	// clockSkew forgives a client clock slightly ahead of ours on "to".
	clockSkew = time.Minute
)

var (
	minStartingBalance = decimal.NewFromInt(10)
	maxStartingBalance = decimal.NewFromInt(1_000_000)
)

// BacktestSignals reads the stored crossovers a backtest replays.
type BacktestSignals interface {
	CrossoversBetween(ctx context.Context, timeframe string, from, until time.Time) ([]store.MarketSignal, error)
	OldestCrossover(ctx context.Context, timeframe string) (time.Time, bool, error)
}

// FuturesRules reads one symbol's futures rules (store.PaperFuturesStore).
type FuturesRules interface {
	SymbolRules(ctx context.Context, symbol string) (store.FuturesSymbolRules, error)
}

// BacktestOptions wires POST /paper/bot/backtest. Without it the route is not mounted.
type BacktestOptions struct {
	Signals BacktestSignals
	Rules   FuturesRules
	Redis   *redis.Client
	Candles MarkFetcher
	Fees    paperfutures.FeeSchedule
	Now     func() time.Time
}

// backtester runs backtests, one at a time per owner.
type backtester struct {
	BacktestOptions
	running sync.Map
}

// ruleSource adapts FuturesRules to signalbot.RuleSource.
type ruleSource struct{ rules FuturesRules }

func (r ruleSource) SymbolRules(ctx context.Context, symbol string) (store.FuturesSymbolRules, bool, error) {
	rules, err := r.rules.SymbolRules(ctx, symbol)
	if errors.Is(err, store.ErrFuturesSymbolNotFound) {
		return store.FuturesSymbolRules{}, false, nil
	}
	return rules, err == nil, err
}

type backtestBody struct {
	configBody
	StartingBalance *string    `json:"startingBalance"`
	From            *time.Time `json:"from"`
	To              *time.Time `json:"to"`
}

type backtestSummaryDTO struct {
	Signals       int    `json:"signals"`
	Trades        int    `json:"trades"`
	Wins          int    `json:"wins"`
	Losses        int    `json:"losses"`
	WinRate       string `json:"winRate"`
	NetPnl        string `json:"netPnl"`
	Fees          string `json:"fees"`
	GrossProfit   string `json:"grossProfit"`
	GrossLoss     string `json:"grossLoss"`
	MaxDrawdown   string `json:"maxDrawdown"`
	ReturnPct     string `json:"returnPct"`
	EndingEquity  string `json:"endingEquity"`
	OpenPositions int    `json:"openPositions"`
	UnrealizedPnl string `json:"unrealizedPnl"`
}

type backtestTradeDTO struct {
	Symbol     string     `json:"symbol"`
	Direction  string     `json:"direction"`
	Leverage   int        `json:"leverage"`
	Quantity   string     `json:"quantity"`
	EntryTime  time.Time  `json:"entryTime"`
	EntryPrice string     `json:"entryPrice"`
	ExitTime   *time.Time `json:"exitTime"`
	ExitPrice  string     `json:"exitPrice"`
	CloseKind  string     `json:"closeKind"`
	Fees       string     `json:"fees"`
	NetPnl     string     `json:"netPnl"`
}

type backtestRangeDTO struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// OldestSignal is the confirmation close of the oldest stored crossover of the timeframe.
	OldestSignal *time.Time `json:"oldestSignal"`
}

type backtestResponse struct {
	Summary backtestSummaryDTO `json:"summary"`
	Skips   map[string]int     `json:"skips"`
	Trades  []backtestTradeDTO `json:"trades"`
	Range   backtestRangeDTO   `json:"range"`
}

// Backtest replays the stored crossovers of a timeframe through the bot's rules and returns
// what the configuration would have earned. It writes nothing.
func (h *Handlers) Backtest(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	var body backtestBody
	if err := decodeBody(c, &body); err != nil {
		return err
	}
	if body.Enabled == nil {
		off := false
		body.Enabled = &off // not part of a backtest; configFrom requires it
	}
	cfg, err := configFrom(body.configBody)
	if err != nil {
		return err
	}
	if err := signalbot.ValidateConfig(cfg); err != nil {
		return rejection(err)
	}
	// shortcut: the replay has only 15-minute mark candles, not the spot series EMA7 trails on,
	// so it refuses rather than report a fixed stop as the trailing one. Simulate it from
	// aggregated mark candles if users need trailing results.
	if cfg.TrailingStop != signalbot.TrailingOff {
		return invalid("the backtest does not simulate the EMA7 trailing stop; set the stop-loss to fixed to backtest")
	}
	bt := h.backtest
	start, from, to, err := backtestBounds(body, bt.Now())
	if err != nil {
		return err
	}

	if _, busy := bt.running.LoadOrStore(owner, struct{}{}); busy {
		return busyError(c, "a backtest is already running; wait for it to finish")
	}
	defer bt.running.Delete(owner)

	ctx, cancel := context.WithTimeout(c.Request().Context(), backtestTimeout)
	defer cancel()
	tf := time.Duration(indicators.Timeframe(cfg.Timeframe).DurationMs()) * time.Millisecond
	signals, err := bt.Signals.CrossoversBetween(ctx, cfg.Timeframe, from.Add(-tf), to.Add(-tf))
	if err != nil {
		return httpx.Internal(err)
	}
	oldest, found, err := bt.Signals.OldestCrossover(ctx, cfg.Timeframe)
	if err != nil {
		return httpx.Internal(err)
	}

	began := bt.Now()
	pages := &markPages{redis: bt.Redis, client: bt.Candles, now: bt.Now, logger: h.logger, memo: map[string][]indicators.Candle{}}
	res, err := signalbot.Backtest(ctx, signalbot.BacktestInput{
		Config: cfg, StartingBalance: start, Fees: bt.Fees, Until: to,
		Signals: signals, Rules: ruleSource{bt.Rules}, Candles: pages,
	})
	h.logger.Info("signalbot.backtest",
		slog.String("owner", owner), slog.String("timeframe", cfg.Timeframe), slog.Int("signals", len(signals)),
		slog.Int("weight_spent", pages.spent), slog.Int64("duration_ms", bt.Now().Sub(began).Milliseconds()),
		slog.Bool("ok", err == nil))
	switch {
	case errors.Is(err, signalbot.ErrBacktestBudget), errors.Is(err, context.DeadlineExceeded):
		return busyError(c, "candle history for this range is still loading; try again in a minute")
	case err != nil:
		return httpx.Internal(err)
	}

	out := backtestResponse{
		Summary: toSummaryDTO(res.Summary), Skips: res.Skips,
		Trades: make([]backtestTradeDTO, 0, len(res.Trades)),
		Range:  backtestRangeDTO{From: from.UTC(), To: to.UTC()},
	}
	if found {
		t := oldest.Add(tf).UTC()
		out.Range.OldestSignal = &t
	}
	for _, tr := range res.Trades {
		out.Trades = append(out.Trades, backtestTradeDTO{
			Symbol: tr.Symbol, Direction: tr.Direction, Leverage: tr.Leverage, Quantity: tr.Quantity.String(),
			EntryTime: tr.EntryTime, EntryPrice: tr.EntryPrice.String(), ExitTime: tr.ExitTime,
			ExitPrice: tr.ExitPrice.String(), CloseKind: tr.CloseKind, Fees: tr.Fees.String(), NetPnl: tr.NetPnL.String(),
		})
	}
	return c.JSON(http.StatusOK, out)
}

// backtestBounds validates the starting balance and range, and clamps a "to" a little in the
// future to now.
func backtestBounds(body backtestBody, now time.Time) (decimal.Decimal, time.Time, time.Time, error) {
	if body.StartingBalance == nil || body.From == nil || body.To == nil {
		return decimal.Zero, time.Time{}, time.Time{}, invalid("startingBalance, from and to are required")
	}
	start, err := decimal.NewFromString(*body.StartingBalance)
	if err != nil {
		return decimal.Zero, time.Time{}, time.Time{}, invalid("startingBalance must be a decimal string")
	}
	if start.LessThan(minStartingBalance) || start.GreaterThan(maxStartingBalance) {
		return decimal.Zero, time.Time{}, time.Time{}, invalid(
			"startingBalance must be between " + minStartingBalance.String() + " and " + maxStartingBalance.String() + ", got " + start.String())
	}
	from, to := *body.From, *body.To
	if to.After(now.Add(clockSkew)) {
		return decimal.Zero, time.Time{}, time.Time{}, invalid("to must not be in the future")
	}
	if to.After(now) {
		to = now
	}
	if !from.Before(to) {
		return decimal.Zero, time.Time{}, time.Time{}, invalid("from must be before to")
	}
	if to.Sub(from) > maxBacktestRange {
		return decimal.Zero, time.Time{}, time.Time{}, invalid("the range from to to must be at most 90 days")
	}
	return start, from, to, nil
}

func busyError(c echo.Context, msg string) error {
	c.Response().Header().Set("Retry-After", "60")
	return httpx.NewError(http.StatusServiceUnavailable, papertrade.ErrBacktestBusy.Code, msg)
}

func toSummaryDTO(s signalbot.BacktestSummary) backtestSummaryDTO {
	return backtestSummaryDTO{
		Signals: s.Signals, Trades: s.Trades, Wins: s.Wins, Losses: s.Losses, WinRate: s.WinRate.String(),
		NetPnl: s.NetPnL.String(), Fees: s.Fees.String(), GrossProfit: s.GrossProfit.String(), GrossLoss: s.GrossLoss.String(),
		MaxDrawdown: s.MaxDrawdown.String(), ReturnPct: s.ReturnPct.String(), EndingEquity: s.EndingEquity.String(),
		OpenPositions: s.OpenPositions, UnrealizedPnl: s.UnrealizedPnL.String(),
	}
}
