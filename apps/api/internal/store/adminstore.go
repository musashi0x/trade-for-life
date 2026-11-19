package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// AdminStore holds the admin audit log and the per-user summaries the admin user list joins
// onto Clerk's users.
type AdminStore struct {
	queries *dbgen.Queries
}

// NewAdminStore builds the adapter.
func NewAdminStore(db *DB) *AdminStore {
	return &AdminStore{queries: dbgen.New(db.Pool)}
}

// AdminAuditEntry is one admin write request. Request is the JSON body, nil when there was
// none.
type AdminAuditEntry struct {
	ID        int64
	Actor     string
	Target    string
	Action    string
	Method    string
	Path      string
	Request   json.RawMessage
	CreatedAt time.Time
}

// AdminUserSummary is what Postgres holds for one user, for the admin list.
type AdminUserSummary struct {
	ClerkUserID          string
	WatchlistCount       int
	HasPaperAccount      bool
	FuturesBalance       decimal.NullDecimal
	OpenFuturesPositions int
	BotEnabled           bool
	BotTimeframe         string
	TelegramLinked       bool
}

// RecordAudit inserts one audit row and returns its id. A request that is not valid JSON is
// stored as a JSON string, so the row is never lost to the column type.
func (s *AdminStore) RecordAudit(ctx context.Context, e AdminAuditEntry) (int64, error) {
	var body []byte
	if len(e.Request) > 0 {
		if json.Valid(e.Request) {
			body = e.Request
		} else {
			quoted, err := json.Marshal(string(e.Request))
			if err != nil {
				return 0, fmt.Errorf("encode audit request: %w", err)
			}
			body = quoted
		}
	}
	id, err := s.queries.InsertAdminAudit(ctx, dbgen.InsertAdminAuditParams{
		Actor: e.Actor, Target: e.Target, Action: e.Action, Method: e.Method, Path: e.Path, Request: body,
	})
	if err != nil {
		return 0, fmt.Errorf("insert admin audit: %w", err)
	}
	return id, nil
}

// ListAudit pages the log newest first. An empty target lists every target; before 0
// starts from the newest row.
func (s *AdminStore) ListAudit(ctx context.Context, target string, before int64, limit int) ([]AdminAuditEntry, error) {
	rows, err := s.queries.ListAdminAudit(ctx, dbgen.ListAdminAuditParams{
		Target: target, Before: before, RowLimit: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list admin audit: %w", err)
	}
	out := make([]AdminAuditEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, AdminAuditEntry{
			ID: r.ID, Actor: r.Actor, Target: r.Target, Action: r.Action, Method: r.Method, Path: r.Path,
			Request: r.Request, CreatedAt: r.CreatedAt.Time,
		})
	}
	return out, nil
}

// UserSummaries returns what is stored for each of ids, keyed by id. Ids with no
// user_settings row are absent from the map.
func (s *AdminStore) UserSummaries(ctx context.Context, ids []string) (map[string]AdminUserSummary, error) {
	out := make(map[string]AdminUserSummary, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.queries.AdminUserSummaries(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("admin user summaries: %w", err)
	}
	for _, r := range rows {
		sum := AdminUserSummary{
			ClerkUserID: r.ClerkUserID, WatchlistCount: int(r.WatchlistCount), HasPaperAccount: r.HasPaperAccount,
			FuturesBalance: r.FuturesBalance, OpenFuturesPositions: int(r.OpenFuturesPositions),
			BotEnabled: r.BotEnabled, TelegramLinked: r.TelegramLinked,
		}
		if r.BotTimeframe != nil {
			sum.BotTimeframe = *r.BotTimeframe
		}
		out[r.ClerkUserID] = sum
	}
	return out, nil
}

// DisableSignalBot turns the owner's bot off and reports whether it was on. An owner with
// no config row is a no-op.
func (s *AdminStore) DisableSignalBot(ctx context.Context, owner string) (bool, error) {
	n, err := s.queries.DisableSignalBot(ctx, owner)
	if err != nil {
		return false, fmt.Errorf("disable signal bot: %w", err)
	}
	return n > 0, nil
}

// PaperPresence reports whether the owner has a spot paper account and a futures wallet.
func (s *AdminStore) PaperPresence(ctx context.Context, owner string) (spot, futures bool, err error) {
	row, err := s.queries.AdminPaperPresence(ctx, owner)
	if err != nil {
		return false, false, fmt.Errorf("admin paper presence: %w", err)
	}
	return row.HasSpot, row.HasFutures, nil
}
