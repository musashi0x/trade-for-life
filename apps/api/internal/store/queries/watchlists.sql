-- Queries backing live stream subscriptions.

-- Returns one row per watched symbol per account, carrying that account's enabled
-- timeframes. Accounts that have never saved settings fall back to the default set rather
-- than being dropped, or their watchlist would silently receive no live updates.
-- name: ListWatchlistSubscriptions :many
SELECT
    w.clerk_user_id,
    w.symbol,
    COALESCE(s.enabled_timeframes, ARRAY['5m', '15m', '1h', '4h', '1d']::TEXT[])
        AS enabled_timeframes
FROM watchlists w
LEFT JOIN user_settings s ON s.clerk_user_id = w.clerk_user_id
ORDER BY w.clerk_user_id, w.symbol;

-- name: ListWatchlist :many
-- Returns one row per watchlist symbol, joined with the per-symbol Telegram
-- direction preference. The COALESCE keeps the BOTH default visible to the
-- web app: a row with no entry in telegram_watchlist_direction reads as
-- BOTH, which the contract type expects for a freshly added symbol.
SELECT
    w.symbol,
    w.created_at,
    COALESCE(d.direction, 'BOTH') AS telegram_direction
FROM watchlists w
LEFT JOIN telegram_watchlist_direction d
  ON d.clerk_user_id = w.clerk_user_id
 AND d.symbol        = w.symbol
WHERE w.clerk_user_id = $1
ORDER BY w.symbol;

-- Adding a symbol already on the watchlist keeps the row and moves its clock.
--
-- DO UPDATE rather than DO NOTHING because created_at is what the retention sweep measures,
-- so re-adding a symbol is how a user keeps it. The list content, its ordering, and the row
-- itself are unchanged either way; only the timestamp moves, which is why the add stays a
-- no-op from the caller's point of view.
-- name: AddWatchlistSymbol :exec
INSERT INTO watchlists (clerk_user_id, symbol) VALUES ($1, $2)
ON CONFLICT (clerk_user_id, symbol) DO UPDATE SET created_at = NOW();

-- name: RemoveWatchlistSymbol :exec
DELETE FROM watchlists WHERE clerk_user_id = $1 AND symbol = $2;

-- name: CountWatchlistSymbols :one
SELECT COUNT(*) FROM watchlists WHERE clerk_user_id = $1;

-- name: IsWatchlistSymbol :one
-- Returns the watchlist row, or no rows if the symbol is not on the user's
-- watchlist. The handler uses this to validate PUT
-- /v1/watchlist/:symbol/telegram-direction: a direction set on a non-watchlist
-- symbol would silently never fire, so the API refuses the request.
SELECT symbol FROM watchlists
WHERE clerk_user_id = $1 AND symbol = $2;

-- The retention sweep, one bounded batch at a time.
--
-- An unbounded DELETE over an expired set would hold row locks across all of it while ingest
-- is reading the same table to reconcile subscriptions. Oldest first so each batch stays
-- contiguous in watchlists_created_at_idx.
--
-- The row-value IN keeps the batch limit meaningful: watchlists is keyed by
-- (clerk_user_id, symbol) and has no surrogate id, so the subquery selects the pair.
-- name: DeleteWatchlistRowsOlderThan :execrows
DELETE FROM watchlists
WHERE (clerk_user_id, symbol) IN (
    SELECT expired.clerk_user_id, expired.symbol FROM watchlists AS expired
    WHERE expired.created_at < sqlc.arg(cutoff)
    ORDER BY expired.created_at
    LIMIT sqlc.arg(batch_size)
);

-- Counts what a sweep would delete without deleting it, for the dry-run pass that sizes the
-- first production run.
-- name: CountWatchlistRowsOlderThan :one
SELECT COUNT(*) FROM watchlists WHERE created_at < sqlc.arg(cutoff);

-- Taken by the sweep so that several API replicas running the same ticker do not delete the
-- same rows at once. Transaction-scoped, so a replica that dies mid-sweep releases it.
-- name: TryWatchlistRetentionLock :one
SELECT pg_try_advisory_xact_lock(sqlc.arg(lock_key)::BIGINT);
