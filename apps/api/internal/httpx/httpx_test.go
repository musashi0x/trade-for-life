package httpx_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

func newServer(t *testing.T) (*echo.Echo, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := logging.New(logging.Options{Service: "test", Level: slog.LevelDebug, Writer: &logs})
	return httpx.NewEcho(logger), &logs
}

func do(e *echo.Echo, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) httpx.ErrorResponse {
	t.Helper()
	var body httpx.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
	}
	return body
}

func TestValidationFailureIsStructured(t *testing.T) {
	e, _ := newServer(t)
	httpx.V1(e).GET("/klines", func(c echo.Context) error {
		return httpx.NewError(http.StatusBadRequest, httpx.CodeInvalidTimeframe,
			"unsupported timeframe").WithDetail("field", "timeframe").WithDetail("value", "3m")
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "/v1/klines", nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	body := decodeError(t, rec)
	if body.Error.Code != httpx.CodeInvalidTimeframe {
		t.Errorf("code = %q, want %q", body.Error.Code, httpx.CodeInvalidTimeframe)
	}
	if body.Error.Details["field"] != "timeframe" {
		t.Errorf("details.field = %v, want timeframe", body.Error.Details["field"])
	}
}

// An unexpected failure must tell the client nothing about internals while telling the
// logs everything, joined by a correlation identifier the user can quote.
func TestInternalFailureIsOpaqueButTraceable(t *testing.T) {
	e, logs := newServer(t)
	httpx.V1(e).GET("/boom", func(c echo.Context) error {
		return httpx.Internal(errSecret)
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "/v1/boom", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "pq: relation \"users\"") {
		t.Errorf("internal detail leaked to the client: %s", rec.Body.String())
	}

	body := decodeError(t, rec)
	requestID, ok := body.Error.Details["request_id"].(string)
	if !ok || requestID == "" {
		t.Fatalf("expected a request_id in details, got %v", body.Error.Details)
	}
	if !strings.Contains(logs.String(), requestID) {
		t.Errorf("request_id %q from the response does not appear in the logs", requestID)
	}
	if !strings.Contains(logs.String(), "relation") {
		t.Errorf("expected the underlying cause in the logs, got %s", logs.String())
	}
}

func TestPanicBecomesEnvelopedFiveHundred(t *testing.T) {
	e, logs := newServer(t)
	httpx.V1(e).GET("/panic", func(c echo.Context) error {
		panic("handler exploded")
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "/v1/panic", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := decodeError(t, rec)
	if body.Error.Code != httpx.CodeInternal {
		t.Errorf("code = %q, want %q", body.Error.Code, httpx.CodeInternal)
	}
	// The stack belongs in the logs, never in the response.
	if strings.Contains(rec.Body.String(), "goroutine") {
		t.Errorf("stack trace leaked to the client: %s", rec.Body.String())
	}
	if !strings.Contains(logs.String(), "handler panicked") {
		t.Errorf("expected the panic in the logs, got %s", logs.String())
	}
}

// A path under an unimplemented version must 404 through the envelope rather than falling
// through to a version that does exist.
func TestUnknownVersionIsRejected(t *testing.T) {
	e, _ := newServer(t)
	httpx.V1(e).GET("/universe", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"ok": "yes"})
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "/v2/universe", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	body := decodeError(t, rec)
	if body.Error.Code != httpx.CodeNotFound {
		t.Errorf("code = %q, want %q", body.Error.Code, httpx.CodeNotFound)
	}
}

func TestCorrelationIdentifierIsSharedAcrossLinesAndReturned(t *testing.T) {
	e, logs := newServer(t)
	httpx.V1(e).GET("/multi", func(c echo.Context) error {
		httpx.LoggerFrom(c).Info("first")
		httpx.LoggerFrom(c).Info("second")
		return c.NoContent(http.StatusNoContent)
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "/v1/multi", nil))

	requestID := rec.Header().Get(httpx.RequestIDHeader)
	if requestID == "" {
		t.Fatal("expected the correlation identifier to be echoed back")
	}
	if got := strings.Count(logs.String(), requestID); got < 3 {
		t.Errorf("request_id appears on %d lines, want every line (>= 3): %s", got, logs.String())
	}
}

func TestInboundCorrelationIdentifierIsAdopted(t *testing.T) {
	e, _ := newServer(t)
	httpx.V1(e).GET("/adopt", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })

	req := httptest.NewRequest(http.MethodGet, "/v1/adopt", nil)
	req.Header.Set(httpx.RequestIDHeader, "req_from_the_edge")
	rec := do(e, req)

	if got := rec.Header().Get(httpx.RequestIDHeader); got != "req_from_the_edge" {
		t.Errorf("request id = %q, want the inbound value", got)
	}
}

// The inbound identifier is attacker-controlled and lands in every log line for the
// request, so anything that could forge a log line or flood output is rejected in favour
// of a generated one.
func TestHostileCorrelationIdentifierIsRejected(t *testing.T) {
	cases := map[string]string{
		"newline injection": "abc\n{\"level\":\"error\",\"msg\":\"forged\"}",
		"carriage return":   "abc\rdef",
		"quotes":            `abc"def`,
		"spaces":            "abc def",
		"too long":          strings.Repeat("a", 129),
	}

	for name, hostile := range cases {
		t.Run(name, func(t *testing.T) {
			e, logs := newServer(t)
			httpx.V1(e).GET("/x", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })

			req := httptest.NewRequest(http.MethodGet, "/v1/x", nil)
			req.Header.Set(httpx.RequestIDHeader, hostile)
			rec := do(e, req)

			if got := rec.Header().Get(httpx.RequestIDHeader); got == hostile {
				t.Errorf("hostile identifier %q was adopted", hostile)
			}
			if strings.Contains(logs.String(), "forged") {
				t.Errorf("log forgery succeeded: %s", logs.String())
			}
		})
	}
}

func TestOversizedBodyIsRejected(t *testing.T) {
	e, _ := newServer(t)
	httpx.V1(e).POST("/upload", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })

	req := httptest.NewRequest(http.MethodPost, "/v1/upload", strings.NewReader(strings.Repeat("x", 2<<20)))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := do(e, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if body := decodeError(t, rec); body.Error.Code != httpx.CodePayloadTooLarge {
		t.Errorf("code = %q, want %q", body.Error.Code, httpx.CodePayloadTooLarge)
	}
}

// A handled rejection must not be logged at error level, or querying for errors stops
// being a usable signal.
func TestClientErrorsAreNotLoggedAtErrorLevel(t *testing.T) {
	e, logs := newServer(t)
	httpx.V1(e).GET("/missing", func(c echo.Context) error {
		return httpx.NotFound("no such symbol")
	})

	do(e, httptest.NewRequest(http.MethodGet, "/v1/missing", nil))

	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		if record["level"] == "ERROR" {
			t.Errorf("a 404 produced an error-level line: %s", line)
		}
	}
}

func TestNotFoundDoesNotDiscloseExistence(t *testing.T) {
	e, _ := newServer(t)
	httpx.V1(e).GET("/alerts/:id", func(c echo.Context) error {
		// The resource exists but belongs to someone else.
		return httpx.NotFound("alert not found")
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "/v1/alerts/someone-elses-id", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "forbidden") {
		t.Errorf("response hints the resource exists: %s", rec.Body.String())
	}
}

var errSecret = &testError{msg: `pq: relation "users" does not exist`}

type testError struct{ msg string }

func (e *testError) Error() string { return e.msg }
