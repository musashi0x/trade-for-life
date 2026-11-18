package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

const cursorKindBotDecisions = "bd"

// signalBotPruneBatch bounds one delete of old decisions.
const signalBotPruneBatch = 500

// SignalBotStore holds the signal bot's configuration, decision log and signal cursor. The
// bot's positions and orders live in the futures tables like any other.
type SignalBotStore struct {
	queries *dbgen.Queries
}

// NewSignalBotStore builds the adapter.
func NewSignalBotStore(db *DB) *SignalBotStore {
	return &SignalBotStore{queries: dbgen.New(db.Pool)}
}

// SignalBotConfig is one user's bot settings.
type SignalBotConfig struct {
	ClerkUserID   string
	Enabled       bool
	Timeframe     string
	MarginUSDT    decimal.Decimal
	Leverage      int
	MaxPositions  int
	StopLossPct   decimal.Decimal
	TakeProfitPct decimal.Decimal
	Direction     string
	SymbolScope   string
	OnOpposite    string
	// EntryBollinger, MinVolumeRatio (0 is off) and TrailingStop ('OFF' or 'EMA7') are
	// migration 00015's options.
	EntryBollinger bool
	MinVolumeRatio decimal.Decimal
	TrailingStop   string
	UpdatedAt      time.Time
}

// SignalBotDecision is what the bot did with one signal for one user. PositionID is set
// exactly for OPENED and REVERSED; the prices are absent when nothing was placed.
type SignalBotDecision struct {
	ID              uuid.UUID
	ClerkUserID     string
	EventID         string
	Symbol          string
	Timeframe       string
	Direction       string
	Status          string
	Reason          string
	Message         string
	PositionID      *uuid.UUID
	EntryPrice      decimal.NullDecimal
	StopPrice       decimal.NullDecimal
	TakeProfitPrice decimal.NullDecimal
	CreatedAt       time.Time
}

// GetConfig returns the owner's configuration and whether one is stored.
func (s *SignalBotStore) GetConfig(ctx context.Context, owner string) (SignalBotConfig, bool, error) {
	row, err := s.queries.GetSignalBotConfig(ctx, owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignalBotConfig{}, false, nil
	}
	if err != nil {
		return SignalBotConfig{}, false, fmt.Errorf("get signal bot config: %w", err)
	}
	return botConfigFromRow(row), true, nil
}

// PutConfig replaces the owner's configuration. The caller validates it and makes sure the
// owner's user_settings row exists.
func (s *SignalBotStore) PutConfig(ctx context.Context, c SignalBotConfig) (SignalBotConfig, error) {
	row, err := s.queries.UpsertSignalBotConfig(ctx, dbgen.UpsertSignalBotConfigParams{
		ClerkUserID: c.ClerkUserID, Enabled: c.Enabled, Timeframe: c.Timeframe, MarginUsdt: c.MarginUSDT,
		Leverage: int32(c.Leverage), MaxPositions: int32(c.MaxPositions),
		StopLossPct: c.StopLossPct, TakeProfitPct: c.TakeProfitPct,
		Direction: c.Direction, SymbolScope: c.SymbolScope, OnOpposite: c.OnOpposite,
		EntryBollinger: c.EntryBollinger, MinVolumeRatio: c.MinVolumeRatio, TrailingStop: c.TrailingStop,
	})
	if err != nil {
		return SignalBotConfig{}, fmt.Errorf("upsert signal bot config: %w", err)
	}
	return botConfigFromRow(row), nil
}

// BotsForSignal returns the enabled bots a signal applies to: same timeframe, symbol on the
// owner's watchlist unless the bot follows every symbol.
func (s *SignalBotStore) BotsForSignal(ctx context.Context, symbol, timeframe string) ([]SignalBotConfig, error) {
	rows, err := s.queries.ListSignalBotsForSignal(ctx, dbgen.ListSignalBotsForSignalParams{
		Symbol: symbol, Timeframe: timeframe,
	})
	if err != nil {
		return nil, fmt.Errorf("list signal bots for %s %s: %w", symbol, timeframe, err)
	}
	return botConfigsFromRows(rows), nil
}

// EnabledBots returns every enabled bot.
func (s *SignalBotStore) EnabledBots(ctx context.Context) ([]SignalBotConfig, error) {
	rows, err := s.queries.ListEnabledSignalBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("list enabled signal bots: %w", err)
	}
	return botConfigsFromRows(rows), nil
}

// DecisionExists reports whether the owner already has a decision for the event.
func (s *SignalBotStore) DecisionExists(ctx context.Context, owner, eventID string) (bool, error) {
	ok, err := s.queries.SignalBotDecisionExists(ctx, dbgen.SignalBotDecisionExistsParams{
		ClerkUserID: owner, EventID: eventID,
	})
	if err != nil {
		return false, fmt.Errorf("check signal bot decision: %w", err)
	}
	return ok, nil
}

// RecordDecision stores one decision. A repeat for the same owner and event is a no-op and
// reports false.
func (s *SignalBotStore) RecordDecision(ctx context.Context, d SignalBotDecision) (bool, error) {
	var pos pgtype.UUID
	if d.PositionID != nil {
		pos = pgUUID(*d.PositionID)
	}
	n, err := s.queries.InsertSignalBotDecision(ctx, dbgen.InsertSignalBotDecisionParams{
		ClerkUserID: d.ClerkUserID, EventID: d.EventID, Symbol: d.Symbol, Timeframe: d.Timeframe,
		Direction: d.Direction, Status: d.Status, Reason: optionalText(d.Reason), Message: optionalText(d.Message),
		PositionID: pos, EntryPrice: d.EntryPrice, StopPrice: d.StopPrice, TakeProfitPrice: d.TakeProfitPrice,
	})
	if err != nil {
		return false, fmt.Errorf("insert signal bot decision: %w", err)
	}
	return n == 1, nil
}

// UpdateOutcome rewrites the status, reason and message of a recorded decision.
func (s *SignalBotStore) UpdateOutcome(ctx context.Context, owner, eventID, status, reason, message string) error {
	if _, err := s.queries.UpdateSignalBotDecisionOutcome(ctx, dbgen.UpdateSignalBotDecisionOutcomeParams{
		ClerkUserID: owner, EventID: eventID, Status: status, Reason: optionalText(reason), Message: optionalText(message),
	}); err != nil {
		return fmt.Errorf("update signal bot decision: %w", err)
	}
	return nil
}

// ListDecisions returns one page of the owner's decisions, newest first, and the cursor of
// the next page ("" when there is none).
func (s *SignalBotStore) ListDecisions(
	ctx context.Context, owner, cursor string, limit int,
) ([]SignalBotDecision, string, error) {
	limit = clampPage(limit, paperDefaultPageSize, 100)
	at, id, err := cursorArgs(cursorKindBotDecisions, cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.queries.ListSignalBotDecisions(ctx, dbgen.ListSignalBotDecisionsParams{
		ClerkUserID: owner, CursorAt: at, CursorID: id, RowLimit: int32(limit + 1),
	})
	if err != nil {
		return nil, "", fmt.Errorf("list signal bot decisions: %w", err)
	}
	out := make([]SignalBotDecision, 0, len(rows))
	for _, r := range rows {
		out = append(out, botDecisionFromRow(r))
	}
	return pageOf(out, limit, cursorKindBotDecisions, func(d SignalBotDecision) (time.Time, uuid.UUID) {
		return d.CreatedAt, d.ID
	})
}

// DecisionsForPositions returns the decisions that opened any of the given positions of the
// owner. A position without one is not a bot position.
func (s *SignalBotStore) DecisionsForPositions(
	ctx context.Context, owner string, positionIDs []uuid.UUID,
) ([]SignalBotDecision, error) {
	if len(positionIDs) == 0 {
		return nil, nil
	}
	ids := make([]pgtype.UUID, len(positionIDs))
	for i, id := range positionIDs {
		ids[i] = pgUUID(id)
	}
	rows, err := s.queries.ListSignalBotDecisionsForPositions(ctx, dbgen.ListSignalBotDecisionsForPositionsParams{
		ClerkUserID: owner, PositionIds: ids,
	})
	if err != nil {
		return nil, fmt.Errorf("list signal bot decisions for positions: %w", err)
	}
	out := make([]SignalBotDecision, 0, len(rows))
	for _, r := range rows {
		out = append(out, botDecisionFromRow(r))
	}
	return out, nil
}

// Cursor returns the last signal seq the bot has finished, creating the cursor at the newest
// stored signal on first use.
func (s *SignalBotStore) Cursor(ctx context.Context) (int64, error) {
	if err := s.queries.InitSignalBotCursor(ctx); err != nil {
		return 0, fmt.Errorf("init signal bot cursor: %w", err)
	}
	seq, err := s.queries.GetSignalBotCursor(ctx)
	if err != nil {
		return 0, fmt.Errorf("get signal bot cursor: %w", err)
	}
	return seq, nil
}

// AdvanceCursor moves the cursor forward to seq. It never moves it back.
func (s *SignalBotStore) AdvanceCursor(ctx context.Context, seq int64) error {
	if err := s.queries.AdvanceSignalBotCursor(ctx, seq); err != nil {
		return fmt.Errorf("advance signal bot cursor: %w", err)
	}
	return nil
}

// CrossoversAfter returns up to limit confirmed crossovers with seq above after, oldest first.
func (s *SignalBotStore) CrossoversAfter(ctx context.Context, after int64, limit int) ([]MarketSignal, error) {
	rows, err := s.queries.ListCrossoverSignalsAfter(ctx, dbgen.ListCrossoverSignalsAfterParams{
		AfterSeq: after, RowLimit: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list crossovers after %d: %w", after, err)
	}
	out := make([]MarketSignal, 0, len(rows))
	for _, r := range rows {
		out = append(out, marketSignalFromRow(r))
	}
	return out, nil
}

// CrossoversBetween returns the confirmed crossovers of one timeframe whose confirmation
// candle opened in [from, until), ordered by that time and then seq.
func (s *SignalBotStore) CrossoversBetween(ctx context.Context, timeframe string, from, until time.Time) ([]MarketSignal, error) {
	rows, err := s.queries.ListCrossoversBetween(ctx, dbgen.ListCrossoversBetweenParams{
		Timeframe: timeframe,
		FromTime:  pgtype.Timestamptz{Time: from, Valid: true},
		UntilTime: pgtype.Timestamptz{Time: until, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("list %s crossovers between %s and %s: %w", timeframe, from, until, err)
	}
	out := make([]MarketSignal, 0, len(rows))
	for _, r := range rows {
		out = append(out, marketSignalFromRow(r))
	}
	return out, nil
}

// OldestCrossover is the confirmation candle open time of the oldest stored crossover of the
// timeframe; false when none is stored.
func (s *SignalBotStore) OldestCrossover(ctx context.Context, timeframe string) (time.Time, bool, error) {
	t, err := s.queries.OldestCrossoverTime(ctx, timeframe)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("oldest %s crossover: %w", timeframe, err)
	}
	return t.Time, t.Valid, nil
}

// PruneDecisions deletes decisions created before olderThan, in batches, and returns how
// many it removed.
func (s *SignalBotStore) PruneDecisions(ctx context.Context, olderThan time.Time) (int64, error) {
	var total int64
	for {
		n, err := s.queries.DeleteSignalBotDecisionsOlderThan(ctx, dbgen.DeleteSignalBotDecisionsOlderThanParams{
			Cutoff: pgtype.Timestamptz{Time: olderThan, Valid: true}, BatchSize: signalBotPruneBatch,
		})
		if err != nil {
			return total, fmt.Errorf("prune signal bot decisions: %w", err)
		}
		total += n
		if n < signalBotPruneBatch {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// SignalBotClose is a closed bot position. ExitClientOrderID
// is the order that made the last fill, empty for a liquidation; Fees totals every fill.
type SignalBotClose struct {
	ClerkUserID, EventID, Timeframe, Direction, Symbol string
	EntryPrice, ExitPrice, RealizedPnL, Fees           decimal.Decimal
	Leverage                                           int
	CloseReason, ExitClientOrderID                     string
	OpenedAt, ClosedAt                                 time.Time
}

// ClosesToNotify returns up to limit closed bot positions not announced yet, oldest first.
func (s *SignalBotStore) ClosesToNotify(ctx context.Context, limit int) ([]SignalBotClose, error) {
	rows, err := s.queries.ListSignalBotClosesToNotify(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("list signal bot closes to notify: %w", err)
	}
	out := make([]SignalBotClose, 0, len(rows))
	for _, r := range rows {
		out = append(out, closeFromRow(r))
	}
	return out, nil
}

// Trades returns the owner's closed bot positions, newest close first, without reset closes.
func (s *SignalBotStore) Trades(ctx context.Context, owner string) ([]SignalBotClose, error) {
	rows, err := s.queries.ListSignalBotTrades(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("list signal bot trades: %w", err)
	}
	out := make([]SignalBotClose, 0, len(rows))
	for _, r := range rows {
		out = append(out, closeFromRow(dbgen.ListSignalBotClosesToNotifyRow(r)))
	}
	return out, nil
}

func closeFromRow(r dbgen.ListSignalBotClosesToNotifyRow) SignalBotClose {
	c := SignalBotClose{
		ClerkUserID: r.ClerkUserID, EventID: r.EventID, Timeframe: r.Timeframe, Direction: r.Direction,
		Symbol: r.Symbol, EntryPrice: r.EntryPrice, ExitPrice: r.ExitPrice, RealizedPnL: r.RealizedPnl,
		Fees: r.Fees, Leverage: int(r.Leverage), OpenedAt: r.OpenedAt.Time, ClosedAt: r.ClosedAt.Time,
	}
	if r.CloseReason != nil {
		c.CloseReason = *r.CloseReason
	}
	if r.ExitClientOrderID != nil {
		c.ExitClientOrderID = *r.ExitClientOrderID
	}
	return c
}

// MarkCloseNotified records that the close of the owner's decision was announced.
func (s *SignalBotStore) MarkCloseNotified(ctx context.Context, owner, eventID string) error {
	if err := s.queries.MarkSignalBotCloseNotified(ctx, dbgen.MarkSignalBotCloseNotifiedParams{
		ClerkUserID: owner, EventID: eventID,
	}); err != nil {
		return fmt.Errorf("mark signal bot close notified: %w", err)
	}
	return nil
}

func botConfigsFromRows(rows []dbgen.SignalBotConfig) []SignalBotConfig {
	out := make([]SignalBotConfig, 0, len(rows))
	for _, r := range rows {
		out = append(out, botConfigFromRow(r))
	}
	return out
}

func botConfigFromRow(r dbgen.SignalBotConfig) SignalBotConfig {
	return SignalBotConfig{
		ClerkUserID: r.ClerkUserID, Enabled: r.Enabled, Timeframe: r.Timeframe, MarginUSDT: r.MarginUsdt,
		Leverage: int(r.Leverage), MaxPositions: int(r.MaxPositions),
		StopLossPct: r.StopLossPct, TakeProfitPct: r.TakeProfitPct, UpdatedAt: r.UpdatedAt.Time,
		Direction: r.Direction, SymbolScope: r.SymbolScope, OnOpposite: r.OnOpposite,
		EntryBollinger: r.EntryBollinger, MinVolumeRatio: r.MinVolumeRatio, TrailingStop: r.TrailingStop,
	}
}

func botDecisionFromRow(r dbgen.SignalBotDecision) SignalBotDecision {
	d := SignalBotDecision{
		ID: uuidOf(r.ID), ClerkUserID: r.ClerkUserID, EventID: r.EventID, Symbol: r.Symbol,
		Timeframe: r.Timeframe, Direction: r.Direction, Status: r.Status,
		PositionID: optionalUUID(r.PositionID), EntryPrice: r.EntryPrice, StopPrice: r.StopPrice,
		TakeProfitPrice: r.TakeProfitPrice, CreatedAt: r.CreatedAt.Time,
	}
	if r.Reason != nil {
		d.Reason = *r.Reason
	}
	if r.Message != nil {
		d.Message = *r.Message
	}
	return d
}
