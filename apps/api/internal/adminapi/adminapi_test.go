package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/accountapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/auth/authtest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbotapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegramapi"
)

const (
	adminID  = "user_admin"
	otherAdm = "user_admin2"
	targetID = "user_target"
)

// calls records the order of side effects across the fakes.
type calls struct {
	mu  sync.Mutex
	log []string
}

func (c *calls) add(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, s)
}

func (c *calls) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.log...)
}

type fakeAdminStore struct {
	calls    *calls
	auditErr error
	audits   []store.AdminAuditEntry
	sums     map[string]store.AdminUserSummary
	botWasOn bool
	filtered []string // ids FilteredUserIDs returns, in order
	totals   store.AdminOverviewTotals
}

func (s *fakeAdminStore) FilteredUserIDs(_ context.Context, filter string, _, _ int) ([]string, int, error) {
	s.calls.add("filter:" + filter)
	return s.filtered, len(s.filtered), nil
}

func (s *fakeAdminStore) OverviewTotals(context.Context) (store.AdminOverviewTotals, error) {
	return s.totals, nil
}

func (s *fakeAdminStore) PaperPresence(context.Context, string) (bool, bool, error) {
	return false, false, nil
}

func (s *fakeAdminStore) RecordAudit(_ context.Context, e store.AdminAuditEntry) (int64, error) {
	s.calls.add("audit:" + e.Action)
	if s.auditErr != nil {
		return 0, s.auditErr
	}
	s.audits = append(s.audits, e)
	return int64(len(s.audits)), nil
}

func (s *fakeAdminStore) ListAudit(context.Context, string, int64, int) ([]store.AdminAuditEntry, error) {
	return s.audits, nil
}

func (s *fakeAdminStore) UserSummaries(_ context.Context, ids []string) (map[string]store.AdminUserSummary, error) {
	out := map[string]store.AdminUserSummary{}
	for _, id := range ids {
		if v, ok := s.sums[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func (s *fakeAdminStore) DisableSignalBot(_ context.Context, owner string) (bool, error) {
	s.calls.add("bot-off:" + owner)
	return s.botWasOn, nil
}

type fakeClerk struct {
	calls   *calls
	known   map[string]bool
	banErr  error
	listErr error
}

func (f *fakeClerk) List(_ context.Context, query string, banned bool, _, _ int) ([]Profile, int, error) {
	f.calls.add(fmt.Sprintf("clerk-list:%s:%t", query, banned))
	if f.listErr != nil {
		return nil, 0, f.listErr
	}
	return []Profile{{ID: targetID, Email: "t@example.com"}, {ID: "user_fresh"}}, 2, nil
}

// ListByIDs knows the ids in known and returns them in reverse, since Clerk's order is not ours.
func (f *fakeClerk) ListByIDs(_ context.Context, ids []string) ([]Profile, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []Profile
	for i := len(ids) - 1; i >= 0; i-- {
		if f.known[ids[i]] {
			out = append(out, Profile{ID: ids[i], Email: ids[i] + "@example.com"})
		}
	}
	return out, nil
}

func (f *fakeClerk) Count(_ context.Context, banned bool) (int, error) {
	if f.listErr != nil {
		return 0, f.listErr
	}
	if banned {
		return 1, nil
	}
	return 7, nil
}

func (f *fakeClerk) Get(_ context.Context, id string) (Profile, error) {
	if !f.known[id] {
		return Profile{}, ErrUserNotFound
	}
	return Profile{ID: id}, nil
}

func (f *fakeClerk) Ban(_ context.Context, id string) (Profile, error) {
	f.calls.add("clerk-ban:" + id)
	if f.banErr != nil {
		return Profile{}, f.banErr
	}
	return Profile{ID: id, Banned: true}, nil
}

func (f *fakeClerk) Unban(_ context.Context, id string) (Profile, error) {
	f.calls.add("clerk-unban:" + id)
	return Profile{ID: id}, nil
}

// fakeAccountStore records which owner each call was made for.
type fakeAccountStore struct {
	calls    *calls
	settings map[string]account.Settings
}

func (s *fakeAccountStore) Watchlist(_ context.Context, owner string) ([]string, error) {
	return []string{owner + "-COIN"}, nil
}
func (s *fakeAccountStore) AddWatchlistSymbol(context.Context, string, string, int) (bool, bool, error) {
	return true, false, nil
}
func (s *fakeAccountStore) RemoveWatchlistSymbol(context.Context, string, string) error { return nil }
func (s *fakeAccountStore) ReplaceWatchlist(_ context.Context, owner string, _ []string) error {
	s.calls.add("watchlist:" + owner)
	return nil
}
func (s *fakeAccountStore) Settings(_ context.Context, owner string) (account.Settings, bool, error) {
	s.calls.add("settings-read:" + owner)
	v, ok := s.settings[owner]
	return v, ok, nil
}
func (s *fakeAccountStore) SaveSettings(_ context.Context, owner string, v account.Settings) (account.Settings, error) {
	s.calls.add("settings-save:" + owner)
	return v, nil
}
func (s *fakeAccountStore) WatchlistWithDirection(_ context.Context, owner string) ([]dbgen.ListWatchlistRow, error) {
	return []dbgen.ListWatchlistRow{{Symbol: owner + "USDT"}}, nil
}

type harness struct {
	e      *echo.Echo
	calls  *calls
	store  *fakeAdminStore
	clerk  *fakeClerk
	accnts *fakeAccountStore
}

// newHarness mounts the admin API (and, for the confinement test, the plain account API)
// behind a stand-in for the session middleware that verifies `caller`.
func newHarness(t *testing.T, caller string, full bool) *harness {
	t.Helper()
	c := &calls{}
	h := &harness{
		e:      httpx.NewEcho(slog.New(slog.NewTextHandler(io.Discard, nil))),
		calls:  c,
		store:  &fakeAdminStore{calls: c, sums: map[string]store.AdminUserSummary{}},
		clerk:  &fakeClerk{calls: c, known: map[string]bool{targetID: true, adminID: true, otherAdm: true}},
		accnts: &fakeAccountStore{calls: c, settings: map[string]account.Settings{}},
	}
	accountHandlers := accountapi.New(accountapi.Options{Store: h.accnts})
	reused := Reused{Account: accountHandlers}
	if full {
		reused.Telegram = telegramapi.New(telegramapi.Options{})
		reused.Paper = paperapi.New(paperapi.Options{})
		reused.Futures = paperapi.NewFutures(paperapi.FuturesOptions{})
		reused.Bot = signalbotapi.New(signalbotapi.Options{})
	}
	g := httpx.V1(h.e).Group("", authtest.OwnerMiddleware(caller))
	accountHandlers.Register(g)
	New(Options{AdminIDs: []string{adminID, otherAdm}, Store: h.store, Clerk: h.clerk, Reused: reused}).Register(g)
	return h
}

func (h *harness) do(method, path, body string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if body != "" {
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	rec := httptest.NewRecorder()
	h.e.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body httpx.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Error.Code
}

func adminRoutes(e *echo.Echo) []string {
	var out []string
	for _, r := range e.Routes() {
		// Echo adds an echo_route_not_found catch-all per group so group middleware runs on
		// unknown paths; those are not routes of ours.
		if strings.HasPrefix(r.Path, "/v1/admin") && r.Method != "echo_route_not_found" {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	sort.Strings(out)
	return out
}

// The admin route table is a security boundary: a new route is an owner-swapped handler,
// so it has to be added here on purpose.
func TestRegisteredRoutesAreExactlyTheTable(t *testing.T) {
	h := newHarness(t, adminID, true)
	want := []string{
		"DELETE /v1/admin/users/:userId/telegram/link",
		"GET /v1/admin/audit",
		"GET /v1/admin/me",
		"GET /v1/admin/overview",
		"GET /v1/admin/users",
		"GET /v1/admin/users/:userId",
		"GET /v1/admin/users/:userId/paper/account",
		"GET /v1/admin/users/:userId/paper/bot",
		"GET /v1/admin/users/:userId/paper/bot/decisions",
		"GET /v1/admin/users/:userId/paper/bot/trades",
		"GET /v1/admin/users/:userId/paper/fills",
		"GET /v1/admin/users/:userId/paper/futures/account",
		"GET /v1/admin/users/:userId/paper/futures/orders",
		"GET /v1/admin/users/:userId/paper/futures/positions",
		"GET /v1/admin/users/:userId/paper/orders",
		"GET /v1/admin/users/:userId/settings",
		"GET /v1/admin/users/:userId/telegram/status",
		"GET /v1/admin/users/:userId/watchlist",
		"POST /v1/admin/users/:userId/ban",
		"POST /v1/admin/users/:userId/paper/account/reset",
		"POST /v1/admin/users/:userId/unban",
		"PUT /v1/admin/users/:userId/paper/bot",
		"PUT /v1/admin/users/:userId/settings",
		"PUT /v1/admin/users/:userId/watchlist",
	}
	got := adminRoutes(h.e)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("admin routes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestNonAdminGets404OnEveryRoute(t *testing.T) {
	for _, caller := range []string{"user_someone", ""} {
		h := newHarness(t, caller, true)
		for _, route := range adminRoutes(h.e) {
			method, path, _ := strings.Cut(route, " ")
			path = strings.ReplaceAll(path, ":userId", targetID)
			rec := h.do(method, path, "{}")
			if rec.Code != http.StatusNotFound || errorCode(t, rec) != httpx.CodeNotFound {
				t.Errorf("caller %q %s = %d %s, want 404 not_found", caller, route, rec.Code, rec.Body.String())
			}
		}
		if got := h.calls.all(); len(got) != 0 {
			t.Errorf("caller %q caused side effects: %v", caller, got)
		}
	}
}

func TestExcludedRoutesAreNotMounted(t *testing.T) {
	h := newHarness(t, adminID, true)
	for _, route := range []string{
		"POST /v1/admin/users/user_target/paper/orders",
		"POST /v1/admin/users/user_target/telegram/link",
		"POST /v1/admin/users/user_target/paper/account/deposit",
		"POST /v1/admin/users/user_target/paper/futures/transfer",
		"POST /v1/admin/users/user_target/paper/bot/backtest",
	} {
		method, path, _ := strings.Cut(route, " ")
		if rec := h.do(method, path, "{}"); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s = %d, want it unmounted", route, rec.Code)
		}
	}
}

func TestMe(t *testing.T) {
	rec := newHarness(t, adminID, false).do(http.MethodGet, "/v1/admin/me", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), adminID) {
		t.Fatalf("GET /me = %d %s", rec.Code, rec.Body.String())
	}
}

func TestReusedReadActsOnTarget(t *testing.T) {
	h := newHarness(t, adminID, false)
	rec := h.do(http.MethodGet, "/v1/admin/users/"+targetID+"/watchlist", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), targetID+"USDT") {
		t.Fatalf("admin watchlist = %d %s, want the target's", rec.Code, rec.Body.String())
	}
	if h.do(http.MethodGet, "/v1/admin/users/"+targetID+"/settings", "").Code != http.StatusOK {
		t.Fatal("admin settings read failed")
	}
	if got := h.calls.all(); len(got) != 1 || got[0] != "settings-read:"+targetID {
		t.Fatalf("calls = %v, want one settings read for the target", got)
	}
}

// The owner swap is confined to /v1/admin: on a user route an admin is just a user.
func TestNonAdminRouteIgnoresRequestedUser(t *testing.T) {
	h := newHarness(t, adminID, false)
	req := httptest.NewRequest(http.MethodGet, "/v1/settings?userId="+targetID, nil)
	req.Header.Set("X-User-Id", targetID)
	rec := httptest.NewRecorder()
	h.e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/settings = %d", rec.Code)
	}
	if got := h.calls.all(); len(got) != 1 || got[0] != "settings-read:"+adminID {
		t.Fatalf("calls = %v, want a read for the admin's own account", got)
	}
}

func TestWriteIsAuditedFirst(t *testing.T) {
	h := newHarness(t, adminID, false)
	body, _ := json.Marshal(account.DefaultSettings())
	rec := h.do(http.MethodPut, "/v1/admin/users/"+targetID+"/settings", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT settings = %d %s", rec.Code, rec.Body.String())
	}
	got := h.calls.all()
	if len(got) != 2 || got[0] != "audit:settings.replace" || got[1] != "settings-save:"+targetID {
		t.Fatalf("calls = %v, want the audit row before the save", got)
	}
	a := h.store.audits[0]
	if a.Actor != adminID || a.Target != targetID || a.Method != http.MethodPut || string(a.Request) != string(body) {
		t.Fatalf("audit row = %+v", a)
	}
}

func TestAuditFailureBlocksWrite(t *testing.T) {
	h := newHarness(t, adminID, false)
	h.store.auditErr = errors.New("db down")
	body, _ := json.Marshal(account.DefaultSettings())
	rec := h.do(http.MethodPut, "/v1/admin/users/"+targetID+"/settings", string(body))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("PUT settings with audit down = %d, want 503", rec.Code)
	}
	for _, c := range h.calls.all() {
		if strings.HasPrefix(c, "settings-save") {
			t.Fatal("settings were saved without an audit row")
		}
	}
}

func TestTargetValidation(t *testing.T) {
	h := newHarness(t, adminID, false)
	if rec := h.do(http.MethodGet, "/v1/admin/users/abc/settings", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed id = %d, want 400", rec.Code)
	}
	body, _ := json.Marshal(account.DefaultSettings())
	rec := h.do(http.MethodPut, "/v1/admin/users/user_nobody/settings", string(body))
	if rec.Code != http.StatusNotFound || errorCode(t, rec) != CodeUserNotFound {
		t.Errorf("unknown target write = %d %s, want 404 %s", rec.Code, rec.Body.String(), CodeUserNotFound)
	}
	if got := h.calls.all(); len(got) != 0 {
		t.Errorf("rejected requests caused side effects: %v", got)
	}
}

func TestBanTurnsBotOffBeforeClerk(t *testing.T) {
	h := newHarness(t, adminID, false)
	h.store.botWasOn = true
	rec := h.do(http.MethodPost, "/v1/admin/users/"+targetID+"/ban", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"botStopped":true`) {
		t.Fatalf("ban = %d %s", rec.Code, rec.Body.String())
	}
	want := []string{"audit:user.ban", "bot-off:" + targetID, "clerk-ban:" + targetID}
	if got := h.calls.all(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func TestBanClerkFailureKeepsBotOff(t *testing.T) {
	h := newHarness(t, adminID, false)
	h.clerk.banErr = errors.New("clerk down")
	rec := h.do(http.MethodPost, "/v1/admin/users/"+targetID+"/ban", "")
	if rec.Code != http.StatusBadGateway || errorCode(t, rec) != CodeUpstreamFailed {
		t.Fatalf("ban with clerk down = %d %s, want 502", rec.Code, rec.Body.String())
	}
	if got := h.calls.all(); len(got) != 3 || got[1] != "bot-off:"+targetID {
		t.Fatalf("calls = %v, want the bot turned off", got)
	}
}

func TestAdminsCannotBeBanned(t *testing.T) {
	for _, id := range []string{adminID, otherAdm} {
		h := newHarness(t, adminID, false)
		rec := h.do(http.MethodPost, "/v1/admin/users/"+id+"/ban", "")
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != CodeCannotBanAdmin {
			t.Fatalf("ban %s = %d %s, want 400 %s", id, rec.Code, rec.Body.String(), CodeCannotBanAdmin)
		}
		for _, c := range h.calls.all() {
			if strings.HasPrefix(c, "bot-off") || strings.HasPrefix(c, "clerk-ban") {
				t.Fatalf("refused ban of %s still acted: %v", id, h.calls.all())
			}
		}
	}
}

func TestUnbanLeavesBotAlone(t *testing.T) {
	h := newHarness(t, adminID, false)
	if rec := h.do(http.MethodPost, "/v1/admin/users/"+targetID+"/unban", ""); rec.Code != http.StatusOK {
		t.Fatalf("unban = %d", rec.Code)
	}
	want := []string{"audit:user.unban", "clerk-unban:" + targetID}
	if got := h.calls.all(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func TestListUsersJoinsStoredData(t *testing.T) {
	h := newHarness(t, adminID, false)
	h.store.sums[targetID] = store.AdminUserSummary{ClerkUserID: targetID, WatchlistCount: 3, BotEnabled: true, BotTimeframe: "4h"}
	rec := h.do(http.MethodGet, "/v1/admin/users?limit=10", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Users      []UserRow `json:"users"`
		TotalCount int       `json:"totalCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.TotalCount != 2 || len(body.Users) != 2 {
		t.Fatalf("list = %+v", body)
	}
	if u := body.Users[0]; !u.HasSettings || u.WatchlistCount != 3 || !u.BotEnabled || u.BotTimeframe == nil {
		t.Errorf("target row = %+v", u)
	}
	if u := body.Users[1]; u.HasSettings || u.BotEnabled || u.FuturesBalance != nil {
		t.Errorf("fresh user row = %+v, want empty flags", u)
	}
	if rec := h.do(http.MethodGet, "/v1/admin/users?limit=500", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("limit=500 = %d, want 400", rec.Code)
	}
	h.clerk.listErr = errors.New("clerk down")
	if rec := h.do(http.MethodGet, "/v1/admin/users", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("list with clerk down = %d, want 502", rec.Code)
	}
}

func TestListAuditValidatesTarget(t *testing.T) {
	h := newHarness(t, adminID, false)
	if rec := h.do(http.MethodGet, "/v1/admin/audit?target=nope", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad target = %d, want 400", rec.Code)
	}
	if rec := h.do(http.MethodGet, "/v1/admin/audit?target="+targetID, ""); rec.Code != http.StatusOK {
		t.Errorf("audit list = %d", rec.Code)
	}
}

// The paper handlers create an account on first use; an admin read must not.
func TestPaperReadsNeedAnExistingAccount(t *testing.T) {
	h := newHarness(t, adminID, true)
	for _, path := range []string{"/paper/account", "/paper/orders", "/paper/fills", "/paper/futures/account", "/paper/futures/positions"} {
		rec := h.do(http.MethodGet, "/v1/admin/users/"+targetID+path, "")
		if rec.Code != http.StatusNotFound || errorCode(t, rec) != CodeNoPaperAccount {
			t.Errorf("GET %s without an account = %d %s, want 404 %s", path, rec.Code, rec.Body.String(), CodeNoPaperAccount)
		}
	}
}

func TestListUsersBotFigures(t *testing.T) {
	h := newHarness(t, adminID, false)
	h.store.sums[targetID] = store.AdminUserSummary{ClerkUserID: targetID, OpenBotPositions: 2, BotTradeCount: 3,
		BotNetPnl: decimal.RequireFromString("-12.5")}
	h.store.sums["user_fresh"] = store.AdminUserSummary{ClerkUserID: "user_fresh"}
	var body struct {
		Users  []UserRow `json:"users"`
		Filter *string   `json:"filter"`
	}
	decodeOK(t, h.do(http.MethodGet, "/v1/admin/users", ""), &body)
	if u := body.Users[0]; u.OpenBotPositions != 2 || u.BotTradeCount != 3 || u.BotNetPnl == nil || *u.BotNetPnl != "-12.5" {
		t.Errorf("target row = %+v", u)
	}
	if u := body.Users[1]; u.BotTradeCount != 0 || u.BotNetPnl != nil {
		t.Errorf("no-trades row = %+v, want null PnL", u)
	}
	if body.Filter != nil {
		t.Errorf("filter echo = %q, want null", *body.Filter)
	}
}

func TestListUsersFilterValidation(t *testing.T) {
	h := newHarness(t, adminID, false)
	for _, q := range []string{"filter=rich", "filter=bot_on&query=alice", "filter=bot_open&query=a", "filter=telegram&query=a"} {
		if rec := h.do(http.MethodGet, "/v1/admin/users?"+q, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, rec.Code)
		}
	}
}

func TestListUsersBannedFilterIsClerks(t *testing.T) {
	h := newHarness(t, adminID, false)
	var body struct {
		Filter *string `json:"filter"`
	}
	decodeOK(t, h.do(http.MethodGet, "/v1/admin/users?filter=banned&query=alice", ""), &body)
	if body.Filter == nil || *body.Filter != FilterBanned {
		t.Errorf("filter echo = %v, want banned", body.Filter)
	}
	if got := h.calls.all(); !slices.Contains(got, "clerk-list:alice:true") || slices.Contains(got, "filter:banned") {
		t.Errorf("calls = %v, want a banned Clerk search and no store filter", got)
	}
}

// Postgres pages a filter: its order and count win, and a user Clerk lost still shows.
func TestListUsersPostgresFilter(t *testing.T) {
	h := newHarness(t, adminID, false)
	h.store.filtered = []string{targetID, "user_gone", adminID}
	h.store.sums["user_gone"] = store.AdminUserSummary{ClerkUserID: "user_gone", BotEnabled: true}
	var body struct {
		Users      []UserRow `json:"users"`
		TotalCount int       `json:"totalCount"`
		Filter     *string   `json:"filter"`
	}
	decodeOK(t, h.do(http.MethodGet, "/v1/admin/users?filter=bot_on", ""), &body)
	var ids []string
	for _, u := range body.Users {
		ids = append(ids, u.ID)
	}
	if !slices.Equal(ids, h.store.filtered) || body.TotalCount != 3 {
		t.Fatalf("ids = %v total %d, want %v total 3", ids, body.TotalCount, h.store.filtered)
	}
	if u := body.Users[1]; !u.ClerkMissing || u.Email != "" || !u.BotEnabled {
		t.Errorf("missing user row = %+v, want clerkMissing with stored data", u)
	}
	if u := body.Users[0]; u.ClerkMissing || u.Email == "" {
		t.Errorf("known user row = %+v", u)
	}
	if body.Filter == nil || *body.Filter != "bot_on" {
		t.Errorf("filter echo = %v", body.Filter)
	}
	h.clerk.listErr = errors.New("clerk down")
	if rec := h.do(http.MethodGet, "/v1/admin/users?filter=bot_on", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("filtered list with clerk down = %d, want 502", rec.Code)
	}
}

func TestOverview(t *testing.T) {
	h := newHarness(t, adminID, false)
	h.store.totals = store.AdminOverviewTotals{BotsEnabled: 2, OpenBotPositions: 2, TelegramLinked: 3, BotTrades: 4,
		BotNetPnl: decimal.RequireFromString("1.25")}
	var body OverviewResponse
	decodeOK(t, h.do(http.MethodGet, "/v1/admin/overview", ""), &body)
	if body.Users == nil || *body.Users != 7 || body.Banned == nil || *body.Banned != 1 || body.BotsEnabled != 2 ||
		body.OpenBotPositions != 2 || body.TelegramLinked != 3 || body.BotNetPnl != "1.25" {
		t.Errorf("overview = %+v", body)
	}

	h.clerk.listErr = errors.New("clerk down")
	body = OverviewResponse{}
	decodeOK(t, h.do(http.MethodGet, "/v1/admin/overview", ""), &body)
	if body.Users != nil || body.Banned != nil || body.TelegramLinked != 3 {
		t.Errorf("overview with clerk down = %+v, want null Clerk counts and the Postgres totals", body)
	}
}

func decodeOK(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatal(err)
	}
}

// fakeTelegramLinks records link revokes in the shared call log; the rest of the store
// interface is never called by a ban.
type fakeTelegramLinks struct {
	telegramapi.Store
	calls *calls
	err   error
}

func (f *fakeTelegramLinks) RevokeLink(_ context.Context, userID string) error {
	if f.err != nil {
		return f.err
	}
	f.calls.add("tg-revoke:" + userID)
	return nil
}

// newBanHarness is newHarness with the Telegram handlers mounted over fake links.
func newBanHarness(t *testing.T, revokeErr error) *harness {
	t.Helper()
	h := newHarness(t, adminID, false)
	h.e = httpx.NewEcho(slog.New(slog.NewTextHandler(io.Discard, nil)))
	tg := telegramapi.New(telegramapi.Options{Store: &fakeTelegramLinks{calls: h.calls, err: revokeErr}})
	g := httpx.V1(h.e).Group("", authtest.OwnerMiddleware(adminID))
	New(Options{AdminIDs: []string{adminID, otherAdm}, Store: h.store, Clerk: h.clerk, Reused: Reused{Telegram: tg}}).Register(g)
	return h
}

func TestBanRevokesTelegramBeforeClerk(t *testing.T) {
	h := newBanHarness(t, nil)
	if rec := h.do(http.MethodPost, "/v1/admin/users/"+targetID+"/ban", ""); rec.Code != http.StatusOK {
		t.Fatalf("ban = %d %s", rec.Code, rec.Body.String())
	}
	want := []string{"audit:user.ban", "bot-off:" + targetID, "tg-revoke:" + targetID, "clerk-ban:" + targetID}
	if got := h.calls.all(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func TestBanRevokeFailureSkipsClerk(t *testing.T) {
	h := newBanHarness(t, errors.New("db down"))
	if rec := h.do(http.MethodPost, "/v1/admin/users/"+targetID+"/ban", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("ban with revoke failing = %d %s, want 500", rec.Code, rec.Body.String())
	}
	want := []string{"audit:user.ban", "bot-off:" + targetID}
	if got := h.calls.all(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v (bot off, Clerk not asked)", got, want)
	}
}
