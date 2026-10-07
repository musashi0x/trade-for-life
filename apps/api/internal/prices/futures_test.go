package prices_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

func newFuturesStore(t *testing.T, now func() time.Time) (*prices.FuturesStore, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return prices.NewFuturesStore(client, now), mr
}

func mark(symbol, price string, eventTime int64) binance.MarkSample {
	return binance.MarkSample{
		Symbol:          symbol,
		MarkPrice:       decimal.RequireFromString(price),
		IndexPrice:      decimal.NullDecimal{Decimal: decimal.RequireFromString(price), Valid: true},
		FundingRate:     decimal.NullDecimal{Decimal: decimal.RequireFromString("-0.00003359"), Valid: true},
		NextFundingTime: 1791360000000,
		EventTime:       eventTime,
	}
}

func TestFuturesMarksRoundTripExactly(t *testing.T) {
	ctx := context.Background()
	store, mr := newFuturesStore(t, nil)

	err := store.WriteMarks(ctx, []binance.MarkSample{
		mark("BTCUSDT", "83809.14382609", 10),
		mark("BTCUSDT", "83800", 9), // older: must not win
		mark("XAUUSDT", "4000", 10),
	}, only("BTCUSDT"))
	if err != nil {
		t.Fatalf("WriteMarks: %v", err)
	}

	got, ok, err := store.GetMark(ctx, "BTCUSDT")
	if err != nil || !ok {
		t.Fatalf("GetMark = %v, %v", ok, err)
	}
	if got.MarkPrice.String() != "83809.14382609" || got.FundingRate.Decimal.String() != "-0.00003359" ||
		got.NextFundingTime != 1791360000000 || got.EventTime != 10 {
		t.Errorf("mark = %+v", got)
	}
	if _, ok, _ := store.GetMark(ctx, "XAUUSDT"); ok {
		t.Error("an ineligible symbol gained a mark")
	}
	if raw, _ := mr.Get(prices.FuturesMarkLastKey); raw != "10" {
		t.Errorf("last key = %q, want 10", raw)
	}

	// A mark without index or rate still decodes; the mark stands on its own.
	bare := binance.MarkSample{Symbol: "ETHUSDT", MarkPrice: decimal.RequireFromString("2000"), EventTime: 11}
	if err := store.WriteMarks(ctx, []binance.MarkSample{bare}, nil); err != nil {
		t.Fatal(err)
	}
	marks, err := store.GetMarks(ctx, []string{"ETHUSDT", "BTCUSDT", "NOPEUSDT"})
	if err != nil {
		t.Fatal(err)
	}
	if len(marks) != 2 || marks["ETHUSDT"].FundingRate.Valid || marks["ETHUSDT"].IndexPrice.Valid {
		t.Errorf("marks = %+v", marks)
	}
}

func TestFuturesMarkCorruptValueReadsAsMissing(t *testing.T) {
	store, mr := newFuturesStore(t, nil)
	mr.HSet(prices.FuturesMarkHashKey, "BTCUSDT", "0|1|2|3|4")
	mr.HSet(prices.FuturesMarkHashKey, "ETHUSDT", "5|1|2")
	for _, symbol := range []string{"BTCUSDT", "ETHUSDT"} {
		if _, ok, err := store.GetMark(context.Background(), symbol); ok || err != nil {
			t.Errorf("GetMark(%s) = %v, %v; want missing", symbol, ok, err)
		}
	}
}

func TestFuturesPricesAreSeparateFromSpot(t *testing.T) {
	ctx := context.Background()
	store, mr := newFuturesStore(t, nil)
	if err := store.WritePrices(ctx, []binance.PriceSample{sample("BTCUSDT", "60030", 5)}, nil); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.GetLast(ctx, "BTCUSDT")
	if err != nil || !ok || got.Price.String() != "60030" {
		t.Fatalf("GetLast = %+v, %v, %v", got, ok, err)
	}
	if mr.Exists(prices.HashKey) {
		t.Error("a futures price was written to the spot hash")
	}

	if err := store.Remove(ctx, []string{"BTCUSDT"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.GetLast(ctx, "BTCUSDT"); ok {
		t.Error("Remove left the futures price readable")
	}
}

func TestFuturesFeedDegraded(t *testing.T) {
	now := time.UnixMilli(100_000)
	store, _ := newFuturesStore(t, func() time.Time { return now })
	ctx := context.Background()

	if !store.FeedDegraded(ctx, 10*time.Second) {
		t.Error("no mark ever written must read as degraded")
	}
	if err := store.WriteMarks(ctx, []binance.MarkSample{mark("BTCUSDT", "1", 95_000)}, nil); err != nil {
		t.Fatal(err)
	}
	if store.FeedDegraded(ctx, 10*time.Second) {
		t.Error("a 5s-old mark must not be degraded at a 10s limit")
	}
	now = time.UnixMilli(106_000)
	if !store.FeedDegraded(ctx, 10*time.Second) {
		t.Error("an 11s-old mark must be degraded at a 10s limit")
	}
}

// The futures mini-ticker's 24h window lands in tfl:ft24 in the spot tfl:t24 encoding, while
// tfl:flast keeps its own "<last>|<eventMs>" form and the spot hash is never touched.
func TestFuturesTickersUseTheSpotEncodingInTheirOwnHash(t *testing.T) {
	ctx := context.Background()
	store, mr := newFuturesStore(t, nil)

	frame, err := binance.ParseFuturesFrame([]byte(`{"stream":"!miniTicker@arr","data":[
		{"e":"24hrMiniTicker","E":1791341633281,"s":"BTCUSDT","ps":"BTCUSDT","c":"83794.20","o":"85525.20","h":"86664.90","l":"83500.00","v":"139605.861","q":"11922719918.25","st":1},
		{"e":"24hrMiniTicker","E":1791341633290,"s":"XAUUSDT","ps":"XAUUSDT","c":"4000","o":"3990","h":"4010","l":"3980","v":"10","q":"40000","st":1}]}`))
	if err != nil {
		t.Fatalf("ParseFuturesFrame: %v", err)
	}
	if err := store.WritePrices(ctx, frame.Prices, only("BTCUSDT")); err != nil {
		t.Fatalf("WritePrices: %v", err)
	}
	if err := store.WriteTickers(ctx, frame.Prices, only("BTCUSDT")); err != nil {
		t.Fatalf("WriteTickers: %v", err)
	}

	tests := []struct {
		name, key, field, want string
	}{
		{"futures ticker", prices.FuturesTickerHashKey, "BTCUSDT", "85525.2|86664.9|83500|83794.2|139605.861|11922719918.25|1791341633281"},
		{"futures last price unchanged", prices.FuturesLastHashKey, "BTCUSDT", "83794.2|1791341633281"},
		{"ineligible symbol skipped", prices.FuturesTickerHashKey, "XAUUSDT", ""},
		{"spot ticker untouched", prices.TickerHashKey, "BTCUSDT", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mr.HGet(tt.key, tt.field); got != tt.want {
				t.Errorf("HGET %s %s = %q, want %q", tt.key, tt.field, got, tt.want)
			}
		})
	}

	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	read, err := prices.ReadTickers(ctx, client, prices.FuturesTickerHashKey, []string{"BTCUSDT"})
	if err != nil || read["BTCUSDT"].Close.String() != "83794.2" {
		t.Errorf("ReadTickers = %+v, %v", read, err)
	}

	if err := store.Remove(ctx, []string{"BTCUSDT"}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if mr.HGet(prices.FuturesTickerHashKey, "BTCUSDT") != "" {
		t.Error("Remove left a retired symbol's 24h window")
	}
}
