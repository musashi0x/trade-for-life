package paperfutures_test

import (
	"errors"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// btcTiers is the first three BTCUSDT tiers from the 2026-10-07 capture.
func btcTiers() []paperfutures.Tier {
	return []paperfutures.Tier{
		{NotionalFloor: d("0"), NotionalCap: d("300000"), MaintMarginRate: d("0.004"), MaintAmount: d("0"), MaxLeverage: 150},
		{NotionalFloor: d("300000"), NotionalCap: d("800000"), MaintMarginRate: d("0.005"), MaintAmount: d("300"), MaxLeverage: 100},
		{NotionalFloor: d("800000"), NotionalCap: d("3000000"), MaintMarginRate: d("0.0065"), MaintAmount: d("1500"), MaxLeverage: 75},
	}
}

func TestValidateTiersAcceptsBinanceTiers(t *testing.T) {
	if err := paperfutures.ValidateTiers(btcTiers()); err != nil {
		t.Fatalf("ValidateTiers(BTCUSDT) = %v", err)
	}
}

func TestValidateTiersRefusesInconsistentTables(t *testing.T) {
	tests := []struct {
		name   string
		mutate func([]paperfutures.Tier) []paperfutures.Tier
	}{
		{"empty", func([]paperfutures.Tier) []paperfutures.Tier { return nil }},
		{"first floor not zero", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[0].NotionalFloor = d("1"); return ts }},
		{"first amount not zero", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[0].MaintAmount = d("1"); return ts }},
		{"gap between tiers", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[1].NotionalFloor = d("300001"); return ts }},
		{"empty tier", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[2].NotionalCap = d("800000"); return ts }},
		{"leverage rises", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[1].MaxLeverage = 200; return ts }},
		{"rate of one", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[0].MaintMarginRate = d("1"); return ts }},
		{"zero rate", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[0].MaintMarginRate = d("0"); return ts }},
		{"zero leverage", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[2].MaxLeverage = 0; return ts }},
		// 300 is exact; 300.0001 breaks continuity at the boundary.
		{"cum off by a hair", func(ts []paperfutures.Tier) []paperfutures.Tier { ts[1].MaintAmount = d("300.0001"); return ts }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := paperfutures.ValidateTiers(tt.mutate(btcTiers()))
			if !errors.Is(err, paperfutures.ErrInvalidTiers) {
				t.Fatalf("ValidateTiers = %v, want ErrInvalidTiers", err)
			}
		})
	}
}

func TestTiersRoundTripExactly(t *testing.T) {
	encoded, err := paperfutures.EncodeTiers(btcTiers())
	if err != nil {
		t.Fatalf("EncodeTiers: %v", err)
	}
	decoded, err := paperfutures.DecodeTiers(encoded)
	if err != nil {
		t.Fatalf("DecodeTiers: %v", err)
	}
	for i, tier := range btcTiers() {
		got := decoded[i]
		if !got.MaintMarginRate.Equal(tier.MaintMarginRate) || !got.MaintAmount.Equal(tier.MaintAmount) ||
			!got.NotionalCap.Equal(tier.NotionalCap) || got.MaxLeverage != tier.MaxLeverage {
			t.Errorf("tier %d = %+v, want %+v", i, got, tier)
		}
	}

	if _, err := paperfutures.DecodeTiers([]byte(`[{"notionalFloor":"0","notionalCap":"5","maintMarginRate":"x","maintAmount":"0","maxLeverage":5}]`)); err == nil {
		t.Error("DecodeTiers accepted a non-decimal rate")
	}
}

func TestBracketsTierLookup(t *testing.T) {
	b := paperfutures.Brackets{Tiers: btcTiers()}
	if b.MaxLeverage() != 150 {
		t.Errorf("MaxLeverage = %d, want 150", b.MaxLeverage())
	}
	tests := []struct {
		notional string
		want     int
		ok       bool
	}{
		{"0", 150, true},
		{"299999.99", 150, true},
		{"300000", 100, true}, // a boundary belongs to the upper tier
		{"2999999", 75, true},
		{"3000000", 0, false}, // past the last cap: nothing may open it
	}
	for _, tt := range tests {
		tier, ok := b.TierFor(d(tt.notional))
		if ok != tt.ok || tier.MaxLeverage != tt.want {
			t.Errorf("TierFor(%s) = %dx, %v; want %dx, %v", tt.notional, tier.MaxLeverage, ok, tt.want, tt.ok)
		}
	}
}

func TestResolveBracketsOrder(t *testing.T) {
	stored, err := paperfutures.EncodeTiers(btcTiers())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)

	live := paperfutures.ResolveBrackets("BTCUSDT", stored, at)
	if live.Source != paperfutures.SourceLive || !live.UpdatedAt.Equal(at) || len(live.Tiers) != 3 {
		t.Errorf("stored tiers resolved to %s with %d tiers", live.Source, len(live.Tiers))
	}

	// No stored row: the committed snapshot, which carries every listed perpetual.
	snap := paperfutures.ResolveBrackets("BTCUSDT", nil, time.Time{})
	if snap.Source != paperfutures.SourceSnapshot || snap.MaxLeverage() < 1 {
		t.Errorf("BTCUSDT without a stored row resolved to %s", snap.Source)
	}

	// A corrupt stored row is not trusted; the snapshot answers instead.
	corrupt := paperfutures.ResolveBrackets("BTCUSDT", []byte(`{"not":"tiers"}`), at)
	if corrupt.Source != paperfutures.SourceSnapshot {
		t.Errorf("a corrupt row resolved to %s, want SNAPSHOT", corrupt.Source)
	}

	fallback := paperfutures.ResolveBrackets("NEWLISTINGUSDT", nil, time.Time{})
	if fallback.Source != paperfutures.SourceFallback || fallback.MaxLeverage() != 20 {
		t.Errorf("unknown symbol resolved to %s at %dx, want FALLBACK at 20x", fallback.Source, fallback.MaxLeverage())
	}
	if err := paperfutures.ValidateTiers(fallback.Tiers); err != nil {
		t.Errorf("the fallback table is itself invalid: %v", err)
	}
}
