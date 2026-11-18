package signalbot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

// errExitNotLive is a stop-loss or take-profit whose clientOrderId was used before and is no
// longer open: the store answers the replay with the dead order, so the position stays
// unprotected until the user acts.
//
// shortcut: a bot exit the user cancelled by hand is never placed again under a new id; add
// a generation suffix to the leg if that turns out to matter.
var errExitNotLive = errors.New("bot exit was used before and is no longer open")

// signalBatch bounds how many signals one tick reads.
const signalBatch = 100

// pruneEvery is how often old decisions are deleted.
const pruneEvery = time.Hour

// Store is the bot's own persistence: configuration, decisions and the signal cursor.
type Store interface {
	Cursor(ctx context.Context) (int64, error)
	AdvanceCursor(ctx context.Context, seq int64) error
	CrossoversAfter(ctx context.Context, after int64, limit int) ([]store.MarketSignal, error)
	BotsForSignal(ctx context.Context, symbol, timeframe string) ([]store.SignalBotConfig, error)
	EnabledBots(ctx context.Context) ([]store.SignalBotConfig, error)
	DecisionExists(ctx context.Context, owner, eventID string) (bool, error)
	RecordDecision(ctx context.Context, d store.SignalBotDecision) (bool, error)
	UpdateOutcome(ctx context.Context, owner, eventID, status, reason, message string) error
	DecisionsForPositions(ctx context.Context, owner string, positionIDs []uuid.UUID) ([]store.SignalBotDecision, error)
	PruneDecisions(ctx context.Context, olderThan time.Time) (int64, error)
	ClosesToNotify(ctx context.Context, limit int) ([]store.SignalBotClose, error)
	MarkCloseNotified(ctx context.Context, owner, eventID string) error
}

// Accounts reads a user's futures wallet, positions and open orders.
type Accounts interface {
	State(ctx context.Context, owner string) (store.FuturesAccountState, error)
}

// Trader is the shared futures order path (paperapi.FuturesTrader).
type Trader interface {
	Rules(ctx context.Context, symbol string) (string, store.FuturesSymbolRules, error)
	FreshLast(ctx context.Context, symbol string) (paperfutures.PriceSample, bool, error)
	Find(ctx context.Context, owner, clientOrderID string) (store.FuturesOrderResult, bool, error)
	Place(ctx context.Context, owner string, req paperfutures.OrderRequest, clientOrderID string) (store.FuturesOrderResult, error)
	Cancel(ctx context.Context, owner string, orderID uuid.UUID) (store.FuturesOrder, error)
	SetLeverage(ctx context.Context, owner, symbol string, leverage int) (string, int, error)
	AmendStop(ctx context.Context, owner string, order store.FuturesOrder, stop decimal.Decimal) (store.FuturesOrder, error)
}

// Notifier announces a position the bot opened (telegram.BotPublisher).
type Notifier interface {
	PublishBotPosition(ctx context.Context, ev telegram.BotPositionEvent) error
}

// Options configures a Bot.
type Options struct {
	Store    Store
	Accounts Accounts
	Trader   Trader
	// Notifier is optional; nil announces nothing.
	Notifier Notifier
	// Candles is optional; nil leaves EMA7 trailing stops where they are.
	Candles      Candles
	PollInterval time.Duration
	MaxSignalAge time.Duration
	Retention    time.Duration
	Logger       *slog.Logger
	Now          func() time.Time
}

// Bot is the worker's signal bot. It is single-instance, like the worker.
type Bot struct {
	store    Store
	accounts Accounts
	trader   Trader
	notifier Notifier
	poll     time.Duration
	maxAge   time.Duration
	keep     time.Duration
	log      *slog.Logger
	now      func() time.Time
	// deadExits holds the exits already reported as not live, so each is logged once.
	deadExits map[string]bool
	candles   Candles
	// trailed is the open time of the last candle each position's trailing stop was checked
	// against, so a candle is applied once.
	//
	// shortcut: entries for closed positions are never removed; a long-lived worker holds one
	// int64 per bot position it ever trailed. Prune against held positions if that grows.
	trailed map[uuid.UUID]int64
}

// New builds a Bot.
func New(opts Options) *Bot {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Bot{store: opts.Store, accounts: opts.Accounts, trader: opts.Trader, notifier: opts.Notifier, poll: opts.PollInterval,
		maxAge: opts.MaxSignalAge, keep: opts.Retention, log: opts.Logger, now: opts.Now,
		deadExits: map[string]bool{}, candles: opts.Candles, trailed: map[uuid.UUID]int64{}}
}

// cycle counts one tick's work for the summary line.
type cycle struct {
	signals, opened, reversed, closed, skipped, failed, orphans, repaired, closes, errors int
	trailed, trailClosed                                                                  int
}

// Run ticks until ctx is cancelled. An error inside a tick is logged and retried on the next
// one; it never stops the loop.
func (b *Bot) Run(ctx context.Context) {
	ticker := time.NewTicker(b.poll)
	defer ticker.Stop()
	lastPrune := time.Time{}
	for {
		if b.now().Sub(lastPrune) >= pruneEvery {
			lastPrune = b.now()
			if n, err := b.store.PruneDecisions(ctx, b.now().Add(-b.keep)); err != nil {
				b.log.Warn("signalbot.prune failed", slog.String("error", err.Error()))
			} else if n > 0 {
				b.log.Info("signalbot.prune", slog.Int64("deleted", n))
			}
		}
		b.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Tick reconciles every enabled bot, then trades the signals after the cursor.
func (b *Bot) Tick(ctx context.Context) {
	var c cycle
	defer func() {
		if c == (cycle{}) {
			return
		}
		b.log.Info("signalbot.cycle",
			slog.Int("signals", c.signals), slog.Int("opened", c.opened), slog.Int("reversed", c.reversed), slog.Int("closed", c.closed),
			slog.Int("skipped", c.skipped), slog.Int("failed", c.failed), slog.Int("orphans_cancelled", c.orphans),
			slog.Int("exits_repaired", c.repaired), slog.Int("closes_notified", c.closes),
			slog.Int("stops_trailed", c.trailed), slog.Int("trailing_closes", c.trailClosed), slog.Int("errors", c.errors))
	}()
	// Closes are announced whatever happens below, and for disabled bots too: their positions
	// still close.
	b.notifyCloses(ctx, &c)

	bots, err := b.store.EnabledBots(ctx)
	if err != nil {
		c.errors++
		b.log.Error("signalbot list enabled bots", slog.String("error", err.Error()))
		return
	}
	for _, bot := range bots {
		if err := b.reconcile(ctx, bot, &c); err != nil {
			c.errors++
			b.log.Warn("signalbot reconcile", slog.String("owner", bot.ClerkUserID), slog.String("error", err.Error()))
		}
	}

	seq, err := b.store.Cursor(ctx)
	if err != nil {
		c.errors++
		b.log.Error("signalbot cursor", slog.String("error", err.Error()))
		return
	}
	signals, err := b.store.CrossoversAfter(ctx, seq, signalBatch)
	if err != nil {
		c.errors++
		b.log.Error("signalbot read signals", slog.String("error", err.Error()))
		return
	}
	for _, sig := range signals {
		if err := b.handleSignal(ctx, sig, &c); err != nil {
			// Stop here and leave the cursor on this signal: the next tick retries it, and
			// every order already placed for it replays under its clientOrderId.
			c.errors++
			b.log.Error("signalbot handle signal", slog.String("event_id", sig.EventID), slog.String("error", err.Error()))
			return
		}
		c.signals++
		if err := b.store.AdvanceCursor(ctx, sig.Seq); err != nil {
			c.errors++
			b.log.Error("signalbot advance cursor", slog.String("error", err.Error()))
			return
		}
	}
}

// handleSignal records one decision for every user the signal applies to. It returns an
// error only for an infrastructure failure; a trading rejection is a FAILED decision.
func (b *Bot) handleSignal(ctx context.Context, sig store.MarketSignal, c *cycle) error {
	bots, err := b.store.BotsForSignal(ctx, sig.Symbol, sig.Timeframe)
	if err != nil {
		return err
	}
	for _, bot := range bots {
		done, err := b.store.DecisionExists(ctx, bot.ClerkUserID, sig.EventID)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		dec, pos, err := b.decide(ctx, bot, sig)
		if err != nil {
			return fmt.Errorf("owner %s: %w", bot.ClerkUserID, err)
		}
		// Record before placing the exits: from here on the position is the bot's, so a crash
		// before the exits exist leaves the reconcile sweep to place them.
		if _, err := b.store.RecordDecision(ctx, dec); err != nil {
			return err
		}
		if pos != nil {
			if dec.Status, err = b.protect(ctx, dec, *pos); err != nil {
				return fmt.Errorf("owner %s: %w", bot.ClerkUserID, err)
			}
		}
		switch dec.Status {
		case StatusOpened:
			c.opened++
		case StatusReversed:
			c.reversed++
		case StatusClosed:
			c.closed++
		case StatusSkipped:
			c.skipped++
		case StatusFailed:
			c.failed++
		}
		if pos != nil && (dec.Status == StatusOpened || dec.Status == StatusReversed) {
			b.notify(ctx, bot, dec, *pos)
		}
	}
	return nil
}

// notify announces an opened position. A failure is only logged: returning it would hold
// the cursor and retry a signal whose trade is already done.
func (b *Bot) notify(ctx context.Context, bot store.SignalBotConfig, dec store.SignalBotDecision, pos store.FuturesPosition) {
	if b.notifier == nil {
		return
	}
	err := b.notifier.PublishBotPosition(ctx, telegram.BotPositionEvent{
		Kind: telegram.BotKindOpen, UserID: dec.ClerkUserID, EventID: dec.EventID, Symbol: pos.Symbol, Timeframe: dec.Timeframe,
		Direction: dec.Direction, Reversed: dec.Status == StatusReversed, Leverage: bot.Leverage,
		Quantity: pos.Quantity.String(), Entry: dec.EntryPrice.Decimal.String(),
		Stop: dec.StopPrice.Decimal.String(), TakeProfit: dec.TakeProfitPrice.Decimal.String(),
	})
	if err != nil {
		b.log.Warn("signalbot notify failed", slog.String("owner", dec.ClerkUserID),
			slog.String("event_id", dec.EventID), slog.String("error", err.Error()))
	}
}

// closeBatch bounds how many closes one tick announces.
const closeBatch = 50

// notifyCloses announces bot positions that closed since the last tick. Each is published,
// then marked: a failed mark republishes on the next tick and the dispatcher's dedupe drops
// the copy. Errors are only logged and counted; they never touch the signal cursor.
func (b *Bot) notifyCloses(ctx context.Context, c *cycle) {
	if b.notifier == nil {
		return
	}
	closes, err := b.store.ClosesToNotify(ctx, closeBatch)
	if err != nil {
		c.errors++
		b.log.Warn("signalbot list closes", slog.String("error", err.Error()))
		return
	}
	for _, cl := range closes {
		// A reset books no PnL and closes every position at once: nothing worth a message.
		if cl.CloseReason != store.FuturesCloseReset {
			err := b.notifier.PublishBotPosition(ctx, telegram.BotPositionEvent{
				Kind: telegram.BotKindClose, UserID: cl.ClerkUserID, EventID: cl.EventID, Symbol: cl.Symbol,
				Timeframe: cl.Timeframe, Direction: cl.Direction, Leverage: cl.Leverage,
				Entry: cl.EntryPrice.String(), Exit: cl.ExitPrice.String(), CloseKind: CloseKind(cl),
				NetPnL: cl.RealizedPnL.Sub(cl.Fees).String(), Fees: cl.Fees.String(),
				HeldSeconds: int64(cl.ClosedAt.Sub(cl.OpenedAt).Seconds()),
			})
			if err != nil {
				c.errors++
				b.log.Warn("signalbot notify close failed", slog.String("owner", cl.ClerkUserID),
					slog.String("event_id", cl.EventID), slog.String("error", err.Error()))
				return
			}
		}
		if err := b.store.MarkCloseNotified(ctx, cl.ClerkUserID, cl.EventID); err != nil {
			c.errors++
			b.log.Warn("signalbot mark close notified", slog.String("event_id", cl.EventID), slog.String("error", err.Error()))
			return
		}
		c.closes++
	}
}

// CloseKind says how a bot position closed: the store's close reason, and for an ordinary
// close the leg of the bot order that made the last fill. Any other order is the user's.
func CloseKind(cl store.SignalBotClose) string {
	switch cl.CloseReason {
	case store.FuturesCloseLiquidated:
		return telegram.BotCloseLiquidated
	case store.FuturesCloseDelisted:
		return telegram.BotCloseDelisted
	}
	if !IsBotOrder(cl.ExitClientOrderID) {
		return telegram.BotCloseManual
	}
	switch cl.ExitClientOrderID[strings.LastIndexByte(cl.ExitClientOrderID, '-')+1:] {
	case LegStopLoss:
		// A stop-loss starts on the losing side of the entry; one that closed in profit was
		// moved there by the EMA7 trailing stop.
		up := cl.ExitPrice.GreaterThan(cl.EntryPrice)
		if (cl.Direction == DirectionUp && up) || (cl.Direction == DirectionDown && cl.ExitPrice.LessThan(cl.EntryPrice)) {
			return telegram.BotCloseTrailing
		}
		return telegram.BotCloseStopLoss
	case LegTakeProfit:
		return telegram.BotCloseTakeProfit
	case LegClose:
		return telegram.BotCloseReversed
	case LegCloseOnly:
		return telegram.BotCloseSignal
	case LegTrailClose:
		return telegram.BotCloseTrailing
	}
	return telegram.BotCloseManual
}

// holding is what one user holds, split into the bot's and the user's own.
type holding struct {
	state store.FuturesAccountState
	// bot maps each open bot position's id to the decision that opened it.
	bot map[uuid.UUID]store.SignalBotDecision
}

func (b *Bot) holding(ctx context.Context, owner string) (holding, error) {
	state, err := b.accounts.State(ctx, owner)
	if err != nil {
		return holding{}, err
	}
	ids := make([]uuid.UUID, 0, len(state.Positions))
	for _, p := range state.Positions {
		ids = append(ids, p.ID)
	}
	decs, err := b.store.DecisionsForPositions(ctx, owner, ids)
	if err != nil {
		return holding{}, err
	}
	h := holding{state: state, bot: make(map[uuid.UUID]store.SignalBotDecision, len(decs))}
	for _, d := range decs {
		h.bot[*d.PositionID] = d
	}
	return h, nil
}

// position is the open position on symbol, if any. One-way mode allows at most one.
func (h holding) position(symbol string) (store.FuturesPosition, bool) {
	for _, p := range h.state.Positions {
		if p.Symbol == symbol && p.ClosedAt == nil && p.Quantity.IsPositive() {
			return p, true
		}
	}
	return store.FuturesPosition{}, false
}

func (h holding) symbolState(symbol string) SymbolState {
	var st SymbolState
	if pos, ok := h.position(symbol); ok {
		if _, mine := h.bot[pos.ID]; mine {
			st.BotSide = pos.Side
		} else {
			st.Manual = true
		}
	}
	for _, o := range h.state.OpenOrders {
		if o.Symbol == symbol && !IsBotOrder(o.ClientOrderID) {
			st.Manual = true
		}
	}
	return st
}

func (h holding) botOrders(symbol string) []store.FuturesOrder {
	var out []store.FuturesOrder
	for _, o := range h.state.OpenOrders {
		if o.Symbol == symbol && IsBotOrder(o.ClientOrderID) {
			out = append(out, o)
		}
	}
	return out
}

// decide applies the rules to one (user, signal) pair and places the entry. It returns the
// decision to record and, when a position is open, the position whose exits are still to be
// placed.
func (b *Bot) decide(
	ctx context.Context, bot store.SignalBotConfig, sig store.MarketSignal,
) (store.SignalBotDecision, *store.FuturesPosition, error) {
	dec := store.SignalBotDecision{
		ClerkUserID: bot.ClerkUserID, EventID: sig.EventID, Symbol: sig.Symbol,
		Timeframe: sig.Timeframe, Direction: sig.Direction,
	}
	skip := func(reason, msg string) (store.SignalBotDecision, *store.FuturesPosition, error) {
		dec.Status, dec.Reason, dec.Message = StatusSkipped, reason, msg
		return dec, nil, nil
	}
	fail := func(reason, msg string) (store.SignalBotDecision, *store.FuturesPosition, error) {
		dec.Status, dec.Reason, dec.Message = StatusFailed, reason, msg
		return dec, nil, nil
	}

	// A signal whose entry already exists is a resume after a crash between the entry and
	// the decision. It goes straight to recording the position, whatever its age: the
	// position is open and only a decision makes it the bot's.
	prior, found, err := b.trader.Find(ctx, bot.ClerkUserID, OrderID(sig.EventID, LegEntry))
	if r, ok := rejection(err); ok {
		return fail(ReasonRejected, r.Message)
	}
	if err != nil {
		return dec, nil, err
	}
	if found {
		_, reversed, err := b.trader.Find(ctx, bot.ClerkUserID, OrderID(sig.EventID, LegClose))
		if err != nil {
			return dec, nil, err
		}
		return b.afterEntry(ctx, bot, dec, prior, reversed)
	}
	// Likewise a close-only that was placed before a crash: the position is already gone, and
	// deciding again would open one.
	if _, closed, err := b.trader.Find(ctx, bot.ClerkUserID, OrderID(sig.EventID, LegCloseOnly)); err != nil {
		return dec, nil, err
	} else if closed {
		return b.closedOnly(ctx, bot.ClerkUserID, dec, nil)
	}

	if sig.CatchUp || b.now().Sub(sig.DetectedAt) > b.maxAge {
		return skip(ReasonStaleSignal, "")
	}
	h, err := b.holding(ctx, bot.ClerkUserID)
	if errors.Is(err, store.ErrPaperAccountNotFound) {
		return fail(ReasonWalletUnfunded, "no paper futures wallet yet; open the futures workspace and transfer USDT")
	}
	if err != nil {
		return dec, nil, err
	}
	cfg := ConfigFromStore(bot)
	filtered := EntryFilter(sig, cfg)
	action, reason := Decide(sig.Direction, filtered != "", h.symbolState(sig.Symbol), cfg)
	if action == ActionSkip || action == ActionHold {
		if reason == ReasonEntryFiltered {
			return skip(reason, filtered)
		}
		return skip(reason, "")
	}
	if action == ActionClose {
		pos, _ := h.position(sig.Symbol)
		if _, err := b.trader.Place(ctx, bot.ClerkUserID, paperfutures.OrderRequest{
			Symbol: pos.Symbol, Side: paperfutures.ClosePositionSide(pos.Engine()), Type: paperfutures.TypeMarket,
			Quantity: pos.Quantity, ReduceOnly: true,
		}, OrderID(sig.EventID, LegCloseOnly)); err != nil {
			if r, ok := rejection(err); ok {
				return fail(ReasonRejected, "closing the "+string(pos.Side)+" position: "+r.Message)
			}
			return dec, nil, err
		}
		return b.closedOnly(ctx, bot.ClerkUserID, dec, h.botOrders(pos.Symbol))
	}

	symbol, rules, err := b.trader.Rules(ctx, sig.Symbol)
	if err != nil {
		if r, ok := rejection(err); ok && r.Code == paperfutures.ErrSymbolUnavailable.Code {
			return skip(ReasonNotPerpetual, "")
		}
		return dec, nil, err
	}
	if action == ActionOpen && len(h.bot) >= bot.MaxPositions {
		return skip(ReasonMaxPositions, fmt.Sprintf("%d of %d bot positions open", len(h.bot), bot.MaxPositions))
	}
	last, ok, err := b.trader.FreshLast(ctx, symbol)
	if err != nil {
		return dec, nil, err
	}
	if !ok {
		return skip(ReasonPriceUnavailable, "")
	}
	maintPct := fallbackMaintPct
	if len(rules.Brackets.Tiers) > 0 {
		maintPct = rules.Brackets.Tiers[0].MaintMarginRate.Mul(hundred)
	}
	if limit := LiquidationLimitPct(bot.Leverage, maintPct); !bot.StopLossPct.LessThan(limit) {
		return skip(ReasonStopBeyondLiquidation,
			fmt.Sprintf("stop-loss %s%% is not below %s%% at %dx on %s", bot.StopLossPct, limit.Round(2), bot.Leverage, symbol))
	}
	qty, ok := Quantity(bot.MarginUSDT, bot.Leverage, last.Price, rules.Filters)
	if !ok {
		return skip(ReasonBelowMinNotional, "")
	}

	if action == ActionReverse {
		// Close first: if the close is refused, the old position keeps its exits.
		pos, _ := h.position(symbol)
		if _, err := b.trader.Place(ctx, bot.ClerkUserID, paperfutures.OrderRequest{
			Symbol: symbol, Side: paperfutures.ClosePositionSide(pos.Engine()), Type: paperfutures.TypeMarket,
			Quantity: pos.Quantity, ReduceOnly: true,
		}, OrderID(sig.EventID, LegClose)); err != nil {
			if r, ok := rejection(err); ok {
				return fail(ReasonRejected, "closing the "+string(pos.Side)+" position: "+r.Message)
			}
			return dec, nil, err
		}
	}
	// Leftover bot orders on the symbol (the old position's exits, or a closed position's
	// losing exit) must go before the new position exists, or they would close it.
	if err := b.cancelBotOrders(ctx, bot.ClerkUserID, h.botOrders(symbol)); err != nil {
		return dec, nil, err
	}
	if _, _, err := b.trader.SetLeverage(ctx, bot.ClerkUserID, symbol, bot.Leverage); err != nil {
		if r, ok := rejection(err); ok {
			return fail(ReasonRejected, "setting leverage: "+r.Message)
		}
		return dec, nil, err
	}
	res, err := b.trader.Place(ctx, bot.ClerkUserID, paperfutures.OrderRequest{
		Symbol: symbol, Side: EntrySide(sig.Direction), Type: paperfutures.TypeMarket, Quantity: qty,
	}, OrderID(sig.EventID, LegEntry))
	if err != nil {
		if r, ok := rejection(err); ok {
			if r.Code == paperfutures.ErrInsufficientMargin.Code || r.Code == papertrade.ErrInsufficientBalance.Code {
				return fail(ReasonWalletUnfunded, r.Message)
			}
			return fail(ReasonRejected, r.Message)
		}
		return dec, nil, err
	}
	return b.afterEntry(ctx, bot, dec, res, action == ActionReverse)
}

// closedOnly finishes a close-only decision: the position's remaining bot exits are cancelled
// (any missed here are orphans the reconcile sweep cancels) and nothing is opened.
func (b *Bot) closedOnly(
	ctx context.Context, owner string, dec store.SignalBotDecision, leftover []store.FuturesOrder,
) (store.SignalBotDecision, *store.FuturesPosition, error) {
	if err := b.cancelBotOrders(ctx, owner, leftover); err != nil {
		return dec, nil, err
	}
	dec.Status = StatusClosed
	return dec, nil, nil
}

// afterEntry turns a filled entry into an OPENED or REVERSED decision with its exit prices,
// and returns the position still to protect (nil when it has already closed).
func (b *Bot) afterEntry(
	ctx context.Context, bot store.SignalBotConfig, dec store.SignalBotDecision,
	res store.FuturesOrderResult, reversed bool,
) (store.SignalBotDecision, *store.FuturesPosition, error) {
	if len(res.Fills) == 0 {
		dec.Status, dec.Reason, dec.Message = StatusFailed, ReasonRejected, "the entry did not fill"
		return dec, nil, nil
	}
	positionID := res.Fills[len(res.Fills)-1].PositionID
	dec.Status, dec.PositionID = StatusOpened, &positionID
	if reversed {
		dec.Status = StatusReversed
	}

	// Read the position back: a replayed entry carries no position, and the exits are priced
	// from the position's average entry.
	state, err := b.accounts.State(ctx, bot.ClerkUserID)
	if err != nil {
		return dec, nil, err
	}
	var pos *store.FuturesPosition
	for i := range state.Positions {
		if state.Positions[i].ID == positionID {
			pos = &state.Positions[i]
		}
	}
	if pos == nil {
		dec.Message = "position already closed"
		return dec, nil, nil
	}
	_, rules, err := b.trader.Rules(ctx, pos.Symbol)
	if err != nil {
		return dec, nil, err
	}
	stop, tp := ExitPrices(pos.Side, pos.EntryPrice, bot.StopLossPct, bot.TakeProfitPct, rules.Filters.TickSize)
	dec.EntryPrice = decimal.NewNullDecimal(pos.EntryPrice)
	dec.StopPrice = decimal.NewNullDecimal(stop)
	dec.TakeProfitPrice = decimal.NewNullDecimal(tp)
	return dec, pos, nil
}

// protect places a recorded position's exits and returns the decision's final status. An
// exit the engine refuses for another reason stays missing until the reconcile sweep places
// it.
func (b *Bot) protect(ctx context.Context, dec store.SignalBotDecision, pos store.FuturesPosition) (string, error) {
	flattened, err := b.placeExits(ctx, dec.ClerkUserID, dec.EventID, pos, dec.StopPrice.Decimal, dec.TakeProfitPrice.Decimal, nil)
	if _, ok := rejection(err); ok || errors.Is(err, errExitNotLive) {
		b.log.Warn("signalbot exit not placed; the reconcile sweep retries it",
			slog.String("owner", dec.ClerkUserID), slog.String("symbol", pos.Symbol), slog.String("error", err.Error()))
		return dec.Status, nil
	}
	if err != nil {
		return dec.Status, err
	}
	if !flattened {
		return dec.Status, nil
	}
	if err := b.store.UpdateOutcome(ctx, dec.ClerkUserID, dec.EventID, StatusFailed, ReasonExitWouldTrigger,
		"the price moved past an exit before it could be placed; the position was closed at market"); err != nil {
		return dec.Status, err
	}
	return StatusFailed, nil
}

// cancelBotOrders cancels the given orders; one that is no longer open is already done.
func (b *Bot) cancelBotOrders(ctx context.Context, owner string, orders []store.FuturesOrder) error {
	for _, o := range orders {
		if _, err := b.trader.Cancel(ctx, owner, o.ID); err != nil && !errors.Is(err, papertrade.ErrOrderNotOpen) {
			return err
		}
	}
	return nil
}

// placeExits places whichever of the stop-loss and take-profit is missing from open. When
// the engine refuses one because the price is already past it, the position is closed at
// market instead and flattened is true.
func (b *Bot) placeExits(
	ctx context.Context, owner, eventID string, pos store.FuturesPosition, stop, tp decimal.Decimal,
	open []store.FuturesOrder,
) (flattened bool, err error) {
	have := map[paperfutures.OrderType]bool{}
	for _, o := range open {
		have[o.Type] = true
	}
	closeSide := paperfutures.ClosePositionSide(pos.Engine())
	for _, leg := range []struct {
		kind  paperfutures.OrderType
		price decimal.Decimal
		id    string
	}{
		{paperfutures.TypeStopMarket, stop, OrderID(eventID, LegStopLoss)},
		{paperfutures.TypeTakeProfitMarket, tp, OrderID(eventID, LegTakeProfit)},
	} {
		if have[leg.kind] {
			continue
		}
		res, err := b.trader.Place(ctx, owner, paperfutures.OrderRequest{
			Symbol: pos.Symbol, Side: closeSide, Type: leg.kind, StopPrice: leg.price,
			WorkingType: paperfutures.MarkPrice, ClosePosition: true,
		}, leg.id)
		if errors.Is(err, paperfutures.ErrWouldTriggerImmediately) {
			return true, b.flatten(ctx, owner, eventID, pos)
		}
		if err != nil {
			return false, err
		}
		if res.Order.Status != store.FuturesStatusNew {
			return false, fmt.Errorf("%w: %s is %s", errExitNotLive, leg.id, res.Order.Status)
		}
	}
	return false, nil
}

// flatten closes a bot position at market and cancels whatever bot orders remain on it.
func (b *Bot) flatten(ctx context.Context, owner, eventID string, pos store.FuturesPosition) error {
	if _, err := b.trader.Place(ctx, owner, paperfutures.OrderRequest{
		Symbol: pos.Symbol, Side: paperfutures.ClosePositionSide(pos.Engine()), Type: paperfutures.TypeMarket,
		Quantity: pos.Quantity, ReduceOnly: true,
	}, OrderID(eventID, LegFlatten)); err != nil {
		return err
	}
	state, err := b.accounts.State(ctx, owner)
	if err != nil {
		return err
	}
	return b.cancelBotOrders(ctx, owner, (holding{state: state}).botOrders(pos.Symbol))
}

// reconcile cancels bot orders on symbols where the bot holds no position, and re-places
// missing exits of the positions it does hold.
func (b *Bot) reconcile(ctx context.Context, bot store.SignalBotConfig, c *cycle) error {
	h, err := b.holding(ctx, bot.ClerkUserID)
	if errors.Is(err, store.ErrPaperAccountNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	held := map[string]store.FuturesPosition{}
	for _, p := range h.state.Positions {
		if _, mine := h.bot[p.ID]; mine {
			held[p.Symbol] = p
		}
	}
	for _, o := range h.state.OpenOrders {
		if !IsBotOrder(o.ClientOrderID) {
			continue
		}
		if _, ok := held[o.Symbol]; ok {
			continue
		}
		if _, err := b.trader.Cancel(ctx, bot.ClerkUserID, o.ID); err != nil && !errors.Is(err, papertrade.ErrOrderNotOpen) {
			return err
		}
		c.orphans++
	}
	for symbol, pos := range held {
		dec := h.bot[pos.ID]
		open := h.botOrders(symbol)
		if bot.TrailingStop == TrailingEMA7 {
			closed, err := b.trail(ctx, bot, pos, dec, open, c)
			if err != nil {
				return err
			}
			if closed {
				continue
			}
		}
		if len(open) >= 2 || !dec.StopPrice.Valid || !dec.TakeProfitPrice.Valid {
			continue
		}
		flattened, err := b.placeExits(ctx, bot.ClerkUserID, dec.EventID, pos, dec.StopPrice.Decimal, dec.TakeProfitPrice.Decimal, open)
		switch {
		case errors.Is(err, errExitNotLive):
			if !b.deadExits[dec.EventID] {
				b.deadExits[dec.EventID] = true
				b.log.Warn("signalbot position has an exit that was cancelled and is not placed again",
					slog.String("owner", bot.ClerkUserID), slog.String("symbol", symbol), slog.String("error", err.Error()))
			}
			continue
		case err != nil:
			if _, ok := rejection(err); ok {
				// Stale price or a transient refusal: try again next tick.
				b.log.Warn("signalbot exit not placed", slog.String("owner", bot.ClerkUserID),
					slog.String("symbol", symbol), slog.String("error", err.Error()))
				continue
			}
			return err
		case flattened:
			if err := b.store.UpdateOutcome(ctx, bot.ClerkUserID, dec.EventID, StatusFailed, ReasonExitWouldTrigger,
				"the price moved past an exit before it could be placed again; the position was closed at market"); err != nil {
				return err
			}
		}
		c.repaired++
	}
	return nil
}

func rejection(err error) (*papertrade.Error, bool) {
	var r *papertrade.Error
	ok := errors.As(err, &r)
	return r, ok
}
