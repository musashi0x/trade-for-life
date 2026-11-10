package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// RequestIDHeader is both read and written: an inbound value is adopted so a trace that
// starts at the edge stays one trace, and the resolved value is echoed back so a client
// can quote it.
const RequestIDHeader = "X-Request-Id"

// maxRequestIDLength bounds an adopted identifier. The value is attacker-controlled and
// lands in every log line for the request, so an unbounded one is a log-flooding lever.
const maxRequestIDLength = 128

type requestIDKey struct{}

// RequestIDFromContext returns the correlation identifier, or "" outside a request.
func RequestIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey{}).(string); ok {
		return id
	}
	return ""
}

// LoggerFrom returns the request-scoped logger, which already carries the correlation
// identifier, method, and path.
func LoggerFrom(c echo.Context) *slog.Logger {
	return logging.FromContext(c.Request().Context())
}

// RequestContext assigns a correlation identifier and puts a logger carrying it on the
// request context, so every line emitted while handling one request shares one id.
func RequestContext(base *slog.Logger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			req := c.Request()

			requestID := sanitizeRequestID(req.Header.Get(RequestIDHeader))
			if requestID == "" {
				requestID = uuid.NewString()
			}

			logger := base.With(
				slog.String("request_id", requestID),
				slog.String("method", req.Method),
				slog.String("path", req.URL.Path),
			)

			ctx := context.WithValue(req.Context(), requestIDKey{}, requestID)
			ctx = logging.WithLogger(ctx, logger)
			c.SetRequest(req.WithContext(ctx))
			c.Response().Header().Set(RequestIDHeader, requestID)

			return next(c)
		}
	}
}

// sanitizeRequestID accepts an inbound identifier only if it is safe to put in a log line.
//
// The value is attacker-controlled. Restricting it to a bounded run of unreserved
// characters removes newline injection into log output and keeps the identifier usable as
// a query term.
func sanitizeRequestID(raw string) string {
	if raw == "" || len(raw) > maxRequestIDLength {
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

// Recover converts a panic into a 500 through the error envelope.
//
// The stack goes to the logs and never to the client. Echo's own recover middleware is not
// used because it writes a response that bypasses the envelope.
func Recover() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) (err error) {
			defer func() {
				r := recover()
				if r == nil {
					return
				}
				if r == http.ErrAbortHandler {
					// Deliberate abort by a handler; propagating it is the contract.
					panic(r)
				}

				LoggerFrom(c).Error("handler panicked",
					slog.Any("panic", r),
					slog.String("stack", string(debug.Stack())),
				)

				panicErr, ok := r.(error)
				if !ok {
					panicErr = errFromPanic(r)
				}
				err = Internal(panicErr)
			}()
			return next(c)
		}
	}
}

type panicValue struct{ value any }

func (p panicValue) Error() string { return "panic" }

func errFromPanic(r any) error { return panicValue{value: r} }

// StatusClientClosedRequest is nginx's non-standard 499: the client disconnected before the
// response was ready. Nothing is written back, so the code only ever reaches the logs.
const StatusClientClosedRequest = 499

// ClientGone reports whether err is the request's own cancellation, meaning the client
// disconnected. Such a request is not a server failure: there is nobody to answer and
// nothing for a human to investigate.
func ClientGone(c echo.Context, err error) bool {
	return errors.Is(err, context.Canceled) &&
		errors.Is(c.Request().Context().Err(), context.Canceled)
}

// AccessLog emits one line per completed request.
//
// Duration is an integer millisecond attribute rather than a formatted string so the
// platform's numeric filters apply to it.
func AccessLog() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			start := time.Now()
			err := next(c)
			status := c.Response().Status
			if err != nil {
				// The error handler has not run yet, so the response status is not final.
				var apiErr *APIError
				var echoErr *echo.HTTPError
				switch {
				case ClientGone(c, err):
					status = StatusClientClosedRequest
				case asAPIError(err, &apiErr):
					status = apiErr.Status
				case errors.As(err, &echoErr):
					// The router's own 404/405; without this an unknown path counts as a 500.
					status = echoErr.Code
				default:
					status = http.StatusInternalServerError
				}
			}

			elapsed := time.Since(start)
			observeRequest(c.Request().Method, c.Path(), status, elapsed)

			logger := LoggerFrom(c)
			attrs := []any{
				slog.Int("status", status),
				slog.Int64("duration_ms", elapsed.Milliseconds()),
			}

			switch {
			case status >= http.StatusInternalServerError:
				// Logged as an error by the error handler already; keep this one at warn so
				// a single failure does not produce two error-level lines.
				logger.Warn("request completed", attrs...)
			default:
				logger.Info("request completed", attrs...)
			}
			return err
		}
	}
}

func asAPIError(err error, target **APIError) bool {
	for err != nil {
		if apiErr, ok := err.(*APIError); ok {
			*target = apiErr
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
