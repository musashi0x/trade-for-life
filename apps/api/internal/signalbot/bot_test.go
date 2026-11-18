package signalbot

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

var botNow = time.Date(2026, 11, 6, 8, 0, 0, 0, time.UTC)

const owner = "user_1"

// world is an in-memory stand-in for the bot store, the futures account and the trader: one
// user, positions filled at the last price, exits that rest until cancelled.
type world struct {
	signals   []store.MarketSignal
	cursor    int64
	bots      []store.SignalBotConfig
	decisions map[string]store.SignalBotDecision // by event id
	positions []store.FuturesPosition
	orders    []store.FuturesOrder
	byID      map[string]store.FuturesOrderResult // clientOrderId → first result
	last      decimal.Decimal
	stale     bool
	noWallet  bool
	// wouldTrigger makes the engine refuse this exit type as already past its price.
	wouldTrigger  paperfutures.OrderType
	placed        []string // clientOrderIds in placement order, replays excluded
	leverage      map[string]int
	notified      []telegram.BotPositionEvent
	closedBy      map[uuid.UUID]string // position → clientOrderId of its closing fill
	closeNotified map[string]bool      // event id → close announced
	candles       []indicators.Candle  // the cached series GetStored serves
	amended       []decimal.Decimal    // stop prices AmendStop accepted, in order
}

func (w *world) GetStored(context.Context, string, indicators.Timeframe) ([]indicators.Candle, bool) {
	return w.candles, len(w.candles) > 0
}

// AmendStop refuses a stop the last price is already past, as the engine does.
func (w *world) AmendStop(_ context.Context, _ string, order store.FuturesOrder, stop decimal.Decimal) (store.FuturesOrder, error) {
	for i, o := range w.orders {
		if o.ID != order.ID {
			continue
		}
		if o.Status != store.FuturesStatusNew {
			return o, papertrade.ErrOrderNotOpen
		}
		if paperfutures.StopConditionMet(o.Type, o.Side, stop, w.last) {
			return o, paperfutures.ErrWouldTriggerImmediately
		}
		w.orders[i].StopPrice = decimal.NewNullDecimal(stop)
		w.amended = append(w.amended, stop)
		return w.orders[i], nil
	}
	return store.FuturesOrder{}, store.ErrPaperOrderNotFound
}

func (w *world) PublishBotPosition(_ context.Context, ev telegram.BotPositionEvent) error {
	w.notified = append(w.notified, ev)
	return nil
}

func newWorld() *world {
	cfg := DefaultConfig()
	cfg.Enabled = true
	return &world{
		bots:          []store.SignalBotConfig{cfg.Store(owner)},
		decisions:     map[string]store.SignalBotDecision{},
		byID:          map[string]store.FuturesOrderResult{},
		last:          d("2000"),
		leverage:      map[string]int{},
		closedBy:      map[uuid.UUID]string{},
		closeNotified: map[string]bool{},
	}
}

func (w *world) signal(direction string) store.MarketSignal {
	seq := int64(len(w.signals) + 1)
	sig := store.MarketSignal{
		Seq: seq, EventID: "sha256:" + strings.Repeat(string(rune('a'+seq)), 64), Kind: "CROSSOVER_CONFIRMED",
		Symbol: "ETHUSDT", Timeframe: "4h", Direction: direction, DetectedAt: botNow.Add(-time.Minute),
	}
	w.signals = append(w.signals, sig)
	return sig
}

// ---- Store ----

func (w *world) Cursor(context.Context) (int64, error) { return w.cursor, nil }
func (w *world) AdvanceCursor(_ context.Context, seq int64) error {
	w.cursor = max(w.cursor, seq)
	return nil
}
func (w *world) CrossoversAfter(_ context.Context, after int64, _ int) ([]store.MarketSignal, error) {
	var out []store.MarketSignal
	for _, s := range w.signals {
		if s.Seq > after {
			out = append(out, s)
		}
	}
	return out, nil
}
func (w *world) BotsForSignal(_ context.Context, _, tf string) ([]store.SignalBotConfig, error) {
	var out []store.SignalBotConfig
	for _, b := range w.bots {
		if b.Enabled && b.Timeframe == tf {
			out = append(out, b)
		}
	}
	return out, nil
}
func (w *world) EnabledBots(context.Context) ([]store.SignalBotConfig, error) {
	var out []store.SignalBotConfig
	for _, b := range w.bots {
		if b.Enabled {
			out = append(out, b)
		}
	}
	return out, nil
}
func (w *world) DecisionExists(_ context.Context, _, eventID string) (bool, error) {
	_, ok := w.decisions[eventID]
	return ok, nil
}
func (w *world) RecordDecision(_ context.Context, dec store.SignalBotDecision) (bool, error) {
	if _, ok := w.decisions[dec.EventID]; ok {
		return false, nil
	}
	w.decisions[dec.EventID] = dec
	return true, nil
}
func (w *world) UpdateOutcome(_ context.Context, _, eventID, status, reason, message string) error {
	dec := w.decisions[eventID]
	dec.Status, dec.Reason, dec.Message = status, reason, message
	w.decisions[eventID] = dec
	return nil
}
func (w *world) DecisionsForPositions(_ context.Context, _ string, ids []uuid.UUID) ([]store.SignalBotDecision, error) {
	var out []store.SignalBotDecision
	for _, dec := range w.decisions {
		for _, id := range ids {
			if dec.PositionID != nil && *dec.PositionID == id {
				out = append(out, dec)
			}
		}
	}
	return out, nil
}
func (w *world) PruneDecisions(context.Context, time.Time) (int64, error) { return 0, nil }

func (w *world) ClosesToNotify(context.Context, int) ([]store.SignalBotClose, error) {
	var out []store.SignalBotClose
	for _, dec := range w.decisions {
		if (dec.Status != StatusOpened && dec.Status != StatusReversed) || w.closeNotified[dec.EventID] {
			continue
		}
		for _, p := range w.positions {
			if p.ID != *dec.PositionID || p.ClosedAt == nil {
				continue
			}
			reason := store.FuturesCloseClosed
			if p.CloseReason != nil {
				reason = *p.CloseReason
			}
			out = append(out, store.SignalBotClose{
				ClerkUserID: owner, EventID: dec.EventID, Timeframe: dec.Timeframe, Direction: dec.Direction,
				Symbol: p.Symbol, EntryPrice: p.EntryPrice, ExitPrice: w.last, RealizedPnL: p.RealizedPnL,
				Fees: d("0.5"), Leverage: 3, CloseReason: reason, ExitClientOrderID: w.closedBy[p.ID],
				OpenedAt: botNow.Add(-90 * time.Minute), ClosedAt: *p.ClosedAt,
			})
		}
	}
	return out, nil
}

func (w *world) MarkCloseNotified(_ context.Context, _, eventID string) error {
	w.closeNotified[eventID] = true
	return nil
}

// closeBy closes the open position on symbol as clientOrderID's fill would.
func (w *world) closeBy(symbol, clientOrderID string, pnl decimal.Decimal) {
	i := w.openPosition(symbol)
	closed := botNow
	w.positions[i].ClosedAt, w.positions[i].RealizedPnL = &closed, pnl
	w.closedBy[w.positions[i].ID] = clientOrderID
}

// ---- Accounts ----

func (w *world) State(context.Context, string) (store.FuturesAccountState, error) {
	if w.noWallet {
		return store.FuturesAccountState{}, store.ErrPaperAccountNotFound
	}
	var st store.FuturesAccountState
	for _, p := range w.positions {
		if p.ClosedAt == nil {
			st.Positions = append(st.Positions, p)
		}
	}
	for _, o := range w.orders {
		if o.Status == store.FuturesStatusNew {
			st.OpenOrders = append(st.OpenOrders, o)
		}
	}
	return st, nil
}

// ---- Trader ----

func (w *world) Rules(_ context.Context, symbol string) (string, store.FuturesSymbolRules, error) {
	if symbol != "ETHUSDT" {
		return "", store.FuturesSymbolRules{}, paperfutures.ErrSymbolUnavailable
	}
	return symbol, store.FuturesSymbolRules{
		Symbol: symbol, Eligible: true, Filters: ethFilters,
		Brackets: paperfutures.Brackets{Tiers: []paperfutures.Tier{{MaintMarginRate: d("0.004"), MaxLeverage: 100}}},
	}, nil
}

func (w *world) FreshLast(context.Context, string) (paperfutures.PriceSample, bool, error) {
	return paperfutures.PriceSample{Price: w.last, EventTime: botNow.UnixMilli()}, !w.stale, nil
}

func (w *world) Find(_ context.Context, _, id string) (store.FuturesOrderResult, bool, error) {
	res, ok := w.byID[id]
	if ok {
		res.Order = w.order(res.Order.ID)
		res.Created = false
	}
	return res, ok, nil
}

func (w *world) order(id uuid.UUID) store.FuturesOrder {
	for _, o := range w.orders {
		if o.ID == id {
			return o
		}
	}
	return store.FuturesOrder{}
}

func (w *world) openPosition(symbol string) int {
	for i, p := range w.positions {
		if p.Symbol == symbol && p.ClosedAt == nil {
			return i
		}
	}
	return -1
}

func (w *world) Place(ctx context.Context, _ string, req paperfutures.OrderRequest, id string) (store.FuturesOrderResult, error) {
	if res, ok, _ := w.Find(ctx, owner, id); ok {
		return res, nil
	}
	order := store.FuturesOrder{
		ID: uuid.New(), ClientOrderID: id, Symbol: req.Symbol, Side: req.Side, Type: req.Type,
		StopPrice: decimal.NewNullDecimal(req.StopPrice), ClosePosition: req.ClosePosition, Status: store.FuturesStatusNew,
	}
	res := store.FuturesOrderResult{Created: true}
	if req.Type.IsStop() {
		if req.Type == w.wouldTrigger {
			return store.FuturesOrderResult{}, paperfutures.ErrWouldTriggerImmediately
		}
	} else {
		order.Status = store.FuturesStatusFilled
		i := w.openPosition(req.Symbol)
		switch {
		case req.ReduceOnly:
			closed := botNow
			w.positions[i].ClosedAt = &closed
			w.closedBy[w.positions[i].ID] = id
			res.Fills = []store.FuturesFill{{PositionID: w.positions[i].ID}}
		default:
			side := paperfutures.Long
			if req.Side == paperfutures.SideSell {
				side = paperfutures.Short
			}
			pos := store.FuturesPosition{ID: uuid.New(), Symbol: req.Symbol, Side: side, Quantity: req.Quantity, EntryPrice: w.last}
			w.positions = append(w.positions, pos)
			res.Fills = []store.FuturesFill{{PositionID: pos.ID}}
		}
	}
	w.orders = append(w.orders, order)
	res.Order = order
	w.byID[id] = res
	w.placed = append(w.placed, id)
	return res, nil
}

func (w *world) Cancel(_ context.Context, _ string, id uuid.UUID) (store.FuturesOrder, error) {
	for i, o := range w.orders {
		if o.ID == id {
			if o.Status != store.FuturesStatusNew {
				return o, papertrade.ErrOrderNotOpen
			}
			w.orders[i].Status = store.FuturesStatusCanceled
			return w.orders[i], nil
		}
	}
	return store.FuturesOrder{}, store.ErrPaperOrderNotFound
}

func (w *world) SetLeverage(_ context.Context, _, symbol string, leverage int) (string, int, error) {
	w.leverage[symbol] = leverage
	return symbol, 100, nil
}

func (w *world) newBot() *Bot {
	return New(Options{
		Store: w, Accounts: w, Trader: w, Notifier: w, Candles: w, PollInterval: time.Second, MaxSignalAge: 5 * time.Minute,
		Retention: time.Hour, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return botNow },
	})
}

func (w *world) openOrders(symbol string) map[paperfutures.OrderType]store.FuturesOrder {
	out := map[paperfutures.OrderType]store.FuturesOrder{}
	for _, o := range w.orders {
		if o.Symbol == symbol && o.Status == store.FuturesStatusNew {
			out[o.Type] = o
		}
	}
	return out
}

func mustDecision(t *testing.T, w *world, sig store.MarketSignal, status, reason string) store.SignalBotDecision {
	t.Helper()
	dec, ok := w.decisions[sig.EventID]
	if !ok {
		t.Fatalf("no decision for %s", sig.EventID)
	}
	if dec.Status != status || dec.Reason != reason {
		t.Fatalf("decision = %s/%s (%s), want %s/%s", dec.Status, dec.Reason, dec.Message, status, reason)
	}
	return dec
}

// ---- Scenarios ----

func TestUpCrossOpensLongWithBothExits(t *testing.T) {
	w := newWorld()
	sig := w.signal(DirectionUp)
	w.newBot().Tick(context.Background())

	dec := mustDecision(t, w, sig, StatusOpened, "")
	pos := w.positions[w.openPosition("ETHUSDT")]
	if pos.Side != paperfutures.Long || !pos.Quantity.Equal(d("0.15")) || *dec.PositionID != pos.ID {
		t.Fatalf("position = %s %s (%s), want LONG 0.15 owned by the decision", pos.Side, pos.Quantity, pos.ID)
	}
	exits := w.openOrders("ETHUSDT")
	sl, tp := exits[paperfutures.TypeStopMarket], exits[paperfutures.TypeTakeProfitMarket]
	if !sl.StopPrice.Decimal.Equal(d("1960")) || sl.Side != paperfutures.SideSell || !sl.ClosePosition {
		t.Errorf("stop-loss = %+v, want SELL closePosition at 1960", sl)
	}
	if !tp.StopPrice.Decimal.Equal(d("2080")) || tp.Side != paperfutures.SideSell {
		t.Errorf("take-profit = %+v, want SELL at 2080", tp)
	}
	if w.leverage["ETHUSDT"] != 3 || w.cursor != sig.Seq {
		t.Errorf("leverage %d, cursor %d; want 3 and %d", w.leverage["ETHUSDT"], w.cursor, sig.Seq)
	}
}

func TestDownCrossOpensShort(t *testing.T) {
	w := newWorld()
	w.signal(DirectionDown)
	w.newBot().Tick(context.Background())

	pos := w.positions[w.openPosition("ETHUSDT")]
	exits := w.openOrders("ETHUSDT")
	if pos.Side != paperfutures.Short ||
		!exits[paperfutures.TypeStopMarket].StopPrice.Decimal.Equal(d("2040")) ||
		!exits[paperfutures.TypeTakeProfitMarket].StopPrice.Decimal.Equal(d("1920")) ||
		exits[paperfutures.TypeStopMarket].Side != paperfutures.SideBuy {
		t.Fatalf("short = %s with exits %+v, want BUY stop 2040 and take-profit 1920", pos.Side, exits)
	}
}

func TestOppositeSignalReverses(t *testing.T) {
	w := newWorld()
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	long := w.positions[w.openPosition("ETHUSDT")]

	down := w.signal(DirectionDown)
	bot.Tick(context.Background())

	mustDecision(t, w, down, StatusReversed, "")
	if w.positions[0].ClosedAt == nil || w.positions[0].ID != long.ID {
		t.Fatal("the long was not closed")
	}
	short := w.positions[w.openPosition("ETHUSDT")]
	exits := w.openOrders("ETHUSDT")
	if short.Side != paperfutures.Short || len(exits) != 2 || exits[paperfutures.TypeStopMarket].Side != paperfutures.SideBuy {
		t.Fatalf("after reversal: %s with %d exits %+v, want a SHORT with its own two BUY exits", short.Side, len(exits), exits)
	}
	if got := w.placed[len(w.placed)-4]; got != OrderID(down.EventID, LegClose) {
		t.Errorf("close order = %s, want %s first", got, OrderID(down.EventID, LegClose))
	}
}

func TestOppositeSignalClosesOnly(t *testing.T) {
	for _, tt := range []struct {
		name                string
		direction, opposite string
	}{
		{"close mode", TradeBoth, OppositeClose},
		{"reverse into a filtered direction", TradeLong, OppositeReverse},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld()
			w.bots[0].Direction, w.bots[0].OnOpposite = tt.direction, tt.opposite
			w.signal(DirectionUp)
			bot := w.newBot()
			bot.Tick(context.Background())

			down := w.signal(DirectionDown)
			bot.Tick(context.Background())

			dec := mustDecision(t, w, down, StatusClosed, "")
			if dec.PositionID != nil {
				t.Errorf("CLOSED decision names position %v, want none", dec.PositionID)
			}
			if w.positions[0].ClosedAt == nil || w.openPosition("ETHUSDT") != -1 {
				t.Fatal("the long is not closed, or a new position was opened")
			}
			if n := len(w.openOrders("ETHUSDT")); n != 0 {
				t.Errorf("%d bot exits left open, want 0", n)
			}
			if got := w.placed[len(w.placed)-1]; got != OrderID(down.EventID, LegCloseOnly) {
				t.Errorf("last order = %s, want the close-only %s", got, OrderID(down.EventID, LegCloseOnly))
			}
		})
	}
}

func TestOppositeSignalIgnored(t *testing.T) {
	w := newWorld()
	w.bots[0].OnOpposite = OppositeIgnore
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	placed := len(w.placed)

	down := w.signal(DirectionDown)
	bot.Tick(context.Background())

	mustDecision(t, w, down, StatusSkipped, ReasonOppositeIgnored)
	if len(w.placed) != placed || w.positions[w.openPosition("ETHUSDT")].Side != paperfutures.Long {
		t.Error("an ignored signal placed orders or changed the long")
	}
}

func TestFilteredDirectionDoesNotOpen(t *testing.T) {
	w := newWorld()
	w.bots[0].Direction = TradeShort
	up := w.signal(DirectionUp)
	w.newBot().Tick(context.Background())

	mustDecision(t, w, up, StatusSkipped, ReasonDirectionFiltered)
	if len(w.placed) != 0 {
		t.Errorf("placed %v, want nothing", w.placed)
	}
}

func TestSameDirectionHolds(t *testing.T) {
	w := newWorld()
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	again := w.signal(DirectionUp)
	placed := len(w.placed)
	bot.Tick(context.Background())

	mustDecision(t, w, again, StatusSkipped, ReasonSameDirection)
	if len(w.placed) != placed {
		t.Errorf("holding placed %d more orders", len(w.placed)-placed)
	}
}

func TestManualExposureIsUntouched(t *testing.T) {
	w := newWorld()
	manual := store.FuturesPosition{ID: uuid.New(), Symbol: "ETHUSDT", Side: paperfutures.Long, Quantity: d("1"), EntryPrice: d("1900")}
	w.positions = append(w.positions, manual)
	sig := w.signal(DirectionDown)
	w.newBot().Tick(context.Background())

	mustDecision(t, w, sig, StatusSkipped, ReasonManualExposure)
	if len(w.placed) != 0 || w.positions[0].ClosedAt != nil || w.leverage["ETHUSDT"] != 0 {
		t.Fatal("the bot touched a manual position")
	}
}

func TestManualOrderBlocks(t *testing.T) {
	w := newWorld()
	w.orders = append(w.orders, store.FuturesOrder{ID: uuid.New(), ClientOrderID: "mine", Symbol: "ETHUSDT", Status: store.FuturesStatusNew})
	sig := w.signal(DirectionUp)
	w.newBot().Tick(context.Background())
	mustDecision(t, w, sig, StatusSkipped, ReasonManualExposure)
}

func TestStaleAndCatchUpSignalsAreSkipped(t *testing.T) {
	w := newWorld()
	old := w.signal(DirectionUp)
	w.signals[0].DetectedAt = botNow.Add(-10 * time.Minute)
	catchUp := w.signal(DirectionUp)
	w.signals[1].CatchUp = true
	w.newBot().Tick(context.Background())

	mustDecision(t, w, old, StatusSkipped, ReasonStaleSignal)
	mustDecision(t, w, catchUp, StatusSkipped, ReasonStaleSignal)
	if len(w.placed) != 0 || w.cursor != 2 {
		t.Errorf("placed %d orders, cursor %d; want none and 2", len(w.placed), w.cursor)
	}
}

func TestChecksSkipWithReasons(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(*world, *store.MarketSignal)
		status string
		reason string
	}{
		{"not a perpetual", func(_ *world, s *store.MarketSignal) { s.Symbol = "FOOUSDT" }, StatusSkipped, ReasonNotPerpetual},
		{"price stale", func(w *world, _ *store.MarketSignal) { w.stale = true }, StatusSkipped, ReasonPriceUnavailable},
		{"below min notional", func(w *world, _ *store.MarketSignal) { w.bots[0].MarginUSDT = d("1") }, StatusSkipped, ReasonBelowMinNotional},
		{"stop beyond liquidation", func(w *world, _ *store.MarketSignal) {
			w.bots[0].Leverage, w.bots[0].StopLossPct = 20, d("4.7")
		}, StatusSkipped, ReasonStopBeyondLiquidation},
		{"no wallet", func(w *world, _ *store.MarketSignal) { w.noWallet = true }, StatusFailed, ReasonWalletUnfunded},
		{"max positions", func(w *world, _ *store.MarketSignal) { w.bots[0].MaxPositions = 1; w.seedBotPosition("BTCUSDT") }, StatusSkipped, ReasonMaxPositions},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld()
			w.signal(DirectionUp)
			tt.setup(w, &w.signals[0])
			w.newBot().Tick(context.Background())
			mustDecision(t, w, w.signals[0], tt.status, tt.reason)
			if w.openPosition("ETHUSDT") != -1 {
				t.Error("a position was opened")
			}
		})
	}
}

// seedBotPosition gives the user an open bot position on another symbol, with its decision.
func (w *world) seedBotPosition(symbol string) {
	pos := store.FuturesPosition{ID: uuid.New(), Symbol: symbol, Side: paperfutures.Long, Quantity: d("1"), EntryPrice: d("1")}
	w.positions = append(w.positions, pos)
	w.decisions["seed"] = store.SignalBotDecision{EventID: "seed", Status: StatusOpened, PositionID: &pos.ID}
}

func TestResumeAfterCrashBetweenEntryAndDecision(t *testing.T) {
	w := newWorld()
	sig := w.signal(DirectionUp)
	bot := w.newBot()
	// The entry filled, then the worker died before recording anything.
	if _, err := w.Place(context.Background(), owner, paperfutures.OrderRequest{
		Symbol: "ETHUSDT", Side: paperfutures.SideBuy, Type: paperfutures.TypeMarket, Quantity: d("0.15"),
	}, OrderID(sig.EventID, LegEntry)); err != nil {
		t.Fatal(err)
	}
	// Restarted much later: the signal is now stale, which must not orphan the position.
	w.signals[0].DetectedAt = botNow.Add(-time.Hour)
	bot.Tick(context.Background())

	dec := mustDecision(t, w, sig, StatusOpened, "")
	open := 0
	for _, p := range w.positions {
		if p.ClosedAt == nil {
			open++
		}
	}
	if open != 1 || len(w.openOrders("ETHUSDT")) != 2 || *dec.PositionID != w.positions[0].ID {
		t.Fatalf("resume left %d positions and %d exits, want one position with both exits", open, len(w.openOrders("ETHUSDT")))
	}
}

func TestReconcileCancelsOrphanedExit(t *testing.T) {
	w := newWorld()
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	// The take-profit fires: the position closes, the stop stays open.
	tp := w.openOrders("ETHUSDT")[paperfutures.TypeTakeProfitMarket]
	for i := range w.orders {
		if w.orders[i].ID == tp.ID {
			w.orders[i].Status = store.FuturesStatusFilled
		}
	}
	closed := botNow
	w.positions[0].ClosedAt = &closed

	bot.Tick(context.Background())
	if n := len(w.openOrders("ETHUSDT")); n != 0 {
		t.Fatalf("%d bot orders still open on a flat symbol, want 0", n)
	}
}

func TestReconcileRepairsMissingExit(t *testing.T) {
	w := newWorld()
	sig := w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	// Lose the stop as if the worker died after recording the decision.
	sl := w.openOrders("ETHUSDT")[paperfutures.TypeStopMarket]
	for i := range w.orders {
		if w.orders[i].ID == sl.ID {
			w.orders = append(w.orders[:i], w.orders[i+1:]...)
			break
		}
	}
	delete(w.byID, OrderID(sig.EventID, LegStopLoss))

	bot.Tick(context.Background())
	if got := w.openOrders("ETHUSDT")[paperfutures.TypeStopMarket]; got.ClientOrderID != OrderID(sig.EventID, LegStopLoss) {
		t.Fatalf("stop after reconcile = %q, want %q", got.ClientOrderID, OrderID(sig.EventID, LegStopLoss))
	}
}

func TestExitWouldTriggerFlattens(t *testing.T) {
	w := newWorld()
	w.wouldTrigger = paperfutures.TypeTakeProfitMarket
	sig := w.signal(DirectionUp)
	w.newBot().Tick(context.Background())

	mustDecision(t, w, sig, StatusFailed, ReasonExitWouldTrigger)
	if w.openPosition("ETHUSDT") != -1 || len(w.openOrders("ETHUSDT")) != 0 {
		t.Fatal("the position or its stop survived a refused take-profit")
	}
}

func TestNotifiesOnlyOpenedPositions(t *testing.T) {
	w := newWorld()
	up := w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	if len(w.notified) != 1 {
		t.Fatalf("after open: %d notifications, want 1", len(w.notified))
	}
	want := telegram.BotPositionEvent{
		Kind: telegram.BotKindOpen, UserID: owner, EventID: up.EventID, Symbol: "ETHUSDT", Timeframe: "4h", Direction: DirectionUp,
		Leverage: 3, Quantity: "0.15", Entry: "2000", Stop: "1960", TakeProfit: "2080",
	}
	if w.notified[0] != want {
		t.Errorf("event = %+v, want %+v", w.notified[0], want)
	}

	w.signal(DirectionUp) // holds
	bot.Tick(context.Background())
	w.cursor = 0 // replay: decisions exist, nothing new
	bot.Tick(context.Background())
	if len(w.notified) != 1 {
		t.Fatalf("after hold and replay: %d notifications, want 1", len(w.notified))
	}

	w.signal(DirectionDown)
	bot.Tick(context.Background())
	if len(w.notified) != 2 || !w.notified[1].Reversed || w.notified[1].Direction != DirectionDown {
		t.Fatalf("after reversal: %+v, want a second, reversed DOWN event", w.notified)
	}

	flat := newWorld()
	flat.wouldTrigger = paperfutures.TypeTakeProfitMarket
	flat.signal(DirectionUp)
	flat.newBot().Tick(context.Background())
	if len(flat.notified) != 0 {
		t.Errorf("a flattened position was announced: %+v", flat.notified)
	}
}

func TestNotifiesCloses(t *testing.T) {
	w := newWorld()
	up := w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	w.closeBy("ETHUSDT", OrderID(up.EventID, LegTakeProfit), d("8"))
	bot.Tick(context.Background())
	bot.Tick(context.Background()) // announced once only

	closes := func() []telegram.BotPositionEvent {
		var out []telegram.BotPositionEvent
		for _, ev := range w.notified {
			if ev.IsClose() {
				out = append(out, ev)
			}
		}
		return out
	}
	got := closes()
	want := telegram.BotPositionEvent{
		Kind: telegram.BotKindClose, UserID: owner, EventID: up.EventID, Symbol: "ETHUSDT", Timeframe: "4h",
		Direction: DirectionUp, Leverage: 3, Entry: "2000", Exit: "2000", CloseKind: telegram.BotCloseTakeProfit,
		NetPnL: "7.5", Fees: "0.5", HeldSeconds: 5400,
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("take-profit close: %+v, want exactly %+v", got, want)
	}

	// A reversal closes the long through the bot's own close order; the next tick announces it.
	w.signal(DirectionUp)
	bot.Tick(context.Background())
	long := w.signals[len(w.signals)-1]
	w.signal(DirectionDown)
	bot.Tick(context.Background())
	bot.Tick(context.Background())
	if got := closes(); len(got) != 2 || got[1].EventID != long.EventID || got[1].CloseKind != telegram.BotCloseReversed {
		t.Fatalf("reversal close: %+v, want a REVERSED close of %s", got, long.EventID)
	}

	// A reset is marked without a message.
	reset := store.FuturesCloseReset
	i := w.openPosition("ETHUSDT")
	closed := botNow
	w.positions[i].ClosedAt, w.positions[i].CloseReason = &closed, &reset
	bot.Tick(context.Background())
	short := w.signals[len(w.signals)-1]
	if len(closes()) != 2 || !w.closeNotified[short.EventID] {
		t.Fatalf("reset: %d closes, marked %v; want no new message and the close marked", len(closes()), w.closeNotified[short.EventID])
	}
}

func TestCloseKind(t *testing.T) {
	id := func(leg string) string { return OrderID("sha256:"+strings.Repeat("a", 64), leg) }
	for _, tt := range []struct {
		reason, order, want string
	}{
		{store.FuturesCloseClosed, id(LegStopLoss), telegram.BotCloseStopLoss},
		{store.FuturesCloseClosed, id(LegTakeProfit), telegram.BotCloseTakeProfit},
		{store.FuturesCloseClosed, id(LegClose), telegram.BotCloseReversed},
		{store.FuturesCloseClosed, id(LegCloseOnly), telegram.BotCloseSignal},
		{store.FuturesCloseClosed, "web-123", telegram.BotCloseManual},
		{store.FuturesCloseClosed, "", telegram.BotCloseManual},
		{store.FuturesCloseLiquidated, "", telegram.BotCloseLiquidated},
		{store.FuturesCloseDelisted, "", telegram.BotCloseDelisted},
		{store.FuturesCloseClosed, id(LegTrailClose), telegram.BotCloseTrailing},
	} {
		if got := CloseKind(store.SignalBotClose{CloseReason: tt.reason, ExitClientOrderID: tt.order}); got != tt.want {
			t.Errorf("CloseKind(%s, %q) = %s, want %s", tt.reason, tt.order, got, tt.want)
		}
	}
	// A stop-loss that closed in profit was trailed there.
	for _, tt := range []struct {
		direction, exit, want string
	}{
		{DirectionUp, "105", telegram.BotCloseTrailing},
		{DirectionUp, "98", telegram.BotCloseStopLoss},
		{DirectionDown, "95", telegram.BotCloseTrailing},
		{DirectionDown, "102", telegram.BotCloseStopLoss},
	} {
		cl := store.SignalBotClose{CloseReason: store.FuturesCloseClosed, ExitClientOrderID: id(LegStopLoss),
			Direction: tt.direction, EntryPrice: d("100"), ExitPrice: d(tt.exit)}
		if got := CloseKind(cl); got != tt.want {
			t.Errorf("CloseKind(stop-loss, %s, exit %s) = %s, want %s", tt.direction, tt.exit, got, tt.want)
		}
	}
}

func TestReplayedSignalPlacesNothingTwice(t *testing.T) {
	w := newWorld()
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	placed := len(w.placed)
	w.cursor = 0 // as if the cursor write was lost
	bot.Tick(context.Background())
	if len(w.placed) != placed {
		t.Fatalf("replay placed %d more orders", len(w.placed)-placed)
	}
}

// flatCandles is n 4h candles closing at price, the last one opening at lastOpen.
func flatCandles(n int, lastOpen int64, price float64) []indicators.Candle {
	out := make([]indicators.Candle, n)
	for i := range out {
		out[i] = indicators.Candle{OpenTime: lastOpen - int64(n-1-i)*4*3_600_000, Close: price}
	}
	return out
}

func TestTrailingStopFollowsEMA7(t *testing.T) {
	w := newWorld()
	w.bots[0].TrailingStop = TrailingEMA7
	w.signal(DirectionUp)
	bot := w.newBot()
	ctx := context.Background()
	bot.Tick(ctx) // opens a long at 2000, stop 1960

	stopPrice := func() string { return w.openOrders("ETHUSDT")[paperfutures.TypeStopMarket].StopPrice.Decimal.String() }
	if got := stopPrice(); got != "1960" {
		t.Fatalf("initial stop %s, want 1960", got)
	}

	// The candle closes with EMA7 at 2100 and the price above it: the stop rises to EMA7.
	open := botNow.UnixMilli()
	w.candles, w.last = flatCandles(10, open, 2100), d("2150")
	bot.Tick(ctx)
	if got := stopPrice(); got != "2100" {
		t.Fatalf("stop after the first close %s, want 2100", got)
	}
	// The same candle is applied once.
	bot.Tick(ctx)
	if len(w.amended) != 1 {
		t.Fatalf("amended %d times, want 1", len(w.amended))
	}

	// EMA7 falls: the stop stays.
	open += 4 * 3_600_000
	w.candles = append(w.candles, indicators.Candle{OpenTime: open, Close: 2000})
	bot.Tick(ctx)
	if got := stopPrice(); got != "2100" {
		t.Fatalf("stop after a falling EMA %s, want 2100", got)
	}

	// EMA7 rises above the price: the stop cannot move there, so the position closes.
	open += 4 * 3_600_000
	w.candles = append(w.candles, indicators.Candle{OpenTime: open, Close: 2600})
	w.last = d("2120")
	bot.Tick(ctx)
	if i := w.openPosition("ETHUSDT"); i != -1 {
		t.Fatal("position still open after the close beyond the trailing stop")
	}
	if len(w.openOrders("ETHUSDT")) != 0 {
		t.Errorf("bot orders left open: %v", w.openOrders("ETHUSDT"))
	}
	if got := w.placed[len(w.placed)-1]; !strings.HasSuffix(got, "-"+LegTrailClose) {
		t.Errorf("closing order %s, want the %s leg", got, LegTrailClose)
	}
}

// A candle that closed before the entry does not trail: the first move waits for the next close.
func TestTrailingStopWaitsForACandleAfterEntry(t *testing.T) {
	w := newWorld()
	w.bots[0].TrailingStop = TrailingEMA7
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	i := w.openPosition("ETHUSDT")
	w.positions[i].OpenedAt = botNow
	// The newest cached 4h candle closes exactly at the entry.
	w.candles, w.last = flatCandles(10, botNow.Add(-4*time.Hour).UnixMilli(), 2100), d("2150")
	bot.Tick(context.Background())
	if len(w.amended) != 0 {
		t.Fatalf("trailed on a candle that closed at the entry: %v", w.amended)
	}
	w.candles = append(w.candles, indicators.Candle{OpenTime: botNow.UnixMilli(), Close: 2100})
	bot.Tick(context.Background())
	if len(w.amended) != 1 {
		t.Fatalf("amended %d times after the first candle closed past the entry, want 1", len(w.amended))
	}
}

// The trail follows the timeframe of the signal that opened the position, not a later setting.
func TestTrailingStopUsesTheDecisionTimeframe(t *testing.T) {
	w := newWorld()
	w.bots[0].TrailingStop = TrailingEMA7
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	w.bots[0].Timeframe = "1d"
	// A 4h candle that opened at the entry and has closed: past the entry on 4h, not on 1d.
	i := w.openPosition("ETHUSDT")
	w.positions[i].OpenedAt = botNow.Add(-time.Hour)
	w.candles, w.last = flatCandles(10, botNow.Add(-time.Hour).UnixMilli(), 2100), d("2150")
	bot.Tick(context.Background())
	if len(w.amended) != 1 {
		t.Fatalf("amended %d times, want 1 (trailing on the 4h decision)", len(w.amended))
	}
}

func TestTrailingStopOffLeavesStop(t *testing.T) {
	w := newWorld()
	w.signal(DirectionUp)
	bot := w.newBot()
	bot.Tick(context.Background())
	w.candles, w.last = flatCandles(10, botNow.UnixMilli(), 2100), d("2150")
	bot.Tick(context.Background())
	if len(w.amended) != 0 {
		t.Fatalf("a bot without trailing amended its stop: %v", w.amended)
	}
}

func TestTrailStop(t *testing.T) {
	tick := d("0.01")
	tests := []struct {
		side          paperfutures.PositionSide
		current, ema7 string
		want          string
		move          bool
	}{
		{paperfutures.Long, "98", "99.004", "99", true},
		{paperfutures.Long, "98", "97", "97", false},
		{paperfutures.Long, "98", "98", "98", false},
		{paperfutures.Short, "102", "101.006", "101.01", true},
		{paperfutures.Short, "102", "103", "103", false},
	}
	for _, tt := range tests {
		got, move := TrailStop(tt.side, d(tt.current), d(tt.ema7), tick)
		if move != tt.move || (move && got.String() != tt.want) {
			t.Errorf("TrailStop(%s, %s, %s) = %s %v, want %s %v", tt.side, tt.current, tt.ema7, got, move, tt.want, tt.move)
		}
	}
}
