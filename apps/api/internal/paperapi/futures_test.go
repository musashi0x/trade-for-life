package paperapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

type fakeFuturesStore struct {
	ensured   []string
	placed    []store.FuturesPlaceParams
	placeErr  error
	placeRes  store.FuturesOrderResult
	transfers []store.TransferParams
	cancelErr error
	rules     map[string]store.FuturesSymbolRules
}

func (f *fakeFuturesStore) EnsureWallet(_ context.Context, owner string, _ decimal.Decimal) error {
	f.ensured = append(f.ensured, owner)
	return nil
}
func (f *fakeFuturesStore) State(context.Context, string) (store.FuturesAccountState, error) {
	return store.FuturesAccountState{Wallet: store.FuturesWallet{Balance: dec("100")}, Locked: decimal.Zero, SpotFree: dec("900")}, nil
}
func (f *fakeFuturesStore) SymbolRules(_ context.Context, symbol string) (store.FuturesSymbolRules, error) {
	r, ok := f.rules[symbol]
	if !ok {
		return store.FuturesSymbolRules{}, store.ErrFuturesSymbolNotFound
	}
	return r, nil
}
func (f *fakeFuturesStore) Transfer(_ context.Context, _ string, p store.TransferParams) (store.TransferResult, error) {
	f.transfers = append(f.transfers, p)
	if p.Amount.GreaterThan(dec("900")) {
		return store.TransferResult{}, paperfutures.ErrTransferInsufficient
	}
	return store.TransferResult{Created: true, SpotFree: dec("400"), FuturesBalance: dec("600")}, nil
}
func (f *fakeFuturesStore) SetLeverage(_ context.Context, _, _ string, leverage, max int) error {
	if leverage > max {
		return paperfutures.ErrLeverageNotAllowed
	}
	return nil
}
func (f *fakeFuturesStore) AdjustMargin(context.Context, string, store.AdjustMarginParams) (store.FuturesPosition, error) {
	return store.FuturesPosition{}, store.ErrFuturesPositionNotFound
}
func (f *fakeFuturesStore) FindOrder(context.Context, string, string) (store.FuturesOrderResult, bool, error) {
	return store.FuturesOrderResult{}, false, nil
}
func (f *fakeFuturesStore) PlaceOrder(_ context.Context, _ string, p store.FuturesPlaceParams) (store.FuturesOrderResult, error) {
	f.placed = append(f.placed, p)
	return f.placeRes, f.placeErr
}
func (f *fakeFuturesStore) CancelOrder(context.Context, string, uuid.UUID) (store.FuturesOrder, error) {
	return store.FuturesOrder{}, f.cancelErr
}
func (f *fakeFuturesStore) AmendStopPrice(context.Context, string, uuid.UUID, decimal.Decimal, paperfutures.PriceSample) (store.FuturesOrder, error) {
	return store.FuturesOrder{}, paperfutures.ErrOrderNotOpen
}
func (f *fakeFuturesStore) ListOrders(context.Context, string, store.FuturesListFilter, string, int) ([]store.FuturesOrder, string, error) {
	return nil, "", nil
}
func (f *fakeFuturesStore) ListFills(context.Context, string, store.FuturesListFilter, string, int) ([]store.FuturesFill, string, error) {
	return nil, "", nil
}
func (f *fakeFuturesStore) ListPositions(context.Context, string, string, int) ([]store.FuturesPosition, string, error) {
	return nil, "", nil
}
func (f *fakeFuturesStore) ListIncome(context.Context, string, store.FuturesListFilter, string, int) ([]store.FuturesIncome, string, error) {
	return nil, "", nil
}
func (f *fakeFuturesStore) ListActivity(_ context.Context, _ string, after int64, _ int) ([]store.FuturesActivity, int64, error) {
	return nil, after, nil
}
func (f *fakeFuturesStore) EquityRange(context.Context, string, time.Time, time.Time) ([]store.FuturesEquityPoint, error) {
	return nil, nil
}

type fakeFuturesPrices struct {
	marks map[string]prices.Mark
	last  map[string]prices.Sample
}

func (p *fakeFuturesPrices) GetMark(_ context.Context, s string) (prices.Mark, bool, error) {
	m, ok := p.marks[s]
	return m, ok, nil
}
func (p *fakeFuturesPrices) GetMarks(_ context.Context, symbols []string) (map[string]prices.Mark, error) {
	out := map[string]prices.Mark{}
	for _, s := range symbols {
		if m, ok := p.marks[s]; ok {
			out[s] = m
		}
	}
	return out, nil
}
func (p *fakeFuturesPrices) GetLast(_ context.Context, s string) (prices.Sample, bool, error) {
	v, ok := p.last[s]
	return v, ok, nil
}

type fakeFuturesPublisher struct{ msgs []paperbus.FuturesMessage }

func (p *fakeFuturesPublisher) PublishFutures(_ context.Context, msg paperbus.FuturesMessage) error {
	p.msgs = append(p.msgs, msg)
	return nil
}

type futuresEnv struct {
	*env
	fstore *fakeFuturesStore
	fpx    *fakeFuturesPrices
	pub    *fakeFuturesPublisher
}

func btcFuturesRules() store.FuturesSymbolRules {
	return store.FuturesSymbolRules{
		Symbol: "BTCUSDT", Eligible: true,
		Filters: paperfutures.Filters{
			Tradable: true, TickSize: dec("0.1"), MinPrice: dec("1"), MaxPrice: dec("10000000"),
			StepSize: dec("0.001"), MinQty: dec("0.001"), MaxQty: dec("1000"),
			MarketStepSize: dec("0.001"), MarketMinQty: dec("0.001"), MarketMaxQty: dec("120"), MinNotional: dec("50"),
		},
		Brackets: paperfutures.ResolveBrackets("BTCUSDT", nil, time.Time{}),
	}
}

func newFuturesEnv(t *testing.T) *futuresEnv {
	t.Helper()
	fe := &futuresEnv{
		env:    &env{t: t},
		fstore: &fakeFuturesStore{rules: map[string]store.FuturesSymbolRules{"BTCUSDT": btcFuturesRules()}},
		fpx: &fakeFuturesPrices{
			marks: map[string]prices.Mark{"BTCUSDT": {MarkPrice: dec("60000"), EventTime: testNow.UnixMilli() - 500}},
			last:  map[string]prices.Sample{"BTCUSDT": {Price: dec("60010"), EventTime: testNow.UnixMilli() - 500}},
		},
		pub: &fakeFuturesPublisher{},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	fe.e = httpx.NewEcho(logger)
	g := fe.e.Group("/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if uid := c.Request().Header.Get("X-Test-User"); uid != "" {
				c.SetRequest(c.Request().WithContext(auth.ContextWithOwner(c.Request().Context(), uid)))
			}
			return next(c)
		}
	})
	h := NewFutures(FuturesOptions{
		Store: fe.fstore, Prices: fe.fpx, Publisher: fe.pub,
		Config: FuturesConfig{
			StartingBalance: dec("10000"), Fees: paperfutures.FeeSchedule{Maker: dec("0.0002"), Taker: dec("0.0005")},
			DefaultLeverage: 20, PriceStaleAfter: 10 * time.Second, MaxOpenOrders: 50,
		},
		Logger: logger, Now: func() time.Time { return testNow },
	})
	h.Register(g)
	h.RegisterPublic(fe.e.Group("/v1"))
	return fe
}

func TestFuturesErrorCodesAllHaveAStatus(t *testing.T) {
	for _, code := range paperfutures.FuturesErrorCodes {
		status, ok := statusByCode[code]
		if !ok || status >= 500 {
			t.Errorf("code %s maps to %d (present %v), want a 4xx", code, status, ok)
		}
	}
}

func TestFuturesRoutesRequireAVerifiedOwner(t *testing.T) {
	fe := newFuturesEnv(t)
	for _, path := range []string{"/v1/paper/futures/account", "/v1/paper/futures/orders", "/v1/paper/futures/income"} {
		res := fe.do(http.MethodGet, path, "", "")
		if res.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", path, res.Code)
		}
	}
	if len(fe.fstore.ensured) != 0 {
		t.Error("a wallet was ensured for an unauthenticated request")
	}
}

func TestFuturesAccountReportsSpotAvailableForTransfers(t *testing.T) {
	fe := newFuturesEnv(t)
	res := fe.do(http.MethodGet, "/v1/paper/futures/account", "user_1", "")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body)
	}
	body := res.json(t)
	if body["spotAvailable"] != "900" || body["availableBalance"] != "100" || body["simulated"] != true {
		t.Errorf("account = %v", body)
	}
}

func TestFuturesTransferValidatesAndMaps(t *testing.T) {
	fe := newFuturesEnv(t)
	res := fe.do(http.MethodPost, "/v1/paper/futures/transfer", "user_1", `{"type":"SPOT_TO_FUTURES","amount":"500"}`)
	if res.Code != http.StatusCreated || res.json(t)["futuresBalance"] != "600" {
		t.Fatalf("transfer = %d %s", res.Code, res.Body)
	}
	res = fe.do(http.MethodPost, "/v1/paper/futures/transfer", "user_1", `{"type":"SPOT_TO_FUTURES","amount":"901"}`)
	if res.Code != http.StatusBadRequest || res.errorCode(t) != paperfutures.ErrTransferInsufficient.Code {
		t.Errorf("over-transfer = %d %s", res.Code, res.Body)
	}
	res = fe.do(http.MethodPost, "/v1/paper/futures/transfer", "user_1", `{"type":"SPOT_TO_FUTURES","amount":500}`)
	if res.Code != http.StatusBadRequest || res.errorCode(t) != papertrade.ErrInvalidOrder.Code {
		t.Errorf("a numeric amount = %d %s, want PAPER_INVALID_ORDER", res.Code, res.Body)
	}
}

func TestFuturesPlaceOrderNeedsFreshPricesAndAPublishedRestingOrder(t *testing.T) {
	fe := newFuturesEnv(t)
	orderID := uuid.New()
	fe.fstore.placeRes = store.FuturesOrderResult{Created: true, Order: store.FuturesOrder{
		ID: orderID, Symbol: "BTCUSDT", Status: store.FuturesStatusNew, Type: paperfutures.TypeLimit,
	}}
	body := `{"symbol":"btcusdt","side":"BUY","type":"LIMIT","quantity":"0.01","price":"59000"}`
	res := fe.do(http.MethodPost, "/v1/paper/futures/orders", "user_1", body)
	if res.Code != http.StatusCreated {
		t.Fatalf("place = %d %s", res.Code, res.Body)
	}
	if len(fe.fstore.placed) != 1 || fe.fstore.placed[0].Last.Price.String() != "60010" || fe.fstore.placed[0].DefaultLeverage != 20 {
		t.Errorf("store got %+v", fe.fstore.placed)
	}
	if len(fe.pub.msgs) != 1 || fe.pub.msgs[0].Op != paperbus.FuturesOpAddOrder || fe.pub.msgs[0].Order.OrderID != orderID {
		t.Errorf("published %+v, want one add_order", fe.pub.msgs)
	}

	fe.fpx.last["BTCUSDT"] = prices.Sample{Price: dec("60010"), EventTime: testNow.UnixMilli() - 60_000}
	res = fe.do(http.MethodPost, "/v1/paper/futures/orders", "user_1", body)
	if res.Code != http.StatusConflict || res.errorCode(t) != papertrade.ErrPriceUnavailable.Code {
		t.Errorf("stale price = %d %s, want 409 PAPER_PRICE_UNAVAILABLE", res.Code, res.Body)
	}
}

func TestFuturesPlaceOrderRejections(t *testing.T) {
	tests := []struct {
		name, body, code string
		status           int
	}{
		{"unknown symbol", `{"symbol":"NOPEUSDT","side":"BUY","type":"MARKET","quantity":"1"}`, paperfutures.ErrSymbolUnavailable.Code, 400},
		{"below the minimum notional", `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT","quantity":"0.001","price":"100"}`, papertrade.ErrMinNotional.Code, 400},
		{"unknown field", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","qty":"1"}`, papertrade.ErrInvalidOrder.Code, 400},
		{"close position with a quantity", `{"symbol":"BTCUSDT","side":"SELL","type":"STOP_MARKET","stopPrice":"50000","closePosition":true,"quantity":"1"}`, papertrade.ErrInvalidOrder.Code, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fe := newFuturesEnv(t)
			res := fe.do(http.MethodPost, "/v1/paper/futures/orders", "user_1", tt.body)
			if res.Code != tt.status || res.errorCode(t) != tt.code {
				t.Errorf("= %d %s, want %d %s", res.Code, res.Body, tt.status, tt.code)
			}
			if len(fe.fstore.placed) != 0 {
				t.Error("a rejected order reached the store")
			}
		})
	}

	fe := newFuturesEnv(t)
	fe.fstore.placeErr = paperfutures.ErrReduceOnlyRejected
	res := fe.do(http.MethodPost, "/v1/paper/futures/orders", "user_1", `{"symbol":"BTCUSDT","side":"BUY","type":"MARKET","quantity":"0.01","reduceOnly":true}`)
	if res.Code != http.StatusBadRequest || res.errorCode(t) != paperfutures.ErrReduceOnlyRejected.Code {
		t.Errorf("store rejection = %d %s", res.Code, res.Body)
	}
}

func TestFuturesCrossUserAndMissingThingsAre404(t *testing.T) {
	fe := newFuturesEnv(t)
	fe.fstore.cancelErr = store.ErrPaperOrderNotFound
	if res := fe.do(http.MethodDelete, "/v1/paper/futures/orders/"+uuid.NewString(), "user_1", ""); res.Code != http.StatusNotFound {
		t.Errorf("cancelling another user's order = %d", res.Code)
	}
	if res := fe.do(http.MethodPost, "/v1/paper/futures/positionMargin", "user_1", `{"symbol":"BTCUSDT","amount":"5","type":"ADD"}`); res.Code != http.StatusNotFound {
		t.Errorf("margin on a missing position = %d %s", res.Code, res.Body)
	}
}

func TestPremiumIndexIsPublicAndRefusesUnknownSymbols(t *testing.T) {
	fe := newFuturesEnv(t)
	res := fe.do(http.MethodGet, "/v1/futures/premiumIndex?symbol=BTCUSDT", "", "")
	if res.Code != http.StatusOK || res.json(t)["markPrice"] != "60000" || res.json(t)["lastPrice"] != "60010" {
		t.Fatalf("premium index = %d %s", res.Code, res.Body)
	}
	if res := fe.do(http.MethodGet, "/v1/futures/premiumIndex?symbol=NOPEUSDT", "", ""); res.Code != http.StatusBadRequest {
		t.Errorf("unknown symbol = %d, want 400", res.Code)
	}
	if strings.Contains(res.Body, "error") && res.Code == http.StatusOK {
		t.Error("unexpected error body")
	}
}

func TestFuturesLeverageIsBoundedByBrackets(t *testing.T) {
	fe := newFuturesEnv(t)
	// BTCUSDT resolves from the committed snapshot, whose first tier allows 150x.
	if res := fe.do(http.MethodPost, "/v1/paper/futures/leverage", "user_1", `{"symbol":"BTCUSDT","leverage":151}`); res.Code != http.StatusBadRequest {
		t.Errorf("151x = %d %s, want 400", res.Code, res.Body)
	}
	if res := fe.do(http.MethodPost, "/v1/paper/futures/leverage", "user_1", `{"symbol":"BTCUSDT","leverage":150}`); res.Code != http.StatusOK {
		t.Errorf("150x = %d %s, want 200", res.Code, res.Body)
	}
}
