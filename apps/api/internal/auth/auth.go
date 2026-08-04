// Package auth verifies Clerk session tokens and derives the account that owns a request.
//
// Identity comes from the verified token and from nowhere else. Every per-user row is keyed
// by the Clerk subject, so a request that could name its own account — in a body, a query
// parameter, a header — would be an authorization bypass wearing the shape of a feature.
package auth

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/clerk/clerk-sdk-go/v2"
	clerkhttp "github.com/clerk/clerk-sdk-go/v2/http"
	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// maxLoggedPartyLength bounds what a rejected `azp` claim may contribute to a log line. The
// value is attacker-controlled, and while slog encodes it as a JSON string rather than
// letting it forge a line, an unbounded one is still a log-flooding lever.
const maxLoggedPartyLength = 200

// unauthorizedMessage is the same for every rejection reason. Distinguishing "expired" from
// "wrong party" from "malformed" in the response tells a caller probing the API which of
// their guesses was closer; the detail goes to the logs under the request id instead.
const unauthorizedMessage = "a valid session token is required"

// Options configures the middleware.
type Options struct {
	// AuthorizedParties is the allowlist the token's `azp` claim must match. A token minted
	// for another Clerk application is a valid token — it is simply not for this API — so
	// without this check it would be accepted here.
	AuthorizedParties []string

	Logger *slog.Logger

	// JSONWebKey pins the verification key instead of fetching the JWKS from Clerk. Set in
	// tests so token verification runs offline; empty in a deployment, where the key is
	// fetched and cached by the SDK.
	JSONWebKey string
}

// Middleware returns Echo middleware that requires a verified Clerk session.
//
// It is built on `WithHeaderAuthorization` rather than `RequireHeaderAuthorization`
// because the latter answers a bare `403` with an empty body when the token is missing or
// undecodable, which escapes the uniform error envelope every other response uses. Wrapping
// the permissive middleware and enforcing the claims here keeps one response shape across
// every rejection reason, and `401` rather than `403`: the caller is unauthenticated, not
// authenticated-and-forbidden.
func Middleware(opts Options) echo.MiddlewareFunc {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	clerkOpts := []clerkhttp.AuthorizationOption{
		// Verification failures — bad signature, expired, wrong party — land here, and the
		// SDK does not call the next handler afterwards. So this path has to write the
		// response itself: leaving it blank would let Echo complete the request as an empty
		// 200, turning every rejected token into a silent success.
		clerkhttp.AuthorizationFailureHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			logging.FromContext(r.Context()).Debug("rejected an invalid session token")
			httpx.WriteError(w, httpx.Unauthorized(unauthorizedMessage),
				httpx.RequestIDFromContext(r.Context()))
		})),
	}

	if len(opts.AuthorizedParties) > 0 {
		clerkOpts = append(clerkOpts, clerkhttp.AuthorizedParty(authorizedParty(opts)))
	}
	if opts.JSONWebKey != "" {
		clerkOpts = append(clerkOpts, clerkhttp.JSONWebKey(opts.JSONWebKey))
	}

	verify := echo.WrapMiddleware(clerkhttp.WithHeaderAuthorization(clerkOpts...))

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return verify(func(c echo.Context) error {
			claims, ok := clerk.SessionClaimsFromContext(c.Request().Context())
			if !ok || claims == nil || claims.Subject == "" {
				// The reason is not returned to the caller: "expired" versus "wrong party"
				// versus "malformed" tells an attacker which of their guesses was closer.
				// The server-side line carries the detail under the request id.
				httpx.LoggerFrom(c).Debug("rejected an unauthenticated request")
				return httpx.Unauthorized(unauthorizedMessage)
			}

			c.SetRequest(c.Request().WithContext(
				withOwner(c.Request().Context(), claims.Subject)))
			return next(c)
		})
	}
}

// authorizedParty checks the allowlist and records what was rejected.
//
// Clerk calls this during verification, off the request context, so the logger is the
// process one rather than the request-scoped one.
func authorizedParty(opts Options) func(string) bool {
	allowed := make(map[string]struct{}, len(opts.AuthorizedParties))
	for _, party := range opts.AuthorizedParties {
		allowed[strings.TrimSuffix(strings.TrimSpace(party), "/")] = struct{}{}
	}

	return func(party string) bool {
		if _, ok := allowed[strings.TrimSuffix(party, "/")]; ok {
			return true
		}
		// Warning rather than error: a token for another application is a rejection the
		// system handles, and it is exactly what a replay attempt looks like — so it must
		// be visible without making `@level:error` unusable.
		opts.Logger.Warn("rejected a token minted for an unauthorized party",
			slog.String("authorized_party", truncate(party, maxLoggedPartyLength)),
			slog.Int("allowed_parties", len(allowed)),
		)
		return false
	}
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "…"
}

// ownerKey is unexported so no other package can put an owner on a context.
type ownerKey struct{}

func withOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

// ContextWithOwner attaches a verified owner to a context.
//
// Only the middleware in this package and the authtest helper should call it. It is
// exported because the context key is unexported, which is what stops any other package
// from inventing an owner — this is the one door, and it is a narrow and visible one.
func ContextWithOwner(ctx context.Context, owner string) context.Context {
	return withOwner(ctx, owner)
}

// OwnerFromContext returns the Clerk subject of the verified caller.
//
// The second return is false outside an authenticated route. Callers must treat that as a
// programming error rather than as an anonymous request: an endpoint reachable without the
// middleware would otherwise silently operate on an empty owner key, which every account's
// rows would be scoped to.
func OwnerFromContext(ctx context.Context) (string, bool) {
	owner, ok := ctx.Value(ownerKey{}).(string)
	return owner, ok && owner != ""
}

// Owner returns the verified caller for a request, or an error suitable for returning
// straight from a handler.
func Owner(c echo.Context) (string, error) {
	owner, ok := OwnerFromContext(c.Request().Context())
	if !ok {
		// Reachable only by mounting a handler outside the authenticated group.
		logging.FromContext(c.Request().Context()).Error(
			"an authenticated handler ran without a verified owner",
			slog.String("path", c.Path()),
		)
		return "", httpx.Unauthorized(unauthorizedMessage)
	}
	return owner, nil
}
