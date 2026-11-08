-- +goose Up
-- +goose StatementBegin

-- The signal bot: per-user configuration, one decision row per signal the bot acted on or
-- skipped, and the worker's read position in market_signals.
--
-- The bot trades in the user's paper futures wallet. It owns no positions of its own: a
-- position is a bot position because a decision row names it, and a bot order is one whose
-- client_order_id starts with 'bot-'.
CREATE TABLE signal_bot_config (
    clerk_user_id   TEXT           PRIMARY KEY REFERENCES user_settings(clerk_user_id) ON DELETE CASCADE,
    enabled         BOOLEAN        NOT NULL DEFAULT FALSE,
    timeframe       TEXT           NOT NULL CHECK (timeframe IN ('1h', '4h', '1d')),
    margin_usdt     NUMERIC(38,18) NOT NULL CHECK (margin_usdt > 0),
    leverage        INTEGER        NOT NULL CHECK (leverage BETWEEN 1 AND 200),
    max_positions   INTEGER        NOT NULL CHECK (max_positions >= 1),
    stop_loss_pct   NUMERIC(38,18) NOT NULL CHECK (stop_loss_pct > 0),
    take_profit_pct NUMERIC(38,18) NOT NULL CHECK (take_profit_pct > 0),
    updated_at      TIMESTAMPTZ    NOT NULL DEFAULT NOW()
);

-- Only enabled bots are scanned for each signal.
CREATE INDEX signal_bot_config_enabled_idx ON signal_bot_config (timeframe) WHERE enabled;

CREATE TABLE signal_bot_decisions (
    id                UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    clerk_user_id     TEXT           NOT NULL REFERENCES user_settings(clerk_user_id) ON DELETE CASCADE,
    -- The market_signals event this decision answers. Not a foreign key: signals are pruned
    -- on their own schedule.
    event_id          TEXT           NOT NULL,
    symbol            TEXT           NOT NULL,
    timeframe         TEXT           NOT NULL,
    direction         TEXT           NOT NULL CHECK (direction IN ('UP', 'DOWN')),
    status            TEXT           NOT NULL CHECK (status IN ('OPENED', 'REVERSED', 'SKIPPED', 'FAILED')),
    reason            TEXT           NULL,
    message           TEXT           NULL,
    -- The futures position the bot opened. Always set for OPENED and REVERSED; also kept on
    -- a FAILED decision whose position was opened and then closed at once (EXIT_WOULD_TRIGGER).
    position_id       UUID           NULL,
    entry_price       NUMERIC(38,18) NULL,
    stop_price        NUMERIC(38,18) NULL,
    take_profit_price NUMERIC(38,18) NULL,
    created_at        TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    -- One decision per user per signal: reprocessing a signal after a restart is a no-op.
    UNIQUE (clerk_user_id, event_id),
    CHECK (status NOT IN ('OPENED', 'REVERSED') OR position_id IS NOT NULL)
);

CREATE INDEX signal_bot_decisions_user_idx ON signal_bot_decisions (clerk_user_id, created_at DESC, id DESC);
CREATE INDEX signal_bot_decisions_position_idx ON signal_bot_decisions (position_id) WHERE position_id IS NOT NULL;

-- The worker's position in market_signals. One row; the single-instance worker is the only
-- writer.
CREATE TABLE signal_bot_cursor (
    id         BOOLEAN     PRIMARY KEY DEFAULT TRUE CHECK (id),
    last_seq   BIGINT      NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Bot positions and orders are ordinary futures rows and stay where they are.
DROP TABLE IF EXISTS signal_bot_cursor;
DROP TABLE IF EXISTS signal_bot_decisions;
DROP TABLE IF EXISTS signal_bot_config;

-- +goose StatementEnd
