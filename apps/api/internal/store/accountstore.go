package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// AccountStore is the per-account read and write surface.
//
// Every method takes the owner as its first argument and passes it into a statement that
// filters on it. There is deliberately no "get by id" that omits the owner: the scoping is
// not something a handler can forget to apply.
type AccountStore struct {
	db      *DB
	queries *dbgen.Queries
}

// NewAccountStore builds the adapter.
func NewAccountStore(db *DB) *AccountStore {
	return &AccountStore{db: db, queries: dbgen.New(db.Pool)}
}

// Watchlist returns the account's watched symbols, sorted.
func (s *AccountStore) Watchlist(ctx context.Context, owner string) ([]string, error) {
	rows, err := s.queries.ListWatchlist(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("list watchlist: %w", err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Symbol)
	}
	return out, nil
}

// WatchlistWithDirection returns the account's watched symbols with the
// per-symbol Telegram direction preference. Used by the handler that
// serves GET /v1/watchlist to the web app's settings page.
func (s *AccountStore) WatchlistWithDirection(ctx context.Context, owner string) ([]dbgen.ListWatchlistRow, error) {
	return s.queries.ListWatchlist(ctx, owner)
}

// AddWatchlistSymbol adds a symbol, reporting whether the account is already at its cap.
//
// The count and the insert run in one transaction: checking outside it lets two concurrent
// adds both observe room and both insert, which is how a hard cap turns into a soft one.
func (s *AccountStore) AddWatchlistSymbol(
	ctx context.Context, owner, symbol string, max int,
) (added bool, atCap bool, err error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return false, false, fmt.Errorf("begin watchlist transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	queries := s.queries.WithTx(tx)

	count, err := queries.CountWatchlistSymbols(ctx, owner)
	if err != nil {
		return false, false, fmt.Errorf("count watchlist: %w", err)
	}
	// The cap is on distinct symbols, so an add that is a no-op cannot push an account over
	// it — re-adding something already watched must not fail at the boundary.
	if int(count) >= max {
		existing, err := queries.ListWatchlist(ctx, owner)
		if err != nil {
			return false, false, fmt.Errorf("list watchlist: %w", err)
		}
		existingSymbols := make([]string, 0, len(existing))
		for _, r := range existing {
			existingSymbols = append(existingSymbols, r.Symbol)
		}
		if !contains(existingSymbols, symbol) {
			return false, true, nil
		}
	}

	if err := queries.AddWatchlistSymbol(ctx, dbgen.AddWatchlistSymbolParams{
		ClerkUserID: owner,
		Symbol:      symbol,
	}); err != nil {
		return false, false, fmt.Errorf("add watchlist symbol: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, false, fmt.Errorf("commit watchlist transaction: %w", err)
	}
	return true, false, nil
}

// RemoveWatchlistSymbol drops a symbol from the account's watchlist.
func (s *AccountStore) RemoveWatchlistSymbol(ctx context.Context, owner, symbol string) error {
	if err := s.queries.RemoveWatchlistSymbol(ctx, dbgen.RemoveWatchlistSymbolParams{
		ClerkUserID: owner,
		Symbol:      symbol,
	}); err != nil {
		return fmt.Errorf("remove watchlist symbol: %w", err)
	}
	return nil
}

// ReplaceWatchlist sets the account's watchlist to exactly the given symbols.
//
// One transaction, so a reader never sees the intermediate empty state — which during the
// first-sign-in migration would look like the upload having wiped the account.
func (s *AccountStore) ReplaceWatchlist(ctx context.Context, owner string, symbols []string) error {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin watchlist transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	queries := s.queries.WithTx(tx)

	existing, err := queries.ListWatchlist(ctx, owner)
	if err != nil {
		return fmt.Errorf("list watchlist: %w", err)
	}
	existingSymbols := make([]string, 0, len(existing))
	for _, r := range existing {
		existingSymbols = append(existingSymbols, r.Symbol)
	}

	desired := make(map[string]struct{}, len(symbols))
	for _, symbol := range symbols {
		desired[symbol] = struct{}{}
	}

	for _, symbol := range existingSymbols {
		if _, keep := desired[symbol]; keep {
			continue
		}
		if err := queries.RemoveWatchlistSymbol(ctx, dbgen.RemoveWatchlistSymbolParams{
			ClerkUserID: owner, Symbol: symbol,
		}); err != nil {
			return fmt.Errorf("remove watchlist symbol: %w", err)
		}
	}

	for symbol := range desired {
		if err := queries.AddWatchlistSymbol(ctx, dbgen.AddWatchlistSymbolParams{
			ClerkUserID: owner, Symbol: symbol,
		}); err != nil {
			return fmt.Errorf("add watchlist symbol: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit watchlist transaction: %w", err)
	}
	return nil
}

// Settings returns the account's saved settings, and false when it has never saved any.
//
// "Never saved" is distinct from "saved the defaults": the first-sign-in migration prompt
// depends on telling them apart, and returning defaults here would erase the difference.
func (s *AccountStore) Settings(ctx context.Context, owner string) (account.Settings, bool, error) {
	row, err := s.queries.GetUserSettings(ctx, owner)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return account.Settings{}, false, nil
		}
		return account.Settings{}, false, fmt.Errorf("get user settings: %w", err)
	}
	return settingsFromRow(row), true, nil
}

// EnsureUserSettings makes sure a user_settings row exists for the owner.
//
// The user_settings table is the FK target for telegram_link,
// telegram_opt_out, and telegram_watchlist_direction, so any write to
// those tables needs a settings row to exist first. A signed-in user
// who has never visited the settings page would otherwise be unable to
// link a Telegram account, which is the entry point to the Telegram
// delivery channel.
//
// The function is idempotent: it checks for an existing row first, and
// only inserts when none is found. The default values mirror the test
// seed in apps/api/internal/store/telegramstore_integration_test.go
// and the package's account.DefaultSettings().
//
// This is the lazy-seed path: the alternative is a Clerk webhook that
// listens for user.created and inserts the row eagerly. The webhook
// path is the right answer at scale (avoids a race between two
// concurrent first-time writes) but adds a public endpoint plus
// signature verification; for the MVP the lazy seed is the right
// trade-off.
func (s *AccountStore) EnsureUserSettings(ctx context.Context, owner string) error {
	exists, err := s.queries.HasUserSettings(ctx, owner)
	if err != nil {
		return fmt.Errorf("check user settings: %w", err)
	}
	if exists {
		return nil
	}
	defaults := account.DefaultSettings()
	_, err = s.queries.UpsertUserSettings(ctx, dbgen.UpsertUserSettingsParams{
		ClerkUserID:          owner,
		EmaPeriods:           int32Slice(defaults.EmaPeriods),
		FormationWindow:      int32(defaults.FormationWindow),
		TouchThreshold:       defaults.TouchThreshold,
		EnabledTimeframes:    timeframeStrings(defaults.EnabledTimeframes),
		MinAlignedTimeframes: int32(defaults.MinAlignedTimeframes),
		AnchorTimeframe:      string(defaults.AnchorTimeframe),
		CrossAlertTimeframes: timeframeStrings(defaults.CrossAlertTimeframes),
		MinQuoteVolume24h:    defaults.MinQuoteVolume24h,
		AlertsWatchlistOnly:  defaults.AlertsWatchlistOnly,
		AlertCooldownMs:      int32(defaults.AlertCooldownMs),
		Muted:                defaults.Muted,
		NotificationsEnabled: defaults.NotificationsEnabled,
	})
	if err != nil {
		return fmt.Errorf("seed user settings: %w", err)
	}
	return nil
}

// SaveSettings writes the account's settings and returns what was stored.
func (s *AccountStore) SaveSettings(
	ctx context.Context, owner string, settings account.Settings,
) (account.Settings, error) {
	row, err := s.queries.UpsertUserSettings(ctx, dbgen.UpsertUserSettingsParams{
		ClerkUserID:          owner,
		EmaPeriods:           int32Slice(settings.EmaPeriods),
		FormationWindow:      int32(settings.FormationWindow),
		TouchThreshold:       settings.TouchThreshold,
		EnabledTimeframes:    timeframeStrings(settings.EnabledTimeframes),
		MinAlignedTimeframes: int32(settings.MinAlignedTimeframes),
		AnchorTimeframe:      string(settings.AnchorTimeframe),
		CrossAlertTimeframes: timeframeStrings(settings.CrossAlertTimeframes),
		MinQuoteVolume24h:    settings.MinQuoteVolume24h,
		AlertsWatchlistOnly:  settings.AlertsWatchlistOnly,
		AlertCooldownMs:      int32(settings.AlertCooldownMs),
		Muted:                settings.Muted,
		NotificationsEnabled: settings.NotificationsEnabled,
	})
	if err != nil {
		return account.Settings{}, fmt.Errorf("upsert user settings: %w", err)
	}
	return settingsFromRow(row), nil
}

func settingsFromRow(row dbgen.UserSetting) account.Settings {
	return account.Settings{
		EmaPeriods:           intSlice(row.EmaPeriods),
		FormationWindow:      int(row.FormationWindow),
		TouchThreshold:       row.TouchThreshold,
		EnabledTimeframes:    toTimeframes(row.EnabledTimeframes),
		MinAlignedTimeframes: int(row.MinAlignedTimeframes),
		AnchorTimeframe:      indicators.Timeframe(row.AnchorTimeframe),
		CrossAlertTimeframes: toTimeframes(row.CrossAlertTimeframes),
		MinQuoteVolume24h:    row.MinQuoteVolume24h,
		AlertsWatchlistOnly:  row.AlertsWatchlistOnly,
		AlertCooldownMs:      int(row.AlertCooldownMs),
		Muted:                row.Muted,
		NotificationsEnabled: row.NotificationsEnabled,
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func int32Slice(values []int) []int32 {
	out := make([]int32, len(values))
	for i, value := range values {
		out[i] = int32(value)
	}
	return out
}

func intSlice(values []int32) []int {
	out := make([]int, len(values))
	for i, value := range values {
		out[i] = int(value)
	}
	return out
}

func timeframeStrings(values []indicators.Timeframe) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = string(value)
	}
	return out
}
