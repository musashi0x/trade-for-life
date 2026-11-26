//go:build integration

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

type tradeEnv struct {
	ctx     context.Context
	db      *store.DB
	futures *store.PaperFuturesStore
	prices  *prices.FuturesStore
	trader  *paperapi.FuturesTrader
	src     *commandSource
	symbol  string
	user    string
}

// newTradeEnv sets up a test symbol and a user with 1000 USDT in the futures wallet, against
// the docker-compose Postgres and Redis.
func newTradeEnv(t *testing.T, symbol string) *tradeEnv {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable"
	}
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Skipf("postgres unreachable: %v", err)
	}
	t.Cleanup(db.Close)
	rdb := redis.NewClient(&redis.Options{Addr: "localhost:56379", DB: 13})
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("redis unreachable: %v", err)
	}
	_ = rdb.FlushDB(ctx)
	t.Cleanup(func() { _ = rdb.FlushDB(ctx); _ = rdb.Close() })

	valid := func(v string) decimal.NullDecimal { return decimal.NullDecimal{Decimal: d(v), Valid: true} }
	if err := dbgen.New(db.Pool).UpsertFuturesSymbol(ctx, dbgen.UpsertFuturesSymbolParams{
		Symbol: symbol, BaseAsset: strings.TrimSuffix(symbol, "USDT"), QuoteAsset: "USDT", Eligible: true,
		TickSize: valid("0.1"), MinPrice: valid("0.1"), MaxPrice: valid("1000000"),
		StepSize: valid("0.001"), MinQty: valid("0.001"), MaxQty: valid("1000"),
		MarketStepSize: valid("0.001"), MarketMinQty: valid("0.001"), MarketMaxQty: valid("1000"),
		MinNotional: valid("5"),
	}); err != nil {
		t.Fatal(err)
	}
	user := "test-tg-trade-" + uuid.NewString()
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = db.Pool.Exec(bg, `DELETE FROM watchlists WHERE clerk_user_id = $1`, user)
		_, _ = db.Pool.Exec(bg, `DELETE FROM user_settings WHERE clerk_user_id = $1`, user)
		_, _ = db.Pool.Exec(bg, `DELETE FROM futures_symbols WHERE symbol = $1`, symbol)
	})
	if err := store.NewAccountStore(db).EnsureUserSettings(ctx, user); err != nil {
		t.Fatal(err)
	}
	futuresStore := store.NewPaperFuturesStore(db)
	if err := futuresStore.EnsureWallet(ctx, user, d("10000")); err != nil {
		t.Fatal(err)
	}
	if _, err := futuresStore.Transfer(ctx, user, store.TransferParams{Direction: store.TransferSpotToFutures, Amount: d("1000")}); err != nil {
		t.Fatal(err)
	}
	futuresPrices := prices.NewFuturesStore(rdb, time.Now)
	trader := paperapi.NewFuturesTrader(paperapi.FuturesOptions{
		Store: futuresStore, Prices: futuresPrices,
		Config: paperapi.FuturesConfig{
			StartingBalance: d("10000"), Fees: paperfutures.FeeSchedule{Maker: d("0.0002"), Taker: d("0.0005")},
			DefaultLeverage: 20, PriceStaleAfter: 10 * time.Second, MaxOpenOrders: 50,
		},
	})
	e := &tradeEnv{ctx: ctx, db: db, futures: futuresStore, prices: futuresPrices, trader: trader, symbol: symbol, user: user,
		src: &commandSource{futures: futuresStore, trader: trader, marks: futuresPrices, defaultLeverage: 20,
			staleAfter: 10 * time.Second, now: time.Now}}
	e.publish("1000")
	return e
}

func (e *tradeEnv) publish(price string) {
	now := time.Now().UnixMilli()
	_ = e.prices.WriteMarks(e.ctx, []binance.MarkSample{{Symbol: e.symbol, MarkPrice: d(price), EventTime: now}}, nil)
	_ = e.prices.WritePrices(e.ctx, []binance.PriceSample{{Symbol: e.symbol, Price: d(price), EventTime: now}}, nil)
}

// do previews then executes one action, as a Confirm press would.
func (e *tradeEnv) do(t *testing.T, a telegram.TradeAction) (telegram.TradeAction, telegram.TradeResult, error) {
	t.Helper()
	if _, err := e.src.PreviewTrade(e.ctx, e.user, &a); err != nil {
		return a, telegram.TradeResult{}, err
	}
	r, err := e.src.ExecuteTrade(e.ctx, e.user, a, telegram.ClientOrderID(uuid.NewString()[:24], a.Kind))
	return a, r, err
}

func (e *tradeEnv) orders(t *testing.T) []store.FuturesOrder {
	t.Helper()
	state, err := e.futures.State(e.ctx, e.user)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.FuturesOrder
	for _, o := range state.OpenOrders {
		if o.Symbol == e.symbol {
			out = append(out, o)
		}
	}
	return out
}

func refused(t *testing.T, err error, want string) {
	t.Helper()
	var r telegram.Refusal
	if !errors.As(err, &r) || !strings.Contains(r.Error(), want) {
		t.Fatalf("err = %v, want a refusal containing %q", err, want)
	}
}

func TestChatTradingManualPosition(t *testing.T) {
	e := newTradeEnv(t, "ZZTGUSDT")
	sym := e.symbol

	_, r, err := e.do(t, telegram.TradeAction{Kind: telegram.TradeOpen, Symbol: strings.ToLower(sym), Side: "LONG", Margin: "100", Leverage: 5})
	if err != nil || r.Quantity != "0.5" || r.Leverage != 5 {
		t.Fatalf("open = %+v, %v; want 0.5 at 5x", r, err)
	}
	_, _, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeOpen, Symbol: sym, Side: "SHORT", Margin: "100"})
	refused(t, err, "Đang có vị thế")

	// Stop-loss: placed new, then moved in place.
	if _, r, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeStopLoss, Symbol: sym, Price: "950"}); err != nil || r.Trigger != "950" {
		t.Fatalf("sl 950 = %+v, %v", r, err)
	}
	first := e.orders(t)
	if _, r, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeStopLoss, Symbol: sym, Price: "960"}); err != nil || r.Trigger != "960" {
		t.Fatalf("sl 960 = %+v, %v", r, err)
	}
	if moved := e.orders(t); len(first) != 1 || len(moved) != 1 || moved[0].ID != first[0].ID || !strings.HasPrefix(moved[0].ClientOrderID, "tg-") {
		t.Fatalf("stop orders before %+v, after %+v: want one tg- stop amended in place", first, moved)
	}
	_, _, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeTakeProfit, Symbol: sym, Price: "990"})
	refused(t, err, "kích hoạt ngay")

	// Partial close, then a press for a position that is no longer the one previewed.
	if _, r, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeClose, Symbol: sym, Percent: 50}); err != nil || r.Quantity != "0.25" || r.Remaining != "0.25" {
		t.Fatalf("close 50%% = %+v, %v", r, err)
	}
	stale := telegram.TradeAction{Kind: telegram.TradeClose, Symbol: sym, Percent: 100, PositionID: uuid.NewString()}
	_, err = e.src.ExecuteTrade(e.ctx, e.user, stale, telegram.ClientOrderID("000000000000000000000000", telegram.TradeClose))
	refused(t, err, "đã thay đổi")

	// A full close also cancels the chat's stop, so the symbol is free again.
	if _, r, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeClose, Symbol: sym, Percent: 100}); err != nil || r.Remaining != "" || r.ExitsLeft {
		t.Fatalf("close all = %+v, %v", r, err)
	}
	if left := e.orders(t); len(left) != 0 {
		t.Fatalf("orders left after a full close: %+v", left)
	}
	_, _, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeClose, Symbol: sym})
	refused(t, err, "Không có vị thế")

	// An open is refused while any order rests on the symbol.
	if _, err := e.trader.Place(e.ctx, e.user, paperfutures.OrderRequest{
		Symbol: sym, Side: paperfutures.SideBuy, Type: paperfutures.TypeLimit, Quantity: d("0.01"), Price: d("900"),
	}, ""); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeOpen, Symbol: sym, Side: "LONG", Margin: "100"})
	refused(t, err, "lệnh chờ")
	_, _, err = e.do(t, telegram.TradeAction{Kind: telegram.TradeOpen, Symbol: sym, Side: "LONG", Margin: "5000"})
	refused(t, err, "lệnh chờ")
}

func TestChatTradingKeepsBotOwnership(t *testing.T) {
	e := newTradeEnv(t, "ZZTGBOTUSDT")
	sym := e.symbol
	var events []string
	t.Cleanup(func() {
		_, _ = e.db.Pool.Exec(context.Background(), `DELETE FROM market_signals WHERE event_id = ANY($1::TEXT[])`, events)
	})
	if _, err := e.db.Pool.Exec(e.ctx, `INSERT INTO watchlists (clerk_user_id, symbol) VALUES ($1, $2)`, e.user, sym); err != nil {
		t.Fatal(err)
	}
	botStore := store.NewSignalBotStore(e.db)
	if _, err := botStore.PutConfig(e.ctx, store.SignalBotConfig{
		ClerkUserID: e.user, Enabled: true, Timeframe: "4h", MarginUSDT: d("100"), Leverage: 3,
		MaxPositions: 5, StopLossPct: d("2"), TakeProfitPct: d("4"),
		Direction: signalbot.TradeBoth, SymbolScope: signalbot.ScopeWatchlist, OnOpposite: signalbot.OppositeReverse,
		TrailingStop: signalbot.TrailingOff,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := botStore.Cursor(e.ctx); err != nil {
		t.Fatal(err)
	}
	candle := time.Now().UTC().Truncate(4 * time.Hour)
	cross, fast, slow := candle.Add(-4*time.Hour), 101.0, 100.0
	id := crossover.EventID(sym, "4h", candle.UnixMilli())
	events = append(events, id)
	if err := store.NewSignalStore(e.db).RecordSignal(e.ctx, store.SignalRecord{
		EventID: id, Kind: "CROSSOVER_CONFIRMED", Symbol: sym, Timeframe: "4h", Direction: signalbot.DirectionUp,
		Price: 1000, CandleOpenTime: candle, DetectedAt: time.Now(), EmaFast: &fast, EmaSlow: &slow, CrossOpenTime: &cross,
	}); err != nil {
		t.Fatal(err)
	}
	signalbot.New(signalbot.Options{
		Store: botStore, Accounts: e.futures, Trader: e.trader,
		PollInterval: time.Second, MaxSignalAge: 5 * time.Minute, Retention: 720 * time.Hour,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Tick(e.ctx)
	e.src.bots = botStore

	exits := e.orders(t)
	if len(exits) != 2 {
		t.Fatalf("bot exits = %+v, want a stop and a take-profit", exits)
	}
	if _, r, err := e.do(t, telegram.TradeAction{Kind: telegram.TradeStopLoss, Symbol: sym, Price: "970"}); err != nil || r.Trigger != "970" {
		t.Fatalf("sl on the bot position = %+v, %v", r, err)
	}
	if _, r, err := e.do(t, telegram.TradeAction{Kind: telegram.TradeTakeProfit, Symbol: sym, Price: "1100"}); err != nil || r.Trigger != "1100" {
		t.Fatalf("tp on the bot position = %+v, %v", r, err)
	}
	for _, o := range e.orders(t) {
		if !signalbot.IsBotOrder(o.ClientOrderID) {
			t.Fatalf("chat left a non-bot order on the bot's symbol: %+v", o)
		}
	}
	if _, _, err := e.do(t, telegram.TradeAction{Kind: telegram.TradeStopLoss, Symbol: sym, Off: true}); err != nil {
		t.Fatalf("sl off = %v", err)
	}
	_, _, err := e.do(t, telegram.TradeAction{Kind: telegram.TradeStopLoss, Symbol: sym, Price: "960"})
	refused(t, err, "của bot không còn lệnh")
}
