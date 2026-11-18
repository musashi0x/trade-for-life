//go:build integration

package signalbot_test

import (
	"context"
	"io"
	"log/slog"
	"os"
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

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

type recorder struct{ events []telegram.BotPositionEvent }

func (r *recorder) PublishBotPosition(_ context.Context, ev telegram.BotPositionEvent) error {
	r.events = append(r.events, ev)
	return nil
}

// TestSignalBotEndToEnd runs the bot against the docker-compose Postgres and Redis with the
// real futures store and order path: an UP cross opens a long with both exits, then a DOWN
// cross reverses it into a short with its own exits.
func TestSignalBotEndToEnd(t *testing.T) {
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
	rdb := redis.NewClient(&redis.Options{Addr: "localhost:56379", DB: 14})
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("redis unreachable: %v", err)
	}
	_ = rdb.FlushDB(ctx)
	t.Cleanup(func() { _ = rdb.FlushDB(ctx); _ = rdb.Close() })

	const symbol = "ZZBOTUSDT"
	valid := func(v string) decimal.NullDecimal { return decimal.NullDecimal{Decimal: d(v), Valid: true} }
	if err := dbgen.New(db.Pool).UpsertFuturesSymbol(ctx, dbgen.UpsertFuturesSymbolParams{
		Symbol: symbol, BaseAsset: "ZZBOT", QuoteAsset: "USDT", Eligible: true,
		TickSize: valid("0.1"), MinPrice: valid("0.1"), MaxPrice: valid("1000000"),
		StepSize: valid("0.001"), MinQty: valid("0.001"), MaxQty: valid("1000"),
		MarketStepSize: valid("0.001"), MarketMinQty: valid("0.001"), MarketMaxQty: valid("1000"),
		MinNotional: valid("5"),
	}); err != nil {
		t.Fatal(err)
	}
	user := "test-signalbot-e2e-" + uuid.NewString()
	var events []string
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = db.Pool.Exec(bg, `DELETE FROM market_signals WHERE event_id = ANY($1::TEXT[])`, events)
		_, _ = db.Pool.Exec(bg, `DELETE FROM watchlists WHERE clerk_user_id = $1`, user)
		_, _ = db.Pool.Exec(bg, `DELETE FROM user_settings WHERE clerk_user_id = $1`, user)
		_, _ = db.Pool.Exec(bg, `DELETE FROM futures_symbols WHERE symbol = $1`, symbol)
	})

	// The user: settings, watchlist, a funded futures wallet and an enabled 4h bot.
	if err := store.NewAccountStore(db).EnsureUserSettings(ctx, user); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO watchlists (clerk_user_id, symbol) VALUES ($1, $2)`, user, symbol); err != nil {
		t.Fatal(err)
	}
	futuresStore := store.NewPaperFuturesStore(db)
	if err := futuresStore.EnsureWallet(ctx, user, d("10000")); err != nil {
		t.Fatal(err)
	}
	if _, err := futuresStore.Transfer(ctx, user, store.TransferParams{Direction: store.TransferSpotToFutures, Amount: d("1000")}); err != nil {
		t.Fatal(err)
	}
	botStore := store.NewSignalBotStore(db)
	if _, err := botStore.PutConfig(ctx, store.SignalBotConfig{
		ClerkUserID: user, Enabled: true, Timeframe: "4h", MarginUSDT: d("100"), Leverage: 3,
		MaxPositions: 5, StopLossPct: d("2"), TakeProfitPct: d("4"),
		Direction: signalbot.TradeBoth, SymbolScope: signalbot.ScopeWatchlist, OnOpposite: signalbot.OppositeReverse,
		TrailingStop: signalbot.TrailingOff,
	}); err != nil {
		t.Fatal(err)
	}
	// Create the cursor before the signals exist, as a running bot would have.
	if _, err := botStore.Cursor(ctx); err != nil {
		t.Fatal(err)
	}

	futuresPrices := prices.NewFuturesStore(rdb, time.Now)
	publish := func(price string) {
		now := time.Now().UnixMilli()
		if err := futuresPrices.WriteMarks(ctx, []binance.MarkSample{{Symbol: symbol, MarkPrice: d(price), EventTime: now}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := futuresPrices.WritePrices(ctx, []binance.PriceSample{{Symbol: symbol, Price: d(price), EventTime: now}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	signals := store.NewSignalStore(db)
	cross := func(direction string, candle time.Time) {
		fast, slow := 101.0, 100.0
		cross := candle.Add(-4 * time.Hour)
		id := crossover.EventID(symbol, "4h", candle.UnixMilli())
		events = append(events, id)
		if err := signals.RecordSignal(ctx, store.SignalRecord{
			EventID: id, Kind: "CROSSOVER_CONFIRMED", Symbol: symbol, Timeframe: "4h", Direction: direction,
			Price: 1000, CandleOpenTime: candle, DetectedAt: time.Now(), EmaFast: &fast, EmaSlow: &slow, CrossOpenTime: &cross,
		}); err != nil {
			t.Fatal(err)
		}
	}

	notes := &recorder{}
	bot := signalbot.New(signalbot.Options{
		Store: botStore, Accounts: futuresStore, Notifier: notes,
		Trader: paperapi.NewFuturesTrader(paperapi.FuturesOptions{
			Store: futuresStore, Prices: futuresPrices,
			Config: paperapi.FuturesConfig{
				StartingBalance: d("10000"), Fees: paperfutures.FeeSchedule{Maker: d("0.0002"), Taker: d("0.0005")},
				DefaultLeverage: 20, PriceStaleAfter: 10 * time.Second, MaxOpenOrders: 50,
			},
		}),
		PollInterval: time.Second, MaxSignalAge: 5 * time.Minute, Retention: 720 * time.Hour,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	check := func(wantSide paperfutures.PositionSide) store.FuturesAccountState {
		t.Helper()
		state, err := futuresStore.State(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		var open []store.FuturesPosition
		for _, p := range state.Positions {
			if p.Symbol == symbol {
				open = append(open, p)
			}
		}
		if len(open) != 1 || open[0].Side != wantSide || !open[0].Quantity.Equal(d("0.3")) || open[0].Leverage != 3 {
			t.Fatalf("positions on %s = %+v, want one %s of 0.3 at 3x", symbol, open, wantSide)
		}
		types := map[paperfutures.OrderType]store.FuturesOrder{}
		for _, o := range state.OpenOrders {
			if o.Symbol == symbol {
				types[o.Type] = o
			}
		}
		if len(types) != 2 || !types[paperfutures.TypeStopMarket].ClosePosition || !types[paperfutures.TypeTakeProfitMarket].ClosePosition {
			t.Fatalf("open orders on %s = %+v, want a closePosition stop and take-profit", symbol, types)
		}
		return state
	}

	publish("1000")
	cross(signalbot.DirectionUp, time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC))
	bot.Tick(ctx)
	state := check(paperfutures.Long)
	for _, o := range state.OpenOrders {
		if o.Type == paperfutures.TypeStopMarket && !o.StopPrice.Decimal.Equal(d("980")) {
			t.Errorf("long stop = %s, want 980", o.StopPrice.Decimal)
		}
	}

	publish("1000")
	cross(signalbot.DirectionDown, time.Date(2026, 11, 6, 4, 0, 0, 0, time.UTC))
	bot.Tick(ctx)
	check(paperfutures.Short)

	decisions, _, err := botStore.ListDecisions(ctx, user, "", 10)
	if err != nil || len(decisions) != 2 || decisions[0].Status != signalbot.StatusReversed || decisions[1].Status != signalbot.StatusOpened {
		t.Fatalf("decisions = %+v %v, want REVERSED then OPENED", decisions, err)
	}

	// The next tick announces the long the reversal closed, priced from its real fills.
	bot.Tick(ctx)
	var closes []telegram.BotPositionEvent
	for _, ev := range notes.events {
		if ev.IsClose() && ev.UserID == user {
			closes = append(closes, ev)
		}
	}
	if len(closes) != 1 {
		t.Fatalf("close events = %+v, want one", closes)
	}
	c := closes[0]
	if c.EventID != decisions[1].EventID || c.CloseKind != telegram.BotCloseReversed || c.Direction != signalbot.DirectionUp ||
		c.Leverage != 3 || !d(c.Entry).IsPositive() || !d(c.Exit).IsPositive() || !d(c.Fees).IsPositive() {
		t.Fatalf("close event = %+v, want the long's REVERSED close with entry, exit and fees", c)
	}
	// Net PnL is realized minus fees, so a flat-price round trip loses exactly the fees.
	if want := d(c.Fees).Neg(); !d(c.NetPnL).Equal(want) {
		t.Errorf("net PnL = %s, want %s at an unchanged price", c.NetPnL, want)
	}
	bot.Tick(ctx) // marked: not announced again
	n := 0
	for _, ev := range notes.events {
		if ev.IsClose() && ev.UserID == user {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("close announced %d times, want once", n)
	}
}

// TestEntryContextSurvivesStorage: the producer's entry context reaches the bot through the
// same read paths the live loop and the backtest use, so a filtered bot can pass a signal.
func TestEntryContextSurvivesStorage(t *testing.T) {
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

	open := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	symbol := "ZZCTX" + uuid.NewString()[:8] + "USDT"
	bb, vol := 99.5, 1.8
	ev := &crossover.Event{
		EventID: crossover.EventID(symbol, "15m", open.UnixMilli()), Symbol: symbol, Timeframe: "15m", Direction: "UP",
		ConfirmClose: 100, ConfirmCandleOpenTime: open.Format(time.RFC3339), CrossCandleOpenTime: open.Add(-15 * time.Minute).Format(time.RFC3339),
		Ema7AtConfirm: 99.9, Ema25AtConfirm: 99.8, DetectedAt: time.Now().UTC().Format(time.RFC3339Nano), BBMiddle: &bb, VolumeRatio: &vol,
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM market_signals WHERE event_id = $1`, ev.EventID)
	})
	if err := store.NewSignalStore(db).Record(ctx, ev); err != nil {
		t.Fatal(err)
	}

	cfg := signalbot.DefaultConfig()
	cfg.EntryBollinger, cfg.MinVolumeRatio = true, d("1.5")
	botStore := store.NewSignalBotStore(db)
	between, err := botStore.CrossoversBetween(ctx, "15m", open, open.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	after, err := botStore.CrossoversAfter(ctx, 0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	var live *store.MarketSignal
	for i := range after {
		if after[i].EventID == ev.EventID {
			live = &after[i]
		}
	}
	if len(between) != 1 || live == nil {
		t.Fatalf("read back %d via CrossoversBetween, found in CrossoversAfter: %v", len(between), live != nil)
	}
	for name, sig := range map[string]store.MarketSignal{"between": between[0], "after": *live} {
		if msg := signalbot.EntryFilter(sig, cfg); msg != "" {
			t.Errorf("%s: EntryFilter = %q, want pass", name, msg)
		}
	}
	cfg.MinVolumeRatio = d("2")
	if msg := signalbot.EntryFilter(between[0], cfg); msg == "" {
		t.Error("volume 1.8 passed a 2× filter")
	}
}
