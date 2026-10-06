-- +goose Up
-- +goose StatementBegin

-- Paper trading: simulated Binance spot orders against live prices, per Clerk user.
--
-- Nothing here is ever sent to an exchange. Every amount is NUMERIC rather than DOUBLE
-- PRECISION because tick and step validation is a modulo check, and a float that is a hair
-- off the grid rejects an order Binance would accept. NUMERIC(38,18) holds every Binance
-- price and quantity (at most 8 decimals) with room for fee and average-cost arithmetic.
--
-- Rows from before an account reset are not deleted. They carry the epoch they were written
-- under and every read filters on the account's current epoch, so a reset racing a worker
-- fill has a well-defined outcome and the old history can be pruned on a schedule instead.

-- Binance trading filters, parsed from exchangeInfo on each universe refresh. Nullable: a
-- symbol whose filters are missing stays in the universe for screening and is simply not
-- tradable on paper.
ALTER TABLE symbols
    ADD COLUMN tick_size    NUMERIC(38,18) NULL,
    ADD COLUMN step_size    NUMERIC(38,18) NULL,
    ADD COLUMN min_qty      NUMERIC(38,18) NULL,
    ADD COLUMN max_qty      NUMERIC(38,18) NULL,
    ADD COLUMN min_notional NUMERIC(38,18) NULL;

-- One account per user. Every mutation locks this row FOR UPDATE first, which serialises
-- writes for one account across API replicas and the worker.
CREATE TABLE paper_accounts (
    id               UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    clerk_user_id    TEXT           NOT NULL UNIQUE REFERENCES user_settings(clerk_user_id) ON DELETE CASCADE,
    epoch            INTEGER        NOT NULL DEFAULT 1,
    starting_balance NUMERIC(38,18) NOT NULL,
    created_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW()
);

-- Holdings per asset. The CHECKs are the last line of defence behind the engine's own
-- sufficiency checks: a bug that would drive a balance negative fails the transaction.
CREATE TABLE paper_balances (
    account_id UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    asset      TEXT           NOT NULL,
    free       NUMERIC(38,18) NOT NULL DEFAULT 0 CHECK (free >= 0),
    locked     NUMERIC(38,18) NOT NULL DEFAULT 0 CHECK (locked >= 0),
    PRIMARY KEY (account_id, asset)
);

-- Cost basis only. Quantity is read from paper_balances so holdings have one source of truth.
CREATE TABLE paper_positions (
    account_id   UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    asset        TEXT           NOT NULL,
    avg_cost     NUMERIC(38,18) NOT NULL DEFAULT 0,
    realized_pnl NUMERIC(38,18) NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, asset)
);

CREATE TABLE paper_orders (
    id                  UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id          UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch               INTEGER        NOT NULL,
    client_order_id     TEXT           NOT NULL,
    symbol              TEXT           NOT NULL,
    side                TEXT           NOT NULL CHECK (side IN ('BUY', 'SELL')),
    type                TEXT           NOT NULL CHECK (type IN ('MARKET', 'LIMIT')),
    price               NUMERIC(38,18) NULL,
    quantity            NUMERIC(38,18) NOT NULL,
    quote_quantity      NUMERIC(38,18) NULL,
    status              TEXT           NOT NULL CHECK (status IN ('NEW', 'FILLED', 'CANCELED')),
    cancel_reason       TEXT           NULL,
    locked_asset        TEXT           NULL,
    locked_amount       NUMERIC(38,18) NOT NULL DEFAULT 0,
    accepted_at         TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    -- Binance event time (epoch ms) of the price sample read at placement. The matcher only
    -- fills against samples newer than this, and comparing two Binance timestamps is immune to
    -- skew between our clock and theirs.
    accepted_price_time BIGINT         NOT NULL,
    updated_at          TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, client_order_id)
);

-- The matcher's reload reads every open order; open orders are a small fraction of the table.
CREATE INDEX paper_orders_open_symbol_idx ON paper_orders (symbol) WHERE status = 'NEW';
CREATE INDEX paper_orders_account_epoch_idx ON paper_orders (account_id, epoch, accepted_at DESC);

CREATE TABLE paper_fills (
    id              UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id        UUID           NOT NULL REFERENCES paper_orders(id) ON DELETE CASCADE,
    account_id      UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch           INTEGER        NOT NULL,
    price           NUMERIC(38,18) NOT NULL,
    quantity        NUMERIC(38,18) NOT NULL,
    quote_amount    NUMERIC(38,18) NOT NULL,
    fee             NUMERIC(38,18) NOT NULL,
    fee_rate        NUMERIC(38,18) NOT NULL,
    liquidity       TEXT           NOT NULL CHECK (liquidity IN ('MAKER', 'TAKER')),
    -- The sampled last price the fill was derived from, kept so the gap between simulated and
    -- real execution can be measured later.
    reference_price NUMERIC(38,18) NOT NULL,
    reference_time  BIGINT         NOT NULL,
    filled_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW()
);

CREATE INDEX paper_fills_account_epoch_idx ON paper_fills (account_id, epoch, filled_at DESC);

-- Change feed polled by the web page. seq is a global identity; it is gap-free per account
-- only because every insert happens under that account's row lock, which is the invariant
-- the cursor depends on. It mirrors alerts.seq so a future SSE stream can replay from it.
CREATE TABLE paper_activity (
    seq        BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id UUID        NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch      INTEGER     NOT NULL,
    type       TEXT        NOT NULL CHECK (type IN ('ORDER_CREATED', 'ORDER_FILLED', 'ORDER_CANCELED', 'ACCOUNT_RESET')),
    order_id   UUID        NULL REFERENCES paper_orders(id) ON DELETE CASCADE,
    fill_id    UUID        NULL REFERENCES paper_fills(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX paper_activity_account_seq_idx ON paper_activity (account_id, seq);

CREATE TABLE paper_equity_snapshots (
    account_id UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch      INTEGER        NOT NULL,
    taken_at   TIMESTAMPTZ    NOT NULL,
    equity     NUMERIC(38,18) NOT NULL,
    PRIMARY KEY (account_id, taken_at)
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS paper_equity_snapshots;
DROP TABLE IF EXISTS paper_activity;
DROP TABLE IF EXISTS paper_fills;
DROP TABLE IF EXISTS paper_orders;
DROP TABLE IF EXISTS paper_positions;
DROP TABLE IF EXISTS paper_balances;
DROP TABLE IF EXISTS paper_accounts;
ALTER TABLE symbols
    DROP COLUMN IF EXISTS min_notional,
    DROP COLUMN IF EXISTS max_qty,
    DROP COLUMN IF EXISTS min_qty,
    DROP COLUMN IF EXISTS step_size,
    DROP COLUMN IF EXISTS tick_size;
-- +goose StatementEnd
