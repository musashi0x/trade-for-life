//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// IsEligible gates the futures klines and market stream endpoints: a listed perpetual is
// eligible, a retired or never-listed one is not, and neither is an error.
//
//	cd apps/api && go test -tags=integration -run TestFuturesSymbolIsEligible ./internal/store/...
func TestFuturesSymbolIsEligible(t *testing.T) {
	db := openPaperTestDB(t)
	s := NewFuturesSymbolStore(db)
	ctx := t.Context()

	const listed, retired = "ZZELIGIBLEUSDT", "ZZRETIREDUSDT"
	for symbol, eligible := range map[string]bool{listed: true, retired: false} {
		if err := s.queries.UpsertFuturesSymbol(ctx, dbgen.UpsertFuturesSymbolParams{
			Symbol: symbol, BaseAsset: symbol[:len(symbol)-4], QuoteAsset: "USDT", Eligible: eligible,
		}); err != nil {
			t.Fatalf("upsert %s: %v", symbol, err)
		}
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM futures_symbols WHERE symbol = ANY($1)`,
			[]string{listed, retired})
	})

	tests := []struct {
		symbol string
		want   bool
	}{
		{listed, true},
		{retired, false},
		{"ZZNEVERLISTEDUSDT", false},
	}
	for _, tt := range tests {
		t.Run(tt.symbol, func(t *testing.T) {
			got, err := s.IsEligible(ctx, tt.symbol)
			if err != nil || got != tt.want {
				t.Errorf("IsEligible(%s) = %v, %v; want %v, nil", tt.symbol, got, err, tt.want)
			}
		})
	}
}
