package logging_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// theToken is the value that must never appear in output, whatever route it takes in.
const theToken = "sess_2xKp9QwErTyUiOpAsDfGhJkLzXcVbNm1234567890"

func newTestLogger(t *testing.T) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	return logging.New(logging.Options{Service: "test", Level: slog.LevelDebug, Writer: &buf}), &buf
}

func TestOutputIsSingleLineJSONWithRequiredFields(t *testing.T) {
	logger, buf := newTestLogger(t)
	logger.Info("hello")

	out := buf.String()
	if strings.Count(strings.TrimRight(out, "\n"), "\n") != 0 {
		t.Fatalf("expected a single line, got %q", out)
	}

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("output is not valid JSON: %v (%q)", err, out)
	}
	for _, key := range []string{"time", "level", "msg", "service"} {
		if _, ok := record[key]; !ok {
			t.Errorf("missing required field %q in %q", key, out)
		}
	}
	if record["service"] != "test" {
		t.Errorf("service = %v, want test", record["service"])
	}
}

// A bearer token must not survive being logged, no matter which sensitive key carries it.
// This is the guard the design calls for: redaction lives in the handler, so a call site
// cannot leak a credential by forgetting to sanitise it first.
func TestBearerTokenNeverReachesOutput(t *testing.T) {
	keys := []string{
		"authorization", "Authorization", "AUTHORIZATION",
		"token", "session_token", "access_token", "refresh_token",
		"cookie", "Set-Cookie", "api_key", "apikey", "X-Api-Key",
		"secret", "password", "credentials", "signature",
	}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			logger, buf := newTestLogger(t)
			logger.Info("request received", slog.String(key, "Bearer "+theToken))

			if strings.Contains(buf.String(), theToken) {
				t.Fatalf("token leaked under key %q: %s", key, buf.String())
			}
			if !strings.Contains(buf.String(), logging.Redacted) {
				t.Fatalf("expected %q marker under key %q, got %s", logging.Redacted, key, buf.String())
			}
		})
	}
}

func TestNestedAttributesAreRedacted(t *testing.T) {
	logger, buf := newTestLogger(t)
	logger.Info("nested", slog.Group("request", slog.String("authorization", theToken)))

	if strings.Contains(buf.String(), theToken) {
		t.Fatalf("token leaked from a nested group: %s", buf.String())
	}
}

func TestRequestHeadersAreRedacted(t *testing.T) {
	logger, buf := newTestLogger(t)

	header := http.Header{}
	header.Set("Authorization", "Bearer "+theToken)
	header.Set("Cookie", "__session="+theToken)
	header.Set("User-Agent", "trade-for-life-test")
	header.Set("X-Request-Id", "req_123")

	logger.Info("inbound", slog.Any("headers", logging.SafeHeaders(header)))

	out := buf.String()
	if strings.Contains(out, theToken) {
		t.Fatalf("token leaked through headers: %s", out)
	}
	// Header names stay: knowing a request carried an Authorization header is diagnostic,
	// its contents are a credential.
	for _, want := range []string{"Authorization", "Cookie", "trade-for-life-test", "req_123"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q to survive redaction, got %s", want, out)
		}
	}
}

func TestConnectionStringsKeepHostAndDropCredentials(t *testing.T) {
	logger, buf := newTestLogger(t)
	logger.Error("dependency unreachable",
		slog.String("database_url", "postgres://app:hunter2@db.internal:5432/tfl?sslmode=require"),
		slog.String("redis_url", "redis://default:s3cr3t@cache.internal:6379"),
	)

	out := buf.String()
	for _, secret := range []string{"hunter2", "s3cr3t", "sslmode"} {
		if strings.Contains(out, secret) {
			t.Errorf("credential %q leaked: %s", secret, out)
		}
	}
	// The host must survive, or the line cannot say which dependency failed.
	for _, want := range []string{"db.internal:5432", "cache.internal:6379"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected host %q to survive, got %s", want, out)
		}
	}
}

func TestRedactURL(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"no scheme", "notaurl", logging.Redacted},
		{"with credentials", "postgres://u:p@h:5432/db", "postgres://" + logging.Redacted + "@h:5432/db"},
		{"without credentials", "redis://h:6379", "redis://" + logging.Redacted + "@h:6379"},
		{"query stripped", "postgres://u:p@h/db?password=x", "postgres://" + logging.Redacted + "@h/db"},
		{"at sign in password", "postgres://u:p@ss@h/db", "postgres://" + logging.Redacted + "@h/db"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := logging.RedactURL(tc.in); got != tc.want {
				t.Errorf("RedactURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// Measured quantities must serialize as JSON numbers, because the platform's log queries
// support numeric comparison only on numbers. A duration formatted into a string is not
// filterable by range.
func TestNumericAttributesSerializeAsNumbers(t *testing.T) {
	logger, buf := newTestLogger(t)
	logger.Info("cycle complete", slog.Int("scan_duration_ms", 4231), slog.Int("symbols_scanned", 377))

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	for _, key := range []string{"scan_duration_ms", "symbols_scanned"} {
		if _, ok := record[key].(float64); !ok {
			t.Errorf("%s = %T, want a JSON number", key, record[key])
		}
	}
}

func TestLevelIsHonoured(t *testing.T) {
	var buf bytes.Buffer
	logger := logging.New(logging.Options{Service: "test", Level: slog.LevelWarn, Writer: &buf})

	logger.Debug("debug line")
	logger.Info("info line")
	if buf.Len() != 0 {
		t.Fatalf("expected nothing below warn, got %s", buf.String())
	}

	logger.Warn("warn line")
	if !strings.Contains(buf.String(), "warn line") {
		t.Fatalf("expected the warn line, got %s", buf.String())
	}
}
