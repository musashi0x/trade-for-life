-- +goose Up
-- +goose StatementBegin

-- The latest scan result per symbol.
--
-- One row per symbol, not per symbol per account. Timeframes are scanned system-wide and
-- each account's enabled set is applied as a filter over the shared result, so two users
-- with different timeframes still share one computation. Per-account rows would multiply
-- the table by the user count to store identical numbers.
CREATE TABLE scan_results (
    symbol TEXT PRIMARY KEY,

    -- Columns the screener sorts and filters on, lifted out of the payload so a query does
    -- not have to parse JSON to answer "what is forming".
    forming_timeframes              TEXT[]           NOT NULL,
    freshest_candles_since_alignment INTEGER,
    mtf_confirmed                   BOOLEAN          NOT NULL DEFAULT FALSE,
    last_price                      DOUBLE PRECISION NOT NULL,
    price_change_percent_24h        DOUBLE PRECISION NOT NULL,
    quote_volume_24h                DOUBLE PRECISION NOT NULL,

    -- The full screener row, including the per-timeframe analyses. Held as a document
    -- because its shape is the indicator output, which the database has no reason to model
    -- column by column and every reason not to have to migrate when a field is added.
    payload JSONB NOT NULL,

    -- Newest candle open time consumed per timeframe, in epoch milliseconds:
    -- {"5m": 1700000000000, ...}. Staleness is derived from this at read time rather than
    -- stored, because a stored flag goes stale itself the moment the clock moves.
    newest_candle_open_time JSONB NOT NULL DEFAULT '{}'::JSONB,

    computed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- The cycle that produced this row, so "why does this say what it says" resolves to
    -- that cycle's log lines.
    cycle_id TEXT
);

-- The screener's default ordering: freshest alignment first among forming symbols.
CREATE INDEX scan_results_freshest_idx
    ON scan_results (freshest_candles_since_alignment)
    WHERE freshest_candles_since_alignment IS NOT NULL;

-- Volume ordering, and the tie-break for symbols with no alignment age.
CREATE INDEX scan_results_volume_idx ON scan_results (quote_volume_24h DESC);

-- Sweeping rows for symbols that have left the scan set.
CREATE INDEX scan_results_computed_at_idx ON scan_results (computed_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS scan_results;
-- +goose StatementEnd
