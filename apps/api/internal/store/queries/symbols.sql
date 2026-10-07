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
-- The trading rules are overwritten on every refresh, including with NULL: exchangeInfo is
-- the source of truth, and a rule Binance stopped publishing must not linger as a stale
-- value that paper trading would keep validating against.
INSERT INTO symbols (
    symbol, base_asset, quote_asset, quote_volume_24h,
    last_price, price_change_percent_24h, eligible,
    tick_size, step_size, min_qty, max_qty, min_notional,
    min_trailing_above_delta, max_trailing_above_delta,
    min_trailing_below_delta, max_trailing_below_delta,
    allow_trailing_stop, oco_allowed, updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, NOW()
)
ON CONFLICT (symbol) DO UPDATE SET
    base_asset               = EXCLUDED.base_asset,
    quote_asset              = EXCLUDED.quote_asset,
    quote_volume_24h         = EXCLUDED.quote_volume_24h,
    last_price               = EXCLUDED.last_price,
    price_change_percent_24h = EXCLUDED.price_change_percent_24h,
    eligible                 = EXCLUDED.eligible,
    tick_size                = EXCLUDED.tick_size,
    step_size                = EXCLUDED.step_size,
    min_qty                  = EXCLUDED.min_qty,
    max_qty                  = EXCLUDED.max_qty,
    min_notional             = EXCLUDED.min_notional,
    min_trailing_above_delta = EXCLUDED.min_trailing_above_delta,
    max_trailing_above_delta = EXCLUDED.max_trailing_above_delta,
    min_trailing_below_delta = EXCLUDED.min_trailing_below_delta,
    max_trailing_below_delta = EXCLUDED.max_trailing_below_delta,
    allow_trailing_stop      = EXCLUDED.allow_trailing_stop,
    oco_allowed              = EXCLUDED.oco_allowed,
    updated_at               = NOW();

-- Delisted pairs are marked ineligible rather than deleted, so historical alerts that
-- reference them still resolve.
--
-- Only rows still eligible are touched, so RETURNING names exactly the symbols this refresh
-- retired rather than every pair ever delisted. Paper trading cancels open orders on those.
-- name: MarkSymbolsIneligible :many
UPDATE symbols SET eligible = FALSE, updated_at = NOW()
WHERE eligible
  AND symbol <> ALL($1::TEXT[])
RETURNING symbol;

-- name: GetTradableSymbol :one
-- What paper trading needs to validate an order on one symbol. Ineligible and filterless
-- rows are returned rather than filtered out, so the caller can tell "no such symbol" from
-- "not tradable right now".
SELECT symbol, base_asset, quote_asset, eligible,
       tick_size, step_size, min_qty, max_qty, min_notional,
       min_trailing_above_delta, max_trailing_above_delta,
       min_trailing_below_delta, max_trailing_below_delta,
       allow_trailing_stop, oco_allowed
FROM symbols
WHERE symbol = $1;
