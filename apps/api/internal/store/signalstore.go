package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// SignalKindCrossoverConfirmed is the kind recorded for a confirmed EMA7×EMA25 crossover. It
// is the only kind today; the column's CHECK constraint is widened when another lands.
const SignalKindCrossoverConfirmed = "CROSSOVER_CONFIRMED"

// SignalRetentionBatchSize bounds one sweep DELETE.
//
// The sweep shares the table with the worker's inserts. Signals are few, so a batch this size
// usually clears the whole expired set in one statement, but the bound keeps a sweep after a
// long outage from holding row locks across months of rows at once.
const SignalRetentionBatchSize = 500

// signalRetentionLockKey is the advisory-lock key the sweep takes. Distinct from the alert
// and watchlist keys, so the three sweeps never wait on each other.
const signalRetentionLockKey int64 = 4_820_117

// maxSignalPage is the largest page ListSignals serves. The handler caps lower; this bound
// exists so the int32 conversion for the query can never overflow.
const maxSignalPage = 1_000

// SignalStore records market-wide signals and serves the public feed.
//
// There is no owner anywhere in it: a signal is a fact about the market, readable by every
// caller of the public endpoint.
type SignalStore struct {
	db      *DB
	queries *dbgen.Queries
}

// NewSignalStore builds the adapter.
func NewSignalStore(db *DB) *SignalStore {
	return &SignalStore{db: db, queries: dbgen.New(db.Pool)}
}

// MarketSignal is one stored signal as the API reads it.
type MarketSignal struct {
	Seq            int64
	EventID        string
	Kind           string
	Symbol         string
	Timeframe      string
	Direction      string
	Price          decimal.Decimal
	EmaFast        decimal.Decimal
	EmaSlow        decimal.Decimal
	CandleOpenTime time.Time
	CrossOpenTime  time.Time
	DetectedAt     time.Time
	CatchUp        bool
	CreatedAt      time.Time
}

// SignalFilter selects one page of the feed. Zero values match everything: Before 0 is the
// newest page, an empty Timeframe or Direction is any, and an empty Symbols is every symbol.
type SignalFilter struct {
	Before    int64
	Timeframe string
	Direction string
	Symbols   []string
	Limit     int
}

// Record stores one confirmed crossover. It satisfies crossover.Recorder.
//
// A repeat of an event already stored is success, not an error: the detector can hand the
// same confirm over again after a restart, and the row it would write is already there.
func (s *SignalStore) Record(ctx context.Context, event *crossover.Event) error {
	params, err := insertParamsFromEvent(event)
	if err != nil {
		return err
	}
	if _, err := s.queries.InsertMarketSignal(ctx, params); err != nil {
		return fmt.Errorf("insert market signal: %w", err)
	}
	return nil
}

// insertParamsFromEvent converts the producer's payload at the store boundary. The detector
// works in float64 and formats times as RFC 3339; the table holds exact decimals and
// timestamps, so the conversion happens once here rather than in every reader.
func insertParamsFromEvent(event *crossover.Event) (dbgen.InsertMarketSignalParams, error) {
	if event == nil {
		return dbgen.InsertMarketSignalParams{}, errors.New("record market signal: nil event")
	}

	// decimal.NewFromFloat panics on NaN and the infinities. The detector should never
	// produce one, but a panic here would take down the scan loop over a single bad row.
	for _, v := range []float64{event.ConfirmClose, event.Ema7AtConfirm, event.Ema25AtConfirm} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return dbgen.InsertMarketSignalParams{}, errors.New("record market signal: non-finite price or ema")
		}
	}

	confirmOpen, err := time.Parse(time.RFC3339Nano, event.ConfirmCandleOpenTime)
	if err != nil {
		return dbgen.InsertMarketSignalParams{}, fmt.Errorf("parse confirm candle open time: %w", err)
	}
	crossOpen, err := time.Parse(time.RFC3339Nano, event.CrossCandleOpenTime)
	if err != nil {
		return dbgen.InsertMarketSignalParams{}, fmt.Errorf("parse cross candle open time: %w", err)
	}
	detectedAt, err := time.Parse(time.RFC3339Nano, event.DetectedAt)
	if err != nil {
		return dbgen.InsertMarketSignalParams{}, fmt.Errorf("parse detected at: %w", err)
	}

	return dbgen.InsertMarketSignalParams{
		EventID:        event.EventID,
		Kind:           SignalKindCrossoverConfirmed,
		Symbol:         event.Symbol,
		Timeframe:      event.Timeframe,
		Direction:      event.Direction,
		Price:          decimal.NewFromFloat(event.ConfirmClose),
		EmaFast:        decimal.NewFromFloat(event.Ema7AtConfirm),
		EmaSlow:        decimal.NewFromFloat(event.Ema25AtConfirm),
		CandleOpenTime: pgtype.Timestamptz{Time: confirmOpen, Valid: true},
		CrossOpenTime:  pgtype.Timestamptz{Time: crossOpen, Valid: true},
		DetectedAt:     pgtype.Timestamptz{Time: detectedAt, Valid: true},
		CatchUp:        event.CatchUp,
	}, nil
}

// ListSignals returns one page of the feed, newest first, and the cursor for the next older
// page. nextBefore is zero when this page reaches the oldest matching row.
func (s *SignalStore) ListSignals(
	ctx context.Context, filter SignalFilter,
) (signals []MarketSignal, nextBefore int64, err error) {
	if filter.Limit <= 0 || filter.Limit > maxSignalPage {
		return nil, 0, fmt.Errorf("list market signals: limit %d outside 1..%d", filter.Limit, maxSignalPage)
	}

	params := dbgen.ListMarketSignalsParams{
		Symbols: filter.Symbols,
		// One more than served, so a full page can tell whether anything older exists
		// without a second COUNT query.
		RowLimit: int32(filter.Limit + 1),
	}
	if params.Symbols == nil {
		params.Symbols = []string{}
	}
	if filter.Before > 0 {
		params.BeforeSeq = &filter.Before
	}
	if filter.Timeframe != "" {
		params.Timeframe = &filter.Timeframe
	}
	if filter.Direction != "" {
		params.Direction = &filter.Direction
	}

	rows, err := s.queries.ListMarketSignals(ctx, params)
	if err != nil {
		return nil, 0, fmt.Errorf("list market signals: %w", err)
	}

	if len(rows) > filter.Limit {
		rows = rows[:filter.Limit]
		nextBefore = rows[len(rows)-1].Seq
	}

	signals = make([]MarketSignal, len(rows))
	for i, row := range rows {
		signals[i] = marketSignalFromRow(row)
	}
	return signals, nextBefore, nil
}

func marketSignalFromRow(row dbgen.MarketSignal) MarketSignal {
	return MarketSignal{
		Seq:            row.Seq,
		EventID:        row.EventID,
		Kind:           row.Kind,
		Symbol:         row.Symbol,
		Timeframe:      row.Timeframe,
		Direction:      row.Direction,
		Price:          row.Price,
		EmaFast:        row.EmaFast,
		EmaSlow:        row.EmaSlow,
		CandleOpenTime: row.CandleOpenTime.Time,
		CrossOpenTime:  row.CrossOpenTime.Time,
		DetectedAt:     row.DetectedAt.Time,
		CatchUp:        row.CatchUp,
		CreatedAt:      row.CreatedAt.Time,
	}
}

// PruneSignals deletes signals created before the cutoff, one bounded batch at a time.
//
// Same shape as PruneWatchlists: swept distinguishes "swept and found nothing" from "another
// process holds the lock, so nothing was done", which a summary line needs to tell apart.
func (s *SignalStore) PruneSignals(
	ctx context.Context, cutoff time.Time,
) (deleted int, swept bool, err error) {
	for {
		batch, held, err := s.pruneSignalBatch(ctx, cutoff)
		if err != nil {
			return deleted, swept, err
		}
		swept = swept || held
		deleted += batch
		if !held || batch < SignalRetentionBatchSize {
			return deleted, swept, nil
		}
	}
}

// pruneSignalBatch deletes one batch, reporting whether this process held the sweep lock.
func (s *SignalStore) pruneSignalBatch(ctx context.Context, cutoff time.Time) (int, bool, error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin signal retention transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	queries := s.queries.WithTx(tx)

	held, err := queries.TrySignalRetentionLock(ctx, signalRetentionLockKey)
	if err != nil {
		return 0, false, fmt.Errorf("take the signal retention lock: %w", err)
	}
	if !held {
		return 0, false, nil
	}

	deleted, err := queries.DeleteMarketSignalsOlderThan(ctx, dbgen.DeleteMarketSignalsOlderThanParams{
		Cutoff:    pgtype.Timestamptz{Time: cutoff, Valid: true},
		BatchSize: SignalRetentionBatchSize,
	})
	if err != nil {
		return 0, false, fmt.Errorf("delete expired market signals: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit signal retention transaction: %w", err)
	}
	return int(deleted), true, nil
}
