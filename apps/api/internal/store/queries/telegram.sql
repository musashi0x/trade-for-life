-- Queries backing the Telegram delivery channel.
--
-- The three tables — telegram_link, telegram_opt_out, telegram_watchlist_direction —
-- are all read by the dispatcher (per-event join) and written by the API (link flow,
-- opt-out editor, watchlist direction selector). The detector does not call any of
-- these; it only emits the cross+confirm event onto Redis.

-- name: GetTelegramLink :one
-- Returns the link row for a single user. chat_id is NULL while the user has never
-- started the bot, and revoked_at is non-NULL after a revoke (the row is kept so a
-- re-link re-uses it).
SELECT
    clerk_user_id,
    chat_id,
    linked_at,
    revoked_at
FROM telegram_link
WHERE clerk_user_id = $1;

-- name: UpsertTelegramLink :exec
-- Used by the link flow: the user calls POST /v1/telegram/link to mint a token, and
-- this writes the token to the row. ON CONFLICT keeps the user to a single row even
-- if a previous revoke left one behind.
INSERT INTO telegram_link (clerk_user_id, link_token)
VALUES ($1, $2)
ON CONFLICT (clerk_user_id) DO UPDATE
    SET link_token = EXCLUDED.link_token,
        updated_at = NOW();

-- name: ConsumeTelegramLinkToken :one
-- Atomic claim-and-update: the bot's /start handler runs this to swap the token for
-- the chat_id in a single statement. WHERE link_token = $2 keeps a stale or stolen
-- token from completing the link.
--
-- This statement is also the one place that re-activates a revoked link: clearing
-- revoked_at here keeps the claim atomic, so a crash can never leave a row that is
-- linked (chat_id set) but still filtered out by the dispatcher (revoked_at set).
-- There is deliberately no `chat_id IS NULL` guard: a revoke leaves chat_id in
-- place, and guarding on it would make every re-link fail. Freshness is carried by
-- link_token, which is one-time and expires from Redis after ten minutes.
UPDATE telegram_link
SET chat_id    = $3,
    link_token = NULL,
    linked_at  = NOW(),
    revoked_at = NULL,
    updated_at = NOW()
WHERE clerk_user_id = $1
  AND link_token    = $2
RETURNING clerk_user_id, chat_id, linked_at;

-- name: RevokeTelegramLink :exec
-- Sets revoked_at to the current time. The row is kept so a re-link re-uses it; the
-- dispatcher's join filters out rows with a non-NULL revoked_at.
UPDATE telegram_link
SET revoked_at = NOW(),
    updated_at = NOW()
WHERE clerk_user_id = $1
  AND revoked_at IS NULL;

-- name: RevokeTelegramLinkForChat :exec
-- Revokes the link only while it still points at the given chat. The dispatcher runs
-- this when Telegram reports the chat unreachable (bot blocked, account deleted). The
-- chat_id guard keeps a stale failure from revoking a re-link to a different chat that
-- landed between the dispatcher's target lookup and the failed send.
UPDATE telegram_link
SET revoked_at = NOW(),
    updated_at = NOW()
WHERE clerk_user_id = $1
  AND chat_id       = $2
  AND revoked_at IS NULL;

-- name: ListOptOut :many
-- Returns every symbol the user has muted for GENERAL_CROSSOVER, sorted for stable
-- UI rendering.
SELECT symbol, created_at
FROM telegram_opt_out
WHERE clerk_user_id = $1
ORDER BY symbol;

-- name: ReplaceOptOut :exec
-- Replaces the user's opt-out list wholesale. The API diffs the incoming list against
-- the existing one and runs the right INSERT/DELETE pairs in a transaction; this query
-- is the DELETE used inside that transaction.
DELETE FROM telegram_opt_out WHERE clerk_user_id = $1;

-- name: AddOptOut :exec
-- Single-symbol add, used by the diff in the API's PUT /v1/telegram/opt-out handler.
INSERT INTO telegram_opt_out (clerk_user_id, symbol)
VALUES ($1, $2)
ON CONFLICT (clerk_user_id, symbol) DO NOTHING;

-- name: CountOptOut :one
-- Used to enforce the 500-symbol cap before the diff is applied.
SELECT COUNT(*) FROM telegram_opt_out WHERE clerk_user_id = $1;

-- name: GetWatchlistDirection :one
-- Returns one row per watchlist symbol. Rows that exist carry the user's choice; rows
-- that don't exist default to BOTH, which the dispatcher implements with COALESCE.
SELECT direction, updated_at
FROM telegram_watchlist_direction
WHERE clerk_user_id = $1
  AND symbol        = $2;

-- name: ListWatchlistDirections :many
-- All of a user's per-symbol direction rows, used by the web app's settings page.
SELECT symbol, direction, updated_at
FROM telegram_watchlist_direction
WHERE clerk_user_id = $1
ORDER BY symbol;

-- name: UpsertWatchlistDirection :exec
-- Single-symbol upsert. Validated at the API layer (must be one of UP_ONLY, DOWN_ONLY,
-- BOTH); the database CHECK constraint is the second line of defence.
INSERT INTO telegram_watchlist_direction (clerk_user_id, symbol, direction)
VALUES ($1, $2, $3)
ON CONFLICT (clerk_user_id, symbol) DO UPDATE
    SET direction  = EXCLUDED.direction,
        updated_at = NOW();

-- name: ListTelegramDeliveryTargets :many
-- The dispatcher's per-event join. For a CROSSOVER_CONFIRMED event with the given
-- (symbol, direction), returns one row per user that should receive a Telegram
-- message, with the chat_id and the alert kind (GENERAL or WATCHLIST).
--
-- A user gets a GENERAL row when:
--   - their link is active (chat_id NOT NULL, revoked_at IS NULL), and
--   - the symbol is not on their opt-out list.
--
-- A user gets a WATCHLIST row when:
--   - their link is active, and
--   - the symbol is on their watchlist, and
--   - the per-symbol direction matches the event's direction (or is BOTH).
-- The opt-out table is intentionally NOT consulted for the watchlist path; the user
-- flagged the symbol and the opt-out would be contradictory.
--
-- UNION dedupes the (user, kind) pair: a user with the symbol on both their watchlist
-- and the universe gets exactly two rows, one per kind. Distinct is the safety net.
SELECT DISTINCT
    u.clerk_user_id,
    l.chat_id,
    CASE
        WHEN w.symbol IS NOT NULL THEN 'WATCHLIST'::text
        ELSE 'GENERAL'::text
    END AS kind
FROM user_settings u
JOIN telegram_link l
  ON l.clerk_user_id = u.clerk_user_id
 AND l.chat_id       IS NOT NULL
 AND l.revoked_at    IS NULL
LEFT JOIN watchlists w
  ON w.clerk_user_id = u.clerk_user_id
 AND w.symbol        = $1
LEFT JOIN telegram_opt_out o
  ON o.clerk_user_id = u.clerk_user_id
 AND o.symbol        = $1
 AND w.symbol IS NULL
LEFT JOIN telegram_watchlist_direction d
  ON d.clerk_user_id = u.clerk_user_id
 AND d.symbol        = $1
 AND w.symbol IS NOT NULL
WHERE
    (
        (w.symbol IS NOT NULL
         AND COALESCE(d.direction, 'BOTH') IN ('BOTH', $2::text))
        OR
        (w.symbol IS NULL AND o.symbol IS NULL)
    );
