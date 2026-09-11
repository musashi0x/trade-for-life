-- +goose Up
-- +goose StatementBegin

-- Supports the retention sweep, which selects the oldest expired watchlist rows first and
-- deletes them one bounded batch at a time.
--
-- Without it that selection is a sequential scan of the whole table on every pass, and the
-- pass runs while ingest is reading the same table to reconcile stream subscriptions. The
-- index is on created_at alone: the sweep is the only reader that does not already know the
-- owner, and every other watchlist query is answered by the primary key.
CREATE INDEX watchlists_created_at_idx ON watchlists (created_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS watchlists_created_at_idx;
-- +goose StatementEnd
