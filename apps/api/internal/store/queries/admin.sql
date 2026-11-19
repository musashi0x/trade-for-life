-- Admin dashboard: audit log and per-user summaries.

-- name: InsertAdminAudit :one
INSERT INTO admin_audit_log (actor, target, action, method, path, request)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id;

-- name: ListAdminAudit :many
-- target '' means every target; before 0 means from the newest.
SELECT * FROM admin_audit_log
WHERE (sqlc.arg(target)::text = '' OR target = sqlc.arg(target)::text)
  AND (sqlc.arg(before)::bigint = 0 OR id < sqlc.arg(before)::bigint)
ORDER BY id DESC
LIMIT sqlc.arg(row_limit)::int;

-- name: AdminUserSummaries :many
-- One row per id that has a user_settings row; ids with no stored data are absent.
SELECT
    us.clerk_user_id,
    (SELECT COUNT(*) FROM watchlists w WHERE w.clerk_user_id = us.clerk_user_id)::int AS watchlist_count,
    (pa.id IS NOT NULL)::boolean AS has_paper_account,
    fa.balance AS futures_balance,
    (SELECT COUNT(*) FROM paper_futures_positions p
        WHERE p.account_id = pa.id AND p.closed_at IS NULL)::int AS open_futures_positions,
    COALESCE(bc.enabled, FALSE)::boolean AS bot_enabled,
    bc.timeframe AS bot_timeframe,
    (tl.chat_id IS NOT NULL AND tl.revoked_at IS NULL)::boolean AS telegram_linked
FROM user_settings us
LEFT JOIN paper_accounts pa ON pa.clerk_user_id = us.clerk_user_id
LEFT JOIN paper_futures_accounts fa ON fa.account_id = pa.id
LEFT JOIN signal_bot_config bc ON bc.clerk_user_id = us.clerk_user_id
LEFT JOIN telegram_link tl ON tl.clerk_user_id = us.clerk_user_id
WHERE us.clerk_user_id = ANY(sqlc.arg(ids)::text[]);

-- name: DisableSignalBot :execrows
UPDATE signal_bot_config SET enabled = FALSE, updated_at = NOW()
WHERE clerk_user_id = $1 AND enabled;

-- name: AdminPaperPresence :one
-- Whether the owner has a spot paper account and a futures wallet. The admin reads check
-- this first, because the paper handlers create both on first use.
SELECT
    EXISTS (SELECT 1 FROM paper_accounts pa WHERE pa.clerk_user_id = $1)::boolean AS has_spot,
    EXISTS (SELECT 1 FROM paper_accounts pa JOIN paper_futures_accounts fa ON fa.account_id = pa.id
            WHERE pa.clerk_user_id = $1)::boolean AS has_futures;
