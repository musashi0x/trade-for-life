package signalbotapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// btClose is a confirmation close on the hour; the test clock sits twelve days later, past
// the end of btClose's candle page.
const (
	btClose   = int64(1_700_006_400_000)
	btQuarter = signalbot.BacktestCandleMs
)

var btNow = time.UnixMilli(btClose + 12*24*3_600_000).UTC()

type fakeSignals struct{ signals []store.MarketSignal }

func (f fakeSignals) CrossoversBetween(_ context.Context, _ string, from, until time.Time) ([]store.MarketSignal, error) {
	var out []store.MarketSignal
	for _, s := range f.signals {
		if !s.CandleOpenTime.Before(from) && s.CandleOpenTime.Before(until) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f fakeSignals) OldestCrossover(context.Context, string) (time.Time, bool, error) {
	if len(f.signals) == 0 {
		return time.Time{}, false, nil
	}
	return f.signals[0].CandleOpenTime, true, nil
}

type fakeRules struct{}

func (fakeRules) SymbolRules(_ context.Context, symbol string) (store.FuturesSymbolRules, error) {
	if symbol != "AAAUSDT" {
		return store.FuturesSymbolRules{}, store.ErrFuturesSymbolNotFound
	}
	d := decimal.RequireFromString
	return store.FuturesSymbolRules{
		Symbol: symbol, Eligible: true,
		Filters: paperfutures.Filters{
			Tradable: true, TickSize: d("0.01"), MarketStepSize: d("0.001"), MarketMinQty: d("0.001"),
			MarketMaxQty: d("1000000"), MinNotional: d("5"),
		},
		Brackets: paperfutures.Brackets{Tiers: []paperfutures.Tier{{
			NotionalCap: d("1000000000"), MaintMarginRate: d("0.004"), MaxLeverage: 50,
		}}},
	}, nil
}

// fakeFetcher serves a flat 100 market whose second candle after btClose reaches 104.5.
type fakeFetcher struct {
	calls int
	err   error
}

func (f *fakeFetcher) FetchMarkKlines(_ context.Context, _, interval string, startMs, endMs int64, limit int) ([]indicators.Candle, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if interval != "15m" || limit != signalbot.BacktestPageCandles {
		return nil, errors.New("unexpected request")
	}
	var out []indicators.Candle
	for t := startMs; t <= endMs && t+btQuarter <= btNow.UnixMilli(); t += btQuarter {
		c := indicators.Candle{OpenTime: t, Open: 100, High: 100, Low: 100, Close: 100, CloseTime: t + btQuarter - 1}
		if t == btClose+btQuarter {
			c.High, c.Close = 104.5, 104
		}
		out = append(out, c)
	}
	return out, nil
}

type btEnv struct {
	e       *echo.Echo
	h       *Handlers
	fetcher *fakeFetcher
	redis   *miniredis.Miniredis
}

func newBacktestEnv(t *testing.T, signals []store.MarketSignal) *btEnv {
	t.Helper()
	mr := miniredis.RunT(t)
	ev := &btEnv{fetcher: &fakeFetcher{}, redis: mr}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ev.e = httpx.NewEcho(logger)
	g := ev.e.Group("/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if uid := c.Request().Header.Get("X-Test-User"); uid != "" {
				c.SetRequest(c.Request().WithContext(auth.ContextWithOwner(c.Request().Context(), uid)))
			}
			return next(c)
		}
	})
	ev.h = New(Options{
		Store: &fakeStore{configs: map[string]store.SignalBotConfig{}}, Accounts: &fakeAccounts{}, Logger: logger,
		Backtest: &BacktestOptions{
			Signals: fakeSignals{signals}, Rules: fakeRules{},
			Redis: redis.NewClient(&redis.Options{Addr: mr.Addr()}), Candles: ev.fetcher,
			Fees: paperfutures.FeeSchedule{Maker: decimal.RequireFromString("0.0002"), Taker: decimal.RequireFromString("0.0005")},
			Now:  func() time.Time { return btNow },
		},
	})
	ev.h.Register(g)
	return ev
}

func (ev *btEnv) do(body, user string) (*httptest.ResponseRecorder, map[string]any) {
	return doRaw(ev.e, http.MethodPost, "/v1/paper/bot/backtest", body, user)
}

func doRaw(e *echo.Echo, method, path, body, user string) (*httptest.ResponseRecorder, map[string]any) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func btSignal() store.MarketSignal {
	return store.MarketSignal{
		Seq: 1, EventID: "e1", Kind: "CROSSOVER_CONFIRMED", Symbol: "AAAUSDT", Timeframe: "1h", Direction: "UP",
		CandleOpenTime: time.UnixMilli(btClose - 3_600_000).UTC(),
	}
}

func btBody(replacements ...string) string {
	from := time.UnixMilli(btClose - 24*3_600_000).UTC().Format(time.RFC3339)
	body := `{"timeframe":"1h","marginUsdt":"100","leverage":2,"maxPositions":2,"stopLossPct":"2","takeProfitPct":"4",` +
		`"startingBalance":"1000","from":"` + from + `","to":"` + btNow.Format(time.RFC3339) + `"}`
	return strings.NewReplacer(replacements...).Replace(body)
}

func TestBacktestRunsAndCachesClosedPages(t *testing.T) {
	ev := newBacktestEnv(t, []store.MarketSignal{btSignal()})
	rec, body := ev.do(btBody(), "user_1")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST = %d %v", rec.Code, body)
	}
	summary := body["summary"].(map[string]any)
	// Entry 2 at 100, take-profit at 104: 8 − 0.1 − 0.104.
	if summary["trades"] != float64(1) || summary["netPnl"] != "7.796" || summary["endingEquity"] != "1007.796" || summary["winRate"] != "100" {
		t.Errorf("summary = %v", summary)
	}
	trades := body["trades"].([]any)
	if len(trades) != 1 || trades[0].(map[string]any)["closeKind"] != "TAKE_PROFIT" {
		t.Errorf("trades = %v", trades)
	}
	rng := body["range"].(map[string]any)
	if rng["oldestSignal"] != time.UnixMilli(btClose).UTC().Format(time.RFC3339) {
		t.Errorf("range = %v, want oldestSignal at the confirmation close", rng)
	}
	first := ev.fetcher.calls
	if first == 0 {
		t.Fatal("no candles were fetched")
	}

	// The entry page closed long before btNow, so a rerun reads it from Redis.
	if rec, body := ev.do(btBody(), "user_1"); rec.Code != http.StatusOK {
		t.Fatalf("rerun = %d %v", rec.Code, body)
	}
	if ev.fetcher.calls != first {
		t.Errorf("rerun fetched %d more pages, want 0", ev.fetcher.calls-first)
	}
}

func TestBacktestEmptyRange(t *testing.T) {
	ev := newBacktestEnv(t, nil)
	rec, body := ev.do(btBody(), "user_1")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST = %d %v", rec.Code, body)
	}
	summary := body["summary"].(map[string]any)
	if summary["trades"] != float64(0) || summary["endingEquity"] != "1000" || len(body["skips"].(map[string]any)) != 0 {
		t.Errorf("body = %v", body)
	}
	if body["range"].(map[string]any)["oldestSignal"] != nil {
		t.Errorf("oldestSignal = %v, want null", body["range"])
	}
}

func TestBacktestRejections(t *testing.T) {
	future := btNow.Add(time.Hour).Format(time.RFC3339)
	old := btNow.Add(-120 * 24 * time.Hour).Format(time.RFC3339)
	tests := []struct {
		name, body, want string
	}{
		{"stop beyond liquidation", btBody(`"leverage":2`, `"leverage":20`, `"stopLossPct":"2"`, `"stopLossPct":"5"`), "stopLossPct"},
		{"range over 90 days", btBody(`"from":"`+time.UnixMilli(btClose-24*3_600_000).UTC().Format(time.RFC3339), `"from":"`+old), "90 days"},
		{"to in the future", btBody(`"to":"`+btNow.Format(time.RFC3339), `"to":"`+future), "future"},
		{"from after to", btBody(`"from":"`+time.UnixMilli(btClose-24*3_600_000).UTC().Format(time.RFC3339), `"from":"`+btNow.Format(time.RFC3339)), "before"},
		{"balance too small", btBody(`"startingBalance":"1000"`, `"startingBalance":"5"`), "startingBalance"},
		{"missing range", btBody(`,"to":"`+btNow.Format(time.RFC3339)+`"`, ``), "required"},
		{"trailing stop", btBody(`"takeProfitPct":"4"`, `"takeProfitPct":"4","trailingStop":"EMA7"`), "trailing stop"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, body := newBacktestEnv(t, nil).do(tt.body, "user_1")
			errObj, _ := body["error"].(map[string]any)
			if rec.Code != http.StatusBadRequest || errObj["code"] != "PAPER_INVALID_BOT_CONFIG" ||
				!strings.Contains(errObj["message"].(string), tt.want) {
				t.Fatalf("POST = %d %v, want 400 naming %q", rec.Code, body, tt.want)
			}
		})
	}
}

func TestBacktestBusy(t *testing.T) {
	t.Run("concurrent run", func(t *testing.T) {
		ev := newBacktestEnv(t, []store.MarketSignal{btSignal()})
		ev.h.backtest.running.Store("user_1", struct{}{})
		rec, body := ev.do(btBody(), "user_1")
		assertBusy(t, rec, body)
		// Another user is not blocked.
		if rec, body := ev.do(btBody(), "user_2"); rec.Code != http.StatusOK {
			t.Errorf("other user = %d %v", rec.Code, body)
		}
	})
	t.Run("history still loading", func(t *testing.T) {
		ev := newBacktestEnv(t, []store.MarketSignal{btSignal()})
		ev.fetcher.err = context.DeadlineExceeded
		rec, body := ev.do(btBody(), "user_1")
		assertBusy(t, rec, body)
		if _, running := ev.h.backtest.running.Load("user_1"); running {
			t.Error("the run guard was not released")
		}
	})
}

func assertBusy(t *testing.T, rec *httptest.ResponseRecorder, body map[string]any) {
	t.Helper()
	errObj, _ := body["error"].(map[string]any)
	if rec.Code != http.StatusServiceUnavailable || errObj["code"] != "PAPER_BACKTEST_BUSY" || rec.Header().Get("Retry-After") != "60" {
		t.Fatalf("POST = %d %v (Retry-After %q), want 503 PAPER_BACKTEST_BUSY", rec.Code, body, rec.Header().Get("Retry-After"))
	}
}

func TestBacktestNeedsAnOwner(t *testing.T) {
	if rec, _ := newBacktestEnv(t, nil).do(btBody(), ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("POST without an owner = %d, want 401", rec.Code)
	}
}

func TestBacktestUnmountedWithoutOptions(t *testing.T) {
	rec, _ := doRaw(newEnv().e, http.MethodPost, "/v1/paper/bot/backtest", btBody(), "user_1")
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST without backtest options = %d, want it unmounted", rec.Code)
	}
}

func TestMarkPages(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	fetcher := &fakeFetcher{}
	newPages := func() *markPages {
		return &markPages{redis: rdb, client: fetcher, now: func() time.Time { return btNow },
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)), memo: map[string][]indicators.Candle{}}
	}
	closed := signalbot.BacktestPage(btClose)
	current := signalbot.BacktestPage(btNow.UnixMilli())

	p := newPages()
	if _, err := p.Page(context.Background(), "AAAUSDT", closed); err != nil {
		t.Fatalf("Page: %v", err)
	}
	if _, err := p.Page(context.Background(), "AAAUSDT", current); err != nil {
		t.Fatalf("Page: %v", err)
	}
	if !mr.Exists(markPageKey("AAAUSDT", closed)) || mr.Exists(markPageKey("AAAUSDT", current)) {
		t.Errorf("cached keys = %v, want only the closed page", mr.Keys())
	}
	if ttl := mr.TTL(markPageKey("AAAUSDT", closed)); ttl != markPageTTL {
		t.Errorf("TTL = %s, want %s", ttl, markPageTTL)
	}

	// A fresh run reads the closed page from Redis and refetches only the open one.
	fetcher.calls = 0
	p = newPages()
	candles, err := p.Page(context.Background(), "AAAUSDT", closed)
	if err != nil || len(candles) != signalbot.BacktestPageCandles || fetcher.calls != 0 {
		t.Errorf("cached page = %d candles, %d fetches, err %v", len(candles), fetcher.calls, err)
	}

	// The allowance stops a run before it overspends.
	p = newPages()
	p.spent = maxRunWeight - 1
	if _, err := p.Page(context.Background(), "BBBUSDT", closed); !errors.Is(err, signalbot.ErrBacktestBudget) {
		t.Errorf("err = %v, want ErrBacktestBudget", err)
	}
}
