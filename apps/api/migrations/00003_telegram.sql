-- +goose Up
-- +goose StatementBegin

-- Telegram delivery channel.
--
-- The bot is registered with BotFather out of band; this schema stores only the link
-- state per user and the user's two preferences (opt-out list and per-watchlist direction).
-- Three tables because the responsibilities are different and mixing them on a single row
-- would couple concerns that can change independently:
--
--   telegram_link — one row per user; "is this account linked, and to which chat_id".
--   telegram_opt_out — per-user symbol mute for the GENERAL_CROSSOVER stream.
--   telegram_watchlist_direction — per-(user, symbol) direction preference for the
--                                  WATCHLIST_CROSSOVER stream. Default is BOTH for a
--                                  symbol not in this table; the absence of a row is a
--                                  valid state and means "deliver both directions".
--
-- All three are owned by the API and read by the dispatcher. The detector (in cmd/worker)
-- does not touch these tables; it only emits the cross+confirm event onto Redis and the
-- dispatcher joins the event to these tables to decide who to message.

-- One row per Clerk user. The chat_id is the Telegram private chat id the user started the
-- bot from; the link_token is a one-time token with a 10-minute TTL in Redis, not in this
-- table (a successful link clears the token; the column stays NULL between attempts).
CREATE TABLE telegram_link (
    clerk_user_id TEXT        PRIMARY KEY REFERENCES user_settings(clerk_user_id) ON DELETE CASCADE,
    chat_id       BIGINT      NULL,
    link_token    TEXT        NULL,
    linked_at     TIMESTAMPTZ NULL,
    -- Setting revoked_at instead of deleting the row preserves history: a re-link
    -- after a revoke should re-use the row, not create a second one.
    revoked_at    TIMESTAMPTZ NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Per-user opt-out for GENERAL_CROSSOVER. The dispatcher skips a general event for
-- (user, symbol) when this row exists. Watchlist alerts ignore this table because the
-- user explicitly flagged the symbol; respect the flag.
CREATE TABLE telegram_opt_out (
    clerk_user_id TEXT        NOT NULL REFERENCES user_settings(clerk_user_id) ON DELETE CASCADE,
    symbol        TEXT        NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (clerk_user_id, symbol)
);

-- A soft cap of 500 rows per user is enforced at the API layer, not here: a CHECK
-- constraint would require a subquery and the cap is a product decision, not a schema
-- invariant. A user landing at the cap is a UX signal, not a corruption.

-- Per-(user, symbol) direction preference for WATCHLIST_CROSSOVER. The default for a
-- symbol not in this table is BOTH, implemented by COALESCE in the dispatcher query.
-- The CHECK constraint keeps the three valid values at the database level so a typo on
-- the Go side is a write-time error, not a runtime "no rows matched" surprise.
CREATE TABLE telegram_watchlist_direction (
    clerk_user_id TEXT        NOT NULL REFERENCES user_settings(clerk_user_id) ON DELETE CASCADE,
    symbol        TEXT        NOT NULL,
    direction     TEXT        NOT NULL CHECK (direction IN ('UP_ONLY', 'DOWN_ONLY', 'BOTH')),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (clerk_user_id, symbol)
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS telegram_watchlist_direction;
DROP TABLE IF EXISTS telegram_opt_out;
DROP TABLE IF EXISTS telegram_link;
-- +goose StatementEnd
