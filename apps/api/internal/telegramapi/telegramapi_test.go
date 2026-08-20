package telegramapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// fakeStore is the Store implementation the handler tests use. It keeps
// state in process; the test sets it up with the rows it needs, runs
// the request, and asserts on the response.
type fakeStore struct {
	links     map[string]*store.TelegramLink
	optOut    map[string][]string
	watchlist map[string]map[string]struct{} // userID -> set of symbols
	direction map[string]string              // userID+"|"+symbol -> direction
	mintErr   error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		links:     map[string]*store.TelegramLink{},
		optOut:    map[string][]string{},
		watchlist: map[string]map[string]struct{}{},
		direction: map[string]string{},
	}
}

func (f *fakeStore) GetLink(ctx context.Context, userID string) (*store.TelegramLink, error) {
	l, ok := f.links[userID]
	if !ok {
		return nil, nil
	}
	return l, nil
}

func (f *fakeStore) MintLinkToken(ctx context.Context, userID, token string) error {
	if f.mintErr != nil {
		return f.mintErr
	}
	// The TelegramLink struct is the read-side; we record a Mint in a
	// side-channel so the test can assert on it.
	_ = userID
	_ = token
	return nil
}

func (f *fakeStore) RevokeLink(ctx context.Context, userID string) error {
	if l, ok := f.links[userID]; ok {
		now := nowStub()
		l.RevokedAt = &now
	}
	return nil
}

func (f *fakeStore) ListOptOut(ctx context.Context, userID string) ([]string, error) {
	return f.optOut[userID], nil
}

func (f *fakeStore) ReplaceOptOut(ctx context.Context, userID string, symbols []string) error {
	if len(symbols) > store.OptOutCap {
		return &limitError{}
	}
	f.optOut[userID] = append([]string{}, symbols...)
	return nil
}

func (f *fakeStore) GetWatchlistDirection(ctx context.Context, userID, symbol string) (string, error) {
	if d, ok := f.direction[userID+"|"+symbol]; ok {
		return d, nil
	}
	return "BOTH", nil
}

func (f *fakeStore) SetWatchlistDirection(ctx context.Context, userID, symbol, direction string) error {
	f.direction[userID+"|"+symbol] = direction
	return nil
}

func (f *fakeStore) IsWatchlistSymbol(ctx context.Context, userID, symbol string) (bool, error) {
	set, ok := f.watchlist[userID]
	if !ok {
		return false, nil
	}
	_, found := set[symbol]
	return found, nil
}

func (f *fakeStore) EnsureUserSettings(ctx context.Context, userID string) error {
	// The fake has no settings state to maintain; the handler's call
	// is a no-op for the test path. The production binding asserts
	// the real table state.
	return nil
}

// nowStub returns a fixed timestamp so the test does not depend on the
// wall clock. The revoke handler only sets RevokedAt; the value is
// checked for non-nil, not for the actual time.
func nowStub() (t time.Time) {
	return time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)
}

// limitError is the error ReplaceOptOut returns when the cap is exceeded,
// mimicking the production behavior for the handler test.
type limitError struct{}

func (e *limitError) Error() string { return "opt_out_limit_exceeded" }

// fakeMinter is a LinkTokens that returns a fixed token. The token's
// value does not need to be cryptographically random in the test.
// revoked records the users whose tokens were dropped, so the revoke
// test can assert the handler cleared Redis as well as the row.
type fakeMinter struct {
	token     string
	revoked   []string
	revokeErr error
}

func (f *fakeMinter) Mint(ctx context.Context, userID string) (string, error) {
	return f.token, nil
}

func (f *fakeMinter) Revoke(ctx context.Context, userID string) error {
	if f.revokeErr != nil {
		return f.revokeErr
	}
	f.revoked = append(f.revoked, userID)
	return nil
}

// withUser is a small helper to set the Clerk user_id on the request
// context the way the auth middleware does, so we don't need to spin up
// a full Clerk session in the handler test. It is unused in this
// self-contained test but kept as a marker for the migration path.
func withUser(r *http.Request, userID string) *http.Request {
	ctx := contextWithOwner(r.Context(), userID)
	return r.WithContext(ctx)
}

// contextWithOwner injects the same context value the auth middleware
// sets via the exported auth.ContextWithOwner helper. In production
// this is the auth middleware's job; the test uses it to skip the
// Clerk token round-trip.
func contextWithOwner(ctx context.Context, userID string) context.Context {
	return auth.ContextWithOwner(ctx, userID)
}

// newTestServer builds an Echo server with the handler mounted under
// the /v1 group and the fake store/minter wired in. The auth shim
// middleware reads the X-Test-User header and sets the request context
// owner so the handler's auth.Owner(c) call succeeds.
func newTestServer(t *testing.T, f *fakeStore, m *fakeMinter, enabled bool, botName string) *httptest.Server {
	t.Helper()
	e := httpx.NewEcho(slog.New(slog.NewTextHandler(io.Discard, nil)))
	g := e.Group("/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			uid := c.Request().Header.Get("X-Test-User")
			if uid != "" {
				ctx := contextWithOwner(c.Request().Context(), uid)
				c.SetRequest(c.Request().WithContext(ctx))
			}
			return next(c)
		}
	})
	h := New(Options{
		Store:   f,
		Tokens:  m,
		Bot:     &fakeBot{name: botName},
		Enabled: enabled,
	})
	h.Register(g)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return srv
}

// fakeBot is a minimal telegram.Bot for the handler test. It only
// needs to satisfy the BotName() method the handlers call; the
// long-poll loop is exercised in a separate test.
type fakeBot struct{ name string }

func (f *fakeBot) BotName() string { return f.name }

func TestMintLink_HappyPath(t *testing.T) {
	f := newFakeStore()
	m := &fakeMinter{token: "tok_abc"}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/telegram/link", nil)
	req.Header.Set("X-Test-User", "user_1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	var body linkResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.BotUsername != "TradeForLifeBot" {
		t.Errorf("bot username: got %q want TradeForLifeBot", body.BotUsername)
	}
	if body.LinkToken != "tok_abc" {
		t.Errorf("link token: got %q want tok_abc", body.LinkToken)
	}
	if !strings.HasPrefix(body.DeepLink, "https://t.me/TradeForLifeBot?start=") {
		t.Errorf("deep link: %q", body.DeepLink)
	}
	if body.ExpiresInSec != 600 {
		t.Errorf("expires_in: got %d want 600", body.ExpiresInSec)
	}
}

func TestMintLink_DisabledReturns503(t *testing.T) {
	f := newFakeStore()
	m := &fakeMinter{token: "tok_abc"}
	srv := newTestServer(t, f, m, false, "TradeForLifeBot")

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/telegram/link", nil)
	req.Header.Set("X-Test-User", "user_1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status: %d", resp.StatusCode)
	}
}

func TestRevokeLink(t *testing.T) {
	f := newFakeStore()
	chatID := int64(987654321)
	f.links["user_1"] = &store.TelegramLink{ClerkUserID: "user_1", ChatID: &chatID}
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/v1/telegram/link", nil)
	req.Header.Set("X-Test-User", "user_1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	if f.links["user_1"].RevokedAt == nil {
		t.Error("expected revoked_at to be set")
	}
	// The handler must also drop any outstanding Redis token: a consume
	// clears revoked_at, so a live token would be a path back to a
	// linked state the user just asked us to end.
	if len(m.revoked) != 1 || m.revoked[0] != "user_1" {
		t.Errorf("expected the user's link token to be revoked, got %v", m.revoked)
	}
}

func TestStatus_ActiveLink(t *testing.T) {
	f := newFakeStore()
	chatID := int64(123456789012)
	f.links["user_1"] = &store.TelegramLink{
		ClerkUserID: "user_1",
		ChatID:      &chatID,
	}
	f.optOut["user_1"] = []string{"BTCUSDT", "ETHUSDT"}
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/telegram/status", nil)
	req.Header.Set("X-Test-User", "user_1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	var body statusResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Linked {
		t.Error("expected linked=true")
	}
	if body.OptOutCount != 2 {
		t.Errorf("opt-out count: got %d want 2", body.OptOutCount)
	}
	// ChatIDMasked should be last 4 digits with "..." prefix
	if !strings.HasPrefix(body.ChatIDMasked, "...") {
		t.Errorf("chat id masked should start with '...', got %q", body.ChatIDMasked)
	}
}

func TestReplaceOptOut_UnderCap(t *testing.T) {
	f := newFakeStore()
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	body := `{"symbols":["BTCUSDT","ETHUSDT","SOLUSDT"]}`
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/telegram/opt-out", strings.NewReader(body))
	req.Header.Set("X-Test-User", "user_1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	if got := f.optOut["user_1"]; len(got) != 3 {
		t.Errorf("opt-out stored: got %v want 3 symbols", got)
	}
}

func TestReplaceOptOut_ExceedsCap(t *testing.T) {
	f := newFakeStore()
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	// Build a list with 501 symbols to exceed the 500 cap.
	symbols := make([]string, store.OptOutCap+1)
	for i := range symbols {
		symbols[i] = "SYM" + string(rune('A'+(i%26))) + string(rune('A'+(i/26%26)))
	}
	body, _ := json.Marshal(map[string]any{"symbols": symbols})
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/telegram/opt-out", strings.NewReader(string(body)))
	req.Header.Set("X-Test-User", "user_1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status: %d", resp.StatusCode)
	}
}

func TestUpdateDirection_HappyPath(t *testing.T) {
	f := newFakeStore()
	f.watchlist["user_1"] = map[string]struct{}{"BTCUSDT": {}}
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	body := `{"direction":"UP_ONLY"}`
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/watchlist/BTCUSDT/telegram-direction", strings.NewReader(body))
	req.Header.Set("X-Test-User", "user_1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	if got := f.direction["user_1|BTCUSDT"]; got != "UP_ONLY" {
		t.Errorf("direction stored: got %q want UP_ONLY", got)
	}
}

func TestUpdateDirection_NotOnWatchlist(t *testing.T) {
	f := newFakeStore()
	// Note: user_1 has no entries in watchlist.
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	body := `{"direction":"DOWN_ONLY"}`
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/watchlist/ETHUSDT/telegram-direction", strings.NewReader(body))
	req.Header.Set("X-Test-User", "user_1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status: %d, want 404", resp.StatusCode)
	}
}

func TestUpdateDirection_InvalidValue(t *testing.T) {
	f := newFakeStore()
	f.watchlist["user_1"] = map[string]struct{}{"SOLUSDT": {}}
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	body := `{"direction":"SIDEWAYS"}`
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/watchlist/SOLUSDT/telegram-direction", strings.NewReader(body))
	req.Header.Set("X-Test-User", "user_1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status: %d, want 400", resp.StatusCode)
	}
}

func TestUpdateDirection_DisabledReturns503(t *testing.T) {
	f := newFakeStore()
	f.watchlist["user_1"] = map[string]struct{}{"BTCUSDT": {}}
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, false, "TradeForLifeBot")

	body := `{"direction":"BOTH"}`
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/watchlist/BTCUSDT/telegram-direction", strings.NewReader(body))
	req.Header.Set("X-Test-User", "user_1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status: %d, want 503", resp.StatusCode)
	}
}

func TestUpdateDirection_PerUserIsolation(t *testing.T) {
	f := newFakeStore()
	f.watchlist["user_1"] = map[string]struct{}{"BTCUSDT": {}}
	f.watchlist["user_2"] = map[string]struct{}{"BTCUSDT": {}}
	m := &fakeMinter{}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	// user_1 sets UP_ONLY
	body := `{"direction":"UP_ONLY"}`
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/watchlist/BTCUSDT/telegram-direction", strings.NewReader(body))
	req.Header.Set("X-Test-User", "user_1")
	req.Header.Set("Content-Type", "application/json")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()

	// user_2 sets DOWN_ONLY
	body = `{"direction":"DOWN_ONLY"}`
	req, _ = http.NewRequest(http.MethodPut, srv.URL+"/v1/watchlist/BTCUSDT/telegram-direction", strings.NewReader(body))
	req.Header.Set("X-Test-User", "user_2")
	req.Header.Set("Content-Type", "application/json")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()

	if got := f.direction["user_1|BTCUSDT"]; got != "UP_ONLY" {
		t.Errorf("user_1 direction: got %q want UP_ONLY", got)
	}
	if got := f.direction["user_2|BTCUSDT"]; got != "DOWN_ONLY" {
		t.Errorf("user_2 direction: got %q want DOWN_ONLY", got)
	}
}

func TestRevokeLink_TokenCleanupFailureLeavesLinkActive(t *testing.T) {
	f := newFakeStore()
	chatID := int64(987654321)
	f.links["user_1"] = &store.TelegramLink{ClerkUserID: "user_1", ChatID: &chatID}
	m := &fakeMinter{revokeErr: errors.New("redis down")}
	srv := newTestServer(t, f, m, true, "TradeForLifeBot")

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/v1/telegram/link", nil)
	req.Header.Set("X-Test-User", "user_1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status: got %d want 500", resp.StatusCode)
	}
	// The row must still be active. Reporting a revoke the user did not
	// get is worse than asking them to retry: the token is still live,
	// so a "revoked" row could be re-linked out from under them.
	if f.links["user_1"].RevokedAt != nil {
		t.Error("expected the link to stay active when token cleanup fails")
	}
}
