-- Queries for the Binance-parity order kinds: stop triggers, trailing checkpoints and OCO
-- order lists. The rules at the top of paper.sql apply here too: every statement that changes
-- money or order state runs after the account row lock, inside the same transaction. The one
-- exception is CheckpointPaperOrderTrailing, which touches no money and is monotonic on its own.

-- An order's feed entry, carrying its OCO list (NULL for a standalone order) so a client can
-- group a list's events without a lookup. Only ever called under the account lock.
-- name: InsertPaperOrderActivity :one
INSERT INTO paper_activity (account_id, epoch, type, order_id, fill_id, order_list_id)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- A stop order starts working. Conditional on NEW and not yet working, so a second trigger of
-- the same order (a stale index, a retried queue entry) changes nothing. A trailing order also
-- records the extreme it triggered from, monotonically: the stored extreme never moves back
-- toward the market, even if a checkpoint landed between the caller's read and this update.
-- name: MarkPaperOrderWorking :one
UPDATE paper_orders SET
    working_time = sqlc.arg(working_time)::BIGINT,
    trailing_time = COALESCE(trailing_time, sqlc.narg(trailing_time)::BIGINT),
    trailing_extreme_time = CASE
        WHEN sqlc.narg(trailing_extreme)::NUMERIC IS NULL THEN trailing_extreme_time
        WHEN trailing_extreme IS NULL
          OR (side = 'SELL' AND sqlc.narg(trailing_extreme)::NUMERIC > trailing_extreme)
          OR (side = 'BUY' AND sqlc.narg(trailing_extreme)::NUMERIC < trailing_extreme)
            THEN sqlc.narg(trailing_extreme_time)::BIGINT
        ELSE trailing_extreme_time
    END,
    trailing_extreme = CASE
        WHEN sqlc.narg(trailing_extreme)::NUMERIC IS NULL THEN trailing_extreme
        WHEN trailing_extreme IS NULL THEN sqlc.narg(trailing_extreme)::NUMERIC
        WHEN side = 'SELL' THEN GREATEST(trailing_extreme, sqlc.narg(trailing_extreme)::NUMERIC)
        ELSE LEAST(trailing_extreme, sqlc.narg(trailing_extreme)::NUMERIC)
    END,
    updated_at = NOW()
WHERE id = sqlc.arg(id) AND status = 'NEW' AND working_time IS NULL
RETURNING *;

-- The worker's trailing checkpoint, written off the hot path. No account lock: it changes no
-- balance and no status, and GREATEST (SELL) / LEAST (BUY) make it monotonic, so racing
-- writers can only move the extreme further from the market. trailing_time is set once, by
-- the first checkpoint or the trigger. Ignored once the order is working or no longer open, and
-- for an extreme no newer than acceptance (which no honest tracker can produce). updated_at is
-- left alone: it is the time of the last state change, which pruning relies on.
-- name: CheckpointPaperOrderTrailing :execrows
UPDATE paper_orders SET
    trailing_time = COALESCE(trailing_time, sqlc.arg(activated_at)::BIGINT),
    trailing_extreme_time = CASE
        WHEN trailing_extreme IS NULL
          OR (side = 'SELL' AND sqlc.arg(extreme)::NUMERIC > trailing_extreme)
          OR (side = 'BUY' AND sqlc.arg(extreme)::NUMERIC < trailing_extreme)
            THEN sqlc.arg(extreme_time)::BIGINT
        ELSE trailing_extreme_time
    END,
    trailing_extreme = CASE
        WHEN trailing_extreme IS NULL THEN sqlc.arg(extreme)::NUMERIC
        WHEN side = 'SELL' THEN GREATEST(trailing_extreme, sqlc.arg(extreme)::NUMERIC)
        ELSE LEAST(trailing_extreme, sqlc.arg(extreme)::NUMERIC)
    END
WHERE id = sqlc.arg(id)
  AND status = 'NEW'
  AND working_time IS NULL
  AND trailing_delta IS NOT NULL
  AND sqlc.arg(activated_at)::BIGINT > accepted_price_time
  AND sqlc.arg(extreme_time)::BIGINT >= sqlc.arg(activated_at)::BIGINT;

-- An OCO list.
-- name: InsertPaperOrderList :one
INSERT INTO paper_order_lists (
    account_id, epoch, list_client_order_id, contingency_type, list_status, locked_asset, locked_amount
) VALUES ($1, $2, $3, 'OCO', 'EXEC_STARTED', $4, $5)
RETURNING *;

-- Not filtered on epoch, for the same reason as GetPaperOrderByClientID: a key reused from an
-- earlier epoch must be seen to be refused.
-- name: GetPaperOrderListByClientID :one
SELECT * FROM paper_order_lists WHERE account_id = $1 AND list_client_order_id = $2;

-- name: GetPaperOrderListForAccount :one
SELECT * FROM paper_order_lists WHERE id = $1 AND account_id = $2;

-- A list's legs: the stop leg first, then the limit leg, the order Binance lists them in.
-- name: ListPaperOrderListLegs :many
SELECT * FROM paper_orders
WHERE order_list_id = $1
ORDER BY (type = 'LIMIT_MAKER'), id;

-- The other leg of a list ends EXPIRED when one leg fills or the stop leg triggers. Only legs
-- still NEW change; the caller writes their ORDER_EXPIRED entries.
-- name: ExpirePaperOrderListSiblings :many
UPDATE paper_orders SET status = 'EXPIRED', cancel_reason = sqlc.arg(reason), updated_at = NOW()
WHERE order_list_id = sqlc.arg(order_list_id) AND id <> sqlc.arg(id) AND status = 'NEW'
RETURNING *;

-- A list cancel ends every leg still open.
-- name: CancelPaperOrderListLegs :many
UPDATE paper_orders SET status = 'CANCELED', cancel_reason = sqlc.arg(reason), updated_at = NOW()
WHERE order_list_id = sqlc.arg(order_list_id) AND status = 'NEW'
RETURNING *;

-- A list finishes when its last open leg fills or is cancelled. Its reservation goes back in
-- the same transaction, so the stored remainder becomes zero. Conditional on EXEC_STARTED:
-- no row back means the list was already done, which the caller treats as inconsistent state.
-- name: ClosePaperOrderList :one
UPDATE paper_order_lists SET list_status = 'ALL_DONE', locked_amount = 0, updated_at = NOW()
WHERE id = $1 AND list_status = 'EXEC_STARTED'
RETURNING *;

-- Reset path: the same transaction deletes every balance row, so the reservations are not
-- released list by list.
-- name: CloseOpenPaperOrderLists :execrows
UPDATE paper_order_lists SET list_status = 'ALL_DONE', locked_amount = 0, updated_at = NOW()
WHERE account_id = $1 AND list_status = 'EXEC_STARTED';

-- Old-epoch lists are invisible to every read. Runs after the order prune; a leg the order
-- prune kept (updated later than the cutoff) would go with its list through the cascade, but a
-- list's updated_at is its last leg event, so it is never older than its legs.
-- name: DeleteStalePaperOrderLists :execrows
DELETE FROM paper_order_lists l
USING paper_accounts a
WHERE l.account_id = a.id AND l.epoch < a.epoch AND l.updated_at < $1;
