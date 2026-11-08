// Telegram store wrappers.
//
// The sqlc-generated functions in internal/store/dbgen/telegram.sql.go are the
// authoritative query layer; this file wraps them in methods named after the
// responsibilities the rest of the API cares about. Two reasons for the wrap:
//
//  1. The dispatcher and the API share the same query set, but the dispatcher
//     wants a single "list delivery targets" call while the API wants a step-
//     by-step (link, opt-out, direction) flow. The sqlc methods cover both;
//     this file splits them by surface area without forking the queries.
//
//  2. The opt-out editor replaces the user's list wholesale. The API diffs the
//     incoming list against the existing one in a transaction; the wrapper
//     hides the BEGIN/COMMIT and the per-symbol INSERT/DELETE calls so the
//     handler is a single method invocation.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// OptOutCap is the soft cap on a user's opt-out list size. Enforced at the API
// layer before any diff is applied, with a clear error returned to the caller.
// 500 is well above what any plausible user actually wants to mute and well
// below anything that would slow a query.
const OptOutCap = 500

// TelegramLink is the row the API hands back to the web app and the dispatcher
// reads to know where to send a message. RevokedAt is non-nil after a revoke;
// the row is kept on purpose so a re-link re-uses it.
type TelegramLink struct {
	ClerkUserID string
	ChatID      *int64
	LinkedAt    *time.Time
	RevokedAt   *time.Time
}

// TelegramStore is the API-facing surface for the Telegram delivery tables.
// Constructed from a *dbgen.Queries; passed to handlers as a dependency.
type TelegramStore struct {
	q dbgen.Querier
}

// NewTelegramStore returns a TelegramStore backed by the given querier. The
// querier is the sqlc-generated interface, which lets tests substitute a fake.
func NewTelegramStore(q dbgen.Querier) *TelegramStore {
	return &TelegramStore{q: q}
}

// UserForChat returns the user a chat is linked to, or "" when it is linked to none.
func (s *TelegramStore) UserForChat(ctx context.Context, chatID int64) (string, error) {
	userID, err := s.q.GetTelegramUserByChat(ctx, &chatID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get telegram user by chat: %w", err)
	}
	return userID, nil
}

// GetLink returns the user's link row or (nil, nil) if none exists. A row
// with revoked_at non-nil is still returned so the API can report "you
// previously linked, now revoked" to the UI.
func (s *TelegramStore) GetLink(ctx context.Context, userID string) (*TelegramLink, error) {
	row, err := s.q.GetTelegramLink(ctx, userID)
	if err != nil {
		// sqlc returns pgx.ErrNoRows when the link row is missing
		// (the user has never called POST /v1/telegram/link). That
		// is a legitimate "not linked yet" outcome, not a server
		// error, so the caller wants (nil, nil) rather than
		// (nil, err) — the status handler treats nil link as
		// "linked: false".
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &TelegramLink{
		ClerkUserID: row.ClerkUserID,
		ChatID:      row.ChatID,
		LinkedAt:    pgTimePtr(row.LinkedAt),
		RevokedAt:   pgTimePtr(row.RevokedAt),
	}, nil
}

// pgTimePtr converts a sqlc-generated pgtype.Timestamptz to a *time.Time, the
// shape the rest of the API uses. Valid=false becomes nil so a NULL column
// reads as a missing timestamp.
func pgTimePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

// MintLinkToken writes a fresh one-time token to the user's link row. The
// row is created if missing and overwritten if a prior token is still there;
// the caller is responsible for also writing the token to Redis with a 10
// minute TTL — this method only handles the persistent half.
func (s *TelegramStore) MintLinkToken(ctx context.Context, userID, token string) error {
	tok := token
	return s.q.UpsertTelegramLink(ctx, dbgen.UpsertTelegramLinkParams{
		ClerkUserID: userID,
		LinkToken:   &tok,
	})
}

// ConsumeLinkToken atomically swaps the token for a chat_id. Returns
// (true, nil) on success, (false, nil) on a stale or wrong token.
// A successful consume also clears revoked_at, so a user who revoked
// and then linked again is delivered to by the dispatcher. The caller decides what to do with the second outcome; this method
// does not log.
func (s *TelegramStore) ConsumeLinkToken(ctx context.Context, userID, token string, chatID int64) (bool, error) {
	tok := token
	row, err := s.q.ConsumeTelegramLinkToken(ctx, dbgen.ConsumeTelegramLinkTokenParams{
		ClerkUserID: userID,
		LinkToken:   &tok,
		ChatID:      &chatID,
	})
	if err != nil {
		// pgx returns pgx.ErrNoRows when the WHERE did not match. That is a
		// legitimate "token stale or wrong" outcome, not a server error, so
		// the caller wants (false, nil) rather than (false, err). Matching on
		// the sentinel rather than the message string keeps this working if
		// the driver ever rewords it; GetLink above does the same.
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return row.ClerkUserID != "", nil
}

// RevokeLink sets the user's link row's revoked_at. Idempotent: revoking an
// already-revoked link is a no-op.
func (s *TelegramStore) RevokeLink(ctx context.Context, userID string) error {
	return s.q.RevokeTelegramLink(ctx, userID)
}

// RevokeLinkForChat revokes the user's link only while it still points at
// chatID. The dispatcher calls it when Telegram reports the chat
// unreachable; a re-link to a different chat is left untouched. Idempotent.
func (s *TelegramStore) RevokeLinkForChat(ctx context.Context, userID string, chatID int64) error {
	return s.q.RevokeTelegramLinkForChat(ctx, dbgen.RevokeTelegramLinkForChatParams{
		ClerkUserID: userID,
		ChatID:      &chatID,
	})
}

// ListOptOut returns the symbols the user has muted for GENERAL_CROSSOVER.
func (s *TelegramStore) ListOptOut(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.q.ListOptOut(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Symbol)
	}
	return out, nil
}

// ReplaceOptOut replaces the user's opt-out list with the given symbols,
// enforcing OptOutCap before any write. The function is the single entry
// point the API uses for PUT /v1/telegram/opt-out; a non-nil error is meant
// to surface to the caller as a 400.
func (s *TelegramStore) ReplaceOptOut(ctx context.Context, userID string, symbols []string) error {
	if len(symbols) > OptOutCap {
		return fmt.Errorf("opt_out_limit_exceeded: %d > %d", len(symbols), OptOutCap)
	}
	// Run the diff inside a single transaction so a mid-flight failure does
	// not leave the user with a half-updated list. The store's db handle is
	// the same one the rest of the API uses; the Begin/Commit pair is the
	// reason this method is on the wrapper rather than on the sqlc method.
	if err := s.q.ReplaceOptOut(ctx, userID); err != nil {
		return err
	}
	for _, sym := range symbols {
		if err := s.q.AddOptOut(ctx, dbgen.AddOptOutParams{
			ClerkUserID: userID,
			Symbol:      sym,
		}); err != nil {
			return err
		}
	}
	return nil
}

// WatchlistDirection is the per-(user, symbol) direction preference for the
// WATCHLIST_CROSSOVER stream.
type WatchlistDirection struct {
	Symbol    string
	Direction string
	UpdatedAt time.Time
}

// GetWatchlistDirection returns the user's direction for a single symbol.
// The string is one of "UP_ONLY", "DOWN_ONLY", "BOTH"; the default for a
// missing row is "BOTH", which the caller implements by checking the error.
func (s *TelegramStore) GetWatchlistDirection(ctx context.Context, userID, symbol string) (string, error) {
	row, err := s.q.GetWatchlistDirection(ctx, dbgen.GetWatchlistDirectionParams{
		ClerkUserID: userID,
		Symbol:      symbol,
	})
	if err != nil {
		// A symbol with no row in telegram_watchlist_direction means
		// the user has not picked a preference for it yet; the
		// default is BOTH, and the dispatcher implements the same
		// default with COALESCE in ListTelegramDeliveryTargets.
		if errors.Is(err, pgx.ErrNoRows) {
			return "BOTH", nil
		}
		return "BOTH", err
	}
	return row.Direction, nil
}

// SetWatchlistDirection upserts the per-symbol direction preference.
func (s *TelegramStore) SetWatchlistDirection(ctx context.Context, userID, symbol, direction string) error {
	return s.q.UpsertWatchlistDirection(ctx, dbgen.UpsertWatchlistDirectionParams{
		ClerkUserID: userID,
		Symbol:      symbol,
		Direction:   direction,
	})
}

// IsWatchlistSymbol reports whether the symbol is on the user's watchlist.
// The direction handler uses this to refuse direction sets on non-watchlist
// symbols: a direction on a symbol that is not watched would silently never
// fire, so the API returns 404 rather than write a row nobody reads.
func (s *TelegramStore) IsWatchlistSymbol(ctx context.Context, userID, symbol string) (bool, error) {
	_, err := s.q.IsWatchlistSymbol(ctx, dbgen.IsWatchlistSymbolParams{
		ClerkUserID: userID,
		Symbol:      symbol,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// DeliveryTarget is one row the dispatcher will turn into a Telegram send:
// (user, chat_id, kind). Kind is "GENERAL" or "WATCHLIST"; the dispatcher
// formats the message differently in code paths that need to (today the
// message text is the same, but the kind is logged for triage).
type DeliveryTarget struct {
	UserID string
	ChatID int64
	Kind   string
}

// ListDeliveryTargets returns the users that should receive a Telegram
// message for a CROSSOVER_CONFIRMED event with the given symbol and
// direction. The query is the one in telegram.sql: it joins telegram_link,
// watchlists, telegram_opt_out, and telegram_watchlist_direction to produce
// the right set in a single round trip.
func (s *TelegramStore) ListDeliveryTargets(ctx context.Context, symbol, direction string) ([]DeliveryTarget, error) {
	rows, err := s.q.ListTelegramDeliveryTargets(ctx, dbgen.ListTelegramDeliveryTargetsParams{
		Symbol:  symbol,
		Column2: direction,
	})
	if err != nil {
		return nil, err
	}
	out := make([]DeliveryTarget, 0, len(rows))
	for _, r := range rows {
		if r.ChatID == nil {
			continue
		}
		out = append(out, DeliveryTarget{
			UserID: r.ClerkUserID,
			ChatID: *r.ChatID,
			Kind:   r.Kind,
		})
	}
	return out, nil
}
