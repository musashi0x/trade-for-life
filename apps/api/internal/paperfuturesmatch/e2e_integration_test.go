//go:build integration

package paperfuturesmatch

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// TestPaperFuturesEndToEnd drives one user through the whole feature with every real piece but
// Clerk and Binance: the HTTP handlers (a header stands in for the verified session), the
// Postgres store, the futures price hashes in Redis (database 15, flushed), and the matcher fed
// frames shaped like the live ones. It walks the spec's story: transfer in, set leverage, open a
// long, add margin, settle a funding time, get liquidated by a mark, and reset both wallets.
//
//	cd apps/api && go test -tags=integration -run TestPaperFuturesEndToEnd ./internal/paperfuturesmatch/
func TestPaperFuturesEndToEnd(t *testing.T) {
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
	rdb := redis.NewClient(&redis.Options{Addr: "localhost:56379", DB: 15})
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Skipf("redis unreachable: %v", err)
	}
	_ = rdb.FlushDB(ctx)
	t.Cleanup(func() { _ = rdb.FlushDB(ctx); _ = rdb.Close() })

	const symbol = "ZZE2EUSDT"
	valid := func(v string) decimal.NullDecimal { return decimal.NullDecimal{Decimal: d(v), Valid: true} }
	if err := dbgen.New(db.Pool).UpsertFuturesSymbol(ctx, dbgen.UpsertFuturesSymbolParams{
		Symbol: symbol, BaseAsset: "ZZE2E", QuoteAsset: "USDT", Eligible: true,
		TickSize: valid("0.1"), MinPrice: valid("0.1"), MaxPrice: valid("1000000"),
		StepSize: valid("0.001"), MinQty: valid("0.001"), MaxQty: valid("1000"),
		MarketStepSize: valid("0.001"), MarketMinQty: valid("0.001"), MarketMaxQty: valid("1000"),
		MinNotional: valid("5"),
	}); err != nil {
		t.Fatal(err)
	}
	user := "test-futures-e2e-" + uuid.NewString()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM user_settings WHERE clerk_user_id = $1`, user)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM futures_symbols WHERE symbol = $1`, symbol)
	})

	futuresStore := store.NewPaperFuturesStore(db)
	futuresPrices := prices.NewFuturesStore(rdb, time.Now)
	fees := paperfutures.FeeSchedule{Maker: d("0.0002"), Taker: d("0.0005")}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := httpx.NewEcho(logger)
	g := e.Group("/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if uid := c.Request().Header.Get("X-Test-User"); uid != "" {
				c.SetRequest(c.Request().WithContext(auth.ContextWithOwner(c.Request().Context(), uid)))
			}
			return next(c)
		}
	})
	handlers := paperapi.NewFutures(paperapi.FuturesOptions{
		Store: futuresStore, Prices: futuresPrices,
		Config: paperapi.FuturesConfig{
			StartingBalance: d("10000"), Fees: fees, DefaultLeverage: 20,
			PriceStaleAfter: 10 * time.Second, MaxOpenOrders: 50,
		},
		Logger: logger,
	})
	handlers.Register(g)
	handlers.RegisterPublic(g)

	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Test-User", user)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	// Live-shaped prices for the symbol, as the worker's writer would record them.
	nowMs := time.Now().UnixMilli()
	// Binance announces funding on a whole hour, and settlement keys are normalized to the
	// minute (paperfutures.FundingKey), so the test's funding time sits on a minute boundary.
	nextFunding := (nowMs/60_000 + 1) * 60_000
	publish := func(mark, last string, at int64, next int64) binance.FuturesFrame {
		frame := binance.FuturesFrame{
			Marks: []binance.MarkSample{{
				Symbol: symbol, MarkPrice: d(mark), EventTime: at, NextFundingTime: next,
				FundingRate: decimal.NullDecimal{Decimal: d("0.001"), Valid: true},
			}},
			Prices: []binance.PriceSample{{Symbol: symbol, Price: d(last), EventTime: at}},
		}
		if err := futuresPrices.WriteMarks(ctx, frame.Marks, nil); err != nil {
			t.Fatal(err)
		}
		if err := futuresPrices.WritePrices(ctx, frame.Prices, nil); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	publish("1000", "1000", nowMs, nextFunding)

	// The premium index is public and reads what the worker wrote.
	if idx := call(http.MethodGet, "/v1/futures/premiumIndex?symbol="+symbol, "", http.StatusOK); idx["markPrice"] != "1000" {
		t.Fatalf("premium index = %v", idx)
	}

	// 1. Fund the wallet and set leverage.
	acct := call(http.MethodGet, "/v1/paper/futures/account", "", http.StatusOK)
	if acct["availableBalance"] != "0" || acct["spotAvailable"] != "10000" {
		t.Fatalf("new wallet = %v", acct)
	}
	call(http.MethodPost, "/v1/paper/futures/transfer", `{"type":"SPOT_TO_FUTURES","amount":"1000"}`, http.StatusCreated)
	call(http.MethodPost, "/v1/paper/futures/leverage", `{"symbol":"`+symbol+`","leverage":10}`, http.StatusOK)

	// 2. Open a 10x long of 1 at the market: 1000 notional, 100 margin, 0.5 taker fee.
	placed := call(http.MethodPost, "/v1/paper/futures/orders",
		`{"symbol":"`+symbol+`","side":"BUY","type":"MARKET","quantity":"1"}`, http.StatusCreated)
	if pos, _ := placed["position"].(map[string]any); pos == nil || pos["isolatedMargin"] != "100" || pos["leverage"] != float64(10) {
		t.Fatalf("placement = %v", placed)
	}
	// Leverage is locked while the position is open.
	if refused := call(http.MethodPost, "/v1/paper/futures/leverage", `{"symbol":"`+symbol+`","leverage":5}`, http.StatusBadRequest); refused["error"] == nil {
		t.Fatal("a leverage change was refused without the error envelope")
	}

	// 3. Add margin: 110 in the position now.
	call(http.MethodPost, "/v1/paper/futures/positionMargin", `{"symbol":"`+symbol+`","amount":"10","type":"ADD"}`, http.StatusOK)
	acct = call(http.MethodGet, "/v1/paper/futures/account", "", http.StatusOK)
	if acct["availableBalance"] != "889.5" || acct["positionMargin"] != "110" {
		t.Fatalf("after open and add: %v", acct)
	}

	// 4. The matcher sees the funding time pass and settles at the stream's rate (history is
	// silent here): a long of 1 at mark 1000 and rate 0.001 pays 1 from its margin.
	matcher, err := NewMatcher(MatcherOptions{
		Store: futuresStore, Bus: noBus{}, History: &fakeHistory{}, Fees: fees, Logger: logger,
		FundingRetryEvery: time.Millisecond, FundingRetryFor: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := matcher.reload(ctx); err != nil {
		t.Fatal(err)
	}
	matcher.OnFrame(ctx, publish("1000", "1000", nowMs+1_000, nextFunding))
	matcher.OnFrame(ctx, publish("1000", "1000", nextFunding+100, nextFunding+3_600_000))
	drain(matcher)
	acct = call(http.MethodGet, "/v1/paper/futures/account", "", http.StatusOK)
	positions, _ := acct["positions"].([]any)
	if len(positions) != 1 || positions[0].(map[string]any)["isolatedMargin"] != "109" {
		t.Fatalf("after funding: %v", acct)
	}
	income := call(http.MethodGet, "/v1/paper/futures/income?type=FUNDING_FEE", "", http.StatusOK)
	if entries, _ := income["income"].([]any); len(entries) != 1 || entries[0].(map[string]any)["amount"] != "-1" {
		t.Fatalf("funding income = %v", income)
	}

	// 5. A mark under the liquidation price liquidates; the user loses exactly the margin.
	liq := positions[0].(map[string]any)["liquidationPrice"].(string)
	matcher.OnFrame(ctx, publish("880", "880", nextFunding+2_000, nextFunding+3_600_000))
	drain(matcher)
	acct = call(http.MethodGet, "/v1/paper/futures/account", "", http.StatusOK)
	if ps, _ := acct["positions"].([]any); len(ps) != 0 || acct["availableBalance"] != "889.5" {
		t.Fatalf("after a mark of 880 against liquidation at %s: %v", liq, acct)
	}
	feed := call(http.MethodGet, "/v1/paper/futures/activity", "", http.StatusOK)
	var liquidated bool
	for _, raw := range feed["entries"].([]any) {
		if raw.(map[string]any)["type"] == "POSITION_LIQUIDATED" {
			liquidated = true
		}
	}
	if !liquidated {
		t.Fatalf("no POSITION_LIQUIDATED entry in %v", feed)
	}

	// 6. A spot reset empties the futures wallet too: the shared epoch.
	if _, err := store.NewPaperStore(db).ResetAccount(ctx, user, d("10000")); err != nil {
		t.Fatal(err)
	}
	acct = call(http.MethodGet, "/v1/paper/futures/account", "", http.StatusOK)
	if acct["availableBalance"] != "0" || acct["netTransfers"] != "0" || acct["spotAvailable"] != "10000" {
		t.Fatalf("after reset: %v", acct)
	}
}
