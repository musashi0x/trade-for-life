-- Signal bot: configuration, decisions and the worker's cursor over market_signals.

-- name: GetSignalBotConfig :one
SELECT * FROM signal_bot_config WHERE clerk_user_id = $1;

-- name: UpsertSignalBotConfig :one
INSERT INTO signal_bot_config (
    clerk_user_id, enabled, timeframe, margin_usdt, leverage, max_positions, stop_loss_pct, take_profit_pct,
    direction, symbol_scope, on_opposite, entry_bollinger, min_volume_ratio, trailing_stop
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
ON CONFLICT (clerk_user_id) DO UPDATE
    SET enabled         = EXCLUDED.enabled,
        timeframe       = EXCLUDED.timeframe,
        margin_usdt     = EXCLUDED.margin_usdt,
        leverage        = EXCLUDED.leverage,
        max_positions   = EXCLUDED.max_positions,
        stop_loss_pct   = EXCLUDED.stop_loss_pct,
        take_profit_pct = EXCLUDED.take_profit_pct,
        direction       = EXCLUDED.direction,
        symbol_scope    = EXCLUDED.symbol_scope,
        on_opposite     = EXCLUDED.on_opposite,
        entry_bollinger = EXCLUDED.entry_bollinger,
        min_volume_ratio = EXCLUDED.min_volume_ratio,
        trailing_stop   = EXCLUDED.trailing_stop,
        updated_at      = NOW()
RETURNING *;

-- The users one signal applies to: bot enabled, same timeframe, and the symbol on their
-- watchlist unless the bot follows every symbol. The direction filter is applied later: an
-- unwanted direction must still reach a bot holding the opposite position.
-- name: ListSignalBotsForSignal :many
SELECT c.*
FROM signal_bot_config c
WHERE c.enabled AND c.timeframe = sqlc.arg(timeframe)
  AND (c.symbol_scope = 'ALL' OR EXISTS (
      SELECT 1 FROM watchlists w WHERE w.clerk_user_id = c.clerk_user_id AND w.symbol = sqlc.arg(symbol)
  ))
ORDER BY c.clerk_user_id;

-- Every enabled bot, for the reconcile sweep.
-- name: ListEnabledSignalBots :many
SELECT * FROM signal_bot_config WHERE enabled ORDER BY clerk_user_id;

-- name: SignalBotDecisionExists :one
SELECT EXISTS (
    SELECT 1 FROM signal_bot_decisions WHERE clerk_user_id = $1 AND event_id = $2
);

-- name: InsertSignalBotDecision :execrows
INSERT INTO signal_bot_decisions (
    clerk_user_id, event_id, symbol, timeframe, direction, status, reason, message,
    position_id, entry_price, stop_price, take_profit_price
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (clerk_user_id, event_id) DO NOTHING;

-- Rewrites the outcome of a decision already recorded, for the one case where the bot learns
-- it after recording: an exit refused because the price was past it, so the position was
-- closed at market.
-- name: UpdateSignalBotDecisionOutcome :execrows
UPDATE signal_bot_decisions
SET status = $3, reason = $4, message = $5
WHERE clerk_user_id = $1 AND event_id = $2;

-- One page of a user's decisions, newest first, keyset on (created_at, id).
-- name: ListSignalBotDecisions :many
SELECT * FROM signal_bot_decisions
WHERE clerk_user_id = sqlc.arg(clerk_user_id)
  AND (sqlc.narg(cursor_at)::TIMESTAMPTZ IS NULL
       OR (created_at, id) < (sqlc.narg(cursor_at)::TIMESTAMPTZ, sqlc.narg(cursor_id)::UUID))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- The decisions that opened any of the given positions: which of a user's open positions
-- the bot owns, and the exit prices it set for them.
-- name: ListSignalBotDecisionsForPositions :many
SELECT * FROM signal_bot_decisions
WHERE clerk_user_id = sqlc.arg(clerk_user_id)
  AND position_id = ANY(sqlc.arg(position_ids)::UUID[]);

-- name: GetSignalBotCursor :one
SELECT last_seq FROM signal_bot_cursor WHERE id;

-- Creates the cursor at the newest stored signal, so a first start trades nothing from
-- before it. A no-op when the cursor exists.
-- name: InitSignalBotCursor :exec
INSERT INTO signal_bot_cursor (id, last_seq)
SELECT TRUE, COALESCE(MAX(seq), 0) FROM market_signals
ON CONFLICT (id) DO NOTHING;

-- name: AdvanceSignalBotCursor :exec
UPDATE signal_bot_cursor SET last_seq = GREATEST(last_seq, $1), updated_at = NOW() WHERE id;

-- name: ListCrossoverSignalsAfter :many
SELECT * FROM market_signals
WHERE kind = 'CROSSOVER_CONFIRMED' AND seq > sqlc.arg(after_seq)
ORDER BY seq
LIMIT sqlc.arg(row_limit);

-- Deletes up to batch_size of the oldest decisions created before the cutoff.
-- name: DeleteSignalBotDecisionsOlderThan :execrows
DELETE FROM signal_bot_decisions
WHERE id IN (
    SELECT expired.id FROM signal_bot_decisions AS expired
    WHERE expired.created_at < sqlc.arg(cutoff)
    ORDER BY expired.created_at
    LIMIT sqlc.arg(batch_size)
);

-- Bot positions that have closed and whose close is not announced yet, oldest close first,
-- with what the message needs: the last fill (its price, and the order that made it, NULL for
-- a liquidation) and the position's total fees. No epoch filter: a reset closes positions of
-- the old epoch.
-- name: ListSignalBotClosesToNotify :many
SELECT d.clerk_user_id, d.event_id, d.timeframe, d.direction,
       p.symbol, p.entry_price, p.leverage, p.realized_pnl, p.close_reason, p.opened_at,
       p.closed_at::TIMESTAMPTZ AS closed_at,
       lf.price AS exit_price, lf.client_order_id AS exit_client_order_id,
       COALESCE(fees.total, 0)::NUMERIC AS fees
FROM signal_bot_decisions d
JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NOT NULL
LEFT JOIN LATERAL (
    SELECT f.price, o.client_order_id
    FROM paper_futures_fills f
    LEFT JOIN paper_futures_orders o ON o.id = f.order_id
    WHERE f.position_id = p.id
    ORDER BY f.reference_time DESC, f.filled_at DESC
    LIMIT 1
) lf ON TRUE
LEFT JOIN LATERAL (
    SELECT SUM(f.fee) AS total FROM paper_futures_fills f WHERE f.position_id = p.id
) fees ON TRUE
WHERE d.status IN ('OPENED', 'REVERSED') AND d.close_notified_at IS NULL
ORDER BY p.closed_at
LIMIT sqlc.arg(row_limit);

-- name: MarkSignalBotCloseNotified :exec
UPDATE signal_bot_decisions SET close_notified_at = NOW()
WHERE clerk_user_id = $1 AND event_id = $2;

-- One user's closed bot positions, newest close first, in the shape of
-- ListSignalBotClosesToNotify. A reset books no PnL, so its closes are left out. Decisions are
-- pruned with SIGNALS_RETENTION, which bounds the result.
-- name: ListSignalBotTrades :many
SELECT d.clerk_user_id, d.event_id, d.timeframe, d.direction,
       p.symbol, p.entry_price, p.leverage, p.realized_pnl, p.close_reason, p.opened_at,
       p.closed_at::TIMESTAMPTZ AS closed_at,
       lf.price AS exit_price, lf.client_order_id AS exit_client_order_id,
       COALESCE(fees.total, 0)::NUMERIC AS fees
FROM signal_bot_decisions d
JOIN paper_futures_positions p ON p.id = d.position_id AND p.closed_at IS NOT NULL
LEFT JOIN LATERAL (
    SELECT f.price, o.client_order_id
    FROM paper_futures_fills f
    LEFT JOIN paper_futures_orders o ON o.id = f.order_id
    WHERE f.position_id = p.id
    ORDER BY f.reference_time DESC, f.filled_at DESC
    LIMIT 1
) lf ON TRUE
LEFT JOIN LATERAL (
    SELECT SUM(f.fee) AS total FROM paper_futures_fills f WHERE f.position_id = p.id
) fees ON TRUE
WHERE d.clerk_user_id = sqlc.arg(clerk_user_id)
  AND d.status IN ('OPENED', 'REVERSED')
  AND p.close_reason <> 'RESET'
ORDER BY p.closed_at DESC;

-- Confirmed crossovers of one timeframe whose confirmation candle opened in [from, until),
-- in the order a backtest replays them.
-- name: ListCrossoversBetween :many
SELECT * FROM market_signals
WHERE kind = 'CROSSOVER_CONFIRMED' AND timeframe = sqlc.arg(timeframe)
  AND candle_open_time >= sqlc.arg(from_time) AND candle_open_time < sqlc.arg(until_time)
ORDER BY candle_open_time, seq;

-- The oldest stored confirmation candle of one timeframe's crossovers, NULL when none.
-- name: OldestCrossoverTime :one
SELECT MIN(candle_open_time)::TIMESTAMPTZ FROM market_signals
WHERE kind = 'CROSSOVER_CONFIRMED' AND timeframe = sqlc.arg(timeframe);
