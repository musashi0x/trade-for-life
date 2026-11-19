package signalbotapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

type fakeStore struct {
	configs   map[string]store.SignalBotConfig
	decisions []store.SignalBotDecision
	next      string
	gotCursor string
	gotLimit  int
	cursorErr error
	trades    []store.SignalBotClose
	tradesFor string
}

func (f *fakeStore) GetConfig(_ context.Context, owner string) (store.SignalBotConfig, bool, error) {
	c, ok := f.configs[owner]
	return c, ok, nil
}

func (f *fakeStore) PutConfig(_ context.Context, c store.SignalBotConfig) (store.SignalBotConfig, error) {
	c.UpdatedAt = time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	f.configs[c.ClerkUserID] = c
	return c, nil
}

func (f *fakeStore) ListDecisions(_ context.Context, _, cursor string, limit int) ([]store.SignalBotDecision, string, error) {
	f.gotCursor, f.gotLimit = cursor, limit
	return f.decisions, f.next, f.cursorErr
}

func (f *fakeStore) Trades(_ context.Context, owner string) ([]store.SignalBotClose, error) {
	f.tradesFor = owner
	return f.trades, nil
}

type fakeAccounts struct{ ensured []string }

func (f *fakeAccounts) EnsureUserSettings(_ context.Context, owner string) error {
	f.ensured = append(f.ensured, owner)
	return nil
}

type env struct {
	e        *echo.Echo
	store    *fakeStore
	accounts *fakeAccounts
}

func newEnv() *env {
	ev := &env{store: &fakeStore{configs: map[string]store.SignalBotConfig{}}, accounts: &fakeAccounts{}}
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
	New(Options{Store: ev.store, Accounts: ev.accounts, Logger: logger}).Register(g)
	return ev
}

func (ev *env) do(method, path, body, user string) (int, map[string]any) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	rec := httptest.NewRecorder()
	ev.e.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

const validBody = `{"enabled":true,"timeframe":"1h","marginUsdt":"50","leverage":5,"maxPositions":3,"stopLossPct":"1.5","takeProfitPct":"3"}`

func TestGetConfigReturnsDefaults(t *testing.T) {
	code, body := newEnv().do(http.MethodGet, "/v1/paper/bot", "", "user_1")
	if code != http.StatusOK || body["enabled"] != false || body["timeframe"] != "4h" || body["marginUsdt"] != "100" ||
		body["leverage"] != float64(3) || body["stopLossPct"] != "2" || body["takeProfitPct"] != "4" || body["updatedAt"] != nil {
		t.Fatalf("GET = %d %v, want 200 with the defaults", code, body)
	}
}

func TestPutConfigSavesForTheVerifiedOwner(t *testing.T) {
	ev := newEnv()
	code, body := ev.do(http.MethodPut, "/v1/paper/bot", validBody, "user_1")
	if code != http.StatusOK || body["timeframe"] != "1h" || body["marginUsdt"] != "50" {
		t.Fatalf("PUT = %d %v", code, body)
	}
	saved := ev.store.configs["user_1"]
	if !saved.Enabled || saved.Leverage != 5 || !saved.StopLossPct.Equal(decimal.RequireFromString("1.5")) {
		t.Errorf("stored = %+v", saved)
	}
	if len(ev.accounts.ensured) != 1 || ev.accounts.ensured[0] != "user_1" {
		t.Errorf("EnsureUserSettings calls = %v, want [user_1]", ev.accounts.ensured)
	}
	code, body = ev.do(http.MethodGet, "/v1/paper/bot", "", "user_1")
	if code != http.StatusOK || body["timeframe"] != "1h" || body["updatedAt"] == nil {
		t.Errorf("GET after PUT = %d %v", code, body)
	}
}

func TestPutConfigOptions(t *testing.T) {
	ev := newEnv()
	// A body without the options (a web build older than them) saves the defaults.
	if code, body := ev.do(http.MethodPut, "/v1/paper/bot", validBody, "user_1"); code != http.StatusOK ||
		body["direction"] != "BOTH" || body["symbolScope"] != "WATCHLIST" || body["onOpposite"] != "REVERSE" {
		t.Fatalf("PUT without options = %d %v, want the defaults", code, body)
	}
	withOptions := strings.TrimSuffix(validBody, "}") + `,"direction":"LONG","symbolScope":"ALL","onOpposite":"CLOSE"}`
	code, body := ev.do(http.MethodPut, "/v1/paper/bot", withOptions, "user_1")
	if code != http.StatusOK || body["direction"] != "LONG" || body["symbolScope"] != "ALL" || body["onOpposite"] != "CLOSE" {
		t.Fatalf("PUT with options = %d %v", code, body)
	}
	if saved := ev.store.configs["user_1"]; saved.Direction != "LONG" || saved.SymbolScope != "ALL" || saved.OnOpposite != "CLOSE" {
		t.Errorf("stored = %+v", saved)
	}
	if body := ev.mustGet(t); body["entryBollinger"] != false || body["minVolumeRatio"] != "0" || body["trailingStop"] != "OFF" {
		t.Errorf("entry and trailing defaults = %v", body)
	}
	entry := strings.TrimSuffix(validBody, "}") + `,"timeframe":"15m","entryBollinger":true,"minVolumeRatio":"1.2","trailingStop":"EMA7"}`
	entry = strings.Replace(entry, `"timeframe":"1h",`, ``, 1)
	if code, body := ev.do(http.MethodPut, "/v1/paper/bot", entry, "user_1"); code != http.StatusOK ||
		body["timeframe"] != "15m" || body["entryBollinger"] != true || body["minVolumeRatio"] != "1.2" || body["trailingStop"] != "EMA7" {
		t.Fatalf("PUT with entry options = %d %v", code, body)
	}
	if saved := ev.store.configs["user_1"]; !saved.EntryBollinger || !saved.MinVolumeRatio.Equal(decimal.RequireFromString("1.2")) || saved.TrailingStop != "EMA7" {
		t.Errorf("stored = %+v", saved)
	}
	bad := strings.TrimSuffix(validBody, "}") + `,"onOpposite":"FLIP"}`
	if code, body := ev.do(http.MethodPut, "/v1/paper/bot", bad, "user_1"); code != http.StatusBadRequest {
		t.Errorf("PUT onOpposite FLIP = %d %v, want 400", code, body)
	}
}

func (ev *env) mustGet(t *testing.T) map[string]any {
	t.Helper()
	code, body := ev.do(http.MethodGet, "/v1/paper/bot", "", "user_1")
	if code != http.StatusOK {
		t.Fatalf("GET = %d %v", code, body)
	}
	return body
}

func TestPutConfigRejections(t *testing.T) {
	tests := []struct {
		name, body, wantText string
	}{
		{"stop beyond liquidation", strings.NewReplacer(`"leverage":5`, `"leverage":20`, `"1.5"`, `"3"`).Replace(validBody), "stopLossPct must be below 2.5"},
		{"bad timeframe", strings.Replace(validBody, `"1h"`, `"30m"`, 1), "timeframe"},
		{"volume ratio below 1", strings.Replace(validBody, `}`, `,"minVolumeRatio":"0.5"}`, 1), "minVolumeRatio"},
		{"volume ratio not a decimal", strings.Replace(validBody, `}`, `,"minVolumeRatio":"x"}`, 1), "minVolumeRatio"},
		{"bad trailing stop", strings.Replace(validBody, `}`, `,"trailingStop":"SWING"}`, 1), "trailingStop"},
		{"missing field", `{"enabled":true,"timeframe":"1h"}`, "required"},
		{"number for a decimal", strings.Replace(validBody, `"50"`, `50`, 1), "JSON object"},
		{"unknown field", strings.Replace(validBody, `}`, `,"owner":"user_2"}`, 1), "JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv()
			code, body := ev.do(http.MethodPut, "/v1/paper/bot", tt.body, "user_1")
			errObj, _ := body["error"].(map[string]any)
			if code != http.StatusBadRequest || errObj["code"] != "PAPER_INVALID_BOT_CONFIG" ||
				!strings.Contains(errObj["message"].(string), tt.wantText) {
				t.Fatalf("PUT = %d %v, want 400 PAPER_INVALID_BOT_CONFIG naming %q", code, body, tt.wantText)
			}
			if len(ev.store.configs) != 0 {
				t.Error("an invalid configuration was stored")
			}
		})
	}
}

func TestNoVerifiedOwnerIsRefused(t *testing.T) {
	for _, path := range []string{"/v1/paper/bot", "/v1/paper/bot/decisions"} {
		if code, _ := newEnv().do(http.MethodGet, path, "", ""); code != http.StatusUnauthorized {
			t.Errorf("GET %s without an owner = %d, want 401", path, code)
		}
	}
}

func TestListDecisionsPages(t *testing.T) {
	ev := newEnv()
	pos := uuid.New()
	ev.store.decisions = []store.SignalBotDecision{{
		ID: uuid.New(), EventID: "cross-eth-4h-1", Symbol: "ETHUSDT", Timeframe: "4h", Direction: "UP", Status: "OPENED", PositionID: &pos,
		EntryPrice: decimal.NewNullDecimal(decimal.RequireFromString("2000")), CreatedAt: time.Now(),
	}, {ID: uuid.New(), Symbol: "BTCUSDT", Status: "SKIPPED", Reason: "MANUAL_EXPOSURE", CreatedAt: time.Now()}}
	ev.store.next = "cursor-2"

	code, body := ev.do(http.MethodGet, "/v1/paper/bot/decisions?limit=2&before=cursor-1", "", "user_1")
	rows, _ := body["decisions"].([]any)
	if code != http.StatusOK || len(rows) != 2 || body["nextBefore"] != "cursor-2" ||
		ev.store.gotCursor != "cursor-1" || ev.store.gotLimit != 2 {
		t.Fatalf("GET decisions = %d %v (cursor %q limit %d)", code, body, ev.store.gotCursor, ev.store.gotLimit)
	}
	first, second := rows[0].(map[string]any), rows[1].(map[string]any)
	if first["eventId"] != "cross-eth-4h-1" || first["positionId"] != pos.String() || first["entryPrice"] != "2000" || first["reason"] != nil ||
		second["reason"] != "MANUAL_EXPOSURE" || second["positionId"] != nil {
		t.Errorf("rows = %v", rows)
	}
}

func TestListDecisionsBadInput(t *testing.T) {
	ev := newEnv()
	if code, _ := ev.do(http.MethodGet, "/v1/paper/bot/decisions?limit=101", "", "user_1"); code != http.StatusBadRequest {
		t.Errorf("limit 101 = %d, want 400", code)
	}
	ev.store.cursorErr = store.ErrInvalidPaperCursor
	if code, _ := ev.do(http.MethodGet, "/v1/paper/bot/decisions?before=junk", "", "user_1"); code != http.StatusBadRequest {
		t.Errorf("bad cursor = %d, want 400", code)
	}
}

func TestListTradesSummarizesNetPnl(t *testing.T) {
	ev := newEnv()
	d := decimal.RequireFromString
	at := time.Date(2026, 11, 8, 4, 0, 0, 0, time.UTC)
	ev.store.trades = []store.SignalBotClose{
		{Symbol: "HBARUSDT", Direction: "UP", Leverage: 3, EntryPrice: d("0.06646"), ExitPrice: d("0.06912"),
			RealizedPnL: d("12.01"), Fees: d("0.3"), CloseReason: store.FuturesCloseClosed,
			ExitClientOrderID: "bot-040c0eb5074543d6272d64fc7e1b4118-tp", OpenedAt: at, ClosedAt: at.Add(time.Hour)},
		// Realized a little, but fees make it a loss.
		{Symbol: "ONDOUSDT", Direction: "DOWN", Leverage: 3, RealizedPnL: d("0.1"), Fees: d("0.25"),
			CloseReason: store.FuturesCloseClosed, ExitClientOrderID: "manual-close"},
		{Symbol: "ETHUSDT", Direction: "UP", RealizedPnL: d("-100"), Fees: d("0"), CloseReason: store.FuturesCloseLiquidated},
	}

	code, body := ev.do(http.MethodGet, "/v1/paper/bot/trades", "", "user_1")
	summary, _ := body["summary"].(map[string]any)
	rows, _ := body["trades"].([]any)
	if code != http.StatusOK || ev.store.tradesFor != "user_1" || len(rows) != 3 {
		t.Fatalf("GET trades = %d %v (owner %q)", code, body, ev.store.tradesFor)
	}
	if summary["trades"] != float64(3) || summary["wins"] != float64(1) || summary["netPnl"] != "-88.44" || summary["fees"] != "0.55" {
		t.Errorf("summary = %v", summary)
	}
	first := rows[0].(map[string]any)
	if first["closeKind"] != "TAKE_PROFIT" || first["netPnl"] != "11.71" || first["exitPrice"] != "0.06912" ||
		rows[1].(map[string]any)["closeKind"] != "MANUAL" || rows[2].(map[string]any)["closeKind"] != "LIQUIDATED" {
		t.Errorf("trades = %v", rows)
	}
}

func TestListTradesNeedsAnOwner(t *testing.T) {
	if code, _ := newEnv().do(http.MethodGet, "/v1/paper/bot/trades", "", ""); code != http.StatusUnauthorized {
		t.Errorf("GET trades without an owner = %d, want 401", code)
	}
}
