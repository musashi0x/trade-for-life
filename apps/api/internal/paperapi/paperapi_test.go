package paperapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// ---- fakes ----------------------------------------------------------------------------

const testOwner = "user_a"

// testNow is the handlers' clock. Price samples are placed relative to it in milliseconds.
var testNow = time.UnixMilli(1_700_000_100_000).UTC()

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func nullDec(s string) decimal.NullDecimal {
	return decimal.NullDecimal{Decimal: dec(s), Valid: true}
}

type fakeStore struct {
	mu sync.Mutex

	ensureCalls []string // owner of each EnsureAccount call, in order
	ensureErr   error

	state    store.PaperAccountState
	stateErr error

	findFn   func(owner, clientOrderID string) (store.PlaceResult, bool, error)
	found    []string // "<owner>|<clientOrderID>" of each FindPlacedOrder call
	placeFn  func(owner string, p store.PlaceParams) (store.PlaceResult, error)
	placed   []store.PlaceParams
	cancelFn func(owner string, id uuid.UUID, reason string) (store.PaperOrder, error)
	canceled []string // "<owner>|<id>|<reason>"

	fakeLists // OCO list methods; see orderlists_test.go

	resetState store.PaperAccountState
	resetErr   error
	resetCalls []decimal.Decimal

	depositFn func(owner string, p store.DepositParams) (store.DepositResult, error)
	deposited []store.DepositParams

	orders     []store.PaperOrder
	ordersNext string
	ordersErr  error
	ordersArgs struct {
		openOnly bool
		cursor   string
		limit    int
	}

	fills     []store.PaperFill
	fillsNext string
	fillsErr  error
	fillsArgs struct {
		cursor string
		limit  int
	}

	activity     []store.PaperActivity
	activityNext int64
	activityErr  error
	activityArgs struct {
		after int64
		limit int
	}

	equity     []store.EquityPoint
	equityErr  error
	equityArgs struct{ from, to time.Time }
}

func (f *fakeStore) EnsureAccount(_ context.Context, owner string, _ decimal.Decimal) (store.PaperAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureCalls = append(f.ensureCalls, owner)
	return store.PaperAccount{}, f.ensureErr
}

func (f *fakeStore) AccountState(context.Context, string) (store.PaperAccountState, error) {
	return f.state, f.stateErr
}

func (f *fakeStore) FindPlacedOrder(_ context.Context, owner, clientOrderID string) (store.PlaceResult, bool, error) {
	f.found = append(f.found, owner+"|"+clientOrderID)
	if f.findFn == nil {
		return store.PlaceResult{}, false, nil
	}
	return f.findFn(owner, clientOrderID)
}

func (f *fakeStore) PlaceOrder(_ context.Context, owner string, p store.PlaceParams) (store.PlaceResult, error) {
	f.placed = append(f.placed, p)
	if f.placeFn == nil {
		return store.PlaceResult{}, errors.New("fakeStore: no placeFn")
	}
	return f.placeFn(owner, p)
}

func (f *fakeStore) CancelOrderAndList(_ context.Context, owner string, id uuid.UUID, reason string) (store.CancelResult, error) {
	f.canceled = append(f.canceled, fmt.Sprintf("%s|%s|%s", owner, id, reason))
	if f.cancelFn == nil {
		return store.CancelResult{}, errors.New("fakeStore: no cancelFn")
	}
	order, err := f.cancelFn(owner, id, reason)
	return store.CancelResult{Order: order, Siblings: f.cancelSiblings}, err
}

func (f *fakeStore) ResetAccount(_ context.Context, _ string, starting decimal.Decimal) (store.PaperAccountState, error) {
	f.resetCalls = append(f.resetCalls, starting)
	return f.resetState, f.resetErr
}

func (f *fakeStore) Deposit(_ context.Context, owner string, p store.DepositParams) (store.DepositResult, error) {
	f.deposited = append(f.deposited, p)
	if f.depositFn == nil {
		return store.DepositResult{}, errors.New("fakeStore: no depositFn")
	}
	return f.depositFn(owner, p)
}

func (f *fakeStore) ListOrders(_ context.Context, _ string, openOnly bool, cursor string, limit int) ([]store.PaperOrder, string, error) {
	f.ordersArgs.openOnly, f.ordersArgs.cursor, f.ordersArgs.limit = openOnly, cursor, limit
	return f.orders, f.ordersNext, f.ordersErr
}

func (f *fakeStore) ListFills(_ context.Context, _ string, cursor string, limit int) ([]store.PaperFill, string, error) {
	f.fillsArgs.cursor, f.fillsArgs.limit = cursor, limit
	return f.fills, f.fillsNext, f.fillsErr
}

func (f *fakeStore) ListActivity(_ context.Context, _ string, after int64, limit int) ([]store.PaperActivity, int64, error) {
	f.activityArgs.after, f.activityArgs.limit = after, limit
	return f.activity, f.activityNext, f.activityErr
}

func (f *fakeStore) EquityRange(_ context.Context, _ string, from, to time.Time) ([]store.EquityPoint, error) {
	f.equityArgs.from, f.equityArgs.to = from, to
	return f.equity, f.equityErr
}

type fakeSymbols struct {
	rows map[string]dbgen.GetTradableSymbolRow
	err  error
}

func (f *fakeSymbols) GetTradableSymbol(_ context.Context, symbol string) (dbgen.GetTradableSymbolRow, error) {
	if f.err != nil {
		return dbgen.GetTradableSymbolRow{}, f.err
	}
	row, ok := f.rows[symbol]
	if !ok {
		return dbgen.GetTradableSymbolRow{}, pgx.ErrNoRows
	}
	return row, nil
}

type fakePrices struct {
	samples map[string]prices.Sample
	getErr  error
	manyErr error
}

func (f *fakePrices) Get(_ context.Context, symbol string) (prices.Sample, bool, error) {
	if f.getErr != nil {
		return prices.Sample{}, false, f.getErr
	}
	s, ok := f.samples[symbol]
	return s, ok, nil
}

func (f *fakePrices) GetMany(_ context.Context, symbols []string) (map[string]prices.Sample, error) {
	if f.manyErr != nil {
		return nil, f.manyErr
	}
	out := map[string]prices.Sample{}
	for _, s := range symbols {
		if v, ok := f.samples[s]; ok {
			out[s] = v
		}
	}
	return out, nil
}

type fakePublisher struct {
	mu   sync.Mutex
	msgs []paperbus.Message
	err  error
	// check runs inside Publish with the context the handler passed.
	check func(ctx context.Context)
}

func (f *fakePublisher) Publish(ctx context.Context, msg paperbus.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.check != nil {
		f.check(ctx)
	}
	f.msgs = append(f.msgs, msg)
	return f.err
}

// ---- harness --------------------------------------------------------------------------

var testConfig = Config{
	StartingBalance: dec("10000"),
	MakerFee:        dec("0.001"),
	TakerFee:        dec("0.002"),
	SlippageBps:     5,
	PriceStaleAfter: 10 * time.Second,
	MaxOpenOrders:   50,
	Deposit:         papertrade.DepositLimits{TopupMax: dec("100000"), BalanceCap: dec("1000000")},
}

type env struct {
	t         *testing.T
	e         *echo.Echo
	store     *fakeStore
	symbols   *fakeSymbols
	prices    *fakePrices
	publisher *fakePublisher
}

func btcRow() dbgen.GetTradableSymbolRow {
	return dbgen.GetTradableSymbolRow{
		Symbol: "BTCUSDT", BaseAsset: "BTC", QuoteAsset: "USDT", Eligible: true,
		TickSize: nullDec("0.01"), StepSize: nullDec("0.00001"),
		MinQty: nullDec("0.00001"), MaxQty: nullDec("9000"), MinNotional: nullDec("5"),
	}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ev := &env{
		t:         t,
		store:     &fakeStore{},
		symbols:   &fakeSymbols{rows: map[string]dbgen.GetTradableSymbolRow{"BTCUSDT": btcRow()}},
		prices:    &fakePrices{samples: map[string]prices.Sample{"BTCUSDT": freshSample("50000")}},
		publisher: &fakePublisher{},
	}
	ev.mount(testConfig)
	return ev
}

func (ev *env) mount(cfg Config) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ev.e = httpx.NewEcho(logger)
	g := ev.e.Group("/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			// The header stands in for the verified session, the way authtest does for
			// other packages; a request without it reaches the "no verified owner" path.
			if uid := c.Request().Header.Get("X-Test-User"); uid != "" {
				c.SetRequest(c.Request().WithContext(auth.ContextWithOwner(c.Request().Context(), uid)))
			}
			return next(c)
		}
	})
	New(Options{
		Store: ev.store, Symbols: ev.symbols, Prices: ev.prices, Publisher: ev.publisher,
		Config: cfg, Logger: logger, Now: func() time.Time { return testNow },
	}).Register(g)
}

func freshSample(price string) prices.Sample {
	return prices.Sample{Price: dec(price), EventTime: testNow.UnixMilli() - 1000}
}

type response struct {
	Code int
	Body string
}

func (r response) json(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil {
		t.Fatalf("body is not a JSON object: %v\n%s", err, r.Body)
	}
	return out
}

func (r response) errorCode(t *testing.T) string {
	t.Helper()
	errBody, _ := r.json(t)["error"].(map[string]any)
	code, _ := errBody["code"].(string)
	return code
}

func (ev *env) do(method, path, user, body string) response {
	ev.t.Helper()
	return ev.doReq(httptest.NewRequest(method, path, strings.NewReader(body)), user)
}

func (ev *env) doReq(req *http.Request, user string) response {
	ev.t.Helper()
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ev.e.ServeHTTP(rec, req)
	return response{Code: rec.Code, Body: rec.Body.String()}
}

func newOrder(status papertrade.OrderStatus) store.PaperOrder {
	return store.PaperOrder{
		ID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), AccountID: uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		ClientOrderID: "cid-1", Symbol: "BTCUSDT", Side: papertrade.SideBuy, Type: papertrade.TypeLimit,
		Price: nullDec("49000"), Quantity: dec("0.001"), Status: status,
		AcceptedPriceTime: testNow.UnixMilli() - 1000, AcceptedAt: testNow, UpdatedAt: testNow,
	}
}

func newFill() *store.PaperFill {
	return &store.PaperFill{
		ID: uuid.MustParse("33333333-3333-3333-3333-333333333333"), OrderID: uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		Symbol: "BTCUSDT", Side: papertrade.SideBuy, Price: dec("50025.00"), Quantity: dec("0.001"),
		QuoteAmount: dec("50.025"), Fee: dec("0.10005"), FeeRate: dec("0.002"), ReferencePrice: dec("50000"),
		Liquidity: papertrade.LiquidityTaker, FilledAt: testNow,
	}
}

const marketBuyBody = `{"symbol":"btcusdt","side":"BUY","type":"MARKET","quantity":"0.001","clientOrderId":"cid-1"}`
const limitBuyBody = `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.001","price":"49000.00","clientOrderId":"cid-1"}`

// ---- auth, ensureAccount, routing -----------------------------------------------------

var allRoutes = []struct {
	name, method, path, body string
}{
	{"account", http.MethodGet, "/v1/paper/account", ""},
	{"reset", http.MethodPost, "/v1/paper/account/reset", ""},
	{"deposit", http.MethodPost, "/v1/paper/account/deposit", `{"amount":"100"}`},
	{"place", http.MethodPost, "/v1/paper/orders", marketBuyBody},
	{"list orders", http.MethodGet, "/v1/paper/orders", ""},
	{"cancel", http.MethodDelete, "/v1/paper/orders/11111111-1111-1111-1111-111111111111", ""},
	{"fills", http.MethodGet, "/v1/paper/fills", ""},
	{"activity", http.MethodGet, "/v1/paper/activity", ""},
	{"equity", http.MethodGet, "/v1/paper/equity", ""},
	{"rules", http.MethodGet, "/v1/paper/rules/BTCUSDT", ""},
	{"place oco", http.MethodPost, "/v1/paper/orderList/oco", ocoSellBody},
	{"cancel list", http.MethodDelete, "/v1/paper/orderList/44444444-4444-4444-4444-444444444444", ""},
}

func TestEveryRouteRequiresAVerifiedOwner(t *testing.T) {
	for _, tt := range allRoutes {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			res := ev.do(tt.method, tt.path, "", tt.body)
			if res.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body %s", res.Code, res.Body)
			}
			if got := res.errorCode(t); got != httpx.CodeUnauthorized {
				t.Errorf("error code = %q, want %q", got, httpx.CodeUnauthorized)
			}
			if len(ev.store.ensureCalls) != 0 {
				t.Errorf("EnsureAccount ran for an unauthenticated request: %v", ev.store.ensureCalls)
			}
		})
	}
}

func TestEveryRouteEnsuresTheAccountFirst(t *testing.T) {
	for _, tt := range allRoutes {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			// Whatever the handler does next is irrelevant; a failing EnsureAccount must stop
			// it before any other store call, which is what "first" means.
			ev.store.ensureErr = errors.New("db down: secret-detail")
			res := ev.do(tt.method, tt.path, testOwner, tt.body)

			if res.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body %s", res.Code, res.Body)
			}
			if strings.Contains(res.Body, "secret-detail") {
				t.Errorf("internal cause leaked to the client: %s", res.Body)
			}
			if len(ev.store.ensureCalls) != 1 || ev.store.ensureCalls[0] != testOwner {
				t.Errorf("EnsureAccount calls = %v, want exactly [%s]", ev.store.ensureCalls, testOwner)
			}
			if len(ev.store.placed)+len(ev.store.canceled)+len(ev.store.resetCalls)+len(ev.store.deposited)+
				len(ev.store.placedOCO)+len(ev.store.canceledList) != 0 {
				t.Error("a mutation ran after EnsureAccount failed")
			}
		})
	}
}

func TestOwnerComesOnlyFromTheSession(t *testing.T) {
	ev := newEnv(t)
	ev.store.placeFn = func(owner string, _ store.PlaceParams) (store.PlaceResult, error) {
		if owner != testOwner {
			t.Errorf("PlaceOrder owner = %q, want the session's %q", owner, testOwner)
		}
		return store.PlaceResult{Order: newOrder(papertrade.StatusFilled), Fill: newFill(), Created: true}, nil
	}
	// A body that tries to name an owner is rejected outright (closed contract).
	res := ev.do(http.MethodPost, "/v1/paper/orders",
		testOwner, `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"0.001","userId":"user_b"}`)
	if res.Code != http.StatusBadRequest || res.errorCode(t) != "PAPER_INVALID_ORDER" {
		t.Errorf("body with an owner field = %d %s, want 400 PAPER_INVALID_ORDER", res.Code, res.Body)
	}
	if len(ev.store.placed) != 0 {
		t.Error("an order with a client-supplied owner reached the store")
	}
}

// ---- POST /orders: validation and error mapping --------------------------------------

func TestPlaceOrderRejectsMalformedRequests(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantCode string
	}{
		{"not json", `not json`, "PAPER_INVALID_ORDER"},
		{"empty body", ``, "PAPER_INVALID_ORDER"},
		{"trailing garbage", marketBuyBody + `{}`, "PAPER_INVALID_ORDER"},
		{"unknown field", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"1","qty":"1"}`, "PAPER_INVALID_ORDER"},
		{"quantity as a JSON number", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":0.001}`, "PAPER_INVALID_ORDER"},
		{"negative quantity", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"-0.001"}`, "PAPER_INVALID_ORDER"},
		{"exponent notation", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"1e-3"}`, "PAPER_INVALID_ORDER"},
		{"explicit plus sign", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"+1"}`, "PAPER_INVALID_ORDER"},
		{"empty decimal string", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":""}`, "PAPER_INVALID_ORDER"},
		{"padded decimal", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":" 1"}`, "PAPER_INVALID_ORDER"},
		{"too many fractional digits", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"0.0000000000000000001"}`, "PAPER_INVALID_ORDER"},
		{"negative price", `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"1","price":"-5"}`, "PAPER_INVALID_ORDER"},
		{"negative quoteQuantity", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quoteQuantity":"-5"}`, "PAPER_INVALID_ORDER"},
		{"clientOrderId with a space", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"1","clientOrderId":"a b"}`, "PAPER_INVALID_ORDER"},
		{"clientOrderId too long", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"1","clientOrderId":"` + strings.Repeat("a", 65) + `"}`, "PAPER_INVALID_ORDER"},
		{"bad side", `{"symbol":"BTCUSDT","side":"HOLD","type":"MARKET","quantity":"1"}`, "PAPER_INVALID_ORDER"},
		{"bad type", `{"symbol":"BTCUSDT","side":"BUY","type":"STOP","quantity":"1"}`, "PAPER_INVALID_ORDER"},
		{"both quantity and quoteQuantity", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"1","quoteQuantity":"5"}`, "PAPER_INVALID_ORDER"},
		{"neither quantity nor quoteQuantity", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET"}`, "PAPER_INVALID_ORDER"},
		{"price on a market order", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"1","price":"5"}`, "PAPER_INVALID_ORDER"},
		{"empty symbol", `{"symbol":"","side":"BUY","type":"MARKET","quantity":"1"}`, "PAPER_SYMBOL_UNAVAILABLE"},
		{"symbol with a space", `{"symbol":"BTC USDT","side":"BUY","type":"MARKET","quantity":"1"}`, "PAPER_SYMBOL_UNAVAILABLE"},
		{"symbol outside the universe", `{"symbol":"NOPEUSDT","side":"BUY","type":"MARKET","quantity":"1"}`, "PAPER_SYMBOL_UNAVAILABLE"},
		{"price off the tick grid", `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.001","price":"49000.005"}`, "PAPER_INVALID_PRICE"},
		{"zero limit price", `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.001","price":"0"}`, "PAPER_INVALID_PRICE"},
		{"quantity off the step grid", `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.000011","price":"49000.00"}`, "PAPER_INVALID_QUANTITY"},
		{"quantity above the maximum", `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"9001","price":"49000.00"}`, "PAPER_INVALID_QUANTITY"},
		{"notional below the minimum", `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.00001","price":"100.00"}`, "PAPER_MIN_NOTIONAL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, tt.body)

			if res.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", res.Code, res.Body)
			}
			if got := res.errorCode(t); got != tt.wantCode {
				t.Errorf("code = %q, want %q", got, tt.wantCode)
			}
			if len(ev.store.placed) != 0 {
				t.Error("a rejected order reached the store")
			}
		})
	}
}

func TestPlaceOrderRejectsSymbolsTheUniverseCannotTrade(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*dbgen.GetTradableSymbolRow)
	}{
		{"not eligible", func(r *dbgen.GetTradableSymbolRow) { r.Eligible = false }},
		{"not a USDT pair", func(r *dbgen.GetTradableSymbolRow) { r.QuoteAsset = "BUSD" }},
		{"no tick size", func(r *dbgen.GetTradableSymbolRow) { r.TickSize = decimal.NullDecimal{} }},
		{"no step size", func(r *dbgen.GetTradableSymbolRow) { r.StepSize = decimal.NullDecimal{} }},
		{"no min quantity", func(r *dbgen.GetTradableSymbolRow) { r.MinQty = decimal.NullDecimal{} }},
		{"no min notional", func(r *dbgen.GetTradableSymbolRow) { r.MinNotional = decimal.NullDecimal{} }},
		{"zero tick size", func(r *dbgen.GetTradableSymbolRow) { r.TickSize = nullDec("0") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			row := btcRow()
			tt.mutate(&row)
			ev.symbols.rows["BTCUSDT"] = row

			res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, marketBuyBody)
			if res.Code != http.StatusBadRequest || res.errorCode(t) != "PAPER_SYMBOL_UNAVAILABLE" {
				t.Errorf("= %d %s, want 400 PAPER_SYMBOL_UNAVAILABLE", res.Code, res.Body)
			}
			if len(ev.store.placed) != 0 {
				t.Error("an order on an untradable symbol reached the store")
			}
		})
	}
}

func TestPlaceOrderMaxQtyIsOptional(t *testing.T) {
	ev := newEnv(t)
	row := btcRow()
	row.MaxQty = decimal.NullDecimal{}
	ev.symbols.rows["BTCUSDT"] = row
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: newOrder(papertrade.StatusFilled), Fill: newFill(), Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, marketBuyBody)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	if got := ev.store.placed[0].Filters.MaxQty; !got.IsZero() {
		t.Errorf("Filters.MaxQty = %s, want 0 (no maximum)", got)
	}
}

func TestPlaceOrderUnexpectedSymbolLookupFailureIs500(t *testing.T) {
	ev := newEnv(t)
	ev.symbols.err = errors.New("connection refused: secret-detail")

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, marketBuyBody)
	if res.Code != http.StatusInternalServerError || res.errorCode(t) != httpx.CodeInternal {
		t.Errorf("= %d %s, want 500 internal_error", res.Code, res.Body)
	}
	if strings.Contains(res.Body, "secret-detail") {
		t.Errorf("internal cause leaked to the client: %s", res.Body)
	}
}

func TestPlaceOrderRequiresAFreshPrice(t *testing.T) {
	nowMs := testNow.UnixMilli()
	tests := []struct {
		name       string
		sample     *prices.Sample
		getErr     error
		body       string
		wantStatus int
		wantCode   string
	}{
		{name: "no sample, market", sample: nil, body: marketBuyBody, wantStatus: 409, wantCode: "PAPER_PRICE_UNAVAILABLE"},
		{name: "no sample, limit", sample: nil, body: limitBuyBody, wantStatus: 409, wantCode: "PAPER_PRICE_UNAVAILABLE"},
		{name: "stale sample, market", sample: &prices.Sample{Price: dec("50000"), EventTime: nowMs - 10_001}, body: marketBuyBody, wantStatus: 409, wantCode: "PAPER_PRICE_UNAVAILABLE"},
		{name: "stale sample, resting limit", sample: &prices.Sample{Price: dec("50000"), EventTime: nowMs - 60_000}, body: limitBuyBody, wantStatus: 409, wantCode: "PAPER_PRICE_UNAVAILABLE"},
		{name: "non-positive price", sample: &prices.Sample{Price: dec("0"), EventTime: nowMs}, body: marketBuyBody, wantStatus: 409, wantCode: "PAPER_PRICE_UNAVAILABLE"},
		{name: "price store failure is a server fault", getErr: errors.New("redis down: secret-detail"), body: marketBuyBody, wantStatus: 500, wantCode: httpx.CodeInternal},
		{name: "exactly at the staleness limit still fills", sample: &prices.Sample{Price: dec("50000"), EventTime: nowMs - 10_000}, body: marketBuyBody, wantStatus: 201},
		{name: "event time ahead of our clock is fresh", sample: &prices.Sample{Price: dec("50000"), EventTime: nowMs + 3_000}, body: marketBuyBody, wantStatus: 201},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.prices.getErr = tt.getErr
			delete(ev.prices.samples, "BTCUSDT")
			if tt.sample != nil {
				ev.prices.samples["BTCUSDT"] = *tt.sample
			}
			ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
				return store.PlaceResult{Order: newOrder(papertrade.StatusFilled), Fill: newFill(), Created: true}, nil
			}

			res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, tt.body)
			if res.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", res.Code, tt.wantStatus, res.Body)
			}
			if tt.wantCode != "" && res.errorCode(t) != tt.wantCode {
				t.Errorf("code = %q, want %q", res.errorCode(t), tt.wantCode)
			}
			if tt.wantStatus != 201 && len(ev.store.placed) != 0 {
				t.Error("an order with no usable price reached the store")
			}
			if strings.Contains(res.Body, "secret-detail") {
				t.Errorf("internal cause leaked to the client: %s", res.Body)
			}
		})
	}
}

func TestPlaceOrderMapsStoreErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"invalid order", papertrade.ErrInvalidOrder, 400, "PAPER_INVALID_ORDER"},
		{"symbol unavailable", papertrade.ErrSymbolUnavailable, 400, "PAPER_SYMBOL_UNAVAILABLE"},
		{"invalid price", papertrade.ErrInvalidPrice, 400, "PAPER_INVALID_PRICE"},
		{"invalid quantity", papertrade.ErrInvalidQuantity, 400, "PAPER_INVALID_QUANTITY"},
		{"min notional", papertrade.ErrMinNotional, 400, "PAPER_MIN_NOTIONAL"},
		{"insufficient balance", papertrade.ErrInsufficientBalance, 400, "PAPER_INSUFFICIENT_BALANCE"},
		{"too many open orders", papertrade.ErrTooManyOpenOrders, 400, "PAPER_TOO_MANY_OPEN_ORDERS"},
		{"price unavailable", papertrade.ErrPriceUnavailable, 409, "PAPER_PRICE_UNAVAILABLE"},
		{"order not open", papertrade.ErrOrderNotOpen, 409, "PAPER_ORDER_NOT_OPEN"},
		{
			"wrapped rejection keeps its code",
			fmt.Errorf("place: %w", &papertrade.Error{Code: papertrade.ErrInsufficientBalance.Code, Message: "need 5 USDT more"}),
			400, "PAPER_INSUFFICIENT_BALANCE",
		},
		{"unclassified rejection fails closed", &papertrade.Error{Code: "PAPER_FROM_THE_FUTURE", Message: "x"}, 500, httpx.CodeInternal},
		{"plain error is a server fault", errors.New("pq: deadlock detected: secret-detail"), 500, httpx.CodeInternal},
		{"account not found is a wiring bug", store.ErrPaperAccountNotFound, 500, httpx.CodeInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
				return store.PlaceResult{}, tt.err
			}

			res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, marketBuyBody)
			if res.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", res.Code, tt.wantStatus, res.Body)
			}
			if res.errorCode(t) != tt.wantCode {
				t.Errorf("code = %q, want %q", res.errorCode(t), tt.wantCode)
			}
			if strings.Contains(res.Body, "secret-detail") {
				t.Errorf("internal cause leaked to the client: %s", res.Body)
			}
			if len(ev.publisher.msgs) != 0 {
				t.Error("a failed placement was announced to the matcher")
			}
		})
	}
}

func TestEveryPaperCodeHasAStatus(t *testing.T) {
	for _, sentinel := range []*papertrade.Error{
		papertrade.ErrSymbolUnavailable, papertrade.ErrInvalidPrice, papertrade.ErrInvalidQuantity,
		papertrade.ErrMinNotional, papertrade.ErrInsufficientBalance, papertrade.ErrPriceUnavailable,
		papertrade.ErrTooManyOpenOrders, papertrade.ErrOrderNotOpen, papertrade.ErrInvalidOrder,
		papertrade.ErrWouldTriggerImmediately, papertrade.ErrWouldMatchImmediately,
		papertrade.ErrInvalidStopPrice, papertrade.ErrInvalidTrailingDelta,
		papertrade.ErrInvalidOCOPrices, papertrade.ErrDepositLimit, papertrade.ErrInvalidBotConfig,
	} {
		if _, ok := statusByCode[sentinel.Code]; !ok {
			t.Errorf("%s has no HTTP status in statusByCode", sentinel.Code)
		}
	}
}

// Every code a later order type or the deposit path returns is a rejection of the request
// itself, so each must reach the client as a 400 carrying its code and its specific message.
func TestNewPaperCodesAre400WithTheirMessage(t *testing.T) {
	for _, sentinel := range []*papertrade.Error{
		papertrade.ErrWouldTriggerImmediately, papertrade.ErrWouldMatchImmediately,
		papertrade.ErrInvalidStopPrice, papertrade.ErrInvalidTrailingDelta,
		papertrade.ErrInvalidOCOPrices, papertrade.ErrDepositLimit, papertrade.ErrInvalidBotConfig,
	} {
		t.Run(sentinel.Code, func(t *testing.T) {
			var apiErr *httpx.APIError
			if !errors.As(mapError(reject(sentinel, "detail %d", 7)), &apiErr) {
				t.Fatalf("mapError did not produce an API error")
			}
			if apiErr.Status != http.StatusBadRequest || apiErr.Code != sentinel.Code || apiErr.Message != "detail 7" {
				t.Errorf("= %d %s %q, want 400 %s \"detail 7\"", apiErr.Status, apiErr.Code, apiErr.Message, sentinel.Code)
			}
		})
	}
}

// ---- POST /orders: success paths ------------------------------------------------------

func TestPlaceOrderPassesTheResolvedRequestToTheStore(t *testing.T) {
	ev := newEnv(t)
	ev.prices.samples["BTCUSDT"] = prices.Sample{Price: dec("50000.12"), EventTime: testNow.UnixMilli() - 2500}
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: newOrder(papertrade.StatusFilled), Fill: newFill(), Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, marketBuyBody)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}

	p := ev.store.placed[0]
	if p.Request.Symbol != "BTCUSDT" || p.Request.BaseAsset != "BTC" {
		t.Errorf("request symbol/base = %q/%q, want BTCUSDT/BTC (uppercased, base from the row)", p.Request.Symbol, p.Request.BaseAsset)
	}
	if p.Request.Side != papertrade.SideBuy || p.Request.Type != papertrade.TypeMarket || !p.Request.Quantity.Equal(dec("0.001")) {
		t.Errorf("request = %+v, want a MARKET BUY of 0.001", p.Request)
	}
	if p.ClientOrderID != "cid-1" {
		t.Errorf("ClientOrderID = %q, want cid-1", p.ClientOrderID)
	}
	wantFilters := papertrade.Filters{
		TickSize: dec("0.01"), StepSize: dec("0.00001"), MinQty: dec("0.00001"), MaxQty: dec("9000"), MinNotional: dec("5"),
	}
	// decimal.Decimal is compared by value with Equal; == would compare internal representation.
	gotF := p.Filters
	if !gotF.TickSize.Equal(wantFilters.TickSize) || !gotF.StepSize.Equal(wantFilters.StepSize) ||
		!gotF.MinQty.Equal(wantFilters.MinQty) || !gotF.MaxQty.Equal(wantFilters.MaxQty) ||
		!gotF.MinNotional.Equal(wantFilters.MinNotional) {
		t.Errorf("Filters = %+v, want %+v", p.Filters, wantFilters)
	}
	if !p.Fees.Maker.Equal(dec("0.001")) || !p.Fees.Taker.Equal(dec("0.002")) || p.Fees.SlippageBps != 5 {
		t.Errorf("Fees = %+v, want the server's configured schedule", p.Fees)
	}
	if !p.Reference.Price.Equal(dec("50000.12")) || p.Reference.EventTime != testNow.UnixMilli()-2500 {
		t.Errorf("Reference = %+v, want the sample the handler read", p.Reference)
	}
	if p.MaxOpenOrders != 50 {
		t.Errorf("MaxOpenOrders = %d, want 50", p.MaxOpenOrders)
	}
}

func TestPlaceOrderAcceptsAQuoteAmountMarketBuy(t *testing.T) {
	ev := newEnv(t)
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: newOrder(papertrade.StatusFilled), Fill: newFill(), Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner,
		`{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quoteQuantity":"100.50"}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	got := ev.store.placed[0].Request
	if !got.QuoteQuantity.Equal(dec("100.5")) || !got.Quantity.IsZero() {
		t.Errorf("request = %+v, want QuoteQuantity 100.5 and no Quantity", got)
	}
}

func TestPlaceOrderFilledOnPlacementIsNotAnnounced(t *testing.T) {
	ev := newEnv(t)
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		o := newOrder(papertrade.StatusFilled)
		o.Type, o.Price = papertrade.TypeMarket, decimal.NullDecimal{}
		return store.PlaceResult{Order: o, Fill: newFill(), Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, marketBuyBody)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	if len(ev.publisher.msgs) != 0 {
		t.Errorf("an immediate fill was published to the matcher: %+v", ev.publisher.msgs)
	}

	body := res.json(t)
	order, _ := body["order"].(map[string]any)
	fill, _ := body["fill"].(map[string]any)
	if order["simulated"] != true || fill["simulated"] != true {
		t.Errorf("simulated flags = %v / %v, want true on both", order["simulated"], fill["simulated"])
	}
	if order["price"] != nil || order["quoteQuantity"] != nil || order["cancelReason"] != nil {
		t.Errorf("nullable order fields = %v / %v / %v, want JSON null", order["price"], order["quoteQuantity"], order["cancelReason"])
	}
	wantFill := map[string]string{
		"price": "50025", "quantity": "0.001", "quoteAmount": "50.025", "fee": "0.10005", "feeRate": "0.002",
		"referencePrice": "50000", "liquidity": "TAKER", "side": "BUY", "symbol": "BTCUSDT",
	}
	for k, want := range wantFill {
		if fill[k] != want {
			t.Errorf("fill.%s = %v, want the decimal string %q", k, fill[k], want)
		}
	}
	for _, k := range []string{"id", "orderId", "filledAt"} {
		if s, _ := fill[k].(string); s == "" {
			t.Errorf("fill.%s is missing", k)
		}
	}
}

func TestPlaceOrderRestingLimitIsAnnouncedToTheMatcher(t *testing.T) {
	ev := newEnv(t)
	order := newOrder(papertrade.StatusNew)
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: order, Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, limitBuyBody)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	if !strings.Contains(strings.ReplaceAll(res.Body, " ", ""), `"fill":null`) {
		t.Errorf("a resting order's response must carry an explicit null fill: %s", res.Body)
	}

	if len(ev.publisher.msgs) != 1 {
		t.Fatalf("published %d messages, want 1", len(ev.publisher.msgs))
	}
	msg := ev.publisher.msgs[0]
	want := store.OpenOrderRef{
		OrderID: order.ID, AccountID: order.AccountID, Symbol: "BTCUSDT", Side: papertrade.SideBuy,
		Price: dec("49000"), Quantity: dec("0.001"), AcceptedPriceTime: order.AcceptedPriceTime,
	}
	if msg.Op != paperbus.OpAdd || msg.Order.OrderID != want.OrderID || msg.Order.AccountID != want.AccountID ||
		msg.Order.Symbol != want.Symbol || msg.Order.Side != want.Side || !msg.Order.Price.Equal(want.Price) ||
		!msg.Order.Quantity.Equal(want.Quantity) || msg.Order.AcceptedPriceTime != want.AcceptedPriceTime {
		t.Errorf("published %+v, want an add of %+v", msg, want)
	}
}

func TestPlaceOrderIdempotentReplayReturns200AndIsNotAnnouncedAgain(t *testing.T) {
	ev := newEnv(t)
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		// The same resting order the first call created.
		return store.PlaceResult{Order: newOrder(papertrade.StatusNew), Created: false}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, limitBuyBody)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a replay; body %s", res.Code, res.Body)
	}
	if got, _ := res.json(t)["order"].(map[string]any)["id"].(string); got != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("order.id = %q, want the original order", got)
	}
	if len(ev.publisher.msgs) != 0 {
		t.Errorf("a replay was announced again: %+v", ev.publisher.msgs)
	}
}

// A retry of an order that already exists must come back unchanged even when the order
// could no longer be placed: here the symbol has been delisted and the feed has gone stale.
func TestPlaceOrderReplayIsAnsweredBeforeSymbolAndPriceChecks(t *testing.T) {
	ev := newEnv(t)
	ev.symbols.err = errors.New("symbol lookup must not run for a replay")
	ev.prices.getErr = errors.New("price lookup must not run for a replay")
	ev.store.findFn = func(owner, cid string) (store.PlaceResult, bool, error) {
		if owner != testOwner || cid != "cid-1" {
			t.Errorf("FindPlacedOrder(%q, %q), want the session owner and the body's clientOrderId", owner, cid)
		}
		return store.PlaceResult{Order: newOrder(papertrade.StatusNew)}, true, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, limitBuyBody)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a replay; body %s", res.Code, res.Body)
	}
	if got, _ := res.json(t)["order"].(map[string]any)["id"].(string); got != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("order.id = %q, want the original order", got)
	}
	if len(ev.store.placed) != 0 {
		t.Errorf("PlaceOrder ran for a replay: %+v", ev.store.placed)
	}
	if len(ev.publisher.msgs) != 0 {
		t.Errorf("a replay was announced again: %+v", ev.publisher.msgs)
	}
}

func TestPlaceOrderReplayAfterResetIsRejected(t *testing.T) {
	ev := newEnv(t)
	ev.store.findFn = func(string, string) (store.PlaceResult, bool, error) {
		return store.PlaceResult{}, false, &papertrade.Error{
			Code: papertrade.ErrInvalidOrder.Code, Message: "clientOrderId was already used before the account was reset",
		}
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, limitBuyBody)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", res.Code, res.Body)
	}
	if got := res.json(t)["error"].(map[string]any)["code"]; got != "PAPER_INVALID_ORDER" {
		t.Errorf("error.code = %v, want PAPER_INVALID_ORDER", got)
	}
}

func TestPlaceOrderPublishFailureStillSucceeds(t *testing.T) {
	ev := newEnv(t)
	ev.publisher.err = errors.New("redis: connection refused")
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: newOrder(papertrade.StatusNew), Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, limitBuyBody)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 even though the publish failed; body %s", res.Code, res.Body)
	}
	if len(ev.publisher.msgs) != 1 {
		t.Errorf("publish attempts = %d, want 1", len(ev.publisher.msgs))
	}
}

func TestPublishOutlivesAClientThatHungUp(t *testing.T) {
	ev := newEnv(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/paper/orders", strings.NewReader(limitBuyBody))
	reqCtx, hangUp := context.WithCancel(req.Context())
	defer hangUp()

	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		// The commit succeeded; the client disconnects right after it.
		hangUp()
		return store.PlaceResult{Order: newOrder(papertrade.StatusNew), Created: true}, nil
	}
	var publishCtxErr error
	var hasDeadline bool
	ev.publisher.check = func(ctx context.Context) {
		publishCtxErr = ctx.Err()
		_, hasDeadline = ctx.Deadline()
	}

	ev.doReq(req.WithContext(reqCtx), testOwner)

	if len(ev.publisher.msgs) != 1 {
		t.Fatalf("published %d messages, want 1", len(ev.publisher.msgs))
	}
	if publishCtxErr != nil {
		t.Errorf("publish context was cancelled with the request: %v", publishCtxErr)
	}
	if !hasDeadline {
		t.Error("publish context has no deadline; a stuck Redis would hold the response")
	}
}

// ---- DELETE /orders/:id ---------------------------------------------------------------

func TestCancelOrder(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	tests := []struct {
		name        string
		path        string
		storeResult func() (store.PaperOrder, error)
		wantStatus  int
		wantCode    string
		wantStore   bool
		wantPublish bool
	}{
		{
			name: "open order is cancelled", path: "/v1/paper/orders/" + id,
			storeResult: func() (store.PaperOrder, error) {
				o := newOrder(papertrade.StatusCanceled)
				reason := "USER"
				o.CancelReason = &reason
				return o, nil
			},
			wantStatus: 200, wantStore: true, wantPublish: true,
		},
		{
			name: "another user's order is a 404", path: "/v1/paper/orders/" + id,
			storeResult: func() (store.PaperOrder, error) { return store.PaperOrder{}, store.ErrPaperOrderNotFound },
			wantStatus:  404, wantCode: httpx.CodeNotFound, wantStore: true,
		},
		{
			name: "filled order is a 409", path: "/v1/paper/orders/" + id,
			storeResult: func() (store.PaperOrder, error) { return store.PaperOrder{}, papertrade.ErrOrderNotOpen },
			wantStatus:  409, wantCode: "PAPER_ORDER_NOT_OPEN", wantStore: true,
		},
		{
			name: "id that is not a uuid is a 404 without a store call", path: "/v1/paper/orders/not-a-uuid",
			wantStatus: 404, wantCode: httpx.CodeNotFound,
		},
		{
			name: "server fault", path: "/v1/paper/orders/" + id,
			storeResult: func() (store.PaperOrder, error) { return store.PaperOrder{}, errors.New("boom: secret-detail") },
			wantStatus:  500, wantCode: httpx.CodeInternal, wantStore: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			if tt.storeResult != nil {
				ev.store.cancelFn = func(string, uuid.UUID, string) (store.PaperOrder, error) { return tt.storeResult() }
			}

			res := ev.do(http.MethodDelete, tt.path, testOwner, "")
			if res.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", res.Code, tt.wantStatus, res.Body)
			}
			if tt.wantCode != "" && res.errorCode(t) != tt.wantCode {
				t.Errorf("code = %q, want %q", res.errorCode(t), tt.wantCode)
			}
			if strings.Contains(res.Body, "secret-detail") {
				t.Errorf("internal cause leaked to the client: %s", res.Body)
			}
			if (len(ev.store.canceled) == 1) != tt.wantStore {
				t.Errorf("store cancel calls = %v, want called=%v", ev.store.canceled, tt.wantStore)
			}
			if tt.wantStore {
				if want := fmt.Sprintf("%s|%s|USER", testOwner, id); ev.store.canceled[0] != want {
					t.Errorf("CancelOrder args = %q, want %q", ev.store.canceled[0], want)
				}
			}
			if (len(ev.publisher.msgs) == 1) != tt.wantPublish {
				t.Errorf("publishes = %+v, want published=%v", ev.publisher.msgs, tt.wantPublish)
			}
			if tt.wantPublish {
				msg := ev.publisher.msgs[0]
				if msg.Op != paperbus.OpRemove || msg.Order.OrderID.String() != id || msg.Order.Symbol != "BTCUSDT" {
					t.Errorf("published %+v, want a remove of order %s on BTCUSDT", msg, id)
				}
				body := res.json(t)
				if body["status"] != "CANCELED" || body["cancelReason"] != "USER" || body["simulated"] != true {
					t.Errorf("cancel response = %v, want the CANCELED order with reason USER and simulated true", body)
				}
			}
		})
	}
}

func TestCancelOrderPublishFailureStillSucceeds(t *testing.T) {
	ev := newEnv(t)
	ev.publisher.err = errors.New("redis down")
	ev.store.cancelFn = func(string, uuid.UUID, string) (store.PaperOrder, error) {
		return newOrder(papertrade.StatusCanceled), nil
	}

	res := ev.do(http.MethodDelete, "/v1/paper/orders/11111111-1111-1111-1111-111111111111", testOwner, "")
	if res.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 even though the publish failed; body %s", res.Code, res.Body)
	}
}

// ---- account --------------------------------------------------------------------------

func accountState() store.PaperAccountState {
	return store.PaperAccountState{
		Account: store.PaperAccount{
			Epoch: 3, StartingBalance: dec("10000"), NetDeposits: dec("5000"),
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		},
		Balances: papertrade.Balances{
			"USDT": {Free: dec("9000.5"), Locked: dec("100")},
			"BTC":  {Free: dec("0.4"), Locked: dec("0.1")},
			"ETH":  {Free: dec("0"), Locked: dec("0")}, // fully sold: no row to show
		},
		Positions: map[string]papertrade.Position{
			"BTC": {AvgCost: dec("40000"), RealizedPnL: dec("12.5")},
			"ETH": {AvgCost: dec("2000"), RealizedPnL: dec("3")},
		},
		OpenOrderCount: 2,
	}
}

func TestGetAccountShape(t *testing.T) {
	ev := newEnv(t)
	ev.store.state = accountState()
	ev.prices.samples["BTCUSDT"] = freshSample("50000")

	res := ev.do(http.MethodGet, "/v1/paper/account", testOwner, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.Code, res.Body)
	}
	body := res.json(t)

	if body["simulated"] != true {
		t.Errorf("simulated = %v, want true", body["simulated"])
	}
	if body["epoch"] != float64(3) || body["openOrderCount"] != float64(2) {
		t.Errorf("epoch/openOrderCount = %v/%v, want 3/2", body["epoch"], body["openOrderCount"])
	}
	if body["startingBalance"] != "10000" || body["createdAt"] != "2026-01-02T03:04:05Z" {
		t.Errorf("startingBalance/createdAt = %v/%v", body["startingBalance"], body["createdAt"])
	}
	// 9100.5 USDT + 0.5 BTC * 50000 = 34100.5.
	if body["equity"] != "34100.5" || body["equityStale"] != false {
		t.Errorf("equity/equityStale = %v/%v, want the string 34100.5 and false", body["equity"], body["equityStale"])
	}
	// 34100.5 - 10000 starting - 5000 topped up = 19100.5.
	if body["netDeposits"] != "5000" || body["totalPnl"] != "19100.5" {
		t.Errorf("netDeposits/totalPnl = %v/%v, want the strings 5000 and 19100.5", body["netDeposits"], body["totalPnl"])
	}

	balances, _ := body["balances"].([]any)
	if len(balances) != 2 {
		t.Fatalf("balances = %v, want USDT then BTC only (no zero ETH row)", balances)
	}
	usdt, _ := balances[0].(map[string]any)
	btcBal, _ := balances[1].(map[string]any)
	if usdt["asset"] != "USDT" || usdt["free"] != "9000.5" || usdt["locked"] != "100" {
		t.Errorf("USDT balance = %v", usdt)
	}
	if btcBal["asset"] != "BTC" || btcBal["free"] != "0.4" || btcBal["locked"] != "0.1" {
		t.Errorf("BTC balance = %v", btcBal)
	}

	positions, _ := body["positions"].([]any)
	if len(positions) != 1 {
		t.Fatalf("positions = %v, want only BTC", positions)
	}
	pos, _ := positions[0].(map[string]any)
	// (50000 - 40000) * 0.5 = 5000.
	want := map[string]any{
		"asset": "BTC", "symbol": "BTCUSDT", "quantity": "0.5", "avgCost": "40000", "realizedPnl": "12.5",
		"markPrice": "50000", "unrealizedPnl": "5000", "priceStale": false,
	}
	for k, w := range want {
		if pos[k] != w {
			t.Errorf("position.%s = %v, want %v", k, pos[k], w)
		}
	}
}

func TestGetAccountMarksStaleAndMissingPrices(t *testing.T) {
	tests := []struct {
		name           string
		sample         *prices.Sample
		wantMark       any
		wantPnl        any
		wantPosStale   bool
		wantEquity     string
		wantEquityStal bool
	}{
		{
			name:     "stale price still marks, flagged",
			sample:   &prices.Sample{Price: dec("50000"), EventTime: testNow.UnixMilli() - 30_000},
			wantMark: "50000", wantPnl: "5000", wantPosStale: true, wantEquity: "34100.5", wantEquityStal: true,
		},
		{
			name:     "no price: null mark and unrealized, equity excludes the holding",
			sample:   nil,
			wantMark: nil, wantPnl: nil, wantPosStale: true, wantEquity: "9100.5", wantEquityStal: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.store.state = accountState()
			delete(ev.prices.samples, "BTCUSDT")
			if tt.sample != nil {
				ev.prices.samples["BTCUSDT"] = *tt.sample
			}

			body := ev.do(http.MethodGet, "/v1/paper/account", testOwner, "").json(t)
			pos, _ := body["positions"].([]any)[0].(map[string]any)
			if pos["markPrice"] != tt.wantMark || pos["unrealizedPnl"] != tt.wantPnl || pos["priceStale"] != tt.wantPosStale {
				t.Errorf("position = %v, want mark %v pnl %v stale %v", pos, tt.wantMark, tt.wantPnl, tt.wantPosStale)
			}
			if body["equity"] != tt.wantEquity || body["equityStale"] != tt.wantEquityStal {
				t.Errorf("equity/equityStale = %v/%v, want %s/%v", body["equity"], body["equityStale"], tt.wantEquity, tt.wantEquityStal)
			}
		})
	}
}

func TestGetAccountSurvivesAPriceStoreFailure(t *testing.T) {
	ev := newEnv(t)
	ev.store.state = accountState()
	ev.prices.manyErr = errors.New("redis down")

	res := ev.do(http.MethodGet, "/v1/paper/account", testOwner, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 with unmarked holdings; body %s", res.Code, res.Body)
	}
	body := res.json(t)
	if body["equityStale"] != true {
		t.Errorf("equityStale = %v, want true when no price could be read", body["equityStale"])
	}
	pos, _ := body["positions"].([]any)[0].(map[string]any)
	if pos["markPrice"] != nil {
		t.Errorf("markPrice = %v, want null", pos["markPrice"])
	}
}

func TestGetAccountEmptyHoldingsRenderEmptyArrays(t *testing.T) {
	ev := newEnv(t)
	ev.store.state = store.PaperAccountState{
		Account:  store.PaperAccount{Epoch: 1, StartingBalance: dec("10000"), CreatedAt: testNow},
		Balances: papertrade.Balances{"USDT": {Free: dec("10000")}},
	}

	body := ev.do(http.MethodGet, "/v1/paper/account", testOwner, "").json(t)
	if p, ok := body["positions"].([]any); !ok || len(p) != 0 {
		t.Errorf("positions = %v, want [] not null", body["positions"])
	}
	if body["equity"] != "10000" || body["equityStale"] != false {
		t.Errorf("equity/equityStale = %v/%v, want 10000/false", body["equity"], body["equityStale"])
	}
	if body["netDeposits"] != "0" || body["totalPnl"] != "0" {
		t.Errorf("netDeposits/totalPnl = %v/%v, want 0/0", body["netDeposits"], body["totalPnl"])
	}
}

// The spec's "top-up is not profit": equity 15000 on a 10000 start with 5000 deposited and no
// trades is zero PnL.
func TestGetAccountTopUpIsNotProfit(t *testing.T) {
	ev := newEnv(t)
	ev.store.state = store.PaperAccountState{
		Account: store.PaperAccount{
			Epoch: 1, StartingBalance: dec("10000"), NetDeposits: dec("5000"), CreatedAt: testNow,
		},
		Balances: papertrade.Balances{"USDT": {Free: dec("15000")}},
	}

	body := ev.do(http.MethodGet, "/v1/paper/account", testOwner, "").json(t)
	if body["equity"] != "15000" || body["netDeposits"] != "5000" || body["totalPnl"] != "0" {
		t.Errorf("equity/netDeposits/totalPnl = %v/%v/%v, want 15000/5000/0",
			body["equity"], body["netDeposits"], body["totalPnl"])
	}
}

func TestGetAccountStoreFailureIs500(t *testing.T) {
	ev := newEnv(t)
	ev.store.stateErr = errors.New("db: secret-detail")

	res := ev.do(http.MethodGet, "/v1/paper/account", testOwner, "")
	if res.Code != http.StatusInternalServerError || strings.Contains(res.Body, "secret-detail") {
		t.Errorf("= %d %s, want a generic 500", res.Code, res.Body)
	}
}

func TestResetAccount(t *testing.T) {
	ev := newEnv(t)
	ev.store.resetState = store.PaperAccountState{
		Account:  store.PaperAccount{Epoch: 4, StartingBalance: dec("10000"), CreatedAt: testNow},
		Balances: papertrade.Balances{"USDT": {Free: dec("10000")}},
	}

	res := ev.do(http.MethodPost, "/v1/paper/account/reset", testOwner, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.Code, res.Body)
	}
	if len(ev.store.resetCalls) != 1 || !ev.store.resetCalls[0].Equal(dec("10000")) {
		t.Errorf("reset calls = %v, want one at the configured starting balance", ev.store.resetCalls)
	}
	body := res.json(t)
	if body["epoch"] != float64(4) || body["simulated"] != true || body["openOrderCount"] != float64(0) {
		t.Errorf("reset response = %v, want the fresh epoch-4 account", body)
	}

	ev.store.resetErr = errors.New("db: secret-detail")
	if res := ev.do(http.MethodPost, "/v1/paper/account/reset", testOwner, ""); res.Code != 500 || strings.Contains(res.Body, "secret-detail") {
		t.Errorf("failing reset = %d %s, want a generic 500", res.Code, res.Body)
	}
}

// ---- lists ----------------------------------------------------------------------------

func TestListOrders(t *testing.T) {
	tests := []struct {
		name         string
		query        string
		next         string
		storeErr     error
		wantStatus   int
		wantCode     string
		wantOpenOnly bool
		wantCursor   string
		wantLimit    int
		wantNext     any
	}{
		{name: "default is all", query: "", wantStatus: 200, wantNext: nil},
		{name: "open only", query: "?status=open", wantStatus: 200, wantOpenOnly: true, wantNext: nil},
		{name: "explicit all", query: "?status=all", wantStatus: 200, wantNext: nil},
		{name: "cursor and limit pass through, next cursor returned", query: "?cursor=abc&limit=25&status=open", next: "def", wantStatus: 200, wantOpenOnly: true, wantCursor: "abc", wantLimit: 25, wantNext: "def"},
		{name: "unknown status", query: "?status=filled", wantStatus: 400, wantCode: httpx.CodeBadRequest},
		{name: "bad limit", query: "?limit=lots", wantStatus: 400, wantCode: httpx.CodeBadRequest},
		{name: "forged cursor", query: "?cursor=forged", storeErr: store.ErrInvalidPaperCursor, wantStatus: 400, wantCode: httpx.CodeBadRequest, wantCursor: "forged"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.store.orders = []store.PaperOrder{newOrder(papertrade.StatusNew)}
			ev.store.ordersNext = tt.next
			ev.store.ordersErr = tt.storeErr

			res := ev.do(http.MethodGet, "/v1/paper/orders"+tt.query, testOwner, "")
			if res.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", res.Code, tt.wantStatus, res.Body)
			}
			if tt.wantCode != "" {
				if res.errorCode(t) != tt.wantCode {
					t.Errorf("code = %q, want %q", res.errorCode(t), tt.wantCode)
				}
				return
			}
			a := ev.store.ordersArgs
			if a.openOnly != tt.wantOpenOnly || a.cursor != tt.wantCursor || a.limit != tt.wantLimit {
				t.Errorf("store args = %+v, want open=%v cursor=%q limit=%d", a, tt.wantOpenOnly, tt.wantCursor, tt.wantLimit)
			}
			body := res.json(t)
			if body["nextCursor"] != tt.wantNext {
				t.Errorf("nextCursor = %v, want %v", body["nextCursor"], tt.wantNext)
			}
			orders, _ := body["orders"].([]any)
			if len(orders) != 1 || orders[0].(map[string]any)["simulated"] != true {
				t.Errorf("orders = %v, want one simulated order", orders)
			}
		})
	}
}

func TestListOrdersEmptyIsAnEmptyArray(t *testing.T) {
	ev := newEnv(t)
	res := ev.do(http.MethodGet, "/v1/paper/orders", testOwner, "")
	if !strings.Contains(res.Body, `"orders":[]`) {
		t.Errorf("body = %s, want an empty array rather than null", res.Body)
	}
}

func TestListFills(t *testing.T) {
	ev := newEnv(t)
	ev.store.fills = []store.PaperFill{*newFill()}
	ev.store.fillsNext = "next-page"

	res := ev.do(http.MethodGet, "/v1/paper/fills?cursor=abc", testOwner, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.Code, res.Body)
	}
	if ev.store.fillsArgs.cursor != "abc" {
		t.Errorf("cursor passed to the store = %q, want abc", ev.store.fillsArgs.cursor)
	}
	body := res.json(t)
	fills, _ := body["fills"].([]any)
	if len(fills) != 1 || fills[0].(map[string]any)["simulated"] != true || body["nextCursor"] != "next-page" {
		t.Errorf("body = %v, want one simulated fill and nextCursor next-page", body)
	}

	ev.store.fillsErr = store.ErrInvalidPaperCursor
	if res := ev.do(http.MethodGet, "/v1/paper/fills?cursor=forged", testOwner, ""); res.Code != 400 || res.errorCode(t) != httpx.CodeBadRequest {
		t.Errorf("forged cursor = %d %s, want 400 bad_request", res.Code, res.Body)
	}
}

// ---- activity -------------------------------------------------------------------------

func TestGetActivity(t *testing.T) {
	filled := newOrder(papertrade.StatusFilled)
	ev := newEnv(t)
	ev.store.activity = []store.PaperActivity{
		{Seq: 8, Type: store.PaperActivityOrderCreated, Order: &filled, CreatedAt: testNow},
		{Seq: 9, Type: store.PaperActivityOrderFilled, Order: &filled, Fill: newFill(), CreatedAt: testNow},
		{Seq: 10, Type: store.PaperActivityAccountReset, CreatedAt: testNow},
	}
	ev.store.activityNext = 10

	res := ev.do(http.MethodGet, "/v1/paper/activity?after=7&limit=3", testOwner, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.Code, res.Body)
	}
	if ev.store.activityArgs.after != 7 || ev.store.activityArgs.limit != 3 {
		t.Errorf("store args = %+v, want after 7 limit 3", ev.store.activityArgs)
	}

	body := res.json(t)
	if body["nextCursor"] != float64(10) {
		t.Errorf("nextCursor = %v, want 10", body["nextCursor"])
	}
	entries, _ := body["entries"].([]any)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	e0, e1, e2 := entries[0].(map[string]any), entries[1].(map[string]any), entries[2].(map[string]any)
	if e0["seq"] != float64(8) || e0["type"] != "ORDER_CREATED" || e0["fill"] != nil || e0["order"] == nil {
		t.Errorf("created entry = %v", e0)
	}
	if e1["type"] != "ORDER_FILLED" || e1["fill"] == nil || e1["order"] == nil {
		t.Errorf("filled entry = %v, want both order and fill", e1)
	}
	if e2["type"] != "ACCOUNT_RESET" || e2["order"] != nil || e2["fill"] != nil {
		t.Errorf("reset entry = %v, want null order and fill", e2)
	}
}

func TestGetActivityNothingNewKeepsTheCursor(t *testing.T) {
	ev := newEnv(t)
	ev.store.activityNext = 42 // the store echoes `after` when nothing is new

	res := ev.do(http.MethodGet, "/v1/paper/activity?after=42", testOwner, "")
	if !strings.Contains(res.Body, `"entries":[]`) || res.json(t)["nextCursor"] != float64(42) {
		t.Errorf("body = %s, want empty entries and the same cursor 42", res.Body)
	}
}

func TestGetActivityParameterValidation(t *testing.T) {
	tests := []struct {
		name  string
		query string
		after int64
		limit int
		want  int
	}{
		{"defaults", "", 0, 0, 200},
		{"limit only", "?limit=500", 0, 500, 200}, // the store clamps; the handler passes it through
		{"negative after", "?after=-1", 0, 0, 400},
		{"non-numeric after", "?after=abc", 0, 0, 400},
		{"fractional after", "?after=1.5", 0, 0, 400},
		{"negative limit", "?limit=-5", 0, 0, 400},
		{"non-numeric limit", "?limit=x", 0, 0, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			res := ev.do(http.MethodGet, "/v1/paper/activity"+tt.query, testOwner, "")
			if res.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %s", res.Code, tt.want, res.Body)
			}
			if tt.want == 200 && (ev.store.activityArgs.after != tt.after || ev.store.activityArgs.limit != tt.limit) {
				t.Errorf("store args = %+v, want after %d limit %d", ev.store.activityArgs, tt.after, tt.limit)
			}
		})
	}
}

// ---- equity ---------------------------------------------------------------------------

func TestGetEquityRangeValidation(t *testing.T) {
	day := 24 * time.Hour
	iso := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	tests := []struct {
		name     string
		query    string
		wantCode int
		from, to time.Time // expected store range for 200s
	}{
		{name: "defaults to the last 7 days", query: "", wantCode: 200, from: testNow.Add(-7 * day), to: testNow},
		{
			name:     "explicit range",
			query:    "?from=" + iso(testNow.Add(-2*day)) + "&to=" + iso(testNow.Add(-day)),
			wantCode: 200, from: testNow.Add(-2 * day), to: testNow.Add(-day),
		},
		{name: "only from: to is now", query: "?from=" + iso(testNow.Add(-3*day)), wantCode: 200, from: testNow.Add(-3 * day), to: testNow},
		{name: "only to: from is 7 days earlier", query: "?to=" + iso(testNow.Add(-day)), wantCode: 200, from: testNow.Add(-8 * day), to: testNow.Add(-day)},
		{
			name:     "exactly 90 days is allowed",
			query:    "?from=" + iso(testNow.Add(-90*day)) + "&to=" + iso(testNow),
			wantCode: 200, from: testNow.Add(-90 * day), to: testNow,
		},
		{name: "from after to", query: "?from=" + iso(testNow) + "&to=" + iso(testNow.Add(-day)), wantCode: 400},
		{name: "range over 90 days", query: "?from=" + iso(testNow.Add(-90*day-time.Second)) + "&to=" + iso(testNow), wantCode: 400},
		{name: "from alone older than 90 days", query: "?from=" + iso(testNow.Add(-100*day)), wantCode: 400},
		{name: "from is not a timestamp", query: "?from=yesterday", wantCode: 400},
		{name: "to is not a timestamp", query: "?to=2026-13-45", wantCode: 400},
		{name: "date without time", query: "?from=2026-01-02", wantCode: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.store.equityArgs.from = time.Time{}

			res := ev.do(http.MethodGet, "/v1/paper/equity"+tt.query, testOwner, "")
			if res.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d; body %s", res.Code, tt.wantCode, res.Body)
			}
			if tt.wantCode == 400 {
				if res.errorCode(t) != httpx.CodeBadRequest {
					t.Errorf("code = %q, want bad_request", res.errorCode(t))
				}
				if !ev.store.equityArgs.from.IsZero() {
					t.Error("an invalid range reached the store")
				}
				return
			}
			if !ev.store.equityArgs.from.Equal(tt.from) || !ev.store.equityArgs.to.Equal(tt.to) {
				t.Errorf("store range = [%s, %s], want [%s, %s]", ev.store.equityArgs.from, ev.store.equityArgs.to, tt.from, tt.to)
			}
		})
	}
}

func TestGetEquityPoints(t *testing.T) {
	ev := newEnv(t)
	ev.store.equity = []store.EquityPoint{
		{
			TakenAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Equity: dec("10000.000000000000000000"),
			NetDeposits: dec("0.000000000000000000"), PnL: dec("0"),
		},
		{
			TakenAt: time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), Equity: dec("15012.5"),
			NetDeposits: dec("5000"), PnL: dec("12.5"),
		},
	}

	res := ev.do(http.MethodGet, "/v1/paper/equity", testOwner, "")
	points, _ := res.json(t)["points"].([]any)
	if len(points) != 2 {
		t.Fatalf("points = %v, want 2", points)
	}
	p0, p1 := points[0].(map[string]any), points[1].(map[string]any)
	if p0["takenAt"] != "2026-01-01T00:00:00Z" || p0["equity"] != "10000" || p1["equity"] != "15012.5" {
		t.Errorf("points = %v, want RFC 3339 times and trimmed decimal strings", points)
	}
	if p0["netDeposits"] != "0" || p0["pnl"] != "0" || p1["netDeposits"] != "5000" || p1["pnl"] != "12.5" {
		t.Errorf("points = %v, want netDeposits 0/5000 and pnl 0/12.5 as decimal strings", points)
	}

	ev.store.equity = nil
	if body := ev.do(http.MethodGet, "/v1/paper/equity", testOwner, "").Body; !strings.Contains(body, `"points":[]`) {
		t.Errorf("body = %s, want an empty array rather than null", body)
	}
}

// The spec's scenario, end to end through the handler: a 1 USDT market buy on a symbol whose
// minimum notional is 5 is refused before the price is read, with both numbers in the message.
func TestPlaceOrderMinNotionalMessageCarriesTheNumbers(t *testing.T) {
	ev := newEnv(t)
	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner,
		`{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quoteQuantity":"1"}`)
	if res.Code != http.StatusBadRequest || res.errorCode(t) != "PAPER_MIN_NOTIONAL" {
		t.Fatalf("= %d %s, want 400 PAPER_MIN_NOTIONAL", res.Code, res.Body)
	}
	errBody, _ := res.json(t)["error"].(map[string]any)
	if msg := errBody["message"]; msg != "order value 1 USDT is below the minimum 5 USDT" {
		t.Errorf("message = %v, want the order value and the minimum", msg)
	}
	if len(ev.store.placed) != 0 {
		t.Error("an order below the minimum reached the store")
	}
}

// ---- rules ----------------------------------------------------------------------------

func TestGetSymbolRules(t *testing.T) {
	i32 := func(v int32) *int32 { return &v }
	yes, no := true, false

	tests := []struct {
		name   string
		path   string
		mutate func(*dbgen.GetTradableSymbolRow)
		want   map[string]any
	}{
		{
			name: "symbol with a trailing filter and both permissions",
			path: "/v1/paper/rules/BTCUSDT",
			mutate: func(r *dbgen.GetTradableSymbolRow) {
				r.MinTrailingAboveDelta, r.MaxTrailingAboveDelta = i32(15), i32(1500)
				r.MinTrailingBelowDelta, r.MaxTrailingBelowDelta = i32(20), i32(2500)
				r.AllowTrailingStop, r.OcoAllowed = &yes, &no
			},
			want: map[string]any{
				"symbol": "BTCUSDT", "baseAsset": "BTC", "quoteAsset": "USDT",
				"tickSize": "0.01", "stepSize": "0.00001", "minQty": "0.00001", "maxQty": "9000",
				"minNotional": "5", "makerFee": "0.001", "takerFee": "0.002",
				"minTrailingAboveDelta": float64(15), "maxTrailingAboveDelta": float64(1500),
				"minTrailingBelowDelta": float64(20), "maxTrailingBelowDelta": float64(2500),
				"allowTrailingStop": true, "ocoAllowed": false,
			},
		},
		{
			name:   "no trailing filter falls back to 10-2000 and unknown permissions read false",
			path:   "/v1/paper/rules/BTCUSDT",
			mutate: func(*dbgen.GetTradableSymbolRow) {},
			want: map[string]any{
				"minTrailingAboveDelta": float64(10), "maxTrailingAboveDelta": float64(2000),
				"minTrailingBelowDelta": float64(10), "maxTrailingBelowDelta": float64(2000),
				"allowTrailingStop": false, "ocoAllowed": false,
			},
		},
		{
			name: "a partial trailing filter is treated as none",
			path: "/v1/paper/rules/BTCUSDT",
			mutate: func(r *dbgen.GetTradableSymbolRow) {
				r.MinTrailingAboveDelta, r.MaxTrailingAboveDelta = i32(15), i32(1500)
			},
			want: map[string]any{"minTrailingAboveDelta": float64(10), "maxTrailingAboveDelta": float64(2000)},
		},
		{
			name:   "no maximum quantity is null, not zero",
			path:   "/v1/paper/rules/BTCUSDT",
			mutate: func(r *dbgen.GetTradableSymbolRow) { r.MaxQty = decimal.NullDecimal{} },
			want:   map[string]any{"maxQty": nil},
		},
		{
			name:   "the symbol is normalised like an order's",
			path:   "/v1/paper/rules/btcusdt",
			mutate: func(*dbgen.GetTradableSymbolRow) {},
			want:   map[string]any{"symbol": "BTCUSDT"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			row := btcRow()
			tt.mutate(&row)
			ev.symbols.rows["BTCUSDT"] = row

			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.Header.Set("X-Test-User", testOwner)
			rec := httptest.NewRecorder()
			ev.e.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Cache-Control"); got != "private, max-age=3600" {
				t.Errorf("Cache-Control = %q, want private, max-age=3600", got)
			}
			body := response{Code: rec.Code, Body: rec.Body.String()}.json(t)
			for k, w := range tt.want {
				if got, present := body[k]; !present || got != w {
					t.Errorf("%s = %v (present %v), want %v", k, got, present, w)
				}
			}
			if _, present := body["simulated"]; present {
				t.Error("rules carry simulated; they are real Binance rules")
			}
		})
	}
}

func TestGetSymbolRulesRejectsSymbolsTheUniverseCannotTrade(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		mutate func(*dbgen.GetTradableSymbolRow)
	}{
		{"unknown symbol", "/v1/paper/rules/NOPEUSDT", nil},
		{"not eligible", "/v1/paper/rules/BTCUSDT", func(r *dbgen.GetTradableSymbolRow) { r.Eligible = false }},
		{"not a USDT pair", "/v1/paper/rules/BTCUSDT", func(r *dbgen.GetTradableSymbolRow) { r.QuoteAsset = "BUSD" }},
		{"no min notional", "/v1/paper/rules/BTCUSDT", func(r *dbgen.GetTradableSymbolRow) { r.MinNotional = decimal.NullDecimal{} }},
		{"zero tick size", "/v1/paper/rules/BTCUSDT", func(r *dbgen.GetTradableSymbolRow) { r.TickSize = nullDec("0") }},
		{"unsafe symbol", "/v1/paper/rules/BTC%20USDT", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			if tt.mutate != nil {
				row := btcRow()
				tt.mutate(&row)
				ev.symbols.rows["BTCUSDT"] = row
			}

			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.Header.Set("X-Test-User", testOwner)
			rec := httptest.NewRecorder()
			ev.e.ServeHTTP(rec, req)

			res := response{Code: rec.Code, Body: rec.Body.String()}
			if res.Code != http.StatusBadRequest || res.errorCode(t) != "PAPER_SYMBOL_UNAVAILABLE" {
				t.Errorf("= %d %s, want 400 PAPER_SYMBOL_UNAVAILABLE", res.Code, res.Body)
			}
			// A rejection must not be cached as if it were the symbol's rules.
			if got := rec.Header().Get("Cache-Control"); got != "" {
				t.Errorf("Cache-Control on a rejection = %q, want none", got)
			}
		})
	}
}

func TestGetSymbolRulesLookupFailureIs500(t *testing.T) {
	ev := newEnv(t)
	ev.symbols.err = errors.New("db down: secret-detail")
	res := ev.do(http.MethodGet, "/v1/paper/rules/BTCUSDT", testOwner, "")
	if res.Code != http.StatusInternalServerError || strings.Contains(res.Body, "secret-detail") {
		t.Errorf("= %d %s, want a 500 that hides the cause", res.Code, res.Body)
	}
}

// ---- misc -----------------------------------------------------------------------------

func TestOversizedBodyKeeps413(t *testing.T) {
	ev := newEnv(t)
	huge := `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"1","clientOrderId":"` + strings.Repeat("a", 1<<20) + `"}`
	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, huge)
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413; body %.200s", res.Code, res.Body)
	}
}

func TestNilPublisherIsSafe(t *testing.T) {
	ev := newEnv(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ev.e = httpx.NewEcho(logger)
	g := ev.e.Group("/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.SetRequest(c.Request().WithContext(auth.ContextWithOwner(c.Request().Context(), testOwner)))
			return next(c)
		}
	})
	New(Options{Store: ev.store, Symbols: ev.symbols, Prices: ev.prices, Config: testConfig,
		Now: func() time.Time { return testNow }}).Register(g)
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: newOrder(papertrade.StatusNew), Created: true}, nil
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/paper/orders", bytes.NewReader([]byte(limitBuyBody)))
	rec := httptest.NewRecorder()
	ev.e.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Errorf("status = %d, want 201 with no publisher configured; body %s", rec.Code, rec.Body.String())
	}
}
