package paperapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

func boolPtr(b bool) *bool { return &b }

func TestPlaceOrderStopFieldsReachTheStore(t *testing.T) {
	ev := newEnv(t)
	row := btcRow()
	row.AllowTrailingStop, row.OcoAllowed = boolPtr(true), boolPtr(true)
	ev.symbols.rows["BTCUSDT"] = row
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: newOrder(papertrade.StatusNew), Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner,
		`{"symbol":"BTCUSDT","side":"SELL","type":"STOP_LOSS_LIMIT","quantity":"0.001","price":"48000","stopPrice":"48500.5","trailingDelta":150}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	p := ev.store.placed[0]
	if p.Request.Type != papertrade.TypeStopLossLimit || !p.Request.StopPrice.Equal(dec("48500.5")) || p.Request.TrailingDelta != 150 {
		t.Errorf("request = %+v, want the stop price and trailing delta", p.Request)
	}
	if !p.Filters.AllowTrailingStop || !p.Filters.OCOAllowed || p.Filters.Trailing != papertrade.DefaultTrailingDeltaBounds {
		t.Errorf("filters = %+v, want the symbol's permissions and the fallback trailing bounds", p.Filters)
	}
}

func TestPlaceOrderRejectsBadStopFields(t *testing.T) {
	const prefix = `{"symbol":"BTCUSDT","side":"SELL","quantity":"0.001","price":"48000",`
	tests := []struct {
		name, body, code string
		allowTrailing    bool
	}{
		{name: "zero stop price", body: prefix + `"type":"STOP_LOSS_LIMIT","stopPrice":"0"}`, code: "PAPER_INVALID_STOP_PRICE"},
		{name: "stop price off the tick grid", body: prefix + `"type":"STOP_LOSS_LIMIT","stopPrice":"48500.005"}`, code: "PAPER_INVALID_STOP_PRICE"},
		{name: "zero trailing delta", body: prefix + `"type":"STOP_LOSS_LIMIT","trailingDelta":0}`, code: "PAPER_INVALID_TRAILING_DELTA", allowTrailing: true},
		{name: "negative trailing delta", body: prefix + `"type":"STOP_LOSS_LIMIT","trailingDelta":-5}`, code: "PAPER_INVALID_TRAILING_DELTA", allowTrailing: true},
		{name: "trailing delta past int32", body: prefix + `"type":"STOP_LOSS_LIMIT","trailingDelta":3000000000}`, code: "PAPER_INVALID_TRAILING_DELTA", allowTrailing: true},
		// Spec: "Trailing delta out of bounds".
		{name: "trailing delta above the maximum", body: prefix + `"type":"STOP_LOSS_LIMIT","trailingDelta":5000}`, code: "PAPER_INVALID_TRAILING_DELTA", allowTrailing: true},
		{name: "trailing not allowed on the symbol", body: prefix + `"type":"STOP_LOSS_LIMIT","trailingDelta":100}`, code: "PAPER_INVALID_TRAILING_DELTA"},
		{name: "trailing delta as a string", body: prefix + `"type":"STOP_LOSS_LIMIT","trailingDelta":"100"}`, code: "PAPER_INVALID_ORDER"},
		{name: "fractional trailing delta", body: prefix + `"type":"STOP_LOSS_LIMIT","trailingDelta":100.5}`, code: "PAPER_INVALID_ORDER"},
		// Spec: "Stop type without a trigger".
		{name: "stop type without a trigger", body: prefix + `"type":"STOP_LOSS_LIMIT"}`, code: "PAPER_INVALID_ORDER"},
		{name: "stop price on a limit", body: prefix + `"type":"LIMIT","stopPrice":"48500"}`, code: "PAPER_INVALID_ORDER"},
		{name: "post-only without a price", body: `{"symbol":"BTCUSDT","side":"BUY","type":"LIMIT_MAKER","quantity":"0.001"}`, code: "PAPER_INVALID_PRICE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			if tt.allowTrailing {
				row := btcRow()
				row.AllowTrailingStop = boolPtr(true)
				ev.symbols.rows["BTCUSDT"] = row
			}
			res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner, tt.body)
			if res.Code != http.StatusBadRequest || res.errorCode(t) != tt.code {
				t.Fatalf("status %d code %q, want 400 %s; body %s", res.Code, res.errorCode(t), tt.code, res.Body)
			}
			if len(ev.store.placed) != 0 {
				t.Fatalf("a rejected order reached the store: %+v", ev.store.placed)
			}
		})
	}
}

// Stop and post-only orders rest, so the matcher hears about them, with the trigger state it
// needs to evaluate them without a database read.
func TestPlaceOrderStopAndPostOnlyAreAnnounced(t *testing.T) {
	ev := newEnv(t)
	order := newOrder(papertrade.StatusNew)
	order.Type, order.Side = papertrade.TypeTakeProfitLimit, papertrade.SideSell
	order.StopPrice = nullDec("51000")
	delta := int32(200)
	order.TrailingDelta = &delta
	ev.store.placeFn = func(string, store.PlaceParams) (store.PlaceResult, error) {
		return store.PlaceResult{Order: order, Created: true}, nil
	}
	row := btcRow()
	row.AllowTrailingStop = boolPtr(true)
	ev.symbols.rows["BTCUSDT"] = row

	res := ev.do(http.MethodPost, "/v1/paper/orders", testOwner,
		`{"symbol":"BTCUSDT","side":"SELL","type":"TAKE_PROFIT_LIMIT","quantity":"0.001","price":"49000","stopPrice":"51000","trailingDelta":200}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	if len(ev.publisher.msgs) != 1 {
		t.Fatalf("published %d messages, want 1", len(ev.publisher.msgs))
	}
	got := ev.publisher.msgs[0]
	if got.Op != paperbus.OpAdd || got.Order.Type != papertrade.TypeTakeProfitLimit ||
		!got.Order.StopPrice.Equal(dec("51000")) || got.Order.TrailingDelta != 200 || got.Order.WorkingTime != 0 {
		t.Errorf("published %+v, want an add carrying the stop state", got)
	}
}

func TestOrderDTOStopAndListFields(t *testing.T) {
	listID := uuid.MustParse("44444444-4444-4444-4444-444444444444")
	ms := func(v int64) *int64 { return &v }

	untriggered := newOrder(papertrade.StatusNew)
	untriggered.Type, untriggered.StopPrice = papertrade.TypeStopLossLimit, nullDec("48500")
	delta := int32(100)
	untriggered.TrailingDelta = &delta

	working := untriggered
	working.WorkingTime, working.TrailingTime = ms(2000), ms(1500)
	working.TrailingExtreme, working.TrailingExtremeTime = nullDec("50100.5"), ms(1800)

	limit := newOrder(papertrade.StatusNew)

	reason := store.PaperExpiryReasonOCO
	expired := newOrder(papertrade.StatusExpired)
	expired.Type, expired.CancelReason, expired.OrderListID = papertrade.TypeLimitMaker, &reason, &listID

	render := func(o store.PaperOrder) map[string]any {
		t.Helper()
		raw, err := json.Marshal(toOrderDTO(o))
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	u := render(untriggered)
	if u["isWorking"] != false || u["workingTime"] != nil || u["stopPrice"] != "48500" || u["trailingDelta"] != float64(100) ||
		u["trailingTime"] != nil || u["trailingExtreme"] != nil || u["orderListId"] != nil || u["expiryReason"] != nil {
		t.Errorf("untriggered stop = %v", u)
	}
	w := render(working)
	if w["isWorking"] != true || w["workingTime"] != float64(2000) || w["trailingTime"] != float64(1500) || w["trailingExtreme"] != "50100.5" {
		t.Errorf("triggered stop = %v", w)
	}
	l := render(limit)
	if l["isWorking"] != true || l["workingTime"] != float64(testNow.UnixMilli()) || l["stopPrice"] != nil || l["trailingDelta"] != nil {
		t.Errorf("limit = %v, want working since acceptance (%d) and no stop fields", l, testNow.UnixMilli())
	}
	e := render(expired)
	if e["status"] != "EXPIRED" || e["cancelReason"] != nil || e["expiryReason"] != "OCO_TRIGGER" || e["orderListId"] != listID.String() {
		t.Errorf("expired leg = %v", e)
	}

	entry := toActivityDTO(store.PaperActivity{Seq: 3, Type: store.PaperActivityOrderExpired, Order: &expired, OrderListID: &listID})
	if entry.OrderListID == nil || *entry.OrderListID != listID.String() {
		t.Errorf("activity orderListId = %v, want %s", entry.OrderListID, listID)
	}
}
