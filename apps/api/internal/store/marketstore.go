package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// MarketStore serves the read side of the shared universe.
//
// It is separate from IngestStore because the two have opposite shapes: ingestion writes
// the universe from one single-instance worker, while this is read by every API replica and
// must never write.
type MarketStore struct {
	queries *dbgen.Queries
}

// NewMarketStore builds the read adapter.
func NewMarketStore(db *DB) *MarketStore {
	return &MarketStore{queries: dbgen.New(db.Pool)}
}

// Universe returns the eligible symbols above the volume floor, highest volume first,
// alongside the newest row timestamp so a caller can tell how fresh the snapshot is.
func (s *MarketStore) Universe(
	ctx context.Context, minQuoteVolume float64, limit int,
) ([]binance.SymbolInfo, time.Time, error) {
	if limit <= 0 {
		limit = 100_000
	}

	rows, err := s.queries.ListEligibleSymbols(ctx, dbgen.ListEligibleSymbolsParams{
		QuoteVolume24h: minQuoteVolume,
		Limit:          int32(limit),
	})
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("list eligible symbols: %w", err)
	}

	universe := make([]binance.SymbolInfo, len(rows))
	var updatedAt time.Time
	for i, row := range rows {
		universe[i] = binance.SymbolInfo{
			Symbol:                row.Symbol,
			BaseAsset:             row.BaseAsset,
			QuoteAsset:            row.QuoteAsset,
			QuoteVolume24h:        row.QuoteVolume24h,
			LastPrice:             row.LastPrice,
			PriceChangePercent24h: row.PriceChangePercent24h,
		}
		// The rows are refreshed as one transaction, so the newest timestamp describes the
		// whole snapshot rather than one pair.
		if row.UpdatedAt.Valid && row.UpdatedAt.Time.After(updatedAt) {
			updatedAt = row.UpdatedAt.Time
		}
	}

	return universe, updatedAt, nil
}

// IsEligible reports whether a symbol is currently in the tradable universe.
//
// The kline endpoint checks this before it will spend upstream weight, so an arbitrary
// symbol from a request cannot be turned into a Binance request.
func (s *MarketStore) IsEligible(ctx context.Context, symbol string) (bool, error) {
	row, err := s.queries.GetSymbol(ctx, symbol)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("get symbol: %w", err)
	}
	return row.Eligible, nil
}

// EligibleAmong returns which of the given symbols are currently in the tradable universe.
//
// It answers the same question as IsEligible for a whole batch in one query, so the batch
// kline endpoint's miss path costs one round trip rather than one per symbol.
func (s *MarketStore) EligibleAmong(
	ctx context.Context, symbols []string,
) (map[string]struct{}, error) {
	eligible := make(map[string]struct{}, len(symbols))
	if len(symbols) == 0 {
		return eligible, nil
	}

	rows, err := s.queries.ListEligibleAmong(ctx, symbols)
	if err != nil {
		return nil, fmt.Errorf("list eligible among %d symbols: %w", len(symbols), err)
	}
	for _, symbol := range rows {
		eligible[symbol] = struct{}{}
	}
	return eligible, nil
}

// PriceChangePercent24h returns the symbol's 24h change from the universe
// snapshot. Used by the Telegram dispatcher to populate the "%" line of
// the alert message; reading from the snapshot avoids an extra Binance
// call on every crossover event.
func (s *MarketStore) PriceChangePercent24h(ctx context.Context, symbol string) (float64, error) {
	v, err := s.queries.GetSymbolPriceChange24h(ctx, symbol)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("get symbol 24h change: %w", err)
	}
	return v, nil
}
