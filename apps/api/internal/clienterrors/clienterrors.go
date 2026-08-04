// Package clienterrors records browser error reports into the server's log stream.
//
// The endpoint is public, because the signed-out path is precisely where a client-only
// failure is otherwise invisible. That makes every field of a report hostile input, and the
// threat is log forgery rather than the usual injection: a message that is a newline
// followed by JSON would, if it reached the log message, produce lines indistinguishable
// from the server's own. Nothing a browser sends is ever interpolated into a message. It is
// attached as slog attributes, which are JSON-encoded values and cannot break out of their
// field.
//
// The rest of the hardening follows from the same assumption — a size cap, a schema
// allowlist that drops anything not on it, per-field truncation, and rate limits on both the
// address and the account — and the residual risk is accepted rather than solved: a caller
// can still spend their limited share of log volume, which is why every line is marked
// client-originated and can be filtered out wholesale.
package clienterrors

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
)

// maxBodyBytes caps the request body well below the global limit. A report is a handful of
// short strings and one stack trace; anything larger is not a report.
const maxBodyBytes = 16 << 10

// Per-field limits. They bound what one report can contribute to a log line, which is the
// only lever a rate-limited caller has left on log volume.
//
// The stack gets the largest share because it is the field that makes a report actionable:
// a message alone says something broke, a stack says where.
const (
	maxMessageLength       = 1000
	maxStackLength         = 4000
	maxBuildLength         = 200
	maxPathLength          = 500
	maxCorrelationIDLength = 128
)

// maxOccurrenceCount bounds the reported count. It is clamped rather than rejected: the
// count is telemetry about how often something happened, not an instruction, and losing the
// report over an implausible counter would be trading the useful part for the decorative one.
const maxOccurrenceCount = 100_000

// TruncationMarker is appended to any value cut to its limit, so a reader can tell a stack
// that ended from one that was cut off.
const TruncationMarker = "…[truncated]"

// Report rate-limit defaults. A browser reports a handful of distinct failures in a session
// and the reporter caps itself well below this, so these bound a hostile caller's share of
// log volume rather than a legitimate one's throughput.
const (
	DefaultAddressRateLimitPerMinute = 30
	DefaultAddressRateLimitBurst     = 10
	DefaultAccountRateLimitPerMinute = 30
	DefaultAccountRateLimitBurst     = 10
)

// AuthOptions configures identity attribution.
type AuthOptions struct {
	// AuthorizedParties is the `azp` allowlist. A token minted for another Clerk application
	// verifies but does not attribute here.
	AuthorizedParties []string

	// JSONWebKey pins the verification key instead of fetching the JWKS from Clerk. Set in
	// tests so verification runs offline; empty in a deployment.
	JSONWebKey string
}

// Options configures the handler.
type Options struct {
	Logger *slog.Logger

	// Auth enables identity attribution. Nil records every report anonymously, which is what
	// a build with no Clerk credentials must do: with no key the JWKS fetch fails on every
	// request, and that would be a round trip per report to learn nothing.
	Auth *AuthOptions

	// Zero values take the documented defaults.
	AddressRateLimitPerMinute int
	AddressRateLimitBurst     int
	AccountRateLimitPerMinute int
	AccountRateLimitBurst     int
}

// Handlers serves the client error endpoint.
type Handlers struct {
	logger *slog.Logger

	// identity is nil when Clerk is not configured.
	identity echo.MiddlewareFunc

	// Separate limiters rather than one: an address bucket and an account bucket key on
	// different things, and sharing a limiter would let a signed-in caller's reports drain
	// the allowance of everyone behind the same address.
	addressLimiter *httpx.RateLimiter
	accountLimiter *httpx.RateLimiter
}

// New builds the handler.
func New(opts Options) *Handlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	h := &Handlers{
		logger: opts.Logger,
		addressLimiter: httpx.NewRateLimiter(
			orDefault(opts.AddressRateLimitPerMinute, DefaultAddressRateLimitPerMinute),
			orDefault(opts.AddressRateLimitBurst, DefaultAddressRateLimitBurst),
		),
		accountLimiter: httpx.NewRateLimiter(
			orDefault(opts.AccountRateLimitPerMinute, DefaultAccountRateLimitPerMinute),
			orDefault(opts.AccountRateLimitBurst, DefaultAccountRateLimitBurst),
		),
	}
	if opts.Auth != nil {
		h.identity = OptionalIdentity(*opts.Auth)
	}
	return h
}

// Register mounts the endpoint.
//
// The middleware order is the point: the cheapest rejection runs first, so a flood is turned
// away before it costs a body read, and token verification — the only expensive step — runs
// only for a request that already survived the address limit.
func (h *Handlers) Register(g *echo.Group) {
	middleware := []echo.MiddlewareFunc{
		httpx.RateLimitByAddress(h.addressLimiter),
		httpx.BodyLimit(maxBodyBytes),
	}
	if h.identity != nil {
		middleware = append(middleware, h.identity)
	}
	middleware = append(middleware, rateLimitByAccount(h.accountLimiter))

	g.POST("/client-errors", h.Report, middleware...)
}

// report is the schema allowlist, and decoding into it is what drops everything else. A
// client that sends its local storage, a session token, or a response body finds those
// fields have nowhere to land. Unknown fields are dropped rather than rejected: a browser
// running an older build should still get its errors recorded.
type report struct {
	Message   string `json:"message"`
	Stack     string `json:"stack"`
	Build     string `json:"build"`
	Path      string `json:"path"`
	RequestID string `json:"requestId"`
	Count     int    `json:"count"`
}

// AcceptedResponse is what a reporter gets back. It exists so a human can curl the endpoint
// and see that a report landed; the reporter itself never reads the body.
type AcceptedResponse struct {
	Recorded bool `json:"recorded"`
}

// Report records one browser error report.
func (h *Handlers) Report(c echo.Context) error {
	var body report
	if err := json.NewDecoder(c.Request().Body).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			// Reached only when the sender omitted a Content-Length; otherwise BodyLimit has
			// already refused the request without reading it.
			return httpx.PayloadTooLarge("the report is too large").
				WithDetail("limit_bytes", maxBodyBytes)
		}
		return httpx.BadRequest("request body is not valid JSON").WithCause(err)
	}

	message, messageTruncated := truncate(strings.TrimSpace(body.Message), maxMessageLength)
	if message == "" {
		return httpx.BadRequest("message is required").WithDetail("field", "message")
	}
	stack, stackTruncated := truncate(body.Stack, maxStackLength)
	build, buildTruncated := truncate(strings.TrimSpace(body.Build), maxBuildLength)
	path, pathTruncated := truncate(strings.TrimSpace(body.Path), maxPathLength)

	// Every reported field carries a `client_` prefix so nothing a browser sends can occupy
	// the name of an attribute the server produces: a report naming its own `request_id`
	// would otherwise sit in a line beside the real one and be indistinguishable from it.
	attrs := []any{
		// The marker the design's residual-risk note depends on. It is what makes
		// client-originated volume separable from the server's own lines.
		slog.Bool("client_originated", true),
		slog.String("client_message", message),
		slog.Int("client_count", occurrenceCount(body.Count)),
		slog.Bool("client_truncated",
			messageTruncated || stackTruncated || buildTruncated || pathTruncated),
	}
	if stack != "" {
		attrs = append(attrs, slog.String("client_stack", stack))
	}
	if build != "" {
		attrs = append(attrs, slog.String("client_build", build))
	}
	if path != "" {
		attrs = append(attrs, slog.String("client_path", path))
	}
	if correlationID := safeCorrelationID(body.RequestID); correlationID != "" {
		attrs = append(attrs, slog.String("client_request_id", correlationID))
	}

	// The account comes from the verified token and from nowhere else. An identity in the
	// body decoded into no field at all, so there is nothing here to prefer it over.
	// Unprefixed because this is the server's own derivation rather than something the
	// report said, and Clerk identifiers are deliberately logged — they are opaque, and they
	// are what makes a support question answerable.
	if owner, ok := auth.OwnerFromContext(c.Request().Context()); ok {
		attrs = append(attrs, slog.String("account_id", owner))
	}

	// Warning rather than error, even though a browser exception is a real defect. This
	// stream is writable by anyone with a network connection, and `@level:error` is only a
	// usable alerting signal while a hostile caller cannot fill it. A human reads these by
	// filtering on `client_originated`, not by watching the error level.
	//
	// The message is a constant. It is the whole defence against log forgery: no part of the
	// report reaches it, so a payload of newlines and JSON produces one line whose content
	// sits inside an encoded attribute value.
	httpx.LoggerFrom(c).Warn("client error report", attrs...)

	return c.JSON(http.StatusAccepted, AcceptedResponse{Recorded: true})
}

// rateLimitByAccount applies the per-account limit only to a caller that has an account.
//
// An anonymous caller is skipped rather than keyed under an empty string: that would put
// every signed-out visitor in one bucket, so one flood would silence every other browser.
// They are already covered by the address limit.
func rateLimitByAccount(limiter *httpx.RateLimiter) echo.MiddlewareFunc {
	limited := httpx.RateLimitByKey(limiter, func(c echo.Context) string {
		owner, _ := auth.OwnerFromContext(c.Request().Context())
		return owner
	})

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if _, ok := auth.OwnerFromContext(c.Request().Context()); !ok {
				return next(c)
			}
			return limited(next)(c)
		}
	}
}

func occurrenceCount(reported int) int {
	if reported < 1 {
		return 1
	}
	if reported > maxOccurrenceCount {
		return maxOccurrenceCount
	}
	return reported
}

// safeCorrelationID accepts a reported request identifier only when it is shaped like one
// the API issues, and drops it otherwise.
//
// Dropping rather than rejecting the report: the correlation is the least important field,
// and refusing the whole report over it would lose the error to save a link. The character
// restriction keeps the value usable as a query term — slog already stops it from forging a
// line, but a value full of quotes and braces is one nobody can search for.
func safeCorrelationID(raw string) string {
	if raw == "" || len(raw) > maxCorrelationIDLength {
		return ""
	}
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return ""
		}
	}
	return raw
}

// truncate cuts a value to a byte limit at a rune boundary.
//
// Cutting mid-rune would emit invalid UTF-8, which the JSON handler replaces with
// substitution characters — losing exactly the non-ASCII text that made the report worth
// reading in the first place.
func truncate(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	cut := value[:limit]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + TruncationMarker, true
}

func orDefault(value, fallback int) int {
	if value <= 0 {
		return fallback
	}
	return value
}
