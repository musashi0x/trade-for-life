-- +goose Up
-- +goose StatementBegin

-- Identity comes from Clerk. This schema stores the Clerk user id as an opaque ownership
-- key and nothing else about the user: no email, no name, no credentials. There is
-- deliberately no `users` table — replicating Clerk's user records here would add a
-- webhook, signature verification, and a replication-lag failure mode for no current gain.

-- The symbol universe, refreshed from Binance. Shared across all accounts: this is market
-- data, not user data.
CREATE TABLE symbols (
    symbol                   TEXT PRIMARY KEY,
    base_asset               TEXT             NOT NULL,
    quote_asset              TEXT             NOT NULL,
    quote_volume_24h         DOUBLE PRECISION NOT NULL,
    last_price               DOUBLE PRECISION NOT NULL,
    price_change_percent_24h DOUBLE PRECISION NOT NULL,
    -- False once a pair stops meeting the eligibility rules. Rows are kept rather than
    -- deleted so historical alerts referencing a delisted pair still resolve.
    eligible                 BOOLEAN          NOT NULL DEFAULT TRUE,
    updated_at               TIMESTAMPTZ      NOT NULL DEFAULT NOW()
);

CREATE INDEX symbols_eligible_volume_idx
    ON symbols (quote_volume_24h DESC)
    WHERE eligible;

-- One row per watched pair per account.
CREATE TABLE watchlists (
    clerk_user_id TEXT        NOT NULL,
    symbol        TEXT        NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- The composite key makes a duplicate add a no-op at the database level rather than
    -- depending on the application to check first.
    PRIMARY KEY (clerk_user_id, symbol)
);

-- Answers "which symbols does any account watch", which drives stream subscriptions.
CREATE INDEX watchlists_symbol_idx ON watchlists (symbol);

-- One row per account. Columns rather than a JSON blob: the scan and alert evaluators read
-- these fields individually, and typed columns make an invalid value a write-time failure
-- instead of a runtime surprise inside the evaluator.
CREATE TABLE user_settings (
    clerk_user_id          TEXT PRIMARY KEY,
    ema_periods            INTEGER[]        NOT NULL,
    formation_window       INTEGER          NOT NULL,
    touch_threshold        DOUBLE PRECISION NOT NULL,
    enabled_timeframes     TEXT[]           NOT NULL,
    min_aligned_timeframes INTEGER          NOT NULL,
    anchor_timeframe       TEXT             NOT NULL,
    cross_alert_timeframes TEXT[]           NOT NULL,
    min_quote_volume_24h   DOUBLE PRECISION NOT NULL,
    alerts_watchlist_only  BOOLEAN          NOT NULL,
    alert_cooldown_ms      INTEGER          NOT NULL,
    muted                  BOOLEAN          NOT NULL,
    notifications_enabled  BOOLEAN          NOT NULL,
    created_at             TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ      NOT NULL DEFAULT NOW(),

    CONSTRAINT user_settings_ema_periods_ascending CHECK (
        array_length(ema_periods, 1) >= 2
    ),
    CONSTRAINT user_settings_formation_window_positive CHECK (formation_window > 0),
    CONSTRAINT user_settings_touch_threshold_range CHECK (
        touch_threshold >= 0 AND touch_threshold <= 1
    ),
    CONSTRAINT user_settings_anchor_timeframe_valid CHECK (
        anchor_timeframe IN ('5m', '15m', '1h', '4h', '1d')
    ),
    CONSTRAINT user_settings_min_aligned_positive CHECK (min_aligned_timeframes >= 1),
    CONSTRAINT user_settings_cooldown_non_negative CHECK (alert_cooldown_ms >= 0)
);

-- Durable alert history. This is the record of what fired — platform log retention is
-- finite and must never be relied on for it.
CREATE TABLE alerts (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Monotonic per-row sequence backing event-stream delivery: a reconnecting client
    -- supplies the last value it saw and receives everything after it.
    --
    -- Gaps are normal and harmless — a rolled-back insert consumes its identity value and
    -- `WHERE seq > cursor` does not care. The hazard is out-of-order *visibility*: values
    -- are assigned before commit, so with concurrent writers a transaction holding seq 10
    -- can commit after one holding seq 11. A reader that advances its cursor to 11 in
    -- between would never deliver 10.
    --
    -- Safe today because the single-instance worker is the only alert writer. If alert
    -- writing is ever sharded, this must be revisited before it silently skips alerts —
    -- switch the cursor to fired_at with an overlap window, or gate delivery behind a
    -- commit-ordered outbox.
    seq              BIGINT GENERATED ALWAYS AS IDENTITY,
    clerk_user_id    TEXT             NOT NULL,
    type             TEXT             NOT NULL,
    symbol           TEXT             NOT NULL,
    -- Null for multi-timeframe alerts, which are not scoped to one timeframe.
    timeframe        TEXT,
    timeframes       TEXT[]           NOT NULL,
    direction        TEXT             NOT NULL,
    -- Open time of the triggering candle, in epoch milliseconds. Part of the dedupe key.
    candle_open_time BIGINT           NOT NULL,
    ema_distance     DOUBLE PRECISION NOT NULL,
    price            DOUBLE PRECISION NOT NULL,
    with_structure   BOOLEAN,
    fired_at         TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    suppressed       BOOLEAN          NOT NULL DEFAULT FALSE,
    suppressed_reason TEXT,
    -- Identifies the scan cycle that raised this alert, so "why did this fire" resolves to
    -- that cycle's log lines.
    cycle_id         TEXT,
    -- Null until the user reads it; drives the unread count.
    read_at          TIMESTAMPTZ,

    CONSTRAINT alerts_type_valid CHECK (type IN ('MTF_TREND', 'EMA_CROSS', 'EMA_TOUCH')),
    CONSTRAINT alerts_direction_valid CHECK (direction IN ('UP', 'DOWN')),
    CONSTRAINT alerts_timeframe_valid CHECK (
        timeframe IS NULL OR timeframe IN ('5m', '15m', '1h', '4h', '1d')
    ),
    CONSTRAINT alerts_suppressed_reason_valid CHECK (
        suppressed_reason IS NULL OR suppressed_reason IN ('cooldown', 'muted')
    ),
    -- A reason without suppression, or suppression without a reason, is a bug in the
    -- writer rather than a state the reader should have to handle.
    CONSTRAINT alerts_suppressed_reason_consistent CHECK (
        (suppressed AND suppressed_reason IS NOT NULL)
        OR (NOT suppressed AND suppressed_reason IS NULL)
    )
);

CREATE UNIQUE INDEX alerts_seq_idx ON alerts (seq);

-- History reads: newest first for one account.
CREATE INDEX alerts_user_fired_at_idx ON alerts (clerk_user_id, fired_at DESC);

-- Event-stream backfill: everything after a supplied cursor for one account.
CREATE INDEX alerts_user_seq_idx ON alerts (clerk_user_id, seq);

-- Unread count, kept small by the partial predicate.
CREATE INDEX alerts_user_unread_idx
    ON alerts (clerk_user_id)
    WHERE read_at IS NULL AND NOT suppressed;

-- Retention sweep scans by age across all accounts.
CREATE INDEX alerts_fired_at_idx ON alerts (fired_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS alerts;
DROP TABLE IF EXISTS user_settings;
DROP TABLE IF EXISTS watchlists;
DROP TABLE IF EXISTS symbols;
-- +goose StatementEnd
