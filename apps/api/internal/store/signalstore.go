package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// The signal kinds the table's CHECK constraint admits. Widening the set is a migration
// (see 00010_signal_kinds.sql) plus a constant here.
const (
	// SignalKindCrossoverConfirmed is a confirmed EMA7×EMA25 crossover, the only kind that
	// carries the EMA pair and the cross candle.
	SignalKindCrossoverConfirmed = "CROSSOVER_CONFIRMED"
	// SignalKindRVOLSpike is a candle whose volume is a multiple of its recent average.
	SignalKindRVOLSpike = "RVOL_SPIKE"
	// SignalKindDonchianBreakout is a close beyond the prior 20 candles' high or low.
	SignalKindDonchianBreakout = "DONCHIAN_BREAKOUT"
	// SignalKindSqueezeBreakout is a close outside the Bollinger Bands after a narrow squeeze.
	SignalKindSqueezeBreakout = "SQUEEZE_BREAKOUT"
)

// SignalKinds lists every kind a stored signal can have, in the order the API documents them.
var SignalKinds = []string{
	SignalKindCrossoverConfirmed,
	SignalKindRVOLSpike,
	SignalKindDonchianBreakout,
	SignalKindSqueezeBreakout,
}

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
	Seq       int64
	EventID   string
	Kind      string
	Symbol    string
	Timeframe string
	Direction string
	Price     decimal.Decimal
	// EmaFast, EmaSlow and CrossOpenTime are set for a crossover and absent for every other
	// kind.
	EmaFast        decimal.NullDecimal
	EmaSlow        decimal.NullDecimal
	CandleOpenTime time.Time
	CrossOpenTime  *time.Time
	DetectedAt     time.Time
	CatchUp        bool
	CreatedAt      time.Time
	// Details is the kind's own measurements as a JSON object. A crossover carries the entry
	// context (bbMiddle, volumeRatio) when the producer had enough candles, else `{}`. Never
	// empty or null, so a caller can embed it as is.
	Details json.RawMessage
}

// SignalRecord is one signal to store, whatever its kind. Detectors work in float64 and the
// table holds exact decimals, so the conversion happens once, in RecordSignal.
type SignalRecord struct {
	EventID        string
	Kind           string
	Symbol         string
	Timeframe      string
	Direction      string
	Price          float64
	CandleOpenTime time.Time
	DetectedAt     time.Time
	CatchUp        bool

	// EmaFast, EmaSlow and CrossOpenTime are required for a crossover and left nil for every
	// other kind. The table refuses a crossover that lacks any of them.
	EmaFast       *float64
	EmaSlow       *float64
	CrossOpenTime *time.Time

	// Details holds the kind's measurements. Nil stores `{}`. Price-valued entries are the
	// caller's to format as decimal strings: the store writes the object as given.
	Details map[string]any
}

// SignalFilter selects one page of the feed. Zero values match everything: Before 0 is the
// newest page, an empty Kind, Timeframe or Direction is any, and an empty Symbols is every symbol.
type SignalFilter struct {
	Before    int64
	Kind      string
	Timeframe string
	Direction string
	Symbols   []string
	Limit     int
}

// Record stores one confirmed crossover. It satisfies crossover.Recorder, which is why it
// takes the producer's event rather than a SignalRecord.
//
// A repeat of an event already stored is success, not an error: the detector can hand the
// same confirm over again after a restart, and the row it would write is already there.
func (s *SignalStore) Record(ctx context.Context, event *crossover.Event) error {
	record, err := recordFromEvent(event)
	if err != nil {
		return err
	}
	return s.RecordSignal(ctx, record)
}

// RecordSignal stores one signal of any kind. A repeat of an event id already stored is
// success, not an error: detectors evaluate the same closed candle more than once, and the
// unique event id turns the repeat into a no-op.
func (s *SignalStore) RecordSignal(ctx context.Context, record SignalRecord) error {
	params, err := insertParams(record)
	if err != nil {
		return err
	}
	if _, err := s.queries.InsertMarketSignal(ctx, params); err != nil {
		return fmt.Errorf("insert market signal: %w", err)
	}
	return nil
}

// Crossover detail keys: the entry context the signal bot's filters read.
const (
	DetailBBMiddle    = "bbMiddle"
	DetailVolumeRatio = "volumeRatio"
)

// recordFromEvent adapts the crossover producer's payload. The detector formats times as
// RFC 3339, so they are parsed here, once, at the store boundary.
func recordFromEvent(event *crossover.Event) (SignalRecord, error) {
	if event == nil {
		return SignalRecord{}, errors.New("record market signal: nil event")
	}
	confirmOpen, err := time.Parse(time.RFC3339Nano, event.ConfirmCandleOpenTime)
	if err != nil {
		return SignalRecord{}, fmt.Errorf("parse confirm candle open time: %w", err)
	}
	crossOpen, err := time.Parse(time.RFC3339Nano, event.CrossCandleOpenTime)
	if err != nil {
		return SignalRecord{}, fmt.Errorf("parse cross candle open time: %w", err)
	}
	detectedAt, err := time.Parse(time.RFC3339Nano, event.DetectedAt)
	if err != nil {
		return SignalRecord{}, fmt.Errorf("parse detected at: %w", err)
	}
	details := map[string]any{}
	if event.BBMiddle != nil {
		bb, err := finiteDecimal("bbMiddle", *event.BBMiddle)
		if err != nil {
			return SignalRecord{}, err
		}
		details[DetailBBMiddle] = bb.String()
	}
	if event.VolumeRatio != nil {
		details[DetailVolumeRatio] = *event.VolumeRatio
	}
	return SignalRecord{
		Details:        details,
		EventID:        event.EventID,
		Kind:           SignalKindCrossoverConfirmed,
		Symbol:         event.Symbol,
		Timeframe:      event.Timeframe,
		Direction:      event.Direction,
		Price:          event.ConfirmClose,
		CandleOpenTime: confirmOpen,
		DetectedAt:     detectedAt,
		CatchUp:        event.CatchUp,
		EmaFast:        &event.Ema7AtConfirm,
		EmaSlow:        &event.Ema25AtConfirm,
		CrossOpenTime:  &crossOpen,
	}, nil
}

// finiteDecimal converts a float64 to an exact decimal. decimal.NewFromFloat panics on NaN
// and the infinities; a detector should never produce one, but a panic here would take down
// the scan loop over a single bad row, so it is an error instead.
func finiteDecimal(name string, v float64) (decimal.Decimal, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return decimal.Decimal{}, fmt.Errorf("record market signal: non-finite %s", name)
	}
	return decimal.NewFromFloat(v), nil
}

func nullDecimal(name string, v *float64) (decimal.NullDecimal, error) {
	if v == nil {
		return decimal.NullDecimal{}, nil
	}
	d, err := finiteDecimal(name, *v)
	if err != nil {
		return decimal.NullDecimal{}, err
	}
	return decimal.NullDecimal{Decimal: d, Valid: true}, nil
}

func insertParams(record SignalRecord) (dbgen.InsertMarketSignalParams, error) {
	price, err := finiteDecimal("price", record.Price)
	if err != nil {
		return dbgen.InsertMarketSignalParams{}, err
	}
	emaFast, err := nullDecimal("ema", record.EmaFast)
	if err != nil {
		return dbgen.InsertMarketSignalParams{}, err
	}
	emaSlow, err := nullDecimal("ema", record.EmaSlow)
	if err != nil {
		return dbgen.InsertMarketSignalParams{}, err
	}

	details := []byte("{}")
	if len(record.Details) > 0 {
		// A NaN or infinity in a measurement makes json.Marshal fail, which is the guard.
		if details, err = json.Marshal(record.Details); err != nil {
			return dbgen.InsertMarketSignalParams{}, fmt.Errorf("record market signal: marshal details: %w", err)
		}
	}

	params := dbgen.InsertMarketSignalParams{
		EventID:        record.EventID,
		Kind:           record.Kind,
		Symbol:         record.Symbol,
		Timeframe:      record.Timeframe,
		Direction:      record.Direction,
		Price:          price,
		EmaFast:        emaFast,
		EmaSlow:        emaSlow,
		CandleOpenTime: pgtype.Timestamptz{Time: record.CandleOpenTime, Valid: true},
		DetectedAt:     pgtype.Timestamptz{Time: record.DetectedAt, Valid: true},
		CatchUp:        record.CatchUp,
		Details:        details,
	}
	if record.CrossOpenTime != nil {
		params.CrossOpenTime = pgtype.Timestamptz{Time: *record.CrossOpenTime, Valid: true}
	}
	return params, nil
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
	if filter.Kind != "" {
		params.Kind = &filter.Kind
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
	var crossOpen *time.Time
	if row.CrossOpenTime.Valid {
		crossOpen = &row.CrossOpenTime.Time
	}
	details := json.RawMessage(row.Details)
	if len(details) == 0 {
		details = json.RawMessage("{}")
	}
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
		CrossOpenTime:  crossOpen,
		DetectedAt:     row.DetectedAt.Time,
		CatchUp:        row.CatchUp,
		CreatedAt:      row.CreatedAt.Time,
		Details:        details,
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
