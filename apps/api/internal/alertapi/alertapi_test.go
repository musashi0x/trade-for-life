package alertapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/alertapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
	"github.com/musashi0x/trade-for-life/apps/api/internal/auth/authtest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const (
	callerID = "user_caller"
	otherID  = "user_other"
)

var epoch = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// fakeStore keeps per-owner alerts and implements the same keyset paging the SQL does, so a
// test can prove both that one account cannot reach another's rows and that paging a fixed
// history returns every alert exactly once.
type fakeStore struct {
	alerts map[string][]store.Alert
}

func newFakeStore() *fakeStore {
	return &fakeStore{alerts: map[string][]store.Alert{}}
}

func (s *fakeStore) add(owner string, alert store.Alert) {
	s.alerts[owner] = append(s.alerts[owner], alert)
}

func (s *fakeStore) AlertHistory(
	_ context.Context, owner string, query store.AlertQuery,
) (store.AlertPage, error) {
	rows := append([]store.Alert(nil), s.alerts[owner]...)
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].FiredAt.Equal(rows[j].FiredAt) {
			return rows[i].FiredAt.After(rows[j].FiredAt)
		}
		return rows[i].ID > rows[j].ID
	})

	page := store.AlertPage{Alerts: []store.Alert{}}
	for _, row := range rows {
		if row.Suppressed && !query.IncludeSuppressed {
			continue
		}
		if !query.Cursor.Zero() && !before(row, query.Cursor) {
			continue
		}
		if len(page.Alerts) == query.Limit {
			page.HasMore = true
			break
		}
		page.Alerts = append(page.Alerts, row)
	}
	if page.HasMore {
		last := page.Alerts[len(page.Alerts)-1]
		page.Next = store.AlertCursor{FiredAt: last.FiredAt, ID: last.ID}
	}
	return page, nil
}

// before is the row comparison (fired_at, id) < (cursor.fired_at, cursor.id).
func before(row store.Alert, cursor store.AlertCursor) bool {
	if !row.FiredAt.Equal(cursor.FiredAt) {
		return row.FiredAt.Before(cursor.FiredAt)
	}
	return row.ID < cursor.ID
}

func (s *fakeStore) UnreadAlertCount(_ context.Context, owner string) (int, error) {
	count := 0
	for _, row := range s.alerts[owner] {
		if row.ReadAt == nil && !row.Suppressed {
			count++
		}
	}
	return count, nil
}

func (s *fakeStore) MarkAlertRead(_ context.Context, owner, id string) (bool, error) {
	for i, row := range s.alerts[owner] {
		if row.ID != id {
			continue
		}
		if row.ReadAt == nil {
			read := epoch
			s.alerts[owner][i].ReadAt = &read
		}
		return true, nil
	}
	return false, nil
}

func (s *fakeStore) MarkAlertsRead(_ context.Context, owner string, ids []string) (int, error) {
	wanted := map[string]struct{}{}
	for _, id := range ids {
		wanted[id] = struct{}{}
	}

	changed := 0
	for i, row := range s.alerts[owner] {
		if _, ok := wanted[row.ID]; !ok || row.ReadAt != nil {
			continue
		}
		read := epoch
		s.alerts[owner][i].ReadAt = &read
		changed++
	}
	return changed, nil
}

func (s *fakeStore) MarkAllAlertsRead(_ context.Context, owner string) (int, error) {
	changed := 0
	for i, row := range s.alerts[owner] {
		if row.ReadAt != nil {
			continue
		}
		read := epoch
		s.alerts[owner][i].ReadAt = &read
		changed++
	}
	return changed, nil
}

// newServer mounts the endpoints behind a stub that puts the given owner on the context,
// standing in for a verified Clerk token.
func newServer(t *testing.T, alertStore alertapi.Store, owner string) *echo.Echo {
	t.Helper()

	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	e := httpx.NewEcho(logger)

	group := httpx.V1(e)
	if owner != "" {
		group.Use(authtest.OwnerMiddleware(owner))
	}
	alertapi.New(alertapi.Options{Store: alertStore, Logger: logger}).Register(group)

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

// alertAt builds a delivered alert. The identifier is deterministic so a test can name a
// specific row.
func alertAt(id string, firedAt time.Time) store.Alert {
	return store.Alert{
		ID:             id,
		Type:           alerts.MtfTrend,
		Symbol:         "BTCUSDT",
		Timeframes:     []indicators.Timeframe{indicators.TF1h, indicators.TF4h},
		Direction:      indicators.DirectionUp,
		CandleOpenTime: firedAt.UnixMilli(),
		Price:          60_000,
		FiredAt:        firedAt,
		CycleID:        "cycle-1",
	}
}

// The central property: an account sees its own alerts and no one else's, and no request
// parameter changes which account a handler reads.
func TestHistoryIsScopedToTheVerifiedCaller(t *testing.T) {
	alertStore := newFakeStore()
	alertStore.add(callerID, alertAt("a1", epoch))
	alertStore.add(otherID, alertAt("b1", epoch))
	alertStore.add(otherID, alertAt("b2", epoch.Add(time.Minute)))

	e := newServer(t, alertStore, callerID)

	recorder := do(e, http.MethodGet, "/v1/alerts?clerk_user_id="+otherID, "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	body := decode[alertapi.HistoryResponse](t, recorder)
	if len(body.Alerts) != 1 || body.Alerts[0].ID != "a1" {
		t.Errorf("alerts = %v, want the caller's own row — another account's alerts were served",
			ids(body.Alerts))
	}
	if body.UnreadCount != 1 {
		t.Errorf("unreadCount = %d, want the caller's own count", body.UnreadCount)
	}
}

// A mark-read must not reach another account's rows either, whatever the request says.
func TestMarkReadCannotTouchAnotherAccount(t *testing.T) {
	alertStore := newFakeStore()
	alertStore.add(otherID, alertAt("b1", epoch))

	e := newServer(t, alertStore, callerID)

	recorder := do(e, http.MethodPost, "/v1/alerts/"+
		"00000000-0000-0000-0000-000000000001/read?clerk_user_id="+otherID, "")
	if recorder.Code != http.StatusNotFound {
		t.Errorf("single mark-read status = %d, want 404 (%s)", recorder.Code, recorder.Body.String())
	}

	recorder = do(e, http.MethodPost, "/v1/alerts/read?clerk_user_id="+otherID,
		`{"ids":["b1"],"clerkUserId":"`+otherID+`"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("bulk mark-read status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	if alertStore.alerts[otherID][0].ReadAt != nil {
		t.Error("another account's alert was marked read")
	}

	recorder = do(e, http.MethodPost, "/v1/alerts/read?clerk_user_id="+otherID, `{"all":true}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("mark-all status = %d, want 200", recorder.Code)
	}
	if alertStore.alerts[otherID][0].ReadAt != nil {
		t.Error("mark-all cleared another account's unread state")
	}
}

// Paging a history that is not changing must return every alert exactly once. A cursor on a
// key the order does not use is how that stops being true.
func TestPagingCoversEveryAlertExactlyOnce(t *testing.T) {
	alertStore := newFakeStore()

	const total = 47
	for i := range total {
		// Every third alert shares its timestamp with its neighbour, which is what a single
		// transaction raising several alerts produces. Without the identifier tie-break the
		// cursor cannot address a position inside such a group.
		firedAt := epoch.Add(time.Duration(i/3) * time.Minute)
		alertStore.add(callerID, alertAt(fmt.Sprintf("alert-%02d", i), firedAt))
	}

	e := newServer(t, alertStore, callerID)

	seen := map[string]int{}
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > total {
			t.Fatal("paging did not terminate")
		}

		target := "/v1/alerts?limit=7"
		if cursor != "" {
			target += "&cursor=" + cursor
		}
		recorder := do(e, http.MethodGet, target, "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
		}

		body := decode[alertapi.HistoryResponse](t, recorder)
		for _, alert := range body.Alerts {
			seen[alert.ID]++
		}
		if body.NextCursor == "" {
			break
		}
		if len(body.Alerts) == 0 {
			t.Fatal("a cursor was issued for a page with nothing on it")
		}
		cursor = body.NextCursor
	}

	if len(seen) != total {
		t.Errorf("saw %d distinct alerts across all pages, want %d — paging skipped rows",
			len(seen), total)
	}
	for id, count := range seen {
		if count != 1 {
			t.Errorf("%s was served %d times — paging repeated a row", id, count)
		}
	}
}

// The pages have to come back newest first, because that is the order the feed renders and a
// client that had to re-sort would be re-sorting a page rather than the history.
func TestHistoryIsNewestFirst(t *testing.T) {
	alertStore := newFakeStore()
	for i := range 5 {
		alertStore.add(callerID, alertAt(fmt.Sprintf("alert-%d", i), epoch.Add(time.Duration(i)*time.Minute)))
	}

	e := newServer(t, alertStore, callerID)
	body := decode[alertapi.HistoryResponse](t, do(e, http.MethodGet, "/v1/alerts", ""))

	for i := 1; i < len(body.Alerts); i++ {
		if body.Alerts[i].FiredAt.After(body.Alerts[i-1].FiredAt) {
			t.Fatalf("alerts are not newest first: %v", ids(body.Alerts))
		}
	}
}

// An unreadable cursor is a rejection, not a silent reset: serving page one would look to a
// client like the feed had emptied and refilled.
func TestAnInvalidCursorIsRejected(t *testing.T) {
	alertStore := newFakeStore()
	alertStore.add(callerID, alertAt("a1", epoch))
	e := newServer(t, alertStore, callerID)

	for _, cursor := range []string{"nonsense", "bm9uc2Vuc2U", "MTIzNDo"} {
		recorder := do(e, http.MethodGet, "/v1/alerts?cursor="+cursor, "")
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("cursor %q: status = %d, want 400 (%s)",
				cursor, recorder.Code, recorder.Body.String())
			continue
		}
		body := decode[httpx.ErrorResponse](t, recorder)
		if body.Error.Details["field"] != "cursor" {
			t.Errorf("cursor %q: details did not name the field: %+v", cursor, body.Error.Details)
		}
	}
}

func TestLimitIsBounded(t *testing.T) {
	e := newServer(t, newFakeStore(), callerID)

	for _, limit := range []string{"0", "-1", "201", "many"} {
		recorder := do(e, http.MethodGet, "/v1/alerts?limit="+limit, "")
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("limit %q: status = %d, want 400", limit, recorder.Code)
		}
	}
}

// A suppressed alert was withheld by a cooldown or a mute. Serving it in the default feed
// later would deliver exactly what those existed to hold back, and counting it as unread
// would put a badge on it.
func TestSuppressedAlertsAreWithheldUnlessAskedFor(t *testing.T) {
	alertStore := newFakeStore()
	alertStore.add(callerID, alertAt("delivered", epoch))

	muted := alertAt("muted", epoch.Add(time.Minute))
	muted.Suppressed = true
	muted.SuppressedReason = alerts.ReasonMuted
	alertStore.add(callerID, muted)

	e := newServer(t, alertStore, callerID)

	body := decode[alertapi.HistoryResponse](t, do(e, http.MethodGet, "/v1/alerts", ""))
	if len(body.Alerts) != 1 || body.Alerts[0].ID != "delivered" {
		t.Errorf("default feed = %v, want only the delivered alert", ids(body.Alerts))
	}
	if body.UnreadCount != 1 {
		t.Errorf("unreadCount = %d, want 1 — a suppressed alert was counted", body.UnreadCount)
	}

	body = decode[alertapi.HistoryResponse](t,
		do(e, http.MethodGet, "/v1/alerts?includeSuppressed=true", ""))
	if len(body.Alerts) != 2 {
		t.Fatalf("with includeSuppressed = %v, want both", ids(body.Alerts))
	}
	if body.Alerts[0].SuppressedReason != alerts.ReasonMuted {
		t.Errorf("the reason was not served: %+v", body.Alerts[0])
	}
}

func TestMarkingOneReadDropsTheUnreadCount(t *testing.T) {
	alertStore := newFakeStore()
	alertStore.add(callerID, alertAt("a1", epoch))
	alertStore.add(callerID, alertAt("a2", epoch.Add(time.Minute)))

	e := newServer(t, alertStore, callerID)

	recorder := do(e, http.MethodPost, "/v1/alerts/a1/read", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}
	body := decode[alertapi.UnreadResponse](t, recorder)
	if body.UnreadCount != 1 {
		t.Errorf("unreadCount = %d, want 1", body.UnreadCount)
	}
	if body.MarkedRead == nil || *body.MarkedRead != 1 {
		t.Errorf("markedRead = %v, want 1", body.MarkedRead)
	}

	// A retry is the caller's intent already satisfied, so it must not start failing.
	recorder = do(e, http.MethodPost, "/v1/alerts/a1/read", "")
	if recorder.Code != http.StatusOK {
		t.Errorf("repeat status = %d, want 200", recorder.Code)
	}
}

func TestMarkAllReadClearsTheCount(t *testing.T) {
	alertStore := newFakeStore()
	for i := range 3 {
		alertStore.add(callerID, alertAt(fmt.Sprintf("a%d", i), epoch.Add(time.Duration(i)*time.Minute)))
	}

	e := newServer(t, alertStore, callerID)

	body := decode[alertapi.UnreadResponse](t,
		do(e, http.MethodPost, "/v1/alerts/read", `{"all":true}`))
	if body.UnreadCount != 0 {
		t.Errorf("unreadCount = %d, want 0", body.UnreadCount)
	}
	if body.MarkedRead == nil || *body.MarkedRead != 3 {
		t.Errorf("markedRead = %v, want 3", body.MarkedRead)
	}
}

// The destructive reading of an empty body is "mark everything", and a client bug that sent
// no identifiers would then clear an account's unread state unrecoverably.
func TestBulkMarkReadRequiresAnExplicitChoice(t *testing.T) {
	alertStore := newFakeStore()
	alertStore.add(callerID, alertAt("a1", epoch))

	e := newServer(t, alertStore, callerID)

	for _, body := range []string{`{}`, `{"ids":[]}`, `{"all":false}`, `{"all":false,"ids":[]}`} {
		recorder := do(e, http.MethodPost, "/v1/alerts/read", body)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("body %s: status = %d, want 400 (%s)", body, recorder.Code, recorder.Body.String())
		}
	}

	if alertStore.alerts[callerID][0].ReadAt != nil {
		t.Error("a request that named nothing still marked an alert read")
	}
}

// Without the middleware there is no verified owner, and a handler must refuse rather than
// operate on an empty owner key that every account's rows would be scoped to.
func TestEndpointsRefuseWithoutAVerifiedOwner(t *testing.T) {
	alertStore := newFakeStore()
	alertStore.add("", alertAt("LEAKED", epoch))
	e := newServer(t, alertStore, "")

	requests := []struct{ method, target, body string }{
		{http.MethodGet, "/v1/alerts", ""},
		{http.MethodGet, "/v1/alerts/unread", ""},
		{http.MethodPost, "/v1/alerts/read", `{"all":true}`},
		{http.MethodPost, "/v1/alerts/LEAKED/read", ""},
	}
	for _, request := range requests {
		recorder := do(e, request.method, request.target, request.body)
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", request.method, request.target, recorder.Code)
		}
		if bytes.Contains(recorder.Body.Bytes(), []byte("LEAKED")) {
			t.Errorf("%s %s: served rows scoped to the empty owner", request.method, request.target)
		}
	}
	if alertStore.alerts[""][0].ReadAt != nil {
		t.Error("an unauthenticated request changed read state")
	}
}

func ids(alerts []alertapi.Alert) []string {
	out := make([]string, len(alerts))
	for i, alert := range alerts {
		out[i] = alert.ID
	}
	return out
}
