-- Records one signal. A repeat of an event_id already stored is a no-op: the producer may
-- hand the same confirm over again after a restart, and that is not an error. The EMA pair
-- and cross candle are NULL for every kind but a crossover; the table's CHECK enforces that
-- a crossover has them.
-- name: InsertMarketSignal :execrows
INSERT INTO market_signals (
    event_id, kind, symbol, timeframe, direction, price, ema_fast, ema_slow,
    candle_open_time, cross_open_time, detected_at, catch_up, details
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (event_id) DO NOTHING;

-- One page of the feed, newest first. Every filter is optional: a NULL scalar or an empty
-- symbol list matches everything. The caller asks for one row more than it serves to learn
-- whether an older page exists.
-- name: ListMarketSignals :many
SELECT * FROM market_signals
WHERE (sqlc.narg(before_seq)::BIGINT IS NULL OR seq < sqlc.narg(before_seq)::BIGINT)
  AND (sqlc.narg(kind)::TEXT IS NULL OR kind = sqlc.narg(kind)::TEXT)
  AND (sqlc.narg(timeframe)::TEXT IS NULL OR timeframe = sqlc.narg(timeframe)::TEXT)
  AND (sqlc.narg(direction)::TEXT IS NULL OR direction = sqlc.narg(direction)::TEXT)
  AND (cardinality(sqlc.arg(symbols)::TEXT[]) = 0 OR symbol = ANY(sqlc.arg(symbols)::TEXT[]))
ORDER BY seq DESC
LIMIT sqlc.arg(row_limit);

-- Deletes up to batch_size of the oldest rows created before the cutoff.
-- name: DeleteMarketSignalsOlderThan :execrows
DELETE FROM market_signals
WHERE seq IN (
    SELECT expired.seq FROM market_signals AS expired
    WHERE expired.created_at < sqlc.arg(cutoff)
    ORDER BY expired.created_at
    LIMIT sqlc.arg(batch_size)
);

-- Taken by the retention sweep. Transaction-scoped, so a process that dies mid-sweep
-- releases it.
-- name: TrySignalRetentionLock :one
SELECT pg_try_advisory_xact_lock(sqlc.arg(lock_key)::BIGINT);
