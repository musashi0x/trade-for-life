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
    (tl.chat_id IS NOT NULL AND tl.revoked_at IS NULL)::boolean AS telegram_linked,
    -- A bot position is one a decision names (OPENED or REVERSED); bt is the user's
    -- ListSignalBotTrades rows, net PnL = realized PnL - fees (0 when there are none). Keep
    -- these, AdminFilteredUserIDs and AdminOverviewTotals in step.
    (SELECT COUNT(*) FROM signal_bot_decisions d
        JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NULL
        WHERE d.clerk_user_id = us.clerk_user_id AND d.status IN ('OPENED', 'REVERSED'))::int AS open_bot_positions,
    COALESCE(bt.trade_count, 0)::int AS bot_trade_count,
    COALESCE(bt.net_pnl, 0)::numeric AS bot_net_pnl
FROM user_settings us
LEFT JOIN paper_accounts pa ON pa.clerk_user_id = us.clerk_user_id
LEFT JOIN paper_futures_accounts fa ON fa.account_id = pa.id
LEFT JOIN signal_bot_config bc ON bc.clerk_user_id = us.clerk_user_id
LEFT JOIN telegram_link tl ON tl.clerk_user_id = us.clerk_user_id
LEFT JOIN LATERAL (
    SELECT COUNT(*) AS trade_count,
           SUM(p.realized_pnl - COALESCE((SELECT SUM(f.fee) FROM paper_futures_fills f
                                          WHERE f.position_id = p.id), 0))::numeric AS net_pnl
    FROM signal_bot_decisions d
    JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NOT NULL
    WHERE d.clerk_user_id = us.clerk_user_id
      AND d.status IN ('OPENED', 'REVERSED')
      AND p.close_reason <> 'RESET'
) bt ON TRUE
WHERE us.clerk_user_id = ANY(sqlc.arg(ids)::text[]);

-- name: AdminFilteredUserIDs :many
-- One page of the users a filter matches (bot_on, bot_open, telegram), newest settings row
-- first. Each predicate is the AdminUserSummaries expression for the same flag.
SELECT us.clerk_user_id
FROM user_settings us
LEFT JOIN signal_bot_config bc ON bc.clerk_user_id = us.clerk_user_id
LEFT JOIN telegram_link tl ON tl.clerk_user_id = us.clerk_user_id
WHERE CASE sqlc.arg(filter)::text
    WHEN 'bot_on' THEN COALESCE(bc.enabled, FALSE)
    WHEN 'telegram' THEN (tl.chat_id IS NOT NULL AND tl.revoked_at IS NULL)
    WHEN 'bot_open' THEN EXISTS (SELECT 1 FROM signal_bot_decisions d
        JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NULL
        WHERE d.clerk_user_id = us.clerk_user_id AND d.status IN ('OPENED', 'REVERSED'))
    ELSE FALSE
END
ORDER BY us.created_at DESC, us.clerk_user_id
OFFSET sqlc.arg(row_offset)::int
LIMIT sqlc.arg(row_limit)::int;

-- name: AdminFilteredUserCount :one
-- How many users AdminFilteredUserIDs matches in all; same predicates.
SELECT COUNT(*)::int
FROM user_settings us
LEFT JOIN signal_bot_config bc ON bc.clerk_user_id = us.clerk_user_id
LEFT JOIN telegram_link tl ON tl.clerk_user_id = us.clerk_user_id
WHERE CASE sqlc.arg(filter)::text
    WHEN 'bot_on' THEN COALESCE(bc.enabled, FALSE)
    WHEN 'telegram' THEN (tl.chat_id IS NOT NULL AND tl.revoked_at IS NULL)
    WHEN 'bot_open' THEN EXISTS (SELECT 1 FROM signal_bot_decisions d
        JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NULL
        WHERE d.clerk_user_id = us.clerk_user_id AND d.status IN ('OPENED', 'REVERSED'))
    ELSE FALSE
END;

-- name: AdminOverviewTotals :one
-- Totals across every user with a settings row, using the AdminUserSummaries definitions.
SELECT
    (SELECT COUNT(*) FROM user_settings)::int AS with_settings,
    (SELECT COUNT(*) FROM user_settings us
        JOIN signal_bot_config bc ON bc.clerk_user_id = us.clerk_user_id
        WHERE bc.enabled)::int AS bots_enabled,
    (SELECT COUNT(*) FROM user_settings us
        JOIN signal_bot_decisions d ON d.clerk_user_id = us.clerk_user_id
        JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NULL
        WHERE d.status IN ('OPENED', 'REVERSED'))::int AS open_bot_positions,
    (SELECT COUNT(*) FROM user_settings us
        JOIN telegram_link tl ON tl.clerk_user_id = us.clerk_user_id
        WHERE tl.chat_id IS NOT NULL AND tl.revoked_at IS NULL)::int AS telegram_linked,
    (SELECT COUNT(*) FROM user_settings us
        JOIN signal_bot_decisions d ON d.clerk_user_id = us.clerk_user_id
        JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NOT NULL
        WHERE d.status IN ('OPENED', 'REVERSED') AND p.close_reason <> 'RESET')::int AS bot_trades,
    (SELECT COALESCE(SUM(p.realized_pnl - COALESCE((SELECT SUM(f.fee) FROM paper_futures_fills f
                                                    WHERE f.position_id = p.id), 0)), 0)
        FROM user_settings us
        JOIN signal_bot_decisions d ON d.clerk_user_id = us.clerk_user_id
        JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NOT NULL
        WHERE d.status IN ('OPENED', 'REVERSED') AND p.close_reason <> 'RESET')::numeric AS bot_net_pnl;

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
