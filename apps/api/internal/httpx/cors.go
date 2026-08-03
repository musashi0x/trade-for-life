package httpx

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

// CORS restricts browser access to the configured web origins.
//
// The allowed list is exact strings, never a pattern and never `*`. A wildcard would let
// any page on the internet read a signed-in user's data through their browser, and once
// credentials are involved the browser refuses `*` anyway — so a permissive-looking
// configuration would fail closed at exactly the wrong moment instead of being caught here.
//
// An empty list disables cross-origin access entirely, which is the correct default for a
// deployment that has not been told which origins to trust.
func CORS(origins []string) echo.MiddlewareFunc {
	if len(origins) == 0 {
		// Echo's CORS middleware treats an empty allow-list as `*`. Emitting no CORS
		// headers at all is the fail-closed reading of "nothing is configured": the browser
		// refuses the request instead of being handed permission for every origin.
		return func(next echo.HandlerFunc) echo.HandlerFunc {
			return next
		}
	}

	return middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: origins,
		// Every method any endpoint uses. A missing one fails only in a browser — curl and
		// the Go tests never send a preflight — so the list is written out in full rather
		// than trimmed to what looks likely.
		AllowMethods: []string{
			http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
			http.MethodDelete, http.MethodOptions,
		},
		// Authorization carries the Clerk session token; the correlation header is adopted
		// so a trace that starts in the browser stays one trace.
		AllowHeaders: []string{
			echo.HeaderContentType, echo.HeaderAuthorization, RequestIDHeader,
		},
		// Read back by the client so a user can quote the identifier of a failed request.
		ExposeHeaders: []string{RequestIDHeader, "Retry-After"},
		MaxAge:        600,
	})
}
