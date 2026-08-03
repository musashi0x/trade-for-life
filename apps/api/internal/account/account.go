// Package account holds per-account state: the watchlist and the scanner settings.
//
// The types here mirror `ScannerSettings` and the watchlist in `packages/contracts`, which
// is what keeps the API and the web app agreeing about the shape. Validation lives here
// rather than in the handlers because the scan and alert evaluators read these fields
// individually, and an invalid value must be a write-time rejection rather than something
// that surfaces inside an evaluator hours later.
package account

import (
	"fmt"
	"sort"
	"strings"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// WatchlistMaxSymbols caps a watchlist. It matches the web app's own cap; the server
// enforces it because the client's copy is a courtesy, not a control.
const WatchlistMaxSymbols = 50

// Bounds on the tunable numeric settings. These are the same limits the UI presents, held
// here so a request that bypasses the UI cannot store a value the evaluators cannot use.
const (
	MinEmaPeriods      = 2
	MaxEmaPeriods      = 8
	MaxEmaPeriod       = 1000
	MaxFormationWindow = 100
	MaxAlertCooldownMs = 24 * 60 * 60 * 1000
)

// Settings is everything a user can tune.
type Settings struct {
	EmaPeriods           []int                  `json:"emaPeriods"`
	FormationWindow      int                    `json:"formationWindow"`
	TouchThreshold       float64                `json:"touchThreshold"`
	EnabledTimeframes    []indicators.Timeframe `json:"enabledTimeframes"`
	MinAlignedTimeframes int                    `json:"minAlignedTimeframes"`
	AnchorTimeframe      indicators.Timeframe   `json:"anchorTimeframe"`
	CrossAlertTimeframes []indicators.Timeframe `json:"crossAlertTimeframes"`
	MinQuoteVolume24h    float64                `json:"minQuoteVolume24h"`
	AlertsWatchlistOnly  bool                   `json:"alertsWatchlistOnly"`
	AlertCooldownMs      int                    `json:"alertCooldownMs"`
	Muted                bool                   `json:"muted"`
	NotificationsEnabled bool                   `json:"notificationsEnabled"`
}

// DefaultSettings mirrors the web app's defaults, served to an account that has never saved
// any. They are returned rather than written, so "never saved" stays distinguishable from
// "saved the defaults" — the first-sign-in migration prompt depends on that difference.
func DefaultSettings() Settings {
	return Settings{
		EmaPeriods:      []int{7, 25, 50, 100, 200},
		FormationWindow: 5,
		TouchThreshold:  0.0015,
		EnabledTimeframes: []indicators.Timeframe{
			indicators.TF5m, indicators.TF15m, indicators.TF1h, indicators.TF4h, indicators.TF1d,
		},
		MinAlignedTimeframes: 2,
		AnchorTimeframe:      indicators.TF1h,
		CrossAlertTimeframes: []indicators.Timeframe{
			indicators.TF1h, indicators.TF4h, indicators.TF1d,
		},
		MinQuoteVolume24h:    100_000,
		AlertsWatchlistOnly:  false,
		AlertCooldownMs:      60_000,
		Muted:                false,
		NotificationsEnabled: false,
	}
}

// ValidationError names the field that was rejected, so the API can return it in the error
// envelope's details rather than making a client guess.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

func invalid(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}

// Validate reports the first problem with the settings.
//
// The rules are the ones the indicator code assumes rather than a general sense of
// reasonableness: a ribbon needs at least two strictly ascending periods to have a trigger
// and a signal line, and an anchor outside the enabled set would make confirmation
// unreachable rather than strict.
func (s Settings) Validate() error {
	switch {
	case len(s.EmaPeriods) < MinEmaPeriods:
		return invalid("emaPeriods", "at least two periods are required")
	case len(s.EmaPeriods) > MaxEmaPeriods:
		return invalid("emaPeriods", fmt.Sprintf("at most %d periods", MaxEmaPeriods))
	}
	for i, period := range s.EmaPeriods {
		if period < 1 || period > MaxEmaPeriod {
			return invalid("emaPeriods", fmt.Sprintf("period %d is out of range", period))
		}
		if i > 0 && period <= s.EmaPeriods[i-1] {
			return invalid("emaPeriods", "periods must be strictly ascending")
		}
	}

	if s.FormationWindow < 1 || s.FormationWindow > MaxFormationWindow {
		return invalid("formationWindow",
			fmt.Sprintf("must be between 1 and %d", MaxFormationWindow))
	}
	if s.TouchThreshold < 0 || s.TouchThreshold > 1 {
		return invalid("touchThreshold", "must be between 0 and 1")
	}
	if s.MinQuoteVolume24h < 0 {
		return invalid("minQuoteVolume24h", "must not be negative")
	}
	if s.AlertCooldownMs < 0 || s.AlertCooldownMs > MaxAlertCooldownMs {
		return invalid("alertCooldownMs",
			fmt.Sprintf("must be between 0 and %d", MaxAlertCooldownMs))
	}

	if len(s.EnabledTimeframes) == 0 {
		return invalid("enabledTimeframes", "at least one timeframe is required")
	}
	if err := validTimeframes("enabledTimeframes", s.EnabledTimeframes); err != nil {
		return err
	}
	if err := validTimeframes("crossAlertTimeframes", s.CrossAlertTimeframes); err != nil {
		return err
	}

	if !indicators.IsTimeframe(string(s.AnchorTimeframe)) {
		return invalid("anchorTimeframe", "unsupported timeframe")
	}
	if !containsTimeframe(s.EnabledTimeframes, s.AnchorTimeframe) {
		// An anchor outside the enabled set can never be satisfied, so confirmation would
		// silently never fire rather than merely being strict.
		return invalid("anchorTimeframe", "must be one of the enabled timeframes")
	}

	if s.MinAlignedTimeframes < 1 {
		return invalid("minAlignedTimeframes", "must be at least 1")
	}
	if s.MinAlignedTimeframes > len(s.EnabledTimeframes) {
		return invalid("minAlignedTimeframes",
			"cannot exceed the number of enabled timeframes")
	}

	return nil
}

func validTimeframes(field string, values []indicators.Timeframe) error {
	seen := make(map[indicators.Timeframe]struct{}, len(values))
	for _, value := range values {
		if !indicators.IsTimeframe(string(value)) {
			return invalid(field, fmt.Sprintf("unsupported timeframe %q", value))
		}
		if _, duplicate := seen[value]; duplicate {
			return invalid(field, fmt.Sprintf("duplicate timeframe %q", value))
		}
		seen[value] = struct{}{}
	}
	return nil
}

func containsTimeframe(values []indicators.Timeframe, want indicators.Timeframe) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// NormalizeSymbol puts a watchlist symbol into the form the universe stores.
//
// Binance symbols are uppercase, and a watchlist entry that differs only in case would
// never match a scan result — the row would sit in the list receiving nothing.
func NormalizeSymbol(raw string) string {
	return strings.ToUpper(strings.TrimSpace(raw))
}

// NormalizeWatchlist deduplicates and sorts a watchlist, rejecting one that is too large.
func NormalizeWatchlist(symbols []string) ([]string, error) {
	seen := make(map[string]struct{}, len(symbols))
	out := make([]string, 0, len(symbols))

	for _, raw := range symbols {
		symbol := NormalizeSymbol(raw)
		if symbol == "" {
			continue
		}
		if _, duplicate := seen[symbol]; duplicate {
			continue
		}
		seen[symbol] = struct{}{}
		out = append(out, symbol)
	}

	if len(out) > WatchlistMaxSymbols {
		return nil, invalid("symbols",
			fmt.Sprintf("a watchlist holds at most %d symbols", WatchlistMaxSymbols))
	}

	sort.Strings(out)
	return out, nil
}
