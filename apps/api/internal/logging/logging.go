// Package logging configures structured JSON logging and enforces credential redaction.
//
// Every process writes single-line JSON to stdout. The platform captures stdout and parses
// JSON into queryable attributes, which is why measured quantities must be emitted as JSON
// numbers rather than formatted into the message: a number can be filtered by range, a
// string cannot.
//
// Redaction is enforced by the handler rather than left to call sites. A call site that
// logs a credential under a sensitive key gets a redacted value regardless of intent,
// because relying on every future call site to remember is not a control.
package logging

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// Redacted replaces any value the handler refuses to emit.
const Redacted = "[redacted]"

// sensitiveKeys are attribute keys whose values never reach a log line. Compared
// lower-cased with '-' normalised to '_', so "Authorization" and "authorization" both hit.
var sensitiveKeys = map[string]struct{}{
	"authorization":           {},
	"auth":                    {},
	"access_token":            {},
	"api_key":                 {},
	"apikey":                  {},
	"bearer":                  {},
	"clerk_secret_key":        {},
	"cookie":                  {},
	"credentials":             {},
	"id_token":                {},
	"password":                {},
	"passwd":                  {},
	"refresh_token":           {},
	"secret":                  {},
	"session_token":           {},
	"set_cookie":              {},
	"signature":               {},
	"telegram_bot_token":      {},
	"telegram_webhook_secret": {},
	"token":                   {},
	"x_api_key":               {},
	"proxy_authorization":     {},
}

// urlKeys carry connection strings: redacted to scheme and host so a log line can still
// say which dependency failed without saying with what password.
var urlKeys = map[string]struct{}{
	"database_url":      {},
	"redis_url":         {},
	"connection_string": {},
	"dsn":               {},
}

func normalizeKey(key string) string {
	return strings.ReplaceAll(strings.ToLower(key), "-", "_")
}

// redactAttr is the handler-level guard. It runs on every attribute of every record.
func redactAttr(_ []string, attr slog.Attr) slog.Attr {
	key := normalizeKey(attr.Key)
	if _, ok := sensitiveKeys[key]; ok {
		return slog.String(attr.Key, Redacted)
	}
	if _, ok := urlKeys[key]; ok {
		return slog.String(attr.Key, RedactURL(attr.Value.String()))
	}
	return attr
}

// Options configures a logger. Kept separate from the config package so that package can
// depend on this one for redaction without a cycle.
type Options struct {
	// Service names the binary and appears on every line.
	Service string
	Level   slog.Level
	// Writer defaults to stdout. Tests capture output by setting it.
	Writer io.Writer
}

// New builds the process logger.
func New(opts Options) *slog.Logger {
	w := opts.Writer
	if w == nil {
		w = os.Stdout
	}
	handler := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       opts.Level,
		ReplaceAttr: redactAttr,
	})
	return slog.New(handler).With(slog.String("service", opts.Service))
}

// RedactURL keeps a connection string's scheme and host and drops everything that could
// carry a credential: userinfo and the query string.
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return Redacted
	}
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	if q := strings.Index(rest, "?"); q >= 0 {
		rest = rest[:q]
	}
	return scheme + "://" + Redacted + "@" + rest
}

// SafeHeaders renders request headers for logging with every sensitive one replaced.
//
// Header names are logged even when their values are not, because knowing that a request
// carried an Authorization header is diagnostic while its contents are a credential.
func SafeHeaders(h http.Header) slog.Value {
	attrs := make([]slog.Attr, 0, len(h))
	for name, values := range h {
		key := normalizeKey(name)
		if _, ok := sensitiveKeys[key]; ok {
			attrs = append(attrs, slog.String(name, Redacted))
			continue
		}
		attrs = append(attrs, slog.String(name, strings.Join(values, ",")))
	}
	return slog.GroupValue(attrs...)
}

// contextKey is unexported so no other package can collide with it.
type contextKey struct{}

// WithLogger returns a context carrying the request-scoped logger.
func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, contextKey{}, logger)
}

// FromContext returns the request-scoped logger, falling back to the default logger so a
// caller never has to nil-check before logging.
func FromContext(ctx context.Context) *slog.Logger {
	if logger, ok := ctx.Value(contextKey{}).(*slog.Logger); ok {
		return logger
	}
	return slog.Default()
}
