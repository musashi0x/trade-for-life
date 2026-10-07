package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// FuturesSymbolStore persists the paper futures universe and its leverage brackets.
type FuturesSymbolStore struct {
	db      *DB
	queries *dbgen.Queries
}

// NewFuturesSymbolStore builds the adapter.
func NewFuturesSymbolStore(db *DB) *FuturesSymbolStore {
	return &FuturesSymbolStore{db: db, queries: dbgen.New(db.Pool)}
}

// ReplaceUniverse writes the eligible perpetuals and marks every symbol absent from them
// ineligible, returning the symbols this call retired. One transaction, for the reason the
// spot universe uses one: a reader must never see the old set retired before the new one is
// written. An empty set is refused as an upstream fault rather than a market-wide delisting,
// which would close every open position.
func (s *FuturesSymbolStore) ReplaceUniverse(ctx context.Context, universe []binance.FuturesSymbol) ([]string, error) {
	if len(universe) == 0 {
		return nil, errors.New("refusing to replace the futures universe with an empty set")
	}

	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin futures universe transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	queries := s.queries.WithTx(tx)

	symbols := make([]string, len(universe))
	for i, info := range universe {
		symbols[i] = info.Symbol
		f := info.Filters
		if err := queries.UpsertFuturesSymbol(ctx, dbgen.UpsertFuturesSymbolParams{
			Symbol:         info.Symbol,
			BaseAsset:      info.BaseAsset,
			QuoteAsset:     info.QuoteAsset,
			Eligible:       true,
			TickSize:       f.TickSize,
			MinPrice:       f.MinPrice,
			MaxPrice:       f.MaxPrice,
			StepSize:       f.StepSize,
			MinQty:         f.MinQty,
			MaxQty:         f.MaxQty,
			MarketStepSize: f.MarketStepSize,
			MarketMinQty:   f.MarketMinQty,
			MarketMaxQty:   f.MarketMaxQty,
			MinNotional:    f.MinNotional,
		}); err != nil {
			return nil, fmt.Errorf("upsert futures symbol %s: %w", info.Symbol, err)
		}
	}

	retired, err := queries.MarkFuturesSymbolsIneligible(ctx, symbols)
	if err != nil {
		return nil, fmt.Errorf("retire absent futures symbols: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit futures universe transaction: %w", err)
	}
	return retired, nil
}

// EligibleSymbols lists the tradable futures symbols.
func (s *FuturesSymbolStore) EligibleSymbols(ctx context.Context) ([]string, error) {
	symbols, err := s.queries.ListEligibleFuturesSymbols(ctx)
	if err != nil {
		return nil, fmt.Errorf("list eligible futures symbols: %w", err)
	}
	return symbols, nil
}

// SetBrackets stores one symbol's validated tiers, encoded by paperfutures.EncodeTiers. It
// reports false for a symbol the universe does not list.
func (s *FuturesSymbolStore) SetBrackets(ctx context.Context, symbol string, tiers []byte, at time.Time) (bool, error) {
	rows, err := s.queries.SetFuturesSymbolBrackets(ctx, dbgen.SetFuturesSymbolBracketsParams{
		Brackets:  tiers,
		UpdatedAt: pgtype.Timestamptz{Time: at, Valid: true},
		Symbol:    symbol,
	})
	if err != nil {
		return false, fmt.Errorf("set brackets for %s: %w", symbol, err)
	}
	return rows > 0, nil
}

// ErrFuturesSymbolNotFound means the futures universe has never listed the symbol.
var ErrFuturesSymbolNotFound = errors.New("futures symbol not found")

// Symbol reads one futures symbol's row, eligible or not.
func (s *FuturesSymbolStore) Symbol(ctx context.Context, symbol string) (dbgen.FuturesSymbol, error) {
	row, err := s.queries.GetFuturesSymbol(ctx, symbol)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.FuturesSymbol{}, ErrFuturesSymbolNotFound
	}
	if err != nil {
		return dbgen.FuturesSymbol{}, fmt.Errorf("read futures symbol %s: %w", symbol, err)
	}
	return row, nil
}

// IsEligible reports whether a symbol is a currently listed perpetual. It is what the futures
// klines and market stream endpoints check before a request may cost upstream weight or a
// Binance subscription; a symbol never listed, or since retired, is not eligible.
func (s *FuturesSymbolStore) IsEligible(ctx context.Context, symbol string) (bool, error) {
	row, err := s.Symbol(ctx, symbol)
	if errors.Is(err, ErrFuturesSymbolNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.Eligible, nil
}
