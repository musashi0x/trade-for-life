-- Queries backing server-side scanning.
--
-- Results are shared: one row per symbol, with each account's enabled timeframes applied as
-- a filter over them at read time. Nothing here is scoped by account, because nothing here
-- is per-account.

-- name: UpsertScanResult :exec
INSERT INTO scan_results (
    symbol, forming_timeframes, freshest_candles_since_alignment, mtf_confirmed,
    last_price, price_change_percent_24h, quote_volume_24h,
    payload, newest_candle_open_time, computed_at, cycle_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NOW(), $10)
ON CONFLICT (symbol) DO UPDATE SET
    forming_timeframes               = EXCLUDED.forming_timeframes,
    freshest_candles_since_alignment = EXCLUDED.freshest_candles_since_alignment,
    mtf_confirmed                    = EXCLUDED.mtf_confirmed,
    last_price                       = EXCLUDED.last_price,
    price_change_percent_24h         = EXCLUDED.price_change_percent_24h,
    quote_volume_24h                 = EXCLUDED.quote_volume_24h,
    payload                          = EXCLUDED.payload,
    newest_candle_open_time          = EXCLUDED.newest_candle_open_time,
    computed_at                      = NOW(),
    cycle_id                         = EXCLUDED.cycle_id;

-- Reads the whole screener. The set is a few hundred rows, so it is returned in one query
-- and filtered per account in the API rather than paginated — pagination over a list the
-- client re-sorts locally would just move the sort server-side without saving anything.
-- name: ListScanResults :many
SELECT * FROM scan_results
ORDER BY quote_volume_24h DESC;

-- name: GetScanResult :one
SELECT * FROM scan_results WHERE symbol = $1;

-- Drops rows for symbols no longer in the scan set, so a delisted pair stops appearing in
-- the screener rather than sitting there frozen at its last computed state.
-- name: DeleteScanResultsOutsideSet :exec
DELETE FROM scan_results WHERE symbol <> ALL($1::TEXT[]);

-- name: CountScanResults :one
SELECT COUNT(*) FROM scan_results;
