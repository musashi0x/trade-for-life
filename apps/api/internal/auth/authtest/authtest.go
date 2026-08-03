// Package authtest provides a stand-in for verified authentication.
//
// It exists so other packages' handler tests can exercise their own logic without signing
// Clerk tokens, and it lives in its own package rather than beside the middleware so that a
// production import of it is visible in the import list rather than buried in a call.
//
// The verification path itself is tested in internal/auth against real signed tokens; this
// helper deliberately verifies nothing.
package authtest

import (
	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
)

// OwnerMiddleware puts the given owner on the request context as though a token had been
// verified. An empty owner leaves the context untouched, which is how a test reaches the
// "no verified owner" path.
func OwnerMiddleware(owner string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if owner == "" {
				return next(c)
			}
			c.SetRequest(c.Request().WithContext(
				auth.ContextWithOwner(c.Request().Context(), owner)))
			return next(c)
		}
	}
}
