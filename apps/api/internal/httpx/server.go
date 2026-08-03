package httpx

import (
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v4"
)

// APIVersion is the only version this build serves. Every resource endpoint sits under it,
// so a future version can be added alongside rather than by changing existing responses.
const APIVersion = "v1"

// maxBodyBytes caps request bodies globally. Individual endpoints may cap lower; none may
// cap higher. An unbounded body is a memory-exhaustion lever on any public endpoint.
const maxBodyBytes = 1 << 20 // 1 MiB

// NewEcho builds the shared HTTP server with the conventions every route depends on:
// correlation, panic recovery, access logging, and the error envelope.
//
// Middleware order is deliberate. RequestContext runs first so everything downstream —
// including the panic recovery and the error handler — has the correlation identifier and
// the request-scoped logger. Recover sits above the handlers but below the access log, so
// a panicking request still produces a completed-request line.
func NewEcho(logger *slog.Logger) *echo.Echo {
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true

	// Echo's default writes plain text and bypasses the envelope.
	e.HTTPErrorHandler = ErrorHandler

	e.Use(RequestContext(logger))
	e.Use(AccessLog())
	e.Use(Recover())
	e.Use(BodyLimit(maxBodyBytes))

	return e
}

// BodyLimit rejects oversized bodies before a handler reads them.
func BodyLimit(limit int64) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			req := c.Request()
			if req.ContentLength > limit {
				return PayloadTooLarge("request body is too large").
					WithDetail("limit_bytes", limit)
			}
			req.Body = http.MaxBytesReader(c.Response(), req.Body, limit)
			return next(c)
		}
	}
}

// V1 returns the versioned route group.
//
// A request under an unimplemented version prefix must not fall through to another
// version, so nothing is registered at the bare root that could catch it: Echo's router
// returns 404 for an unmatched path, and ErrorHandler renders it through the envelope.
func V1(e *echo.Echo) *echo.Group {
	return e.Group("/" + APIVersion)
}
