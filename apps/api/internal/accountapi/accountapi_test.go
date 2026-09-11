package accountapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/accountapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/auth/authtest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

const (
	callerID = "user_caller"
	otherID  = "user_other"
)

// fakeStore keeps per-owner state, so a test can prove that a request scoped to one account
// cannot observe or change another's.
type fakeStore struct {
	watchlists map[string][]string
	settings   map[string]account.Settings
	direction  map[string]string
	// createdAt is when each (owner|symbol) row was added, defaulting to fixedCreatedAt.
	// The retention window is measured from it, so the expiry assertions need it fixed.
	createdAt map[string]time.Time
}

// fixedCreatedAt is the default age of a fake watchlist row.
var fixedCreatedAt = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func newFakeStore() *fakeStore {
	return &fakeStore{
		watchlists: map[string][]string{},
		settings:   map[string]account.Settings{},
		direction:  map[string]string{},
		createdAt:  map[string]time.Time{},
	}
}

func (s *fakeStore) Watchlist(_ context.Context, owner string) ([]string, error) {
	return append([]string(nil), s.watchlists[owner]...), nil
}

func (s *fakeStore) WatchlistWithDirection(_ context.Context, owner string) ([]dbgen.ListWatchlistRow, error) {
	syms := s.watchlists[owner]
	rows := make([]dbgen.ListWatchlistRow, 0, len(syms))
	for _, sym := range syms {
		dir := s.direction[owner+"|"+sym]
		if dir == "" {
			dir = "BOTH"
		}
		created, ok := s.createdAt[owner+"|"+sym]
		if !ok {
			created = fixedCreatedAt
		}
		rows = append(rows, dbgen.ListWatchlistRow{
			Symbol:            sym,
			TelegramDirection: dir,
			CreatedAt:         pgtype.Timestamptz{Time: created, Valid: true},
		})
	}
	return rows, nil
}

func (s *fakeStore) AddWatchlistSymbol(
	_ context.Context, owner, symbol string, max int,
) (bool, bool, error) {
	current := s.watchlists[owner]
	for _, existing := range current {
		if existing == symbol {
			return true, false, nil
		}
	}
	if len(current) >= max {
		return false, true, nil
	}
	s.watchlists[owner] = append(current, symbol)
	return true, false, nil
}

func (s *fakeStore) RemoveWatchlistSymbol(_ context.Context, owner, symbol string) error {
	kept := make([]string, 0, len(s.watchlists[owner]))
	for _, existing := range s.watchlists[owner] {
		if existing != symbol {
			kept = append(kept, existing)
		}
	}
	s.watchlists[owner] = kept
	return nil
}

func (s *fakeStore) ReplaceWatchlist(_ context.Context, owner string, symbols []string) error {
	s.watchlists[owner] = append([]string(nil), symbols...)
	return nil
}

func (s *fakeStore) Settings(_ context.Context, owner string) (account.Settings, bool, error) {
	settings, ok := s.settings[owner]
	return settings, ok, nil
}

func (s *fakeStore) SaveSettings(
	_ context.Context, owner string, settings account.Settings,
) (account.Settings, error) {
	s.settings[owner] = settings
	return settings, nil
}

// newServer mounts the endpoints behind a stub that puts the given owner on the context,
// standing in for a verified Clerk token.
func newServer(t *testing.T, store accountapi.Store, owner string) *echo.Echo {
	t.Helper()

	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	e := httpx.NewEcho(logger)

	group := httpx.V1(e)
	if owner != "" {
		group.Use(authtest.OwnerMiddleware(owner))
	}
	accountapi.New(accountapi.Options{Store: store, Logger: logger}).Register(group)

	return e
}

// newServerWithRetention mounts the endpoints with a watchlist expiry window configured.
func newServerWithRetention(
	t *testing.T, store accountapi.Store, owner string, retention time.Duration,
) *echo.Echo {
	t.Helper()

	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	e := httpx.NewEcho(logger)

	group := httpx.V1(e)
	if owner != "" {
		group.Use(authtest.OwnerMiddleware(owner))
	}
	accountapi.New(accountapi.Options{
		Store: store, Logger: logger, Retention: retention,
	}).Register(group)

	return e
}

func do(e *echo.Echo, method, target, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, target, reader)
	if body != "" {
		request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)
	return recorder
}

func decode[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var body T
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, recorder.Body.String())
	}
	return body
}

// The central property: an account sees its own rows and no one else's, and there is no
// request parameter that changes which account a handler reads.
func TestWatchlistIsScopedToTheVerifiedCaller(t *testing.T) {
	store := newFakeStore()
	store.watchlists[callerID] = []string{"BTCUSDT"}
	store.watchlists[otherID] = []string{"ETHUSDT", "SOLUSDT"}

	e := newServer(t, store, callerID)

	recorder := do(e, http.MethodGet, "/v1/watchlist?clerk_user_id="+otherID, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	body := decode[accountapi.WatchlistResponse](t, recorder)
	if len(body.Symbols) != 1 || body.Symbols[0] != "BTCUSDT" {
		t.Errorf("symbols = %v, want the caller's own list — another account's rows were served",
			body.Symbols)
	}
}

// A write must not reach another account's rows either, whatever the request says.
func TestWatchlistWritesCannotTouchAnotherAccount(t *testing.T) {
	store := newFakeStore()
	store.watchlists[otherID] = []string{"ETHUSDT"}

	e := newServer(t, store, callerID)

	if recorder := do(e, http.MethodDelete,
		"/v1/watchlist/ETHUSDT?clerk_user_id="+otherID, ""); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}

	if len(store.watchlists[otherID]) != 1 {
		t.Errorf("another account's watchlist was modified: %v", store.watchlists[otherID])
	}
}

func TestAddAndRemoveWatchlistSymbol(t *testing.T) {
	store := newFakeStore()
	e := newServer(t, store, callerID)

	recorder := do(e, http.MethodPut, "/v1/watchlist/btcusdt", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("add status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}
	body := decode[accountapi.WatchlistResponse](t, recorder)
	// Binance symbols are uppercase; a lowercase entry would sit in the list matching
	// nothing the scanner ever produces.
	if len(body.Symbols) != 1 || body.Symbols[0] != "BTCUSDT" {
		t.Fatalf("symbols = %v, want [BTCUSDT]", body.Symbols)
	}

	recorder = do(e, http.MethodDelete, "/v1/watchlist/BTCUSDT", "")
	body = decode[accountapi.WatchlistResponse](t, recorder)
	if len(body.Symbols) != 0 {
		t.Errorf("symbols = %v after removal, want empty", body.Symbols)
	}
}

// Removing something absent is the caller's intent already satisfied, so a retry must not
// fail.
func TestRemovingAnAbsentSymbolSucceeds(t *testing.T) {
	e := newServer(t, newFakeStore(), callerID)

	if recorder := do(e, http.MethodDelete, "/v1/watchlist/BTCUSDT", ""); recorder.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", recorder.Code)
	}
}

func TestWatchlistCapIsEnforcedServerSide(t *testing.T) {
	store := newFakeStore()
	full := make([]string, account.WatchlistMaxSymbols)
	for i := range full {
		full[i] = "SYM" + string(rune('A'+i%26)) + string(rune('A'+i/26)) + "USDT"
	}
	store.watchlists[callerID] = full

	e := newServer(t, store, callerID)

	recorder := do(e, http.MethodPut, "/v1/watchlist/ONEMOREUSDT", "")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", recorder.Code)
	}
	body := decode[httpx.ErrorResponse](t, recorder)
	if body.Error.Code != httpx.CodeConflict {
		t.Errorf("code = %q, want %q", body.Error.Code, httpx.CodeConflict)
	}
}

func TestReplaceWatchlistRejectsAnOversizedImport(t *testing.T) {
	e := newServer(t, newFakeStore(), callerID)

	symbols := make([]string, account.WatchlistMaxSymbols+1)
	for i := range symbols {
		symbols[i] = "SYM" + string(rune('A'+i%26)) + string(rune('A'+i/26)) + "USDT"
	}
	payload, _ := json.Marshal(map[string]any{"symbols": symbols})

	recorder := do(e, http.MethodPut, "/v1/watchlist", string(payload))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", recorder.Code, recorder.Body.String())
	}
	body := decode[httpx.ErrorResponse](t, recorder)
	if body.Error.Details["field"] != "symbols" {
		t.Errorf("details did not name the field: %+v", body.Error.Details)
	}
}

// "Never saved" has to stay distinguishable from "saved the defaults": the first-sign-in
// migration prompt is the thing that depends on it.
func TestSettingsServesDefaultsUnsavedThenReportsSaved(t *testing.T) {
	store := newFakeStore()
	e := newServer(t, store, callerID)

	recorder := do(e, http.MethodGet, "/v1/settings", "")
	body := decode[accountapi.SettingsResponse](t, recorder)
	if body.Saved {
		t.Error("saved = true for an account that has never written settings")
	}
	if body.Settings.AnchorTimeframe != indicators.TF1h {
		t.Errorf("anchor = %q, want the default", body.Settings.AnchorTimeframe)
	}

	settings := account.DefaultSettings()
	settings.Muted = true
	payload, _ := json.Marshal(settings)

	recorder = do(e, http.MethodPut, "/v1/settings", string(payload))
	if recorder.Code != http.StatusOK {
		t.Fatalf("save status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	recorder = do(e, http.MethodGet, "/v1/settings", "")
	body = decode[accountapi.SettingsResponse](t, recorder)
	if !body.Saved {
		t.Error("saved = false after writing settings")
	}
	if !body.Settings.Muted {
		t.Error("the saved value was not returned")
	}
}

func TestSettingsAreScopedToTheVerifiedCaller(t *testing.T) {
	store := newFakeStore()
	otherSettings := account.DefaultSettings()
	otherSettings.MinQuoteVolume24h = 999_999
	store.settings[otherID] = otherSettings

	e := newServer(t, store, callerID)

	recorder := do(e, http.MethodGet, "/v1/settings?clerk_user_id="+otherID, "")
	body := decode[accountapi.SettingsResponse](t, recorder)
	if body.Saved {
		t.Fatal("another account's settings were served")
	}
	if body.Settings.MinQuoteVolume24h == 999_999 {
		t.Error("another account's values leaked into the response")
	}
}

// Validation belongs on the server: the evaluators read these fields individually, and an
// invalid combination has to be a write-time rejection rather than a runtime surprise.
func TestInvalidSettingsAreRejectedWithTheOffendingField(t *testing.T) {
	cases := map[string]func(*account.Settings){
		"emaPeriods": func(s *account.Settings) {
			s.EmaPeriods = []int{25, 7} // not ascending
		},
		"anchorTimeframe": func(s *account.Settings) {
			// Enabled set does not contain the anchor, so confirmation could never fire.
			s.EnabledTimeframes = []indicators.Timeframe{indicators.TF5m}
			s.AnchorTimeframe = indicators.TF1d
			s.MinAlignedTimeframes = 1
		},
		"minAlignedTimeframes": func(s *account.Settings) {
			s.EnabledTimeframes = []indicators.Timeframe{indicators.TF1h}
			s.AnchorTimeframe = indicators.TF1h
			s.MinAlignedTimeframes = 3
		},
		"touchThreshold":  func(s *account.Settings) { s.TouchThreshold = 2 },
		"formationWindow": func(s *account.Settings) { s.FormationWindow = 0 },
		"enabledTimeframes": func(s *account.Settings) {
			s.EnabledTimeframes = []indicators.Timeframe{"3m"}
		},
	}

	for field, mutate := range cases {
		e := newServer(t, newFakeStore(), callerID)
		settings := account.DefaultSettings()
		mutate(&settings)
		payload, _ := json.Marshal(settings)

		recorder := do(e, http.MethodPut, "/v1/settings", string(payload))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", field, recorder.Code, recorder.Body.String())
			continue
		}
		body := decode[httpx.ErrorResponse](t, recorder)
		if body.Error.Details["field"] != field {
			t.Errorf("%s: details named %v", field, body.Error.Details["field"])
		}
	}
}

// Without the middleware there is no verified owner, and a handler must refuse rather than
// operate on an empty owner key that every account's rows would be scoped to.
func TestEndpointsRefuseWithoutAVerifiedOwner(t *testing.T) {
	store := newFakeStore()
	store.watchlists[""] = []string{"LEAKED"}
	e := newServer(t, store, "")

	for _, target := range []string{"/v1/watchlist", "/v1/settings"} {
		recorder := do(e, http.MethodGet, target, "")
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", target, recorder.Code)
		}
		if bytes.Contains(recorder.Body.Bytes(), []byte("LEAKED")) {
			t.Errorf("%s: served rows scoped to the empty owner", target)
		}
	}
}

// TestGetWatchlistIncludesTelegramDirection: GET /v1/watchlist must
// include the per-row telegramDirection field so the settings page can
// render the direction control without a second request.
func TestGetWatchlistIncludesTelegramDirection(t *testing.T) {
	store := newFakeStore()
	store.watchlists[callerID] = []string{"BTCUSDT", "ETHUSDT"}
	store.direction[callerID+"|BTCUSDT"] = "UP_ONLY"
	// ETHUSDT has no row in the direction table; it should default to BOTH.

	e := newServer(t, store, callerID)

	recorder := do(e, http.MethodGet, "/v1/watchlist", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	body := decode[accountapi.WatchlistResponse](t, recorder)
	if len(body.Rows) != 2 {
		t.Fatalf("rows: got %d, want 2", len(body.Rows))
	}
	dirs := map[string]string{}
	for _, r := range body.Rows {
		dirs[r.Symbol] = r.TelegramDirection
	}
	if dirs["BTCUSDT"] != "UP_ONLY" {
		t.Errorf("BTCUSDT direction: got %q, want UP_ONLY", dirs["BTCUSDT"])
	}
	if dirs["ETHUSDT"] != "BOTH" {
		t.Errorf("ETHUSDT direction (default): got %q, want BOTH", dirs["ETHUSDT"])
	}
}

// The browser renders the countdown from expiresAt rather than deriving it, so the window
// lives in one place and a client cannot disagree with the sweep that will actually run.
func TestWatchlistRowsCarryTheirExpiry(t *testing.T) {
	store := newFakeStore()
	store.watchlists[callerID] = []string{"BTCUSDT"}

	e := newServerWithRetention(t, store, callerID, 7*24*time.Hour)

	recorder := do(e, http.MethodGet, "/v1/watchlist", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	body := decode[accountapi.WatchlistResponse](t, recorder)
	if len(body.Rows) != 1 {
		t.Fatalf("rows: got %d, want 1", len(body.Rows))
	}
	row := body.Rows[0]
	if !row.CreatedAt.Equal(fixedCreatedAt) {
		t.Errorf("createdAt = %s, want %s", row.CreatedAt, fixedCreatedAt)
	}
	if row.ExpiresAt == nil {
		t.Fatal("expiresAt is null while a retention window is configured")
	}
	want := fixedCreatedAt.Add(7 * 24 * time.Hour)
	if !row.ExpiresAt.Equal(want) {
		t.Errorf("expiresAt = %s, want %s", row.ExpiresAt, want)
	}
}

// Null expiry is how the web app knows not to show a countdown. A zero time would render as
// the year 1, and a far-future date would be a countdown nobody asked for.
func TestWatchlistRowsHaveNoExpiryWhenRetentionIsOff(t *testing.T) {
	store := newFakeStore()
	store.watchlists[callerID] = []string{"BTCUSDT"}

	e := newServer(t, store, callerID)

	recorder := do(e, http.MethodGet, "/v1/watchlist", "")
	body := decode[accountapi.WatchlistResponse](t, recorder)
	if len(body.Rows) != 1 {
		t.Fatalf("rows: got %d, want 1", len(body.Rows))
	}
	if body.Rows[0].ExpiresAt != nil {
		t.Errorf("expiresAt = %s, want null when nothing expires", body.Rows[0].ExpiresAt)
	}
}

// Re-adding a symbol is how a user keeps it, so the response to that request has to carry the
// refreshed expiry. The writes used to answer with an empty Rows.
func TestWatchlistWritesAnswerWithRows(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
		body   string
	}{
		{name: "add", method: http.MethodPut, target: "/v1/watchlist/ETHUSDT"},
		{name: "remove", method: http.MethodDelete, target: "/v1/watchlist/SOLUSDT"},
		{
			name:   "replace",
			method: http.MethodPut,
			target: "/v1/watchlist",
			body:   `{"symbols":["BTCUSDT","ETHUSDT"]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakeStore()
			store.watchlists[callerID] = []string{"BTCUSDT", "SOLUSDT"}

			e := newServerWithRetention(t, store, callerID, 7*24*time.Hour)

			recorder := do(e, tt.method, tt.target, tt.body)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
			}

			body := decode[accountapi.WatchlistResponse](t, recorder)
			if len(body.Rows) != len(body.Symbols) {
				t.Fatalf("rows = %d, symbols = %d; the two shapes disagree",
					len(body.Rows), len(body.Symbols))
			}
			if len(body.Rows) == 0 {
				t.Fatal("rows is empty; a client cannot refresh an expiry from this response")
			}
			for _, row := range body.Rows {
				if row.ExpiresAt == nil {
					t.Errorf("%s: expiresAt is null while retention is configured", row.Symbol)
				}
			}
		})
	}
}
