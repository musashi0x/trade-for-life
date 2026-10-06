package paperapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const ocoSellBody = `{"symbol":"BTCUSDT","side":"SELL","quantity":"0.001","price":"51000","stopPrice":"49000","stopLimitPrice":"48900","listClientOrderId":"list-1"}`

// fakeLists is the OCO half of fakeStore.
type fakeLists struct {
	cancelSiblings []store.PaperOrder // returned by CancelOrderAndList alongside cancelFn's order

	findListFn   func(owner, listClientOrderID string) (store.OrderListResult, bool, error)
	placeOCOFn   func(owner string, p store.OCOParams) (store.OrderListResult, error)
	placedOCO    []store.OCOParams
	cancelListFn func(owner string, id uuid.UUID) (store.OrderListResult, error)
	canceledList []uuid.UUID
}

func (f *fakeLists) FindPlacedOrderList(_ context.Context, owner, id string) (store.OrderListResult, bool, error) {
	if f.findListFn == nil {
		return store.OrderListResult{}, false, nil
	}
	return f.findListFn(owner, id)
}

func (f *fakeLists) PlaceOCO(_ context.Context, owner string, p store.OCOParams) (store.OrderListResult, error) {
	f.placedOCO = append(f.placedOCO, p)
	if f.placeOCOFn == nil {
		return store.OrderListResult{}, errors.New("fakeStore: no placeOCOFn")
	}
	return f.placeOCOFn(owner, p)
}

func (f *fakeLists) CancelOrderList(_ context.Context, owner string, id uuid.UUID, _ string) (store.OrderListResult, error) {
	f.canceledList = append(f.canceledList, id)
	if f.cancelListFn == nil {
		return store.OrderListResult{}, errors.New("fakeStore: no cancelListFn")
	}
	return f.cancelListFn(owner, id)
}

var testListID = uuid.MustParse("44444444-4444-4444-4444-444444444444")

// ocoResult is a SELL list on BTCUSDT with the given status for both legs.
func ocoResult(listStatus string, legStatus papertrade.OrderStatus) store.OrderListResult {
	listID := testListID
	stop := newOrder(legStatus)
	stop.ID, stop.Side, stop.Type = uuid.MustParse("55555555-5555-5555-5555-555555555555"), papertrade.SideSell, papertrade.TypeStopLossLimit
	stop.Price, stop.StopPrice, stop.OrderListID = nullDec("48900"), nullDec("49000"), &listID
	limit := newOrder(legStatus)
	limit.ID, limit.Side, limit.Type = uuid.MustParse("66666666-6666-6666-6666-666666666666"), papertrade.SideSell, papertrade.TypeLimitMaker
	limit.Price, limit.OrderListID = nullDec("51000"), &listID
	return store.OrderListResult{
		List: store.PaperOrderList{
			ID: listID, ListClientOrderID: "list-1", ContingencyType: "OCO", ListStatus: listStatus,
			LockedAsset: "BTC", LockedAmount: dec("0.001"), CreatedAt: testNow, UpdatedAt: testNow,
		},
		Orders:  []store.PaperOrder{stop, limit},
		Created: true,
	}
}

func ocoEnv(t *testing.T) *env {
	t.Helper()
	ev := newEnv(t)
	row := btcRow()
	row.OcoAllowed = boolPtr(true)
	ev.symbols.rows["BTCUSDT"] = row
	return ev
}

func TestPlaceOCO(t *testing.T) {
	ev := ocoEnv(t)
	ev.store.placeOCOFn = func(string, store.OCOParams) (store.OrderListResult, error) {
		return ocoResult(store.PaperListExecStarted, papertrade.StatusNew), nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orderList/oco", testOwner, ocoSellBody)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	p := ev.store.placedOCO[0]
	if p.Request.Symbol != "BTCUSDT" || p.Request.BaseAsset != "BTC" || p.Request.Side != papertrade.SideSell ||
		!p.Request.Price.Equal(dec("51000")) || !p.Request.StopPrice.Equal(dec("49000")) ||
		!p.Request.StopLimitPrice.Equal(dec("48900")) || !p.Request.Quantity.Equal(dec("0.001")) {
		t.Errorf("request = %+v", p.Request)
	}
	if p.ListClientOrderID != "list-1" || !p.Filters.OCOAllowed || p.MaxOpenOrders != 50 || !p.Reference.Price.Equal(dec("50000")) {
		t.Errorf("params = %+v", p)
	}

	body := res.json(t)
	if body["simulated"] != true || body["orderListId"] != testListID.String() || body["contingencyType"] != "OCO" ||
		body["listStatusType"] != "EXEC_STARTED" || body["listOrderStatus"] != "EXECUTING" ||
		body["listClientOrderId"] != "list-1" || body["symbol"] != "BTCUSDT" {
		t.Errorf("list = %v", body)
	}
	if orders, _ := body["orders"].([]any); len(orders) != 2 {
		t.Errorf("orders = %v, want both legs", body["orders"])
	}

	if len(ev.publisher.msgs) != 2 {
		t.Fatalf("published %d messages, want an add per leg", len(ev.publisher.msgs))
	}
	for _, msg := range ev.publisher.msgs {
		if msg.Op != paperbus.OpAdd || msg.Order.OrderListID != testListID || msg.Order.Type == "" {
			t.Errorf("published %+v, want an add of a leg carrying its list and type", msg)
		}
	}
}

func TestPlaceOCOReplayIsAnsweredFirst(t *testing.T) {
	ev := ocoEnv(t)
	delete(ev.symbols.rows, "BTCUSDT") // a replay must not need the symbol any more
	ev.store.findListFn = func(owner, id string) (store.OrderListResult, bool, error) {
		if owner != testOwner || id != "list-1" {
			t.Errorf("lookup %s/%s", owner, id)
		}
		r := ocoResult(store.PaperListAllDone, papertrade.StatusFilled)
		r.Created = false
		return r, true, nil
	}
	res := ev.do(http.MethodPost, "/v1/paper/orderList/oco", testOwner, ocoSellBody)
	if res.Code != http.StatusOK || res.json(t)["listOrderStatus"] != "ALL_DONE" {
		t.Fatalf("status %d body %s, want 200 with the stored list", res.Code, res.Body)
	}
	if len(ev.store.placedOCO) != 0 || len(ev.publisher.msgs) != 0 {
		t.Fatal("a replay placed or announced something")
	}
}

func TestPlaceOCORejections(t *testing.T) {
	tests := []struct {
		name, body, code string
		status           int
		ocoAllowed       bool
		storeErr         error
		stale            bool
	}{
		{name: "unknown field", body: `{"symbol":"BTCUSDT","side":"SELL","qty":"1"}`, code: "PAPER_INVALID_ORDER", status: 400, ocoAllowed: true},
		{name: "zero stop price", body: `{"symbol":"BTCUSDT","side":"SELL","quantity":"0.001","price":"51000","stopPrice":"0","stopLimitPrice":"48900"}`, code: "PAPER_INVALID_STOP_PRICE", status: 400, ocoAllowed: true},
		{name: "bad listClientOrderId", body: `{"symbol":"BTCUSDT","side":"SELL","quantity":"0.001","price":"51000","stopPrice":"49000","stopLimitPrice":"48900","listClientOrderId":"has space"}`, code: "PAPER_INVALID_ORDER", status: 400, ocoAllowed: true},
		{name: "symbol does not allow OCO", body: ocoSellBody, code: "PAPER_INVALID_ORDER", status: 400},
		{name: "unknown symbol", body: `{"symbol":"NOPEUSDT","side":"SELL","quantity":"0.001","price":"51000","stopPrice":"49000","stopLimitPrice":"48900"}`, code: "PAPER_SYMBOL_UNAVAILABLE", status: 400, ocoAllowed: true},
		{name: "stale price", body: ocoSellBody, code: "PAPER_PRICE_UNAVAILABLE", status: 409, ocoAllowed: true, stale: true},
		// Spec: "Invalid OCO prices" — judged by the store against the reference price.
		{name: "prices on the wrong sides", body: ocoSellBody, code: "PAPER_INVALID_OCO_PRICES", status: 400, ocoAllowed: true, storeErr: papertrade.ErrInvalidOCOPrices},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			if tt.ocoAllowed {
				ev = ocoEnv(t)
			}
			if tt.stale {
				ev.prices.samples["BTCUSDT"] = prices.Sample{Price: dec("50000"), EventTime: testNow.UnixMilli() - 60_000}
			}
			ev.store.placeOCOFn = func(string, store.OCOParams) (store.OrderListResult, error) {
				return store.OrderListResult{}, tt.storeErr
			}
			res := ev.do(http.MethodPost, "/v1/paper/orderList/oco", testOwner, tt.body)
			if res.Code != tt.status || res.errorCode(t) != tt.code {
				t.Fatalf("status %d code %q, want %d %s; body %s", res.Code, res.errorCode(t), tt.status, tt.code, res.Body)
			}
			if len(ev.publisher.msgs) != 0 {
				t.Fatal("a rejected list was announced")
			}
		})
	}
}

// Spec: "Cancelling one leg cancels the list" — through either endpoint the matcher hears about
// every leg that closed.
func TestCancelOrderListAndLegCascade(t *testing.T) {
	ev := newEnv(t)
	ev.store.cancelListFn = func(_ string, id uuid.UUID) (store.OrderListResult, error) {
		if id != testListID {
			t.Errorf("cancel list %s, want %s", id, testListID)
		}
		return ocoResult(store.PaperListAllDone, papertrade.StatusCanceled), nil
	}
	res := ev.do(http.MethodDelete, "/v1/paper/orderList/"+testListID.String(), testOwner, "")
	if res.Code != http.StatusOK || res.json(t)["listStatusType"] != "ALL_DONE" {
		t.Fatalf("status %d body %s, want 200 with the closed list", res.Code, res.Body)
	}
	if len(ev.publisher.msgs) != 2 || ev.publisher.msgs[0].Op != paperbus.OpRemove || ev.publisher.msgs[1].Op != paperbus.OpRemove {
		t.Fatalf("published %+v, want a remove per leg", ev.publisher.msgs)
	}

	legs := ocoResult(store.PaperListAllDone, papertrade.StatusCanceled).Orders
	ev = newEnv(t)
	ev.store.cancelFn = func(string, uuid.UUID, string) (store.PaperOrder, error) { return legs[1], nil }
	ev.store.cancelSiblings = []store.PaperOrder{legs[0]}
	res = ev.do(http.MethodDelete, "/v1/paper/orders/"+legs[1].ID.String(), testOwner, "")
	if res.Code != http.StatusOK || res.json(t)["id"] != legs[1].ID.String() {
		t.Fatalf("status %d body %s, want 200 with the cancelled leg", res.Code, res.Body)
	}
	if len(ev.publisher.msgs) != 2 || ev.publisher.msgs[0].Order.OrderID != legs[1].ID || ev.publisher.msgs[1].Order.OrderID != legs[0].ID {
		t.Fatalf("published %+v, want removes for the leg and its sibling", ev.publisher.msgs)
	}

	for _, tt := range []struct {
		name   string
		path   string
		err    error
		status int
	}{
		{name: "not a uuid", path: "/v1/paper/orderList/nope", status: 404},
		{name: "unknown or foreign list", path: "/v1/paper/orderList/" + testListID.String(), err: store.ErrPaperOrderListNotFound, status: 404},
		{name: "already done", path: "/v1/paper/orderList/" + testListID.String(), err: papertrade.ErrOrderNotOpen, status: 409},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.store.cancelListFn = func(string, uuid.UUID) (store.OrderListResult, error) { return store.OrderListResult{}, tt.err }
			if res := ev.do(http.MethodDelete, tt.path, testOwner, ""); res.Code != tt.status {
				t.Fatalf("status %d, want %d; body %s", res.Code, tt.status, res.Body)
			}
			if len(ev.publisher.msgs) != 0 {
				t.Fatal("a failed cancel was announced")
			}
		})
	}
}
