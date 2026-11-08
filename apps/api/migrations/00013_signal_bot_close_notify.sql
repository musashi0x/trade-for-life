-- +goose Up
-- +goose StatementBegin

-- When the worker announced that a bot position closed. NULL while the position is open or
-- its close has not been announced yet.
ALTER TABLE signal_bot_decisions ADD COLUMN close_notified_at TIMESTAMPTZ NULL;

-- Positions that closed before this column existed count as announced, so the first deploy
-- does not send a message for every historical close.
UPDATE signal_bot_decisions d
SET close_notified_at = NOW()
FROM paper_futures_positions p
WHERE p.id = d.position_id AND p.closed_at IS NOT NULL;

-- The worker's per-tick scan: bot positions whose close is still to announce.
CREATE INDEX signal_bot_decisions_close_pending_idx ON signal_bot_decisions (position_id)
    WHERE status IN ('OPENED', 'REVERSED') AND close_notified_at IS NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS signal_bot_decisions_close_pending_idx;
ALTER TABLE signal_bot_decisions DROP COLUMN IF EXISTS close_notified_at;

-- +goose StatementEnd
