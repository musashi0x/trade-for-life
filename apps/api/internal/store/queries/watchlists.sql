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
SELECT symbol FROM watchlists
WHERE clerk_user_id = $1
ORDER BY symbol;

-- name: AddWatchlistSymbol :exec
INSERT INTO watchlists (clerk_user_id, symbol) VALUES ($1, $2)
ON CONFLICT (clerk_user_id, symbol) DO NOTHING;

-- name: RemoveWatchlistSymbol :exec
DELETE FROM watchlists WHERE clerk_user_id = $1 AND symbol = $2;

-- name: CountWatchlistSymbols :one
SELECT COUNT(*) FROM watchlists WHERE clerk_user_id = $1;
