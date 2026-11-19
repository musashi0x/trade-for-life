package adminapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// maxAuditBody bounds what one audit row stores. Every admin body is a small JSON document;
// the server-wide body limit already refused anything far larger.
const maxAuditBody = 64 << 10

var userIDPattern = regexp.MustCompile(`^user_[A-Za-z0-9_]{1,59}$`)

type actorKey struct{}

// ActorFromContext returns the admin making the request. Inside a /users/:userId route the
// owner on the context is the target, so this is the only way to name the admin.
func ActorFromContext(ctx context.Context) (string, bool) {
	actor, ok := ctx.Value(actorKey{}).(string)
	return actor, ok && actor != ""
}

// requireAdmin answers 404 to any verified caller not on the allowlist, the same as an
// unknown route, so the admin group cannot be discovered by a signed-in user.
func (h *Handlers) requireAdmin(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		owner, ok := auth.OwnerFromContext(c.Request().Context())
		if !ok || !h.isAdmin(owner) {
			return echo.ErrNotFound
		}
		ctx := context.WithValue(c.Request().Context(), actorKey{}, owner)
		c.SetRequest(c.Request().WithContext(ctx))
		return next(c)
	}
}

func (h *Handlers) isAdmin(id string) bool {
	_, ok := h.admins[id]
	return ok
}

// targetUser makes the path's :userId the owner the reused handler acts on. It runs only
// after requireAdmin, and is the single place in the API where an owner comes from the
// request.
func (h *Handlers) targetUser(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		target := c.Param("userId")
		if !userIDPattern.MatchString(target) {
			return httpx.BadRequest("userId must be a Clerk user id")
		}
		actor, ok := ActorFromContext(c.Request().Context())
		if !ok {
			// Reachable only by mounting this middleware without requireAdmin.
			return echo.ErrNotFound
		}
		ctx := c.Request().Context()
		ctx = logging.WithLogger(ctx, logging.FromContext(ctx).With(
			slog.String("admin_actor", actor), slog.String("target_user", target)))
		ctx = auth.ContextWithOwner(ctx, target)
		c.SetRequest(c.Request().WithContext(ctx))
		return next(c)
	}
}

// write guards a mutating route: the target must exist in Clerk (so a typo cannot create
// orphan rows), and the audit row is written before the handler runs. A failed audit
// insert refuses the request, so no admin change is ever unattributed.
func (h *Handlers) write(action string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			ctx := c.Request().Context()
			target, _ := auth.OwnerFromContext(ctx)
			actor, _ := ActorFromContext(ctx)

			if _, err := h.clerk.Get(ctx, target); err != nil {
				if errors.Is(err, ErrUserNotFound) {
					return httpx.NewError(http.StatusNotFound, CodeUserNotFound, "no such user")
				}
				return upstreamFailed(err)
			}

			body, err := readBody(c)
			if err != nil {
				return err
			}
			if _, err := h.store.RecordAudit(ctx, store.AdminAuditEntry{
				Actor: actor, Target: target, Action: action,
				Method: c.Request().Method, Path: c.Request().URL.Path, Request: body,
			}); err != nil {
				return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
					"the admin audit log is unavailable; nothing was changed").WithCause(err)
			}
			logging.FromContext(ctx).Info("admin write", slog.String("action", action))
			return next(c)
		}
	}
}

// paperExists answers 404 ADMIN_NO_PAPER_ACCOUNT unless the target already has the spot
// account (or, with futures, the futures wallet). The reused paper handlers create both on
// first use, which an admin looking must not do.
func (h *Handlers) paperExists(futures bool) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			ctx := c.Request().Context()
			target, _ := auth.OwnerFromContext(ctx)
			spot, fut, err := h.store.PaperPresence(ctx, target)
			if err != nil {
				return httpx.Internal(err)
			}
			if !spot || (futures && !fut) {
				return httpx.NewError(http.StatusNotFound, CodeNoPaperAccount, "this user has no paper account of that kind")
			}
			return next(c)
		}
	}
}

// readBody reads the request body for the audit row and puts it back for the handler.
func readBody(c echo.Context) ([]byte, error) {
	req := c.Request()
	if req.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, maxAuditBody+1))
	if err != nil {
		return nil, httpx.BadRequest("could not read the request body")
	}
	if len(body) > maxAuditBody {
		return nil, httpx.PayloadTooLarge("request body is too large")
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

func upstreamFailed(err error) error {
	return httpx.NewError(http.StatusBadGateway, CodeUpstreamFailed, "the identity provider did not answer").
		WithCause(err)
}
