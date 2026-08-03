package clienterrors

import (
	"net/http"

	"github.com/clerk/clerk-sdk-go/v2"
	clerkhttp "github.com/clerk/clerk-sdk-go/v2/http"
	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
)

// OptionalIdentity attaches the verified account when a request carries a usable session
// token and leaves an anonymous request untouched.
//
// This is deliberately not auth.Middleware. Requiring a token would lose every report from a
// signed-out visitor, which is the case where a client-only failure is otherwise invisible.
// A token that fails verification also falls through to anonymous rather than being
// rejected: a session that expired while the tab was open is exactly the condition that
// produces the errors worth having.
//
// Attribution is all this grants. There is no per-account data behind the endpoint, so the
// worst a forged token can achieve is a report filed under nobody.
func OptionalIdentity(opts AuthOptions) echo.MiddlewareFunc {
	var clerkOpts []clerkhttp.AuthorizationOption
	if len(opts.AuthorizedParties) > 0 {
		// No log line on a party mismatch, unlike the authenticated middleware. That one is
		// reached only by a caller holding a token for this API; this one is reachable by
		// anyone, so a line per refused party would be a flooding lever aimed at the very
		// stream this endpoint writes to.
		clerkOpts = append(clerkOpts,
			clerkhttp.AuthorizedPartyMatches(opts.AuthorizedParties...))
	}
	if opts.JSONWebKey != "" {
		clerkOpts = append(clerkOpts, clerkhttp.JSONWebKey(opts.JSONWebKey))
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			var handlerErr error

			// Both the verified and the failed path lead here, so the handler runs exactly
			// once whichever way verification goes. That is why this is assembled per request
			// rather than through echo.WrapMiddleware: the SDK's failure handler replaces the
			// continuation instead of wrapping it, so the continuation is the thing that has
			// to be handed to it, and it only exists once `next` is in scope.
			cont := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				claims, ok := clerk.SessionClaimsFromContext(ctx)
				if ok && claims != nil && claims.Subject != "" {
					ctx = auth.ContextWithOwner(ctx, claims.Subject)
				}
				c.SetRequest(r.WithContext(ctx))
				handlerErr = next(c)
			})

			// Built into a fresh slice: appending onto the shared one would let two concurrent
			// requests write the same backing array and run each other's continuation.
			perRequest := make([]clerkhttp.AuthorizationOption, 0, len(clerkOpts)+1)
			perRequest = append(perRequest, clerkOpts...)
			perRequest = append(perRequest, clerkhttp.AuthorizationFailureHandler(cont))

			clerkhttp.WithHeaderAuthorization(perRequest...)(cont).
				ServeHTTP(c.Response(), c.Request())
			return handlerErr
		}
	}
}
