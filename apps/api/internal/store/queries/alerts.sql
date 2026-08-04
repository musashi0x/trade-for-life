-- Queries backing persisted alert history, per-user read state, and the retention sweep.
--
-- Every account-scoped statement filters on clerk_user_id in the statement itself rather
-- than by the caller remembering to. A query that could return or update another account's
-- alert is one forgotten WHERE clause away from being a data leak, so the constraint lives
-- here.

-- fired_at is left to its DEFAULT NOW() rather than accepted as a parameter: the raise time
-- is what history is ordered and expired by, and a writer with a skewed clock supplying its
-- own would reorder a user's feed and hide rows behind the retention cutoff early.
-- name: InsertAlert :one
INSERT INTO alerts (
    clerk_user_id, type, symbol, timeframe, timeframes, direction,
    candle_open_time, ema_distance, price, with_structure,
    suppressed, suppressed_reason, cycle_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- One page of history, newest first.
--
-- The keyset is (fired_at, id) — the sort key itself, compared as a row. Paginating on a
-- column the ORDER BY does not use is precisely how pages repeat and skip rows, and fired_at
-- alone is not unique: one transaction raising several alerts stamps them all with the same
-- NOW(), so id is the tie-break that makes the order total.
--
-- Deliberately not seq. seq's ordering is only trustworthy while a single writer holds it —
-- see the column comment in 00001 — and that promise is spent on the event stream, whose
-- cursor never looks back. History is re-readable from the top, so it does not need to
-- borrow the same guarantee and does not add a second thing to fix if alert writing is ever
-- sharded.
-- name: ListAlerts :many
SELECT * FROM alerts
WHERE clerk_user_id = sqlc.arg(clerk_user_id)
  AND (sqlc.arg(include_suppressed)::BOOLEAN OR NOT suppressed)
  AND (
      sqlc.narg(cursor_fired_at)::TIMESTAMPTZ IS NULL
      OR (fired_at, id) < (
          sqlc.narg(cursor_fired_at)::TIMESTAMPTZ,
          sqlc.narg(cursor_id)::UUID
      )
  )
ORDER BY fired_at DESC, id DESC
LIMIT sqlc.arg(page_size);

-- Suppressed rows are excluded: a suppressed alert is by definition one the user was never
-- shown, and counting it as unread would put a badge on something muting was meant to
-- withhold.
-- name: CountUnreadAlerts :one
SELECT COUNT(*) FROM alerts
WHERE clerk_user_id = $1 AND read_at IS NULL AND NOT suppressed;

-- COALESCE rather than a read_at IS NULL guard, so a repeated mark-read is a no-op that
-- still reports the row as found. Without it a retry could not be told apart from an id
-- belonging to somebody else, which is the one case that must answer 404.
-- name: MarkAlertRead :one
UPDATE alerts SET read_at = COALESCE(read_at, NOW())
WHERE id = sqlc.arg(id) AND clerk_user_id = sqlc.arg(clerk_user_id)
RETURNING id;

-- name: MarkAlertsRead :execrows
UPDATE alerts SET read_at = NOW()
WHERE clerk_user_id = sqlc.arg(clerk_user_id)
  AND read_at IS NULL
  AND id = ANY(sqlc.arg(ids)::UUID[]);

-- name: MarkAllAlertsRead :execrows
UPDATE alerts SET read_at = NOW()
WHERE clerk_user_id = $1 AND read_at IS NULL;

-- The retention sweep, one bounded batch at a time.
--
-- An unbounded DELETE over an expired set would hold row locks across all of it and write
-- one enormous WAL record while the worker is trying to insert into the same table. Oldest
-- first so each batch stays contiguous in alerts_fired_at_idx.
-- name: DeleteAlertsOlderThan :execrows
DELETE FROM alerts
WHERE id IN (
    SELECT expired.id FROM alerts AS expired
    WHERE expired.fired_at < sqlc.arg(cutoff)
    ORDER BY expired.fired_at
    LIMIT sqlc.arg(batch_size)
);

-- Taken by the sweep so that several API replicas running the same ticker do not delete the
-- same rows at once. Transaction-scoped, so a replica that dies mid-sweep releases it.
-- name: TryAlertRetentionLock :one
SELECT pg_try_advisory_xact_lock(sqlc.arg(lock_key)::BIGINT);
