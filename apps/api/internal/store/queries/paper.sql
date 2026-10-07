-- Queries backing paper trading: simulated spot orders against live prices, per Clerk user.
--
-- Two rules shape every statement here.
--
-- Mutations are serialised per account by the account row lock (LockPaperAccountBy*), which
-- the store takes first in every write transaction. Nothing below takes that lock implicitly;
-- a statement that changes balances, orders, fills or activity is only correct when run after
-- it, inside the same transaction.
--
-- Reads that a handler serves filter on the owner (clerk_user_id) and on the account's current
-- epoch in the statement itself, by joining paper_accounts. A reset bumps the epoch instead of
-- deleting history, so a read that forgot the epoch would show pre-reset orders as current, and
-- one that forgot the owner would be a data leak. Keeping both in the SQL means a caller cannot
-- forget either.

-- Returns no row when the account already exists, which is how the caller knows whether to
-- seed the starting balance. Concurrent first calls are safe: the loser blocks on the unique
-- index until the winner commits and then takes the DO NOTHING branch.
-- name: InsertPaperAccount :one
INSERT INTO paper_accounts (clerk_user_id, starting_balance)
VALUES ($1, $2)
ON CONFLICT (clerk_user_id) DO NOTHING
RETURNING *;

-- name: GetPaperAccountByUser :one
SELECT * FROM paper_accounts WHERE clerk_user_id = $1;

-- The serialisation point for every user-initiated mutation (place, cancel, reset).
-- name: LockPaperAccountByUser :one
SELECT * FROM paper_accounts WHERE clerk_user_id = $1 FOR UPDATE;

-- The same lock for worker paths, which know the order but not its owner.
-- name: LockPaperAccountByID :one
SELECT * FROM paper_accounts WHERE id = $1 FOR UPDATE;

-- A reset zeroes net_deposits and net_transfers along with the epoch: top-ups and transfers
-- belong to the epoch they were made in, so the deposit cap and the PnL baseline both start over.
-- name: BumpPaperAccountEpoch :one
UPDATE paper_accounts
SET epoch = epoch + 1, starting_balance = $2, net_deposits = 0, net_transfers = 0, updated_at = NOW()
WHERE id = $1
RETURNING *;

-- name: ListPaperBalances :many
SELECT * FROM paper_balances WHERE account_id = $1 ORDER BY asset;

-- The row is written whole: the engine returns the complete post-trade balance, so there is no
-- increment here that could double-apply on a retry.
-- name: UpsertPaperBalance :exec
INSERT INTO paper_balances (account_id, asset, free, locked)
VALUES ($1, $2, $3, $4)
ON CONFLICT (account_id, asset) DO UPDATE SET
    free   = EXCLUDED.free,
    locked = EXCLUDED.locked;

-- name: DeletePaperBalances :exec
DELETE FROM paper_balances WHERE account_id = $1;

-- name: ListPaperPositions :many
SELECT * FROM paper_positions WHERE account_id = $1 ORDER BY asset;

-- name: GetPaperPosition :one
SELECT * FROM paper_positions WHERE account_id = $1 AND asset = $2;

-- name: UpsertPaperPosition :exec
INSERT INTO paper_positions (account_id, asset, avg_cost, realized_pnl)
VALUES ($1, $2, $3, $4)
ON CONFLICT (account_id, asset) DO UPDATE SET
    avg_cost     = EXCLUDED.avg_cost,
    realized_pnl = EXCLUDED.realized_pnl;

-- name: DeletePaperPositions :exec
DELETE FROM paper_positions WHERE account_id = $1;

-- The trigger columns are NULL for MARKET, LIMIT and LIMIT_MAKER. working_time is not here: an
-- order is never triggered at placement (a stop that would trigger immediately is rejected), so
-- only the worker's trigger path ever sets it.
-- name: InsertPaperOrder :one
INSERT INTO paper_orders (
    account_id, epoch, client_order_id, symbol, side, type, price, quantity,
    quote_quantity, status, locked_asset, locked_amount, accepted_price_time,
    stop_price, trailing_delta, trailing_time, trailing_extreme, trailing_extreme_time,
    order_list_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19
)
RETURNING *;

-- Deliberately not filtered on epoch: the unique constraint spans epochs, so the idempotency
-- check has to see an old-epoch row to tell a replay from a reuse that would violate it.
-- name: GetPaperOrderByClientID :one
SELECT * FROM paper_orders WHERE account_id = $1 AND client_order_id = $2;

-- Advisory only: the worker learns which account to lock from it, then re-reads the order
-- under that lock. Nothing decided from this row survives into the transaction.
-- name: GetPaperOrderAccountID :one
SELECT account_id FROM paper_orders WHERE id = $1;

-- name: GetPaperOrderForAccount :one
SELECT * FROM paper_orders WHERE id = $1 AND account_id = $2;

-- No epoch filter needed: a reset cancels every NEW order, so all open orders are current.
-- name: CountOpenPaperOrders :one
SELECT COUNT(*) FROM paper_orders WHERE account_id = $1 AND status = 'NEW';

-- Conditional transitions. No row back means the order was no longer NEW: another writer
-- filled or cancelled it first, which the caller treats as a lost race, not a failure.
-- name: MarkPaperOrderFilled :one
UPDATE paper_orders SET status = 'FILLED', updated_at = NOW()
WHERE id = $1 AND status = 'NEW'
RETURNING *;

-- name: MarkPaperOrderCanceled :one
UPDATE paper_orders SET status = 'CANCELED', cancel_reason = $2, updated_at = NOW()
WHERE id = $1 AND status = 'NEW'
RETURNING *;

-- Reset path. Locks are not released order by order because the same transaction deletes
-- every balance row.
-- name: CancelOpenPaperOrders :execrows
UPDATE paper_orders SET status = 'CANCELED', cancel_reason = $2, updated_at = NOW()
WHERE account_id = $1 AND status = 'NEW';

-- One page of the owner's current-epoch orders, newest first. The keyset is the sort key
-- itself, (accepted_at, id): accepted_at alone is not unique, because NOW() is the
-- transaction start time and a burst of placements can share it.
-- name: ListPaperOrders :many
SELECT o.*
FROM paper_orders o
JOIN paper_accounts a ON a.id = o.account_id AND a.epoch = o.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND (NOT sqlc.arg(open_only)::BOOLEAN OR o.status = 'NEW')
  AND (
      sqlc.narg(cursor_accepted_at)::TIMESTAMPTZ IS NULL
      OR (o.accepted_at, o.id) < (
          sqlc.narg(cursor_accepted_at)::TIMESTAMPTZ,
          sqlc.narg(cursor_id)::UUID
      )
  )
ORDER BY o.accepted_at DESC, o.id DESC
LIMIT sqlc.arg(row_limit);

-- Orders referenced by a page of activity. Owner-scoped like every other read even though the
-- ids came from the owner's own feed, so a bug upstream cannot turn into a cross-account read.
-- name: ListPaperOrdersByIDs :many
SELECT o.*
FROM paper_orders o
JOIN paper_accounts a ON a.id = o.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND o.id = ANY(sqlc.arg(ids)::UUID[]);

-- Every open order, for the matcher's startup load and its periodic safety-net reload. Served
-- by the partial index on status = 'NEW'. The column list must stay identical to
-- ListOpenPaperOrdersForSymbols: the store converts one row type into the other.
-- name: ListOpenPaperOrders :many
SELECT id, account_id, symbol, side, type, price, quantity, accepted_price_time,
       stop_price, trailing_delta, working_time, trailing_time, trailing_extreme,
       trailing_extreme_time, order_list_id
FROM paper_orders
WHERE status = 'NEW'
ORDER BY accepted_at, id;

-- Open orders on symbols that just left the universe, for the delisting cancel.
-- name: ListOpenPaperOrdersForSymbols :many
SELECT id, account_id, symbol, side, type, price, quantity, accepted_price_time,
       stop_price, trailing_delta, working_time, trailing_time, trailing_extreme,
       trailing_extreme_time, order_list_id
FROM paper_orders
WHERE status = 'NEW'
  AND symbol = ANY(sqlc.arg(symbols)::TEXT[])
ORDER BY accepted_at, id;

-- name: InsertPaperFill :one
INSERT INTO paper_fills (
    order_id, account_id, epoch, price, quantity, quote_amount, fee, fee_rate,
    liquidity, reference_price, reference_time
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- Orders fill in full, so there is at most one fill per order. Used by the idempotent replay.
-- name: GetPaperFillByOrder :one
SELECT * FROM paper_fills WHERE order_id = $1 ORDER BY filled_at, id LIMIT 1;

-- One page of the owner's current-epoch fills, newest first; keyset as for ListPaperOrders.
-- Symbol and side live on the order, so they are joined in rather than duplicated per fill.
-- name: ListPaperFills :many
SELECT f.*, o.symbol, o.side
FROM paper_fills f
JOIN paper_orders o ON o.id = f.order_id
JOIN paper_accounts a ON a.id = f.account_id AND a.epoch = f.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND (
      sqlc.narg(cursor_filled_at)::TIMESTAMPTZ IS NULL
      OR (f.filled_at, f.id) < (
          sqlc.narg(cursor_filled_at)::TIMESTAMPTZ,
          sqlc.narg(cursor_id)::UUID
      )
  )
ORDER BY f.filled_at DESC, f.id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListPaperFillsByIDs :many
SELECT f.*, o.symbol, o.side
FROM paper_fills f
JOIN paper_orders o ON o.id = f.order_id
JOIN paper_accounts a ON a.id = f.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND f.id = ANY(sqlc.arg(ids)::UUID[]);

-- Only ever called under the account lock; that is what makes the per-account seq gap-free.
-- name: InsertPaperActivity :one
INSERT INTO paper_activity (account_id, epoch, type, order_id, fill_id)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- Entries after the client's cursor, oldest first, current epoch only. The ACCOUNT_RESET entry
-- is written under the new epoch, so a client polling across a reset still sees it.
--
-- Spot and futures share the feed and its seq; a read names its market and gets that market's
-- entries plus the two kinds that belong to both, TRANSFER and ACCOUNT_RESET. The cursor stays
-- valid under the filter because it only ever skips forward over the other market's entries.
-- name: ListPaperActivityAfter :many
SELECT act.*
FROM paper_activity act
JOIN paper_accounts a ON a.id = act.account_id AND a.epoch = act.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND act.seq > sqlc.arg(after_seq)
  AND (act.market = sqlc.arg(market)::TEXT OR act.type IN ('TRANSFER', 'ACCOUNT_RESET'))
ORDER BY act.seq
LIMIT sqlc.arg(row_limit);

-- Accounts the hourly equity job should value: touched recently (created, reset or topped up)
-- or with recent activity. Paged by id so one run never holds a huge result set. net_deposits
-- comes from the same statement as epoch, and the caller reads balances in the same
-- transaction, so a snapshot's equity and its net deposits describe one moment.
-- name: ListActivePaperAccounts :many
SELECT a.id, a.epoch, a.net_deposits, a.net_transfers
FROM paper_accounts a
WHERE a.id > sqlc.arg(after_id)::UUID
  AND (
      a.updated_at >= sqlc.arg(since)::TIMESTAMPTZ
      OR EXISTS (
          SELECT 1 FROM paper_activity act
          WHERE act.account_id = a.id AND act.created_at >= sqlc.arg(since)::TIMESTAMPTZ
      )
  )
ORDER BY a.id
LIMIT sqlc.arg(row_limit);

-- name: ListPaperBalancesForAccounts :many
SELECT * FROM paper_balances
WHERE account_id = ANY(sqlc.arg(account_ids)::UUID[])
ORDER BY account_id, asset;

-- A rerun of the same hour (worker restart) is a no-op rather than an error. net_deposits is
-- the value read together with the balances the equity was computed from, never a fresh read.
-- name: InsertPaperEquitySnapshot :execrows
INSERT INTO paper_equity_snapshots (account_id, epoch, taken_at, equity, net_deposits, net_transfers)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (account_id, taken_at) DO NOTHING;

-- starting_balance is the account's current one, which is the baseline of every snapshot the
-- epoch join lets through: a reset is the only thing that changes it, and it bumps the epoch.
-- name: ListPaperEquity :many
SELECT s.taken_at, s.equity, s.net_deposits, s.net_transfers, a.starting_balance
FROM paper_equity_snapshots s
JOIN paper_accounts a ON a.id = s.account_id AND a.epoch = s.epoch
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND s.taken_at >= sqlc.arg(from_time)::TIMESTAMPTZ
  AND s.taken_at <= sqlc.arg(to_time)::TIMESTAMPTZ
ORDER BY s.taken_at;

-- name: DeletePaperEquitySnapshotsBefore :execrows
DELETE FROM paper_equity_snapshots WHERE taken_at < $1;

-- Old-epoch rows are invisible to every read, so deleting them needs no account lock: no
-- writer touches them and no cursor can point into them. Activity goes first because it
-- references fills and orders; the FKs cascade anyway, but explicit deletes keep the counts
-- honest. An order's updated_at is its last state change, which is never earlier than its fill.
-- name: DeleteStalePaperActivity :execrows
DELETE FROM paper_activity act
USING paper_accounts a
WHERE act.account_id = a.id AND act.epoch < a.epoch AND act.created_at < $1;

-- name: DeleteStalePaperFills :execrows
DELETE FROM paper_fills f
USING paper_accounts a
WHERE f.account_id = a.id AND f.epoch < a.epoch AND f.filled_at < $1;

-- name: DeleteStalePaperOrders :execrows
DELETE FROM paper_orders o
USING paper_accounts a
WHERE o.account_id = a.id AND o.epoch < a.epoch AND o.updated_at < $1;

-- Virtual USDT top-ups. Like every mutation above, these run only under the account lock.

-- Deliberately not filtered on epoch, like GetPaperOrderByClientID: client_ref is unique per
-- account across epochs, so the idempotency check has to see an old-epoch row to tell a replay
-- from a reuse that would violate the constraint.
-- name: GetPaperDepositByClientRef :one
SELECT * FROM paper_deposits WHERE account_id = $1 AND client_ref = $2;

-- name: InsertPaperDeposit :one
INSERT INTO paper_deposits (account_id, epoch, client_ref, amount)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- Written whole, as BumpPaperAccountEpoch writes its columns: the store adds the deposit to the
-- net_deposits it read under the lock, so a retried statement cannot double-apply.
-- name: SetPaperAccountNetDeposits :one
UPDATE paper_accounts
SET net_deposits = $2, updated_at = NOW()
WHERE id = $1
RETURNING *;

-- A separate statement from InsertPaperActivity, which every order path shares: a deposit entry
-- has no order or fill, and its type is fixed.
-- name: InsertPaperDepositActivity :one
INSERT INTO paper_activity (account_id, epoch, type, deposit_id)
VALUES ($1, $2, 'ACCOUNT_DEPOSIT', $3)
RETURNING *;

-- Deposits referenced by a page of activity; owner-scoped like ListPaperOrdersByIDs.
-- name: ListPaperDepositsByIDs :many
SELECT d.*
FROM paper_deposits d
JOIN paper_accounts a ON a.id = d.account_id
WHERE a.clerk_user_id = sqlc.arg(clerk_user_id)
  AND d.id = ANY(sqlc.arg(ids)::UUID[]);

-- Old-epoch deposits, like the other stale rows, are invisible to every read; the activity
-- entries that reference them go first in the prune order.
-- name: DeleteStalePaperDeposits :execrows
DELETE FROM paper_deposits d
USING paper_accounts a
WHERE d.account_id = a.id AND d.epoch < a.epoch AND d.created_at < $1;
