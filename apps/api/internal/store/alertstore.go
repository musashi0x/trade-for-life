package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// AlertRetentionBatchSize bounds one sweep DELETE.
//
// The sweep competes with the worker's alert writes for the same table. One unbounded DELETE
// would hold row locks across the whole expired set and write a single enormous WAL record;
// a few thousand rows at a time finishes in milliseconds and leaves gaps for everything
// else.
const AlertRetentionBatchSize = 5_000

// alertRetentionLockKey is the advisory-lock key the sweep takes. The value is arbitrary;
// only its being the same in every API replica matters, which is what stops several of them
// deleting the same rows at once.
const alertRetentionLockKey int64 = 4_820_113

// AlertStore persists raised alerts and serves one account's history and read state.
//
// Same rule as AccountStore: the owner is an argument to every method and goes into a
// statement that filters on it. There is no method that reaches an alert by identifier
// alone, so no handler can be written that reads or marks another account's row.
type AlertStore struct {
	db      *DB
	queries *dbgen.Queries
}

// NewAlertStore builds the adapter.
func NewAlertStore(db *DB) *AlertStore {
	return &AlertStore{db: db, queries: dbgen.New(db.Pool)}
}

// Alert is one persisted alert as the API reads it.
type Alert struct {
	// ID is the server-assigned identifier. It is what lets a client discard an alert it
	// already holds when history and the live stream both carry it.
	ID  string
	Seq int64

	Type           alerts.Type
	Symbol         string
	Timeframe      indicators.Timeframe
	Timeframes     []indicators.Timeframe
	Direction      indicators.TrendDirection
	CandleOpenTime int64
	EmaDistance    float64
	Price          float64
	WithStructure  *bool

	FiredAt          time.Time
	Suppressed       bool
	SuppressedReason string
	// CycleID identifies the scan cycle that raised this alert, so "why did this fire"
	// resolves to that cycle's log lines.
	CycleID string
	// ReadAt is nil until the user reads it.
	ReadAt *time.Time
}

// AlertCursor is a position in the history order.
//
// Both fields, because fired_at alone is not unique: one transaction raising several alerts
// stamps them all with the same NOW(), and a cursor that could not tell them apart would
// re-serve or skip the rest of that group.
type AlertCursor struct {
	FiredAt time.Time
	ID      string
}

// Zero reports whether this is the start of the history rather than a position within it.
func (c AlertCursor) Zero() bool { return c.ID == "" }

// AlertQuery is one page request.
type AlertQuery struct {
	Limit  int
	Cursor AlertCursor
	// IncludeSuppressed serves the rows the user was never shown. Off by default: a
	// suppressed alert was withheld by a cooldown or a mute, and putting it in the default
	// feed later would deliver exactly what those existed to hold back.
	IncludeSuppressed bool
}

// AlertPage is one page of history, newest first.
type AlertPage struct {
	Alerts []Alert
	// HasMore is measured rather than inferred from a full page: the query reads one row
	// past the page and discards it, so a client is never handed a cursor that turns out to
	// address nothing.
	HasMore bool
	// Next is the cursor for the following page, meaningful only when HasMore.
	Next AlertCursor
}

// RecordAlert persists one raised alert, reporting whether it was worth recording.
//
// The ShouldPersist gate is applied here rather than left to the caller. A duplicate or a
// seeded alert did not happen to the user, and the difference between "held back" and "never
// occurred" is not something a call site should be able to get wrong by passing the decision
// it happens to hold.
func (s *AlertStore) RecordAlert(
	ctx context.Context,
	owner string,
	candidate alerts.Candidate,
	decision alerts.Decision,
	cycleID string,
) (Alert, bool, error) {
	if !decision.ShouldPersist() {
		return Alert{}, false, nil
	}

	row, err := s.queries.InsertAlert(ctx, dbgen.InsertAlertParams{
		ClerkUserID:      owner,
		Type:             string(candidate.Type),
		Symbol:           candidate.Symbol,
		Timeframe:        optionalString(string(candidate.Timeframe)),
		Timeframes:       timeframeStrings(candidate.Timeframes),
		Direction:        string(candidate.Direction),
		CandleOpenTime:   candidate.CandleOpenTime,
		EmaDistance:      candidate.EmaDistance,
		Price:            candidate.Price,
		WithStructure:    candidate.WithStructure,
		Suppressed:       !decision.Deliver,
		SuppressedReason: optionalString(decision.Reason),
		CycleID:          optionalString(cycleID),
	})
	if err != nil {
		return Alert{}, false, fmt.Errorf("insert alert: %w", err)
	}
	return alertFromRow(row), true, nil
}

// AlertHistory returns one page of the account's alerts, newest first.
func (s *AlertStore) AlertHistory(
	ctx context.Context, owner string, query AlertQuery,
) (AlertPage, error) {
	if query.Limit <= 0 {
		return AlertPage{Alerts: []Alert{}}, nil
	}

	params := dbgen.ListAlertsParams{
		ClerkUserID:       owner,
		IncludeSuppressed: query.IncludeSuppressed,
		// One past the page, so HasMore is an observation rather than a guess.
		PageSize: int32(query.Limit) + 1,
	}
	if !query.Cursor.Zero() {
		id, err := parseAlertID(query.Cursor.ID)
		if err != nil {
			return AlertPage{}, err
		}
		params.CursorFiredAt = pgtype.Timestamptz{Time: query.Cursor.FiredAt, Valid: true}
		params.CursorID = id
	}

	rows, err := s.queries.ListAlerts(ctx, params)
	if err != nil {
		return AlertPage{}, fmt.Errorf("list alerts: %w", err)
	}

	page := AlertPage{Alerts: make([]Alert, 0, query.Limit)}
	if len(rows) > query.Limit {
		page.HasMore = true
		rows = rows[:query.Limit]
	}
	for _, row := range rows {
		page.Alerts = append(page.Alerts, alertFromRow(row))
	}
	if page.HasMore && len(page.Alerts) > 0 {
		last := page.Alerts[len(page.Alerts)-1]
		page.Next = AlertCursor{FiredAt: last.FiredAt, ID: last.ID}
	}
	return page, nil
}

// UnreadAlertCount returns how many delivered alerts the account has not read.
func (s *AlertStore) UnreadAlertCount(ctx context.Context, owner string) (int, error) {
	count, err := s.queries.CountUnreadAlerts(ctx, owner)
	if err != nil {
		return 0, fmt.Errorf("count unread alerts: %w", err)
	}
	return int(count), nil
}

// MarkAlertRead marks one alert read, reporting false when the account has no such alert.
//
// "Not theirs" and "does not exist" are the same answer on purpose: distinguishing them
// would confirm the existence of another account's alert to anyone willing to guess an
// identifier.
func (s *AlertStore) MarkAlertRead(ctx context.Context, owner, id string) (bool, error) {
	alertID, err := parseAlertID(id)
	if err != nil {
		return false, err
	}

	_, err = s.queries.MarkAlertRead(ctx, dbgen.MarkAlertReadParams{
		ID:          alertID,
		ClerkUserID: owner,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("mark alert read: %w", err)
	}
	return true, nil
}

// MarkAlertsRead marks the named alerts read and returns how many changed.
//
// Identifiers belonging to another account are not rejected, they simply match nothing: the
// statement is scoped by owner, so the count is the honest answer to "how many of mine did
// that change" and reveals nothing about the rest.
func (s *AlertStore) MarkAlertsRead(ctx context.Context, owner string, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	parsed := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		alertID, err := parseAlertID(id)
		if err != nil {
			return 0, err
		}
		parsed = append(parsed, alertID)
	}

	changed, err := s.queries.MarkAlertsRead(ctx, dbgen.MarkAlertsReadParams{
		ClerkUserID: owner,
		Ids:         parsed,
	})
	if err != nil {
		return 0, fmt.Errorf("mark alerts read: %w", err)
	}
	return int(changed), nil
}

// MarkAllAlertsRead clears the account's unread state and returns how many changed.
func (s *AlertStore) MarkAllAlertsRead(ctx context.Context, owner string) (int, error) {
	changed, err := s.queries.MarkAllAlertsRead(ctx, owner)
	if err != nil {
		return 0, fmt.Errorf("mark all alerts read: %w", err)
	}
	return int(changed), nil
}

// PruneAlerts deletes every alert raised before the cutoff and returns how many went.
//
// It runs across all accounts, in bounded batches, under an advisory lock so that the
// several API replicas running this on a ticker do not sweep the same rows at once. A
// replica that loses the lock does nothing this round rather than waiting: the work is
// already being done, and the next tick will find whatever is left.
func (s *AlertStore) PruneAlerts(ctx context.Context, cutoff time.Time) (int, error) {
	deleted := 0
	for {
		batch, held, err := s.pruneBatch(ctx, cutoff)
		if err != nil {
			return deleted, err
		}
		deleted += batch
		if !held || batch < AlertRetentionBatchSize {
			return deleted, nil
		}
	}
}

// pruneBatch deletes one batch, reporting whether this process held the sweep lock.
func (s *AlertStore) pruneBatch(ctx context.Context, cutoff time.Time) (int, bool, error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin alert retention transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	queries := s.queries.WithTx(tx)

	// Transaction-scoped, so a replica that dies mid-sweep releases it rather than leaving
	// retention wedged until someone notices.
	held, err := queries.TryAlertRetentionLock(ctx, alertRetentionLockKey)
	if err != nil {
		return 0, false, fmt.Errorf("take the alert retention lock: %w", err)
	}
	if !held {
		return 0, false, nil
	}

	deleted, err := queries.DeleteAlertsOlderThan(ctx, dbgen.DeleteAlertsOlderThanParams{
		Cutoff:    pgtype.Timestamptz{Time: cutoff, Valid: true},
		BatchSize: AlertRetentionBatchSize,
	})
	if err != nil {
		return 0, false, fmt.Errorf("delete expired alerts: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit alert retention transaction: %w", err)
	}
	return int(deleted), true, nil
}

func alertFromRow(row dbgen.Alert) Alert {
	alert := Alert{
		ID:               alertIDString(row.ID),
		Type:             alerts.Type(row.Type),
		Symbol:           row.Symbol,
		Timeframe:        indicators.Timeframe(derefString(row.Timeframe)),
		Timeframes:       toTimeframes(row.Timeframes),
		Direction:        indicators.TrendDirection(row.Direction),
		CandleOpenTime:   row.CandleOpenTime,
		EmaDistance:      row.EmaDistance,
		Price:            row.Price,
		WithStructure:    row.WithStructure,
		FiredAt:          row.FiredAt.Time,
		Suppressed:       row.Suppressed,
		SuppressedReason: derefString(row.SuppressedReason),
		CycleID:          derefString(row.CycleID),
	}
	if row.Seq != nil {
		alert.Seq = *row.Seq
	}
	if row.ReadAt.Valid {
		readAt := row.ReadAt.Time
		alert.ReadAt = &readAt
	}
	return alert
}

// ErrInvalidAlertID is returned for an identifier that is not a UUID at all. Callers turn it
// into a rejection rather than a lookup, because there is no row it could ever match.
var ErrInvalidAlertID = errors.New("alert id is not a valid identifier")

func parseAlertID(raw string) (pgtype.UUID, error) {
	parsed, err := uuid.Parse(raw)
	if err != nil {
		return pgtype.UUID{}, ErrInvalidAlertID
	}
	return pgtype.UUID{Bytes: parsed, Valid: true}, nil
}

func alertIDString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return uuid.UUID(id.Bytes).String()
}

// optionalString maps an empty string onto the NULL the column expects. The three columns
// that use it — timeframe, suppressed_reason, cycle_id — all carry constraints that an empty
// string would violate, so this is what keeps "not set" from being written as a value.
func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
