package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanloop"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// ScanStore persists and reads the shared scan results.
type ScanStore struct {
	db      *DB
	queries *dbgen.Queries
}

// NewScanStore builds the adapter.
func NewScanStore(db *DB) *ScanStore {
	return &ScanStore{db: db, queries: dbgen.New(db.Pool)}
}

// ScanSymbols returns the eligible symbols, highest volume first.
func (s *ScanStore) ScanSymbols(ctx context.Context, minQuoteVolume float64, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 100_000
	}
	rows, err := s.queries.ListEligibleSymbols(ctx, dbgen.ListEligibleSymbolsParams{
		QuoteVolume24h: minQuoteVolume,
		Limit:          int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list eligible symbols: %w", err)
	}

	symbols := make([]string, len(rows))
	for i, row := range rows {
		symbols[i] = row.Symbol
	}
	return symbols, nil
}

// UniverseInfo returns the metadata the screener rows carry, for the given symbols.
//
// It reads the same ordered listing rather than one row per symbol: the scan set is derived
// from that listing moments earlier, so this is one query instead of several hundred.
func (s *ScanStore) UniverseInfo(
	ctx context.Context, symbols []string,
) (map[string]scanner.SymbolInfo, error) {
	if len(symbols) == 0 {
		return map[string]scanner.SymbolInfo{}, nil
	}

	wanted := make(map[string]struct{}, len(symbols))
	for _, symbol := range symbols {
		wanted[symbol] = struct{}{}
	}

	rows, err := s.queries.ListEligibleSymbols(ctx, dbgen.ListEligibleSymbolsParams{
		QuoteVolume24h: 0,
		Limit:          int32(len(symbols) * 2),
	})
	if err != nil {
		return nil, fmt.Errorf("list eligible symbols: %w", err)
	}

	info := make(map[string]scanner.SymbolInfo, len(symbols))
	for _, row := range rows {
		if _, ok := wanted[row.Symbol]; !ok {
			continue
		}
		info[row.Symbol] = scanner.SymbolInfo{
			Symbol:                row.Symbol,
			BaseAsset:             row.BaseAsset,
			QuoteAsset:            row.QuoteAsset,
			QuoteVolume24h:        row.QuoteVolume24h,
			LastPrice:             row.LastPrice,
			PriceChangePercent24h: row.PriceChangePercent24h,
		}
	}
	return info, nil
}

// SaveScanResult persists one symbol's latest result.
func (s *ScanStore) SaveScanResult(ctx context.Context, result scanloop.Result) error {
	payload, err := json.Marshal(result.Row)
	if err != nil {
		return fmt.Errorf("encode scan result: %w", err)
	}

	newest, err := json.Marshal(stringKeyed(result.NewestCandleOpenTime))
	if err != nil {
		return fmt.Errorf("encode newest candle times: %w", err)
	}

	var cycleID *string
	if result.CycleID != "" {
		cycleID = &result.CycleID
	}

	var freshest *int32
	if result.Row.FreshestCandlesSinceAlignment != nil {
		value := int32(*result.Row.FreshestCandlesSinceAlignment)
		freshest = &value
	}

	if err := s.queries.UpsertScanResult(ctx, dbgen.UpsertScanResultParams{
		Symbol:                        result.Row.Symbol,
		FormingTimeframes:             timeframeStrings(result.Row.FormingTimeframes),
		FreshestCandlesSinceAlignment: freshest,
		MtfConfirmed:                  result.Row.Mtf != nil,
		LastPrice:                     result.Row.LastPrice,
		PriceChangePercent24h:         result.Row.PriceChangePercent24h,
		QuoteVolume24h:                result.Row.QuoteVolume24h,
		Payload:                       payload,
		NewestCandleOpenTime:          newest,
		CycleID:                       cycleID,
	}); err != nil {
		return fmt.Errorf("upsert scan result: %w", err)
	}
	return nil
}

// PruneScanResults drops rows for symbols outside the current scan set.
func (s *ScanStore) PruneScanResults(ctx context.Context, symbols []string) error {
	if len(symbols) == 0 {
		// An empty set almost certainly means the scan set failed to load rather than that
		// the market vanished. Deleting everything on it would empty the screener.
		return nil
	}
	if err := s.queries.DeleteScanResultsOutsideSet(ctx, symbols); err != nil {
		return fmt.Errorf("delete scan results outside the set: %w", err)
	}
	return nil
}

// StoredResult is a persisted row as the API reads it.
type StoredResult struct {
	Row scanner.ScanResult
	// NewestCandleOpenTime per timeframe, from which staleness is derived at read time.
	NewestCandleOpenTime map[indicators.Timeframe]int64
	ComputedAt           time.Time
	CycleID              string
}

// ScanResults returns every stored row, highest volume first.
func (s *ScanStore) ScanResults(ctx context.Context) ([]StoredResult, error) {
	rows, err := s.queries.ListScanResults(ctx)
	if err != nil {
		return nil, fmt.Errorf("list scan results: %w", err)
	}

	results := make([]StoredResult, 0, len(rows))
	for _, row := range rows {
		var stored scanner.ScanResult
		if err := json.Unmarshal(row.Payload, &stored); err != nil {
			// A row the current build cannot decode is skipped rather than failing the whole
			// read: one unreadable symbol must not blank the screener.
			continue
		}

		newest := map[string]int64{}
		_ = json.Unmarshal(row.NewestCandleOpenTime, &newest)

		results = append(results, StoredResult{
			Row:                  stored,
			NewestCandleOpenTime: timeframeKeyed(newest),
			ComputedAt:           row.ComputedAt.Time,
			CycleID:              derefString(row.CycleID),
		})
	}
	return results, nil
}

func stringKeyed(values map[indicators.Timeframe]int64) map[string]int64 {
	out := make(map[string]int64, len(values))
	for timeframe, value := range values {
		out[string(timeframe)] = value
	}
	return out
}

func timeframeKeyed(values map[string]int64) map[indicators.Timeframe]int64 {
	out := make(map[indicators.Timeframe]int64, len(values))
	for raw, value := range values {
		if indicators.IsTimeframe(raw) {
			out[indicators.Timeframe(raw)] = value
		}
	}
	return out
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
