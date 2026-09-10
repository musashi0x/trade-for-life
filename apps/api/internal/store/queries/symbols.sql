-- Queries for the shared symbol universe.
--
-- The per-account queries — watchlists, settings, alerts — arrive with the tasks that
-- introduce their endpoints. These exist so the generated package is real from the start
-- rather than an empty placeholder.

-- name: GetSymbol :one
SELECT * FROM symbols WHERE symbol = $1;

-- name: ListEligibleSymbols :many
SELECT *
FROM symbols
WHERE eligible
  AND quote_volume_24h >= $1
ORDER BY quote_volume_24h DESC
LIMIT $2;

-- name: ListEligibleAmong :many
-- The batch kline endpoint checks every missed symbol in one round trip rather than one
-- GetSymbol per symbol, so a batch of misses costs one query however large it is.
SELECT symbol
FROM symbols
WHERE eligible
  AND symbol = ANY(sqlc.arg(symbols)::TEXT[]);

-- name: CountEligibleSymbols :one
SELECT COUNT(*) FROM symbols WHERE eligible;

-- name: GetSymbolPriceChange24h :one
-- Returns the 24h price-change percent for a single symbol, used by the
-- Telegram dispatcher to populate the "%" line of the alert message. The
-- universe snapshot the worker refreshes is the source of truth; an
-- extra Binance call would defeat the point of having a shared cache.
SELECT price_change_percent_24h FROM symbols WHERE symbol = $1;

-- name: UpsertSymbol :exec
INSERT INTO symbols (
    symbol, base_asset, quote_asset, quote_volume_24h,
    last_price, price_change_percent_24h, eligible, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
ON CONFLICT (symbol) DO UPDATE SET
    base_asset               = EXCLUDED.base_asset,
    quote_asset              = EXCLUDED.quote_asset,
    quote_volume_24h         = EXCLUDED.quote_volume_24h,
    last_price               = EXCLUDED.last_price,
    price_change_percent_24h = EXCLUDED.price_change_percent_24h,
    eligible                 = EXCLUDED.eligible,
    updated_at               = NOW();

-- Delisted pairs are marked ineligible rather than deleted, so historical alerts that
-- reference them still resolve.
-- name: MarkSymbolsIneligible :exec
UPDATE symbols SET eligible = FALSE, updated_at = NOW()
WHERE symbol <> ALL($1::TEXT[]);
