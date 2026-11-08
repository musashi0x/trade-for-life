package main

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

var d = decimal.RequireFromString

func TestPeriodStartIsUTCMidnight(t *testing.T) {
	now := time.Date(2026, 11, 8, 5, 30, 0, 0, time.FixedZone("ICT", 7*3600))
	if got, want := periodStart(now, 1), time.Date(2026, 11, 7, 22, 30, 0, 0, time.UTC).Truncate(24*time.Hour); !got.Equal(want) {
		t.Errorf("today starts %v, want %v", got, want)
	}
	if got := periodStart(time.Date(2026, 11, 8, 5, 0, 0, 0, time.UTC), 7); !got.Equal(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("7 days start %v", got)
	}
}

// The same cases as the web's pnl.test.ts, so the two views agree.
func TestPeriodPnL(t *testing.T) {
	today := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	pt := func(at string, equity, pnl string) store.FuturesEquityPoint {
		ts, _ := time.Parse(time.RFC3339, at)
		return store.FuturesEquityPoint{TakenAt: ts, Equity: d(equity), NetTransfers: d("1000"), PnL: d(pnl)}
	}
	tests := []struct {
		name   string
		points []store.FuturesEquityPoint
		total  string
		net    string
		want   telegram.PnLPeriod
	}{
		{"from the last snapshot at or before the start",
			[]store.FuturesEquityPoint{pt("2026-11-07T23:00:00Z", "1010", "10"), pt("2026-11-08T00:00:00Z", "1020", "20"), pt("2026-11-08T03:00:00Z", "990", "-10")},
			"5.5", "1000", telegram.PnLPeriod{PnL: "-14.5", Fraction: "-0.014216"}},
		{"from zero when the wallet is younger than the period",
			[]store.FuturesEquityPoint{pt("2026-11-08T03:00:00Z", "1010", "10")}, "25", "1000", telegram.PnLPeriod{PnL: "25", Fraction: "0.025"}},
		{"no fraction without equity", nil, "0", "0", telegram.PnLPeriod{PnL: "0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := periodPnL(tt.points, today, d(tt.total), d(tt.net)); got != tt.want {
				t.Errorf("periodPnL = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestBotPnLCountsOnlyBotPositions(t *testing.T) {
	mark := d("110")
	pos := func(side paperfutures.PositionSide) store.FuturesPosition {
		return store.FuturesPosition{ID: uuid.New(), Symbol: "X", Side: side, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("50"), Leverage: 2}
	}
	botLong, botStale, own := pos(paperfutures.Long), pos(paperfutures.Short), pos(paperfutures.Long)
	open := []marked{{pos: botLong, mark: &mark}, {pos: botStale}, {pos: own, mark: &mark}}
	trades := []store.SignalBotClose{
		{RealizedPnL: d("12"), Fees: d("0.3")},
		{RealizedPnL: d("0.1"), Fees: d("0.2")}, // fees make it a loss
	}
	got := botPnL(trades, open, map[uuid.UUID]bool{botLong.ID: true, botStale.ID: true})
	want := telegram.BotPnL{Realized: "11.6", Unrealized: "10", Open: 2, Trades: 2, Wins: 1}
	if *got != want {
		t.Errorf("botPnL = %+v, want %+v", *got, want)
	}
}
