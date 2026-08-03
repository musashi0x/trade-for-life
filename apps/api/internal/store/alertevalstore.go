package store

import (
	"context"
	"fmt"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanloop"
)

// AlertEvalStore reads the per-account configuration alert evaluation needs.
//
// Separate from AccountStore because the access shape is the opposite one: that answers "this
// account's row" for a request that already knows the owner, this sweeps every account at
// once. Reading them one owner at a time would put a query per account inside the scan loop.
type AlertEvalStore struct {
	db *DB
}

// NewAlertEvalStore builds the adapter.
func NewAlertEvalStore(db *DB) *AlertEvalStore {
	return &AlertEvalStore{db: db}
}

// AlertAccounts returns every account the worker raises alerts for.
//
// An account qualifies on either a settings row or a watchlist entry: a watchlist with no
// saved settings is a signed-in user who never opened the settings panel, and dropping it
// would silence exactly the symbols they picked out by hand.
func (s *AlertEvalStore) AlertAccounts(ctx context.Context) ([]scanloop.AlertAccount, error) {
	settings, order, err := s.allSettings(ctx)
	if err != nil {
		return nil, err
	}

	watchlists, watchOrder, err := s.allWatchlists(ctx)
	if err != nil {
		return nil, err
	}

	for _, owner := range watchOrder {
		if _, known := settings[owner]; !known {
			// "Never saved" is served the same defaults the API serves it, so what an account
			// is alerted on matches what its screener shows.
			settings[owner] = account.DefaultSettings()
			order = append(order, owner)
		}
	}

	out := make([]scanloop.AlertAccount, 0, len(order))
	for _, owner := range order {
		out = append(out, scanloop.AlertAccount{
			Owner:     owner,
			Settings:  settings[owner],
			Watchlist: watchlists[owner],
		})
	}
	return out, nil
}

// allSettings reads every saved settings row, returning the accounts in a stable order.
func (s *AlertEvalStore) allSettings(
	ctx context.Context,
) (map[string]account.Settings, []string, error) {
	const query = `
		SELECT clerk_user_id, ema_periods, formation_window, touch_threshold,
		       enabled_timeframes, min_aligned_timeframes, anchor_timeframe,
		       cross_alert_timeframes, min_quote_volume_24h, alerts_watchlist_only,
		       alert_cooldown_ms, muted, notifications_enabled
		FROM user_settings
		ORDER BY clerk_user_id`

	rows, err := s.db.Pool.Query(ctx, query)
	if err != nil {
		return nil, nil, fmt.Errorf("list user settings: %w", err)
	}
	defer rows.Close()

	settings := map[string]account.Settings{}
	var order []string

	for rows.Next() {
		var (
			owner                string
			emaPeriods           []int32
			formationWindow      int32
			enabledTimeframes    []string
			minAlignedTimeframes int32
			anchorTimeframe      string
			crossAlertTimeframes []string
			parsed               account.Settings
		)

		if err := rows.Scan(
			&owner, &emaPeriods, &formationWindow, &parsed.TouchThreshold,
			&enabledTimeframes, &minAlignedTimeframes, &anchorTimeframe,
			&crossAlertTimeframes, &parsed.MinQuoteVolume24h, &parsed.AlertsWatchlistOnly,
			&parsed.AlertCooldownMs, &parsed.Muted, &parsed.NotificationsEnabled,
		); err != nil {
			return nil, nil, fmt.Errorf("scan user settings: %w", err)
		}

		parsed.EmaPeriods = intSlice(emaPeriods)
		parsed.FormationWindow = int(formationWindow)
		parsed.EnabledTimeframes = toTimeframes(enabledTimeframes)
		parsed.MinAlignedTimeframes = int(minAlignedTimeframes)
		parsed.AnchorTimeframe = indicators.Timeframe(anchorTimeframe)
		parsed.CrossAlertTimeframes = toTimeframes(crossAlertTimeframes)

		settings[owner] = parsed
		order = append(order, owner)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read user settings: %w", err)
	}

	return settings, order, nil
}

// allWatchlists reads every account's watched symbols in one pass.
func (s *AlertEvalStore) allWatchlists(
	ctx context.Context,
) (map[string][]string, []string, error) {
	const query = `SELECT clerk_user_id, symbol FROM watchlists ORDER BY clerk_user_id, symbol`

	rows, err := s.db.Pool.Query(ctx, query)
	if err != nil {
		return nil, nil, fmt.Errorf("list watchlists: %w", err)
	}
	defer rows.Close()

	watchlists := map[string][]string{}
	var order []string

	for rows.Next() {
		var owner, symbol string
		if err := rows.Scan(&owner, &symbol); err != nil {
			return nil, nil, fmt.Errorf("scan watchlist: %w", err)
		}
		if _, seen := watchlists[owner]; !seen {
			order = append(order, owner)
		}
		watchlists[owner] = append(watchlists[owner], symbol)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read watchlists: %w", err)
	}

	return watchlists, order, nil
}
