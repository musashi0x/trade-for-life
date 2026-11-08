package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

// equitySlack fetches a little before the 30-day start so the snapshot at the boundary is in.
const equitySlack = 2 * time.Hour

// commandSource answers the bot's chat commands from the same stores the API reads. futures
// is nil with PAPER_FUTURES_ENABLED off, bots with SIGNAL_BOT_ENABLED off.
type commandSource struct {
	links      *store.TelegramStore
	futures    *store.PaperFuturesStore
	marks      *prices.FuturesStore
	bots       *store.SignalBotStore
	staleAfter time.Duration
	now        func() time.Time
}

var _ telegram.CommandSource = (*commandSource)(nil)

func (s *commandSource) UserForChat(ctx context.Context, chatID int64) (string, error) {
	return s.links.UserForChat(ctx, chatID)
}

// marked is an open position with its fresh mark, if there is one.
type marked struct {
	pos  store.FuturesPosition
	mark *decimal.Decimal
}

// account reads the futures wallet and marks its positions the way the API's account view
// does: a mark older than staleAfter is no mark, and equity then values the position at
// its margin.
func (s *commandSource) account(ctx context.Context, owner string) (store.FuturesAccountState, []marked, decimal.Decimal, bool, error) {
	state, err := s.futures.State(ctx, owner)
	if err != nil {
		return state, nil, decimal.Zero, false, err
	}
	symbols := make([]string, len(state.Positions))
	for i, p := range state.Positions {
		symbols[i] = p.Symbol
	}
	marks, err := s.marks.GetMarks(ctx, symbols)
	if err != nil {
		marks = nil // valued at margin and reported stale, like the API
	}
	out := make([]marked, len(state.Positions))
	positions := make([]paperfutures.Position, len(state.Positions))
	values := make([]decimal.Decimal, len(state.Positions))
	stale := false
	for i, p := range state.Positions {
		out[i].pos, positions[i] = p, p.Engine()
		if m, ok := marks[p.Symbol]; ok && s.now().Sub(time.UnixMilli(m.EventTime)) <= s.staleAfter {
			out[i].mark, values[i] = &m.MarkPrice, m.MarkPrice
		} else {
			stale = true
		}
	}
	return state, out, paperfutures.Equity(state.Wallet.Balance, state.Locked, positions, values), stale, nil
}

// botPositions returns which of the open positions a bot decision names.
func (s *commandSource) botPositions(ctx context.Context, owner string, open []marked) (map[uuid.UUID]bool, error) {
	if s.bots == nil || len(open) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, len(open))
	for i, m := range open {
		ids[i] = m.pos.ID
	}
	decisions, err := s.bots.DecisionsForPositions(ctx, owner, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]bool, len(decisions))
	for _, d := range decisions {
		if d.PositionID != nil {
			out[*d.PositionID] = true
		}
	}
	return out, nil
}

func (s *commandSource) Positions(ctx context.Context, owner string) ([]telegram.PositionLine, error) {
	if s.futures == nil {
		return nil, telegram.ErrFeatureOff
	}
	_, open, _, _, err := s.account(ctx, owner)
	if errors.Is(err, store.ErrPaperAccountNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	mine, err := s.botPositions(ctx, owner, open)
	if err != nil {
		return nil, err
	}
	lines := make([]telegram.PositionLine, len(open))
	for i, m := range open {
		p := m.pos
		lines[i] = telegram.PositionLine{
			Symbol: p.Symbol, Side: string(p.Side), Leverage: p.Leverage,
			Quantity: p.Quantity.String(), Entry: p.EntryPrice.String(), Bot: mine[p.ID],
		}
		if m.mark != nil {
			lines[i].Mark = m.mark.String()
			lines[i].UnrealizedPnl = paperfutures.Unrealized(p.Engine(), *m.mark).Round(paperfutures.Scale).String()
			lines[i].ROE = paperfutures.ROE(p.Engine(), *m.mark).String()
		}
	}
	return lines, nil
}

func (s *commandSource) PnL(ctx context.Context, owner string) (telegram.PnLReport, error) {
	if s.futures == nil {
		return telegram.PnLReport{}, telegram.ErrFeatureOff
	}
	state, open, equity, stale, err := s.account(ctx, owner)
	if errors.Is(err, store.ErrPaperAccountNotFound) {
		return telegram.PnLReport{NoWallet: true}, nil
	}
	if err != nil {
		return telegram.PnLReport{}, err
	}
	now := s.now().UTC()
	points, err := s.futures.EquityRange(ctx, owner, periodStart(now, 30).Add(-equitySlack), now)
	if err != nil {
		return telegram.PnLReport{}, err
	}
	total := paperfutures.TotalPnL(equity, state.Wallet.NetTransfers)
	r := telegram.PnLReport{
		Total: total.String(),
		Today: periodPnL(points, periodStart(now, 1), total, state.Wallet.NetTransfers),
		Week:  periodPnL(points, periodStart(now, 7), total, state.Wallet.NetTransfers),
		Month: periodPnL(points, periodStart(now, 30), total, state.Wallet.NetTransfers),
		Stale: stale,
	}
	if s.bots == nil {
		return r, nil
	}
	trades, err := s.bots.Trades(ctx, owner)
	if err != nil {
		return telegram.PnLReport{}, err
	}
	mine, err := s.botPositions(ctx, owner, open)
	if err != nil {
		return telegram.PnLReport{}, err
	}
	r.Bot = botPnL(trades, open, mine)
	return r, nil
}

// periodStart is 00:00 UTC of the first of `days` calendar days ending today, as Binance
// counts its PnL periods.
func periodStart(now time.Time, days int) time.Time {
	return now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -(days - 1))
}

// periodPnL is the total PnL now minus the total at the last snapshot at or before start.
// With no snapshot that old the wallet is younger than the period, its PnL started at zero,
// and the base equity is what was transferred in. The same rule as the web's PnL tab.
func periodPnL(points []store.FuturesEquityPoint, start time.Time, total, netTransfers decimal.Decimal) telegram.PnLPeriod {
	basePnL, baseEquity := decimal.Zero, netTransfers
	for i := len(points) - 1; i >= 0; i-- {
		if !points[i].TakenAt.After(start) {
			basePnL, baseEquity = points[i].PnL, points[i].Equity
			break
		}
	}
	pnl := total.Sub(basePnL)
	out := telegram.PnLPeriod{PnL: pnl.String()}
	if baseEquity.IsPositive() {
		out.Fraction = pnl.DivRound(baseEquity, 6).String()
	}
	return out
}

// botPnL sums the bot's closed trades (net of fees, as the close notice reports them) and
// the marked unrealized PnL of its open positions.
func botPnL(trades []store.SignalBotClose, open []marked, mine map[uuid.UUID]bool) *telegram.BotPnL {
	realized, unrealized := decimal.Zero, decimal.Zero
	out := &telegram.BotPnL{Trades: len(trades)}
	for _, t := range trades {
		net := t.RealizedPnL.Sub(t.Fees)
		realized = realized.Add(net)
		if net.IsPositive() {
			out.Wins++
		}
	}
	for _, m := range open {
		if !mine[m.pos.ID] {
			continue
		}
		out.Open++
		if m.mark != nil {
			unrealized = unrealized.Add(paperfutures.Unrealized(m.pos.Engine(), *m.mark))
		}
	}
	out.Realized, out.Unrealized = realized.String(), unrealized.Round(paperfutures.Scale).String()
	return out
}

func (s *commandSource) Bot(ctx context.Context, owner string) (telegram.BotReport, error) {
	cfg, err := s.botConfig(ctx, owner)
	if err != nil {
		return telegram.BotReport{}, err
	}
	return s.botReport(ctx, owner, cfg)
}

// SetBotEnabled flips only the on/off switch, keeping the rest of the saved (or default)
// configuration, validated as the API's PUT validates it.
func (s *commandSource) SetBotEnabled(ctx context.Context, owner string, enabled bool) (telegram.BotReport, error) {
	cfg, err := s.botConfig(ctx, owner)
	if err != nil {
		return telegram.BotReport{}, err
	}
	cfg.Enabled = enabled
	if err := signalbot.ValidateConfig(cfg); err != nil {
		return telegram.BotReport{}, fmt.Errorf("saved bot config no longer valid: %w", err)
	}
	if _, err := s.bots.PutConfig(ctx, store.SignalBotConfig{
		ClerkUserID: owner, Enabled: cfg.Enabled, Timeframe: cfg.Timeframe, MarginUSDT: cfg.MarginUSDT,
		Leverage: cfg.Leverage, MaxPositions: cfg.MaxPositions, StopLossPct: cfg.StopLossPct, TakeProfitPct: cfg.TakeProfitPct,
	}); err != nil {
		return telegram.BotReport{}, err
	}
	return s.botReport(ctx, owner, cfg)
}

func (s *commandSource) botConfig(ctx context.Context, owner string) (signalbot.Config, error) {
	if s.bots == nil {
		return signalbot.Config{}, telegram.ErrFeatureOff
	}
	c, found, err := s.bots.GetConfig(ctx, owner)
	if err != nil || !found {
		return signalbot.DefaultConfig(), err
	}
	return signalbot.Config{
		Enabled: c.Enabled, Timeframe: c.Timeframe, MarginUSDT: c.MarginUSDT, Leverage: c.Leverage,
		MaxPositions: c.MaxPositions, StopLossPct: c.StopLossPct, TakeProfitPct: c.TakeProfitPct,
	}, nil
}

func (s *commandSource) botReport(ctx context.Context, owner string, c signalbot.Config) (telegram.BotReport, error) {
	r := telegram.BotReport{
		Enabled: c.Enabled, Timeframe: c.Timeframe, MarginUSDT: c.MarginUSDT.String(), Leverage: c.Leverage,
		MaxPositions: c.MaxPositions, StopLossPct: c.StopLossPct.String(), TakeProfitPct: c.TakeProfitPct.String(),
	}
	if s.futures == nil {
		return r, nil
	}
	_, open, _, _, err := s.account(ctx, owner)
	if errors.Is(err, store.ErrPaperAccountNotFound) {
		return r, nil
	}
	if err != nil {
		return telegram.BotReport{}, err
	}
	mine, err := s.botPositions(ctx, owner, open)
	if err != nil {
		return telegram.BotReport{}, err
	}
	r.Open = len(mine)
	return r, nil
}
