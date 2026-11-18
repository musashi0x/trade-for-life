-- Queries backing paper futures: simulated USDⓈ-M perpetuals (isolated margin, one-way mode),
-- funded from the spot paper account.
--
-- The rules of paper.sql apply unchanged. Every mutation runs after the account row lock
-- (LockPaperAccountBy*) and, when it touches the futures wallet, after
-- LockPaperFuturesAccount, in that order, inside one transaction. Reads a handler serves
-- filter on the owner and on the account's current epoch in the statement itself.

-- The futures universe -----------------------------------------------------------------------

-- Trading rules are overwritten on every refresh, including with NULL, as for spot. Brackets
-- are not touched here: they come from a separate daily refresh with its own failure modes.
-- name: UpsertFuturesSymbol :exec
INSERT INTO futures_symbols (
    symbol, base_asset, quote_asset, eligible,
    tick_size, min_price, max_price, step_size, min_qty, max_qty,
    market_step_size, market_min_qty, market_max_qty, min_notional, updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NOW()
)
ON CONFLICT (symbol) DO UPDATE SET
    base_asset       = EXCLUDED.base_asset,
    quote_asset      = EXCLUDED.quote_asset,
    eligible         = EXCLUDED.eligible,
    tick_size        = EXCLUDED.tick_size,
    min_price        = EXCLUDED.min_price,
    max_price        = EXCLUDED.max_price,
    step_size        = EXCLUDED.step_size,
    min_qty          = EXCLUDED.min_qty,
    max_qty          = EXCLUDED.max_qty,
    market_step_size = EXCLUDED.market_step_size,
    market_min_qty   = EXCLUDED.market_min_qty,
    market_max_qty   = EXCLUDED.market_max_qty,
    min_notional     = EXCLUDED.min_notional,
    updated_at       = NOW();

-- Only rows still eligible are touched, so RETURNING names exactly the symbols this refresh
-- retired: their positions are closed and their orders cancelled.
-- name: MarkFuturesSymbolsIneligible :many
UPDATE futures_symbols SET eligible = FALSE, updated_at = NOW()
WHERE eligible
  AND symbol <> ALL(sqlc.arg(keep)::TEXT[])
RETURNING symbol;

-- name: ListEligibleFuturesSymbols :many
SELECT symbol FROM futures_symbols WHERE eligible ORDER BY symbol;

-- Ineligible rows are returned rather than filtered out, so the caller can tell "no such
-- symbol" from "not tradable right now".
-- name: GetFuturesSymbol :one
SELECT * FROM futures_symbols WHERE symbol = $1;

-- Only for symbols already listed: a bracket row for a symbol the universe does not know would
-- be data nothing reads.
-- name: SetFuturesSymbolBrackets :execrows
UPDATE futures_symbols
SET brackets = sqlc.arg(brackets)::JSONB, brackets_updated_at = sqlc.arg(updated_at)::TIMESTAMPTZ
WHERE symbol = sqlc.arg(symbol);

-- The futures wallet -------------------------------------------------------------------------

-- Returns no row when the wallet already exists. Called under the account lock, so there is
-- no race between two first calls.
-- name: InsertPaperFuturesAccount :one
INSERT INTO paper_futures_accounts (account_id)
VALUES ($1)
ON CONFLICT (account_id) DO NOTHING
RETURNING *;

-- name: GetPaperFuturesAccount :one
SELECT * FROM paper_futures_accounts WHERE account_id = $1;

-- Always taken after LockPaperAccountBy*, never alone: the fixed order is what keeps a transfer
-- and a reset from deadlocking.
-- name: LockPaperFuturesAccount :one
SELECT * FROM paper_futures_accounts WHERE account_id = $1 FOR UPDATE;

-- Written whole: the engine returns the post-trade balance, so a retried statement cannot
-- double-apply.
-- name: SetPaperFuturesBalance :one
UPDATE paper_futures_accounts
SET balance = $2, updated_at = NOW()
WHERE account_id = $1
RETURNING *;

-- name: SetPaperFuturesWallet :one
UPDATE paper_futures_accounts
SET balance = $2, net_transfers = $3, updated_at = NOW()
WHERE account_id = $1
RETURNING *;

-- name: SetPaperAccountNetTransfers :one
UPDATE paper_accounts
SET net_transfers = $2, updated_at = NOW()
WHERE id = $1
RETURNING *;

-- Transfers ----------------------------------------------------------------------------------

-- Not filtered on epoch, like deposits: client_ref is unique per account across epochs, so the
-- idempotency check must see an old-epoch row to tell a replay from a reuse.
-- name: GetPaperTransferByClientRef :one
SELECT * FROM paper_transfers WHERE account_id = $1 AND client_ref = $2;

-- name: InsertPaperTransfer :one
INSERT INTO paper_transfers (account_id, epoch, direction, amount, client_ref)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- A transfer entry carries no market of its own meaning: reads of either market return it.
-- name: InsertPaperTransferActivity :one
INSERT INTO paper_activity (account_id, epoch, type, market, transfer_id)
VALUES ($1, $2, 'TRANSFER', $3, $4)
RETURNING *;

-- name: ListPaperTransfersByIDs :many
SELECT t.*
FROM paper_transfers t
JOIN paper_accounts a ON a.id = t.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND t.id = ANY(sqlc.arg(ids)::UUID[]);

-- Leverage -----------------------------------------------------------------------------------

-- name: GetPaperFuturesLeverage :one
SELECT leverage FROM paper_futures_leverage WHERE account_id = $1 AND symbol = $2;

-- name: ListPaperFuturesLeverage :many
SELECT symbol, leverage FROM paper_futures_leverage WHERE account_id = $1 ORDER BY symbol;

-- name: UpsertPaperFuturesLeverage :exec
INSERT INTO paper_futures_leverage (account_id, symbol, leverage)
VALUES ($1, $2, $3)
ON CONFLICT (account_id, symbol) DO UPDATE SET leverage = EXCLUDED.leverage;

-- Positions ----------------------------------------------------------------------------------

-- name: GetOpenPaperFuturesPosition :one
SELECT * FROM paper_futures_positions
WHERE account_id = $1 AND symbol = $2 AND closed_at IS NULL;

-- Worker paths know the position, not its owner; the caller locks the account the row names.
-- name: GetPaperFuturesPositionByID :one
SELECT * FROM paper_futures_positions WHERE id = $1;

-- name: GetPaperFuturesPositionForUser :one
SELECT p.*
FROM paper_futures_positions p
JOIN paper_accounts a ON a.id = p.account_id AND a.epoch = p.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id) AND p.id = sqlc.arg(id);

-- name: InsertPaperFuturesPosition :one
INSERT INTO paper_futures_positions (
    account_id, epoch, symbol, side, quantity, entry_price, isolated_margin, leverage, opened_time
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- Written whole from the engine's result.
-- name: UpdatePaperFuturesPosition :one
UPDATE paper_futures_positions
SET quantity = $2, entry_price = $3, isolated_margin = $4, realized_pnl = $5, updated_at = NOW()
WHERE id = $1 AND closed_at IS NULL
RETURNING *;

-- name: ClosePaperFuturesPosition :one
UPDATE paper_futures_positions
SET quantity = 0, isolated_margin = 0, realized_pnl = sqlc.arg(realized_pnl),
    closed_at = NOW(), closed_time = sqlc.arg(closed_time), close_reason = sqlc.arg(close_reason),
    updated_at = NOW()
WHERE id = sqlc.arg(id) AND closed_at IS NULL
RETURNING *;

-- A reset closes every open position without booking PnL: the epoch they belong to is over.
-- name: CloseOpenPaperFuturesPositionsForReset :execrows
UPDATE paper_futures_positions
SET quantity = 0, isolated_margin = 0, closed_at = NOW(),
    closed_time = sqlc.arg(closed_time), close_reason = 'RESET', updated_at = NOW()
WHERE account_id = sqlc.arg(account_id) AND closed_at IS NULL;

-- name: ListOpenPaperFuturesPositionsForAccount :many
SELECT * FROM paper_futures_positions
WHERE account_id = $1 AND closed_at IS NULL
ORDER BY symbol;

-- The worker's position index: everything the liquidation check needs, nothing else.
-- name: ListOpenPaperFuturesPositions :many
SELECT id, account_id, symbol, side, quantity, entry_price, isolated_margin, opened_time
FROM paper_futures_positions
WHERE closed_at IS NULL
ORDER BY id;

-- name: ListOpenPaperFuturesPositionsForSymbols :many
SELECT * FROM paper_futures_positions
WHERE closed_at IS NULL AND symbol = ANY(sqlc.arg(symbols)::TEXT[])
ORDER BY id;

-- Positions that held size at funding time T: opened by a sample before T and not closed by a
-- sample before T. A position a reset closed is excluded whatever its times say: its epoch is
-- over, and charging it would move money in the new one.
-- name: ListPaperFuturesPositionsOpenAt :many
SELECT * FROM paper_futures_positions
WHERE symbol = sqlc.arg(symbol)
  AND opened_time < sqlc.arg(funding_time)
  AND (closed_at IS NULL OR (closed_time >= sqlc.arg(funding_time) AND close_reason <> 'RESET'))
ORDER BY id;

-- Open and closed positions of the current epoch, newest first, keyset-paged by (opened_at, id)
-- like the spot lists.
-- name: ListPaperFuturesPositions :many
SELECT p.*
FROM paper_futures_positions p
JOIN paper_accounts a ON a.id = p.account_id AND a.epoch = p.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND (
      sqlc.narg(cursor_at)::TIMESTAMPTZ IS NULL
      OR (p.opened_at, p.id) < (sqlc.narg(cursor_at)::TIMESTAMPTZ, sqlc.narg(cursor_id)::UUID)
  )
ORDER BY p.opened_at DESC, p.id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListPaperFuturesPositionsByIDs :many
SELECT p.*
FROM paper_futures_positions p
JOIN paper_accounts a ON a.id = p.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND p.id = ANY(sqlc.arg(ids)::UUID[]);

-- Orders -------------------------------------------------------------------------------------

-- name: InsertPaperFuturesOrder :one
INSERT INTO paper_futures_orders (
    account_id, epoch, client_order_id, symbol, side, type, quantity, price, stop_price,
    working_type, reduce_only, close_position, leverage, status, locked_amount,
    accepted_price_time
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
RETURNING *;

-- Not filtered on epoch, like spot: see GetPaperTransferByClientRef.
-- name: GetPaperFuturesOrderByClientID :one
SELECT * FROM paper_futures_orders WHERE account_id = $1 AND client_order_id = $2;

-- name: GetPaperFuturesOrderByID :one
SELECT * FROM paper_futures_orders WHERE id = $1;

-- name: GetPaperFuturesOrderForUser :one
SELECT o.*
FROM paper_futures_orders o
JOIN paper_accounts a ON a.id = o.account_id AND a.epoch = o.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id) AND o.id = sqlc.arg(id);

-- name: CountOpenPaperFuturesOrders :one
SELECT COUNT(*) FROM paper_futures_orders
WHERE account_id = $1 AND epoch = $2 AND status = 'NEW';

-- name: CountOpenPaperFuturesOrdersForSymbol :one
SELECT COUNT(*) FROM paper_futures_orders
WHERE account_id = $1 AND symbol = $2 AND status = 'NEW';

-- Every status change is conditional on NEW, so a cancel racing a fill has one winner and the
-- loser sees no row.
-- name: MarkPaperFuturesOrderFilled :one
UPDATE paper_futures_orders
SET status = 'FILLED', locked_amount = 0, working_time = sqlc.narg(working_time), updated_at = NOW()
WHERE id = sqlc.arg(id) AND status = 'NEW'
RETURNING *;

-- name: MarkPaperFuturesOrderCanceled :one
UPDATE paper_futures_orders
SET status = 'CANCELED', locked_amount = 0, cancel_reason = sqlc.arg(reason), updated_at = NOW()
WHERE id = sqlc.arg(id) AND status = 'NEW'
RETURNING *;

-- name: MarkPaperFuturesOrderExpired :one
UPDATE paper_futures_orders
SET status = 'EXPIRED', locked_amount = 0, expiry_reason = sqlc.arg(reason),
    working_time = sqlc.narg(working_time), updated_at = NOW()
WHERE id = sqlc.arg(id) AND status = 'NEW'
RETURNING *;

-- RETURNING the pre-update reservation would need a subquery; the caller sums locked_amount
-- from ListOpenPaperFuturesOrdersForAccount before cancelling instead.
-- name: CancelOpenPaperFuturesOrdersForSymbol :many
UPDATE paper_futures_orders
SET status = 'CANCELED', locked_amount = 0, cancel_reason = sqlc.arg(reason), updated_at = NOW()
WHERE account_id = sqlc.arg(account_id) AND symbol = sqlc.arg(symbol) AND status = 'NEW'
RETURNING *;

-- name: CancelOpenPaperFuturesOrders :many
UPDATE paper_futures_orders
SET status = 'CANCELED', locked_amount = 0, cancel_reason = sqlc.arg(reason), updated_at = NOW()
WHERE account_id = sqlc.arg(account_id) AND status = 'NEW'
RETURNING *;

-- name: ListOpenPaperFuturesOrdersForAccount :many
SELECT * FROM paper_futures_orders
WHERE account_id = $1 AND status = 'NEW'
ORDER BY accepted_at;

-- The worker's order index.
-- name: ListOpenPaperFuturesOrders :many
SELECT * FROM paper_futures_orders WHERE status = 'NEW' ORDER BY id;

-- Current-epoch orders, newest first. open_only narrows to resting orders.
-- name: ListPaperFuturesOrders :many
SELECT o.*
FROM paper_futures_orders o
JOIN paper_accounts a ON a.id = o.account_id AND a.epoch = o.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND (NOT sqlc.arg(open_only)::BOOLEAN OR o.status = 'NEW')
  AND (sqlc.narg(symbol)::TEXT IS NULL OR o.symbol = sqlc.narg(symbol)::TEXT)
  AND (
      sqlc.narg(cursor_at)::TIMESTAMPTZ IS NULL
      OR (o.accepted_at, o.id) < (sqlc.narg(cursor_at)::TIMESTAMPTZ, sqlc.narg(cursor_id)::UUID)
  )
ORDER BY o.accepted_at DESC, o.id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListPaperFuturesOrdersByIDs :many
SELECT o.*
FROM paper_futures_orders o
JOIN paper_accounts a ON a.id = o.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND o.id = ANY(sqlc.arg(ids)::UUID[]);

-- Fills --------------------------------------------------------------------------------------

-- name: InsertPaperFuturesFill :one
INSERT INTO paper_futures_fills (
    order_id, position_id, account_id, epoch, symbol, side, price, quantity, fee, fee_rate,
    liquidity, is_liquidation, realized_pnl, position_amt_after, reference_price, reference_time
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
RETURNING *;

-- A filled order's legs, oldest first, for an idempotent replay of its placement.
-- name: ListPaperFuturesFillsByOrder :many
SELECT * FROM paper_futures_fills WHERE order_id = $1 ORDER BY filled_at, id;

-- The size a position held at funding time T is the size after its last fill priced before T.
-- No row means the position had not opened by T.
-- name: GetPaperFuturesPositionAmtBefore :one
SELECT position_amt_after
FROM paper_futures_fills
WHERE position_id = sqlc.arg(position_id) AND reference_time < sqlc.arg(before_time)
ORDER BY reference_time DESC, filled_at DESC
LIMIT 1;

-- name: ListPaperFuturesFills :many
SELECT f.*
FROM paper_futures_fills f
JOIN paper_accounts a ON a.id = f.account_id AND a.epoch = f.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND (sqlc.narg(symbol)::TEXT IS NULL OR f.symbol = sqlc.narg(symbol)::TEXT)
  AND (
      sqlc.narg(cursor_at)::TIMESTAMPTZ IS NULL
      OR (f.filled_at, f.id) < (sqlc.narg(cursor_at)::TIMESTAMPTZ, sqlc.narg(cursor_id)::UUID)
  )
ORDER BY f.filled_at DESC, f.id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListPaperFuturesFillsByIDs :many
SELECT f.*
FROM paper_futures_fills f
JOIN paper_accounts a ON a.id = f.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND f.id = ANY(sqlc.arg(ids)::UUID[]);

-- Income -------------------------------------------------------------------------------------

-- Returns no row when the funding for this position and time was already recorded, which is
-- how settlement stays idempotent across worker restarts.
-- name: InsertPaperFuturesIncome :one
INSERT INTO paper_futures_income (
    account_id, epoch, type, symbol, amount, position_id, fill_id, transfer_id,
    funding_time, funding_rate, mark_price
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (position_id, funding_time) DO NOTHING
RETURNING *;

-- name: ListPaperFuturesIncome :many
SELECT i.*
FROM paper_futures_income i
JOIN paper_accounts a ON a.id = i.account_id AND a.epoch = i.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND (sqlc.narg(income_type)::TEXT IS NULL OR i.type = sqlc.narg(income_type)::TEXT)
  AND (
      sqlc.narg(cursor_at)::TIMESTAMPTZ IS NULL
      OR (i.created_at, i.id) < (sqlc.narg(cursor_at)::TIMESTAMPTZ, sqlc.narg(cursor_id)::UUID)
  )
ORDER BY i.created_at DESC, i.id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListPaperFuturesIncomeByIDs :many
SELECT i.*
FROM paper_futures_income i
JOIN paper_accounts a ON a.id = i.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND i.id = ANY(sqlc.arg(ids)::UUID[]);

-- Activity -----------------------------------------------------------------------------------

-- Only ever called under the account lock, like InsertPaperActivity.
-- name: InsertPaperFuturesActivity :one
INSERT INTO paper_activity (
    account_id, epoch, type, market, futures_order_id, futures_fill_id, futures_position_id,
    futures_income_id
) VALUES ($1, $2, $3, 'FUTURES', $4, $5, $6, $7)
RETURNING *;

-- Equity history -----------------------------------------------------------------------------

-- Wallets the hourly job should value: holding money or a position. A wallet emptied and
-- closed out stops producing points, which is the same as its curve going flat.
-- name: ListActivePaperFuturesAccounts :many
SELECT fa.account_id, fa.balance, fa.net_transfers, a.epoch
FROM paper_futures_accounts fa
JOIN paper_accounts a ON a.id = fa.account_id
WHERE fa.account_id > sqlc.arg(after_id)::UUID
  AND (
      fa.balance > 0
      OR EXISTS (
          SELECT 1 FROM paper_futures_positions p
          WHERE p.account_id = fa.account_id AND p.closed_at IS NULL
      )
      OR EXISTS (
          SELECT 1 FROM paper_futures_orders o
          WHERE o.account_id = fa.account_id AND o.status = 'NEW'
      )
  )
ORDER BY fa.account_id
LIMIT sqlc.arg(row_limit);

-- name: ListOpenPaperFuturesPositionsForAccounts :many
SELECT * FROM paper_futures_positions
WHERE closed_at IS NULL AND account_id = ANY(sqlc.arg(account_ids)::UUID[])
ORDER BY account_id, symbol;

-- name: SumOpenPaperFuturesOrderLocks :many
SELECT account_id, COALESCE(SUM(locked_amount), 0)::NUMERIC(38,18) AS locked
FROM paper_futures_orders
WHERE status = 'NEW' AND account_id = ANY(sqlc.arg(account_ids)::UUID[])
GROUP BY account_id;

-- A rerun of the same hour is a no-op, as for spot.
-- name: InsertPaperFuturesEquitySnapshot :execrows
INSERT INTO paper_futures_equity_snapshots (account_id, epoch, taken_at, equity, net_transfers)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (account_id, taken_at) DO NOTHING;

-- name: ListPaperFuturesEquity :many
SELECT s.taken_at, s.equity, s.net_transfers
FROM paper_futures_equity_snapshots s
JOIN paper_accounts a ON a.id = s.account_id AND a.epoch = s.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND s.taken_at >= sqlc.arg(from_time)::TIMESTAMPTZ
  AND s.taken_at <= sqlc.arg(to_time)::TIMESTAMPTZ
ORDER BY s.taken_at;

-- name: DeletePaperFuturesEquitySnapshotsBefore :execrows
DELETE FROM paper_futures_equity_snapshots WHERE taken_at < $1;

-- Pruning old epochs -------------------------------------------------------------------------

-- Old-epoch rows are invisible to every read and touched by no writer, so they are deleted
-- without the account lock, children first.
-- name: DeleteStalePaperFuturesIncome :execrows
DELETE FROM paper_futures_income i
USING paper_accounts a
WHERE i.account_id = a.id AND i.epoch < a.epoch AND i.created_at < $1;

-- name: DeleteStalePaperFuturesFills :execrows
DELETE FROM paper_futures_fills f
USING paper_accounts a
WHERE f.account_id = a.id AND f.epoch < a.epoch AND f.filled_at < $1;

-- name: DeleteStalePaperFuturesOrders :execrows
DELETE FROM paper_futures_orders o
USING paper_accounts a
WHERE o.account_id = a.id AND o.epoch < a.epoch AND o.updated_at < $1;

-- name: DeleteStalePaperFuturesPositions :execrows
DELETE FROM paper_futures_positions p
USING paper_accounts a
WHERE p.account_id = a.id AND p.epoch < a.epoch AND p.updated_at < $1;

-- name: DeleteStalePaperTransfers :execrows
DELETE FROM paper_transfers t
USING paper_accounts a
WHERE t.account_id = a.id AND t.epoch < a.epoch AND t.created_at < $1;

-- Moves an open stop order's trigger price; the signal bot's trailing stop.
-- name: SetPaperFuturesOrderStopPrice :one
UPDATE paper_futures_orders
SET stop_price = sqlc.arg(stop_price), updated_at = NOW()
WHERE id = sqlc.arg(id) AND status = 'NEW'
RETURNING *;
