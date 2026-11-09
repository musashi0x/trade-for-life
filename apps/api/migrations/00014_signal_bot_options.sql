-- +goose Up
-- +goose StatementBegin

-- Three bot options. The defaults are what every bot did before they existed: trade both
-- directions, follow the watchlist, reverse on an opposite signal.
ALTER TABLE signal_bot_config
    ADD COLUMN direction    TEXT NOT NULL DEFAULT 'BOTH'      CHECK (direction IN ('BOTH', 'LONG', 'SHORT')),
    ADD COLUMN symbol_scope TEXT NOT NULL DEFAULT 'WATCHLIST' CHECK (symbol_scope IN ('WATCHLIST', 'ALL')),
    ADD COLUMN on_opposite  TEXT NOT NULL DEFAULT 'REVERSE'   CHECK (on_opposite IN ('REVERSE', 'CLOSE', 'IGNORE'));

-- CLOSED: an opposite signal that only closed the bot's position. It opens nothing, so it
-- names no position.
ALTER TABLE signal_bot_decisions DROP CONSTRAINT signal_bot_decisions_status_check;
ALTER TABLE signal_bot_decisions ADD CONSTRAINT signal_bot_decisions_status_check
    CHECK (status IN ('OPENED', 'REVERSED', 'SKIPPED', 'FAILED', 'CLOSED'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- CLOSED decisions cannot be expressed without the option; they are log rows only.
DELETE FROM signal_bot_decisions WHERE status = 'CLOSED';
ALTER TABLE signal_bot_decisions DROP CONSTRAINT signal_bot_decisions_status_check;
ALTER TABLE signal_bot_decisions ADD CONSTRAINT signal_bot_decisions_status_check
    CHECK (status IN ('OPENED', 'REVERSED', 'SKIPPED', 'FAILED'));
ALTER TABLE signal_bot_config
    DROP COLUMN IF EXISTS on_opposite,
    DROP COLUMN IF EXISTS symbol_scope,
    DROP COLUMN IF EXISTS direction;

-- +goose StatementEnd
