package clienterrors_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth/authtest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/clienterrors"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// harness mounts the endpoint and captures what it logs, which is the only output this
// endpoint has: the response body says nothing about what was recorded.
type harness struct {
	echo *echo.Echo
	logs *bytes.Buffer
}

func newHarness(t *testing.T, opts clienterrors.Options, owner string) *harness {
	t.Helper()

	logs := &bytes.Buffer{}
	// Warn rather than debug: the access log's per-request info line would otherwise be
	// counted by the tests that assert on how many lines a report produces.
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelWarn, Writer: logs,
	})

	opts.Logger = logger
	e := httpx.NewEcho(logger)
	group := httpx.V1(e)
	if owner != "" {
		group.Use(authtest.OwnerMiddleware(owner))
	}
	clienterrors.New(opts).Register(group)

	return &harness{echo: e, logs: logs}
}

func newReportRequest(body string) *http.Request {
	request := httptest.NewRequest(
		http.MethodPost, "/v1/client-errors", strings.NewReader(body))
	request.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	return request
}

func (h *harness) serve(request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	h.echo.ServeHTTP(recorder, request)
	return recorder
}

// post sends a report from the given address. An empty address takes httptest's default.
func (h *harness) post(body, address string) *httptest.ResponseRecorder {
	request := newReportRequest(body)
	if address != "" {
		request.RemoteAddr = address + ":54321"
	}
	return h.serve(request)
}

// lines returns every log record emitted so far, parsed. A record that does not parse is a
// failure in itself: the whole point of the endpoint is that it cannot break the format.
func (h *harness) lines(t *testing.T) []map[string]any {
	t.Helper()

	var records []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(h.logs.String()), "\n") {
		if raw == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, raw)
		}
		records = append(records, record)
	}
	return records
}

func (h *harness) only(t *testing.T) map[string]any {
	t.Helper()

	records := h.lines(t)
	if len(records) != 1 {
		t.Fatalf("emitted %d log lines, want exactly 1:\n%s", len(records), h.logs.String())
	}
	return records[0]
}

// The central property of this endpoint. A report whose message is newlines and JSON-shaped
// text must not be able to forge a second log line, because a forged line is indistinguishable
// from one the server wrote about itself.
func TestForgedContentProducesOneLineWithTheContentAsAnAttribute(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	forged := "boom\n" +
		`{"time":"2026-01-01T00:00:00Z","level":"ERROR","msg":"database is on fire"}` + "\n" +
		`{"level":"ERROR","msg":"deploy rolled back"}`

	payload, err := json.Marshal(map[string]any{"message": forged, "stack": "at x\nat y"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if recorder := h.post(string(payload), ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}

	record := h.only(t)
	if record["msg"] != "client error report" {
		t.Errorf("msg = %q; report content reached the log message", record["msg"])
	}
	if record["client_message"] != forged {
		t.Errorf("client_message = %q, want the reported text verbatim", record["client_message"])
	}
	if record["level"] == "ERROR" {
		t.Error("a client report was logged at error level, which anyone can then trigger")
	}
	if record["client_originated"] != true {
		t.Error("the line is not marked client-originated, so it cannot be filtered out")
	}
}

// The fields a report may carry are exactly the ones in the contract. Everything else has
// nowhere to land, which is what stops a well-meaning client from posting its session token,
// its local storage, or the body of the request that failed.
func TestFieldsOutsideTheSchemaAreDropped(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	body := `{
		"message": "render failed",
		"token": "eyJhbGciOiJSUzI1NiJ9.secret-session-token",
		"localStorage": {"tfl.watchlist": ["BTCUSDT", "ETHUSDT"]},
		"watchlist": ["SOLUSDT"],
		"responseBody": {"symbols": ["BTCUSDT"]},
		"accountId": "user_someone_else"
	}`

	if recorder := h.post(body, ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}

	output := h.logs.String()
	for _, leaked := range []string{
		"secret-session-token", "tfl.watchlist", "SOLUSDT", "user_someone_else",
	} {
		if strings.Contains(output, leaked) {
			t.Errorf("%q reached the log line:\n%s", leaked, output)
		}
	}

	record := h.only(t)
	if _, ok := record["account_id"]; ok {
		t.Error("an identity supplied in the body became the account of the report")
	}
}

// A signed-out visitor is the case this endpoint exists for, so a report with no session
// must still be recorded.
func TestAnonymousReportsAreAccepted(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	if recorder := h.post(`{"message":"boom"}`, ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}
	if _, ok := h.only(t)["account_id"]; ok {
		t.Error("an anonymous report was attributed to an account")
	}
}

// The account is the verified one whatever the body says.
func TestAccountComesFromTheVerifiedSession(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "user_verified")

	body := `{"message":"boom","accountId":"user_attacker","clerk_user_id":"user_attacker"}`
	if recorder := h.post(body, ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}

	if account := h.only(t)["account_id"]; account != "user_verified" {
		t.Errorf("account_id = %v, want the verified subject", account)
	}
}

func TestOversizedReportIsRefused(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	body := `{"message":"` + strings.Repeat("a", 32<<10) + `"}`
	recorder := h.post(body, "")
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (%s)", recorder.Code, recorder.Body.String())
	}
	if len(h.lines(t)) != 0 {
		t.Errorf("a refused report still produced log volume:\n%s", h.logs.String())
	}

	var envelope httpx.ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.Error.Code != httpx.CodePayloadTooLarge {
		t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodePayloadTooLarge)
	}
}

func TestLongFieldsAreTruncatedAndMarked(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	payload, err := json.Marshal(map[string]any{
		"message": strings.Repeat("m", 4000),
		"stack":   strings.Repeat("s", 200),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if recorder := h.post(string(payload), ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}

	record := h.only(t)
	message, _ := record["client_message"].(string)
	if len(message) >= 4000 {
		t.Errorf("message was not truncated: %d bytes", len(message))
	}
	if !strings.HasSuffix(message, clienterrors.TruncationMarker) {
		t.Error("a truncated message carries no marker, so a cut stack reads as a complete one")
	}
	if record["client_truncated"] != true {
		t.Error("client_truncated is not set on a truncated report")
	}
	if stack, _ := record["client_stack"].(string); strings.Contains(stack, clienterrors.TruncationMarker) {
		t.Error("a field under the limit was marked as truncated")
	}
}

// Truncation must not cut a rune in half: the JSON handler would replace the fragment, and
// the non-ASCII text is often the reason the report is worth reading.
func TestTruncationKeepsValidUTF8(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	payload, err := json.Marshal(map[string]any{"message": strings.Repeat("é", 2000)})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if recorder := h.post(string(payload), ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}

	message, _ := h.only(t)["client_message"].(string)
	if strings.ContainsRune(strings.TrimSuffix(message, clienterrors.TruncationMarker), '�') {
		t.Errorf("truncation produced invalid UTF-8: %q", message)
	}
}

func TestMessageIsRequired(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	for _, body := range []string{`{}`, `{"message":"   "}`, `{"stack":"at x"}`} {
		recorder := h.post(body, "")
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", body, recorder.Code)
		}
	}
	if len(h.lines(t)) != 0 {
		t.Errorf("a rejected report still produced log volume:\n%s", h.logs.String())
	}
}

// The count is telemetry, so an implausible one is clamped rather than allowed to lose the
// report it describes.
func TestOccurrenceCountIsNormalized(t *testing.T) {
	for _, tc := range []struct {
		reported int
		want     float64
	}{
		{reported: 0, want: 1},
		{reported: -5, want: 1},
		{reported: 7, want: 7},
		{reported: 1 << 30, want: 100_000},
	} {
		h := newHarness(t, clienterrors.Options{}, "")
		payload, err := json.Marshal(map[string]any{"message": "boom", "count": tc.reported})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if recorder := h.post(string(payload), ""); recorder.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", recorder.Code)
		}
		if got := h.only(t)["client_count"]; got != tc.want {
			t.Errorf("count %d recorded as %v, want %v", tc.reported, got, tc.want)
		}
	}
}

// A correlation identifier that could not have come from this API is dropped rather than
// taken as a reason to refuse the report.
func TestUnsafeCorrelationIdentifierIsDroppedNotRejected(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	body := `{"message":"boom","requestId":"abc\ndef {\"level\":\"ERROR\"}"}`
	if recorder := h.post(body, ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}
	if _, ok := h.only(t)["client_request_id"]; ok {
		t.Error("an unusable correlation identifier was recorded")
	}
}

func TestCorrelationIdentifierIsRecorded(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	body := `{"message":"boom","requestId":"01HZY-3f2a_9.b"}`
	if recorder := h.post(body, ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}
	if got := h.only(t)["client_request_id"]; got != "01HZY-3f2a_9.b" {
		t.Errorf("client_request_id = %v, want the reported identifier", got)
	}
}

// The limit has to contain one caller rather than the endpoint: a flood is only survivable
// if everyone else keeps being heard while it runs.
func TestFloodFromOneAddressDoesNotAffectOtherCallers(t *testing.T) {
	h := newHarness(t, clienterrors.Options{
		AddressRateLimitPerMinute: 60,
		AddressRateLimitBurst:     3,
	}, "")

	var rejected int
	for i := 0; i < 50; i++ {
		if h.post(`{"message":"flood"}`, "203.0.113.9").Code == http.StatusTooManyRequests {
			rejected++
		}
	}
	if rejected == 0 {
		t.Fatal("a 50-report flood was never rate limited")
	}

	recorder := h.post(`{"message":"from another caller"}`, "198.51.100.4")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("second caller status = %d, want 202 (%s)", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Retry-After") != "" {
		t.Error("a caller who sent one report was told to back off")
	}

	var found bool
	for _, record := range h.lines(t) {
		if record["client_message"] == "from another caller" {
			found = true
		}
	}
	if !found {
		t.Error("the flood suppressed logging for a different address")
	}
}

// The rejection has to tell the reporter how long to wait, or every client invents its own
// answer and the fastest one wins.
func TestRateLimitedReportCarriesRetryAfter(t *testing.T) {
	h := newHarness(t, clienterrors.Options{
		AddressRateLimitPerMinute: 60,
		AddressRateLimitBurst:     1,
	}, "")

	h.post(`{"message":"one"}`, "203.0.113.9")
	recorder := h.post(`{"message":"two"}`, "203.0.113.9")
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", recorder.Code)
	}
	if recorder.Header().Get("Retry-After") == "" {
		t.Error("a 429 carried no Retry-After")
	}
}

// The account limit is keyed on the verified subject, so one account cannot spend the
// allowance of an address it happens to share.
func TestAccountLimitAppliesToTheVerifiedAccount(t *testing.T) {
	h := newHarness(t, clienterrors.Options{
		AccountRateLimitPerMinute: 60,
		AccountRateLimitBurst:     2,
	}, "user_verified")

	var rejected int
	for i := 0; i < 20; i++ {
		// A different address each time: without the account limit every one of these would
		// land in a fresh bucket and none would be refused.
		address := "203.0.113." + string(rune('0'+i%10))
		if h.post(`{"message":"flood"}`, address).Code == http.StatusTooManyRequests {
			rejected++
		}
	}
	if rejected == 0 {
		t.Error("an account spread across addresses was never limited")
	}
}

func TestResponseIsTheAcceptedEnvelope(t *testing.T) {
	h := newHarness(t, clienterrors.Options{}, "")

	recorder := h.post(`{"message":"boom"}`, "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", recorder.Code)
	}

	var body clienterrors.AcceptedResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, recorder.Body.String())
	}
	if !body.Recorded {
		t.Error("recorded = false on an accepted report")
	}
}

// Guards the assumption the harness rests on: nothing in this package writes to the default
// logger, so a report cannot escape the capture buffer in a test.
func TestReportUsesTheRequestScopedLogger(t *testing.T) {
	previous := slog.Default()
	slog.SetDefault(logging.New(logging.Options{
		Service: "default", Level: slog.LevelDebug, Writer: io.Discard,
	}))
	t.Cleanup(func() { slog.SetDefault(previous) })

	h := newHarness(t, clienterrors.Options{}, "")
	h.post(`{"message":"boom"}`, "")

	record := h.only(t)
	if _, ok := record["request_id"]; !ok {
		t.Error("the report line carries no request_id, so it cannot be correlated")
	}
}
