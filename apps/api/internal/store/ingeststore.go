package store

import (
	"context"
	"fmt"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// IngestStore implements the database surface market-data ingestion needs.
type IngestStore struct {
	db      *DB
	queries *dbgen.Queries
}

// NewIngestStore builds the adapter.
func NewIngestStore(db *DB) *IngestStore {
	return &IngestStore{db: db, queries: dbgen.New(db.Pool)}
}

// ReplaceUniverse persists the discovered universe and marks everything absent from it
// ineligible, returning the symbols this call retired — those that were eligible before
// and are not in the new universe.
//
// It runs in one transaction so a reader never sees a moment where the old set has been
// retired and the new one not yet written — which would look like the whole market
// delisting at once.
func (s *IngestStore) ReplaceUniverse(
	ctx context.Context, universe []binance.SymbolInfo,
) (newlyIneligible []string, err error) {
	if len(universe) == 0 {
		// An empty universe is almost certainly an upstream problem rather than every pair
		// delisting. Retiring the whole set on it would take the screener down.
		return nil, fmt.Errorf("refusing to replace the universe with an empty set")
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin universe transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	queries := s.queries.WithTx(tx)

	symbols := make([]string, len(universe))
	for i, info := range universe {
		symbols[i] = info.Symbol
		params := dbgen.UpsertSymbolParams{
			Symbol:                info.Symbol,
			BaseAsset:             info.BaseAsset,
			QuoteAsset:            info.QuoteAsset,
			QuoteVolume24h:        info.QuoteVolume24h,
			LastPrice:             info.LastPrice,
			PriceChangePercent24h: info.PriceChangePercent24h,
			Eligible:              true,
			TickSize:              info.Filters.TickSize,
			StepSize:              info.Filters.StepSize,
			MinQty:                info.Filters.MinQty,
			MaxQty:                info.Filters.MaxQty,
			MinNotional:           info.Filters.MinNotional,
			AllowTrailingStop:     info.Filters.AllowTrailingStop,
			OcoAllowed:            info.Filters.OCOAllowed,
		}
		// The four bounds are written together or left NULL together; the parser already
		// refuses a partial filter, and this keeps the columns from ever holding one.
		if td := info.Filters.TrailingDelta; td != nil {
			params.MinTrailingAboveDelta = &td.MinAbove
			params.MaxTrailingAboveDelta = &td.MaxAbove
			params.MinTrailingBelowDelta = &td.MinBelow
			params.MaxTrailingBelowDelta = &td.MaxBelow
		}
		if err := queries.UpsertSymbol(ctx, params); err != nil {
			return nil, fmt.Errorf("upsert %s: %w", info.Symbol, err)
		}
	}

	// Delisted or newly ineligible pairs are marked rather than deleted, so historical
	// alerts referencing them still resolve.
	retired, err := queries.MarkSymbolsIneligible(ctx, symbols)
	if err != nil {
		return nil, fmt.Errorf("retire absent symbols: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit universe transaction: %w", err)
	}
	return retired, nil
}

// ScanSymbols returns the eligible symbols the scan loop covers, highest volume first.
func (s *IngestStore) ScanSymbols(ctx context.Context, minQuoteVolume float64, limit int) ([]string, error) {
	if limit <= 0 {
		// The query needs a bound; this is effectively "every eligible pair".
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

// Watchlists returns every account's watched symbols with its enabled timeframes.
//
// Rows arrive one per (account, symbol) and are folded into one entry per account, because
// that is the shape the subscription union consumes.
func (s *IngestStore) Watchlists(ctx context.Context) ([]binance.AccountWatchlist, error) {
	rows, err := s.queries.ListWatchlistSubscriptions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list watchlist subscriptions: %w", err)
	}

	byUser := make(map[string]*binance.AccountWatchlist)
	var order []string

	for _, row := range rows {
		entry, ok := byUser[row.ClerkUserID]
		if !ok {
			entry = &binance.AccountWatchlist{
				ClerkUserID:       row.ClerkUserID,
				EnabledTimeframes: toTimeframes(row.EnabledTimeframes),
			}
			byUser[row.ClerkUserID] = entry
			order = append(order, row.ClerkUserID)
		}
		entry.Symbols = append(entry.Symbols, row.Symbol)
	}

	// Iterating the recorded order rather than the map keeps the result deterministic;
	// the query is already ordered by account and symbol.
	out := make([]binance.AccountWatchlist, 0, len(order))
	for _, userID := range order {
		out = append(out, *byUser[userID])
	}
	return out, nil
}

// toTimeframes converts stored strings, dropping any value the current build does not
// support rather than propagating it into a stream subscription.
func toTimeframes(raw []string) []indicators.Timeframe {
	out := make([]indicators.Timeframe, 0, len(raw))
	for _, value := range raw {
		if indicators.IsTimeframe(value) {
			out = append(out, indicators.Timeframe(value))
		}
	}
	return out
}
