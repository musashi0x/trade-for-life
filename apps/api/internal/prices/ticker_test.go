package prices_test

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

func withStats(s binance.PriceSample, open, high, low, volume, quoteVolume string) binance.PriceSample {
	s.Stats = &binance.Ticker24h{
		Open:        decimal.RequireFromString(open),
		High:        decimal.RequireFromString(high),
		Low:         decimal.RequireFromString(low),
		Volume:      decimal.RequireFromString(volume),
		QuoteVolume: decimal.RequireFromString(quoteVolume),
	}
	return s
}

// The spec scenario: the 24h window is kept per eligible symbol with its event time, in the
// documented `o|h|l|c|v|q|eventMs` encoding.
func TestWriteTickersRecordsTheWindowExactly(t *testing.T) {
	store, mr := newTestStore(t, nil)
	ctx := context.Background()

	err := store.WriteTickers(ctx, []binance.PriceSample{
		withStats(sample("BTCUSDT", "63250.01000000", 1700), "62000.00", "64000", "61000", "10000.5", "630000000"),
		withStats(sample("DUSTUSDT", "1", 1700), "1", "1", "1", "1", "1"),
		sample("NOSTATSUSDT", "5", 1700),
	}, only("BTCUSDT", "NOSTATSUSDT"))
	if err != nil {
		t.Fatalf("WriteTickers: %v", err)
	}

	if got := mr.HGet(prices.TickerHashKey, "BTCUSDT"); got != "62000|64000|61000|63250.01|10000.5|630000000|1700" {
		t.Errorf("stored = %q", got)
	}
	if mr.HGet(prices.TickerHashKey, "DUSTUSDT") != "" {
		t.Error("an ineligible symbol gained a ticker")
	}
	if mr.HGet(prices.TickerHashKey, "NOSTATSUSDT") != "" {
		t.Error("a sample without a window was written")
	}
	// The price hash is a separate contract that paper fills decode; tickers never touch it.
	if mr.Exists(prices.HashKey) {
		t.Error("WriteTickers wrote the price hash")
	}

	got, err := store.Tickers(ctx, []string{"BTCUSDT", "ETHUSDT"})
	if err != nil {
		t.Fatalf("Tickers: %v", err)
	}
	ticker, ok := got["BTCUSDT"]
	if !ok {
		t.Fatal("BTCUSDT ticker missing")
	}
	if !ticker.Close.Equal(decimal.RequireFromString("63250.01")) || ticker.EventTime != 1700 {
		t.Errorf("ticker = %+v", ticker)
	}
	if _, ok := got["ETHUSDT"]; ok {
		t.Error("a symbol with nothing recorded was reported")
	}
}

func TestWriteTickersKeepsTheNewestEventInABatch(t *testing.T) {
	store, mr := newTestStore(t, nil)
	err := store.WriteTickers(context.Background(), []binance.PriceSample{
		withStats(sample("BTCUSDT", "2", 20), "1", "2", "1", "1", "1"),
		withStats(sample("BTCUSDT", "1", 10), "1", "2", "1", "1", "1"),
	}, nil)
	if err != nil {
		t.Fatalf("WriteTickers: %v", err)
	}
	if got := mr.HGet(prices.TickerHashKey, "BTCUSDT"); got != "1|2|1|2|1|1|20" {
		t.Errorf("stored = %q, want the event-time-20 sample", got)
	}
}

func TestDecodeTickerRefusesForeignValues(t *testing.T) {
	for _, raw := range []string{
		"", "1|2|3", "1|2|3|4|5|6|x", "1|2|3|4|5|6|0", "a|2|3|4|5|6|7", "1|2|3|-4|5|6|7", "1|2|3|4|5|6|7|8",
	} {
		if _, ok := prices.DecodeTicker(raw); ok {
			t.Errorf("DecodeTicker(%q) accepted a value this package could not have written", raw)
		}
	}
}

func TestAllTickersReadsEveryReadableWindow(t *testing.T) {
	store, mr := newTestStore(t, nil)
	ctx := context.Background()

	empty, err := store.AllTickers(ctx)
	if err != nil {
		t.Fatalf("AllTickers on an empty hash: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("empty hash read %d tickers", len(empty))
	}

	if err := store.WriteTickers(ctx, []binance.PriceSample{
		withStats(sample("BTCUSDT", "63250", 1700), "62000", "64000", "61000", "10", "630000"),
		withStats(sample("ETHUSDT", "2500", 1700), "2400", "2600", "2300", "20", "50000"),
	}, nil); err != nil {
		t.Fatalf("WriteTickers: %v", err)
	}
	mr.HSet(prices.TickerHashKey, "BADUSDT", "not|a|ticker")

	got, err := store.AllTickers(ctx)
	if err != nil {
		t.Fatalf("AllTickers: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("read %d tickers, want 2 (the unreadable one dropped): %v", len(got), got)
	}
	if !got["BTCUSDT"].Close.Equal(decimal.RequireFromString("63250")) {
		t.Errorf("BTCUSDT close = %s", got["BTCUSDT"].Close)
	}
	if !got["ETHUSDT"].QuoteVolume.Equal(decimal.RequireFromString("50000")) {
		t.Errorf("ETHUSDT quote volume = %s", got["ETHUSDT"].QuoteVolume)
	}
}

func TestRemoveTickersDropsRetiredSymbols(t *testing.T) {
	store, mr := newTestStore(t, nil)
	ctx := context.Background()
	if err := store.WriteTickers(ctx, []binance.PriceSample{
		withStats(sample("OLDUSDT", "1", 1), "1", "1", "1", "1", "1"),
		withStats(sample("BTCUSDT", "1", 1), "1", "1", "1", "1", "1"),
	}, nil); err != nil {
		t.Fatalf("WriteTickers: %v", err)
	}
	if err := store.RemoveTickers(ctx, []string{"OLDUSDT"}); err != nil {
		t.Fatalf("RemoveTickers: %v", err)
	}
	if mr.HGet(prices.TickerHashKey, "OLDUSDT") != "" {
		t.Error("retired symbol still has a ticker")
	}
	if mr.HGet(prices.TickerHashKey, "BTCUSDT") == "" {
		t.Error("RemoveTickers removed a symbol it was not given")
	}
}
