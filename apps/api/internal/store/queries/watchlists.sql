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

-- name: AddWatchlistSymbol :exec
INSERT INTO watchlists (clerk_user_id, symbol) VALUES ($1, $2)
ON CONFLICT (clerk_user_id, symbol) DO NOTHING;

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
