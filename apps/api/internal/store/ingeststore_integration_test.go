//go:build integration

package store

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// These run against the real Postgres on :55432 (see telegramstore_integration_test.go for
// the harness). Retiring symbols is global by design — everything absent from the list is
// marked ineligible — so every statement runs inside a transaction that is rolled back,
// leaving the development database's universe untouched.

// The upsert must write the trading filters exactly, NULL included, and the tradable-symbol
// read must return them as the same decimals.
func TestSymbolFiltersRoundTrip_Integration(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	queries := dbgen.New(tx)

	valid := func(v string) decimal.NullDecimal {
		return decimal.NullDecimal{Decimal: decimal.RequireFromString(v), Valid: true}
	}
	i32 := func(v int32) *int32 { return &v }
	yes, no := true, false

	if err := queries.UpsertSymbol(ctx, dbgen.UpsertSymbolParams{
		Symbol: "ZZFILTERSUSDT", BaseAsset: "ZZFILTERS", QuoteAsset: "USDT",
		QuoteVolume24h: 1, LastPrice: 1, Eligible: true,
		TickSize:              valid("0.01000000"),
		StepSize:              valid("0.00001000"),
		MinQty:                valid("0.00001000"),
		MaxQty:                valid("9000.00000000"),
		MinNotional:           valid("5.00000000"),
		MinTrailingAboveDelta: i32(10), MaxTrailingAboveDelta: i32(2000),
		MinTrailingBelowDelta: i32(15), MaxTrailingBelowDelta: i32(2500),
		AllowTrailingStop: &yes, OcoAllowed: &no,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	row, err := queries.GetTradableSymbol(ctx, "ZZFILTERSUSDT")
	if err != nil {
		t.Fatalf("get tradable symbol: %v", err)
	}
	if !row.Eligible || row.BaseAsset != "ZZFILTERS" || row.QuoteAsset != "USDT" {
		t.Errorf("row = %+v, want an eligible ZZFILTERS/USDT pair", row)
	}
	for name, pair := range map[string][2]decimal.NullDecimal{
		"tick size":    {row.TickSize, valid("0.01")},
		"step size":    {row.StepSize, valid("0.00001")},
		"min qty":      {row.MinQty, valid("0.00001")},
		"max qty":      {row.MaxQty, valid("9000")},
		"min notional": {row.MinNotional, valid("5")},
	} {
		if !pair[0].Valid || !pair[0].Decimal.Equal(pair[1].Decimal) {
			t.Errorf("%s = %v, want %s", name, pair[0], pair[1].Decimal)
		}
	}
	for name, pair := range map[string][2]any{
		"min trailing above": {row.MinTrailingAboveDelta, int32(10)},
		"max trailing above": {row.MaxTrailingAboveDelta, int32(2000)},
		"min trailing below": {row.MinTrailingBelowDelta, int32(15)},
		"max trailing below": {row.MaxTrailingBelowDelta, int32(2500)},
	} {
		got, _ := pair[0].(*int32)
		if got == nil || *got != pair[1].(int32) {
			t.Errorf("%s = %v, want %v", name, got, pair[1])
		}
	}
	if row.AllowTrailingStop == nil || !*row.AllowTrailingStop || row.OcoAllowed == nil || *row.OcoAllowed {
		t.Errorf("allowTrailingStop/ocoAllowed = %v/%v, want true/false", row.AllowTrailingStop, row.OcoAllowed)
	}

	// A refresh that no longer carries a rule overwrites it with NULL rather than keeping
	// the stale value.
	if err := queries.UpsertSymbol(ctx, dbgen.UpsertSymbolParams{
		Symbol: "ZZFILTERSUSDT", BaseAsset: "ZZFILTERS", QuoteAsset: "USDT",
		QuoteVolume24h: 1, LastPrice: 1, Eligible: true,
		TickSize: valid("0.01"),
	}); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	row, err = queries.GetTradableSymbol(ctx, "ZZFILTERSUSDT")
	if err != nil {
		t.Fatalf("get tradable symbol after the second upsert: %v", err)
	}
	if row.StepSize.Valid || row.MinQty.Valid || row.MaxQty.Valid || row.MinNotional.Valid {
		t.Errorf("filters survived a refresh that dropped them: %+v", row)
	}
	if row.MinTrailingAboveDelta != nil || row.MaxTrailingAboveDelta != nil ||
		row.MinTrailingBelowDelta != nil || row.MaxTrailingBelowDelta != nil ||
		row.AllowTrailingStop != nil || row.OcoAllowed != nil {
		t.Errorf("trailing rules or permission flags survived a refresh that dropped them: %+v", row)
	}
}

// RETURNING must name exactly what this call retired: not symbols still in the universe,
// and not symbols retired by an earlier refresh.
func TestMarkSymbolsIneligibleReturnsOnlyNewlyRetired_Integration(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	queries := dbgen.New(tx)

	// Start from a known state inside the transaction: everything already ineligible.
	if _, err := tx.Exec(ctx, `UPDATE symbols SET eligible = FALSE`); err != nil {
		t.Fatalf("reset eligibility: %v", err)
	}
	for _, symbol := range []string{"ZZKEEPUSDT", "ZZDROPUSDT"} {
		if err := queries.UpsertSymbol(ctx, dbgen.UpsertSymbolParams{
			Symbol: symbol, BaseAsset: symbol[:len(symbol)-4], QuoteAsset: "USDT", Eligible: true,
		}); err != nil {
			t.Fatalf("upsert %s: %v", symbol, err)
		}
	}

	retired, err := queries.MarkSymbolsIneligible(ctx, []string{"ZZKEEPUSDT"})
	if err != nil {
		t.Fatalf("mark ineligible: %v", err)
	}
	if len(retired) != 1 || retired[0] != "ZZDROPUSDT" {
		t.Fatalf("retired = %v, want [ZZDROPUSDT]", retired)
	}

	// Already retired: a second refresh with the same universe retires nothing.
	retired, err = queries.MarkSymbolsIneligible(ctx, []string{"ZZKEEPUSDT"})
	if err != nil {
		t.Fatalf("second mark ineligible: %v", err)
	}
	if len(retired) != 0 {
		t.Errorf("second refresh retired %v, want nothing", retired)
	}
}
