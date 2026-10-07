-- +goose Up
-- +goose StatementBegin

-- Paper futures: simulated Binance USDⓈ-M perpetuals (isolated margin, one-way mode) per
-- Clerk user, funded by transfers from the spot paper account. Nothing here is ever sent to
-- an exchange. Additive: spot paper trading reads none of the new tables, and every new
-- column on an existing table has a default that leaves current rows meaning what they did.
--
-- Money is NUMERIC(38,18) for the same reason as spot: margin, liquidation and funding
-- arithmetic must be exact, and a float that is a hair off decides a liquidation wrongly.

-- The futures universe, kept apart from the spot `symbols` table: a futures symbol need not
-- exist on spot (1000PEPEUSDT), its filters differ, and the scanner must never see it.
-- Rows are marked ineligible rather than deleted, like spot, so closed positions still
-- resolve their symbol. Filters are nullable: a symbol whose filters will not parse stays
-- listed and is simply not tradable.
CREATE TABLE futures_symbols (
    symbol              TEXT           PRIMARY KEY,
    base_asset          TEXT           NOT NULL,
    quote_asset         TEXT           NOT NULL,
    eligible            BOOLEAN        NOT NULL,
    tick_size           NUMERIC(38,18) NULL,
    min_price           NUMERIC(38,18) NULL,
    max_price           NUMERIC(38,18) NULL,
    step_size           NUMERIC(38,18) NULL,
    min_qty             NUMERIC(38,18) NULL,
    max_qty             NUMERIC(38,18) NULL,
    market_step_size    NUMERIC(38,18) NULL,
    market_min_qty      NUMERIC(38,18) NULL,
    market_max_qty      NUMERIC(38,18) NULL,
    min_notional        NUMERIC(38,18) NULL,
    -- Leverage brackets from the daily refresh, as written by paperfutures.EncodeTiers: an array
    -- of tiers whose numbers are decimal strings, never JSON floats. NULL until the first
    -- successful refresh, when readers fall back to the committed snapshot.
    brackets            JSONB          NULL,
    brackets_updated_at TIMESTAMPTZ    NULL,
    updated_at          TIMESTAMPTZ    NOT NULL DEFAULT NOW()
);

CREATE INDEX futures_symbols_eligible_idx ON futures_symbols (symbol) WHERE eligible;

-- Transfers are netted out of PnL on both wallets, so moving money between them is never a
-- gain or a loss. Signed: a transfer from spot to futures lowers the spot side. Reset zeroes
-- it with the epoch.
ALTER TABLE paper_accounts
    ADD COLUMN net_transfers NUMERIC(38,18) NOT NULL DEFAULT 0;

-- Read in the same snapshot as the balances, like net_deposits.
ALTER TABLE paper_equity_snapshots
    ADD COLUMN net_transfers NUMERIC(38,18) NOT NULL DEFAULT 0;

-- One futures wallet per paper account. It has no epoch of its own: its rows carry the spot
-- account's epoch, so a spot reset clears both and reset-then-transfer cannot mint money.
-- balance is the free part only; isolated margin lives on positions and order reservations on
-- orders, so the CHECK below is the last line of defence against a negative free balance.
-- Lock order is always paper_accounts first, then this row.
CREATE TABLE paper_futures_accounts (
    account_id    UUID           PRIMARY KEY REFERENCES paper_accounts(id) ON DELETE CASCADE,
    balance       NUMERIC(38,18) NOT NULL DEFAULT 0 CHECK (balance >= 0),
    net_transfers NUMERIC(38,18) NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ    NOT NULL DEFAULT NOW()
);

-- Leverage is a preference, not money, so it survives a reset like Binance's does.
CREATE TABLE paper_futures_leverage (
    account_id UUID    NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    symbol     TEXT    NOT NULL,
    leverage   INTEGER NOT NULL CHECK (leverage BETWEEN 1 AND 200),
    PRIMARY KEY (account_id, symbol)
);

-- One row per position lifetime. A position that closes keeps its row (quantity 0, closed_at
-- set) so fills, funding and income still point at it; a flip closes one row and opens another.
-- opened_time and closed_time are Binance event times (epoch ms) of the samples the opening
-- and closing fills priced from. Liquidation only considers mark samples newer than
-- opened_time, and funding charges a position open at a funding time T when
-- opened_time < T <= closed_time: Binance clock against Binance clock, never ours.
CREATE TABLE paper_futures_positions (
    id              UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id      UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch           INTEGER        NOT NULL,
    symbol          TEXT           NOT NULL,
    side            TEXT           NOT NULL CHECK (side IN ('LONG', 'SHORT')),
    quantity        NUMERIC(38,18) NOT NULL CHECK (quantity >= 0),
    entry_price     NUMERIC(38,18) NOT NULL CHECK (entry_price > 0),
    isolated_margin NUMERIC(38,18) NOT NULL CHECK (isolated_margin >= 0),
    leverage        INTEGER        NOT NULL CHECK (leverage BETWEEN 1 AND 200),
    realized_pnl    NUMERIC(38,18) NOT NULL DEFAULT 0,
    opened_time     BIGINT         NOT NULL,
    opened_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    closed_at       TIMESTAMPTZ    NULL,
    closed_time     BIGINT         NULL,
    close_reason    TEXT           NULL CHECK (close_reason IN ('CLOSED', 'LIQUIDATED', 'RESET', 'DELISTED')),
    updated_at      TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    CHECK ((closed_at IS NULL) = (close_reason IS NULL) AND (closed_at IS NULL) = (closed_time IS NULL)),
    CHECK (closed_at IS NOT NULL OR quantity > 0)
);

-- One-way mode: at most one open position per account and symbol, enforced by the database.
CREATE UNIQUE INDEX paper_futures_positions_open_idx
    ON paper_futures_positions (account_id, symbol) WHERE closed_at IS NULL;
-- The liquidation sweep and funding read open positions by symbol.
CREATE INDEX paper_futures_positions_open_symbol_idx
    ON paper_futures_positions (symbol) WHERE closed_at IS NULL;
CREATE INDEX paper_futures_positions_account_epoch_idx
    ON paper_futures_positions (account_id, epoch, opened_at DESC);

-- quantity is NULL only for a closePosition stop, which closes whatever is open when it
-- triggers. locked_amount is the margin plus fee reserved from the free balance while the
-- order rests; reduce-only and closePosition orders reserve nothing.
CREATE TABLE paper_futures_orders (
    id                  UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id          UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch               INTEGER        NOT NULL,
    client_order_id     TEXT           NOT NULL,
    symbol              TEXT           NOT NULL,
    side                TEXT           NOT NULL CHECK (side IN ('BUY', 'SELL')),
    type                TEXT           NOT NULL CHECK (type IN ('MARKET', 'LIMIT', 'STOP_MARKET', 'TAKE_PROFIT_MARKET')),
    quantity            NUMERIC(38,18) NULL CHECK (quantity > 0),
    price               NUMERIC(38,18) NULL CHECK (price > 0),
    stop_price          NUMERIC(38,18) NULL CHECK (stop_price > 0),
    working_type        TEXT           NOT NULL DEFAULT 'CONTRACT_PRICE' CHECK (working_type IN ('CONTRACT_PRICE', 'MARK_PRICE')),
    reduce_only         BOOLEAN        NOT NULL DEFAULT FALSE,
    close_position      BOOLEAN        NOT NULL DEFAULT FALSE,
    leverage            INTEGER        NOT NULL CHECK (leverage BETWEEN 1 AND 200),
    status              TEXT           NOT NULL CHECK (status IN ('NEW', 'FILLED', 'CANCELED', 'EXPIRED')),
    cancel_reason       TEXT           NULL,
    expiry_reason       TEXT           NULL,
    locked_amount       NUMERIC(38,18) NOT NULL DEFAULT 0 CHECK (locked_amount >= 0),
    accepted_at         TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    -- Binance event time (epoch ms) of the sample read at placement; only later samples fill
    -- or trigger the order.
    accepted_price_time BIGINT         NOT NULL,
    -- Event time of the sample that triggered a stop. Stops fill in the same transaction as
    -- their trigger, so a NEW order never has it set.
    working_time        BIGINT         NULL,
    updated_at          TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, client_order_id),
    CHECK (type <> 'LIMIT' OR price IS NOT NULL),
    CHECK (type NOT IN ('STOP_MARKET', 'TAKE_PROFIT_MARKET') OR stop_price IS NOT NULL),
    CHECK (close_position = (quantity IS NULL)),
    CHECK (NOT close_position OR type IN ('STOP_MARKET', 'TAKE_PROFIT_MARKET')),
    CHECK (NOT (close_position AND reduce_only)),
    CHECK (NOT (reduce_only OR close_position) OR locked_amount = 0)
);

CREATE INDEX paper_futures_orders_open_symbol_idx ON paper_futures_orders (symbol) WHERE status = 'NEW';
CREATE INDEX paper_futures_orders_account_epoch_idx ON paper_futures_orders (account_id, epoch, accepted_at DESC);

-- One row per fill leg. A flip writes two: a close leg on the old position and an open leg on
-- the new one, so every fill belongs to exactly one position. order_id is NULL for a
-- liquidation, which no order caused. position_amt_after is the position's size right after
-- this leg; funding takes the size held at a funding time from the last leg before it, by
-- reference_time, which is Binance's clock like the funding time itself.
CREATE TABLE paper_futures_fills (
    id                 UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id           UUID           NULL REFERENCES paper_futures_orders(id) ON DELETE CASCADE,
    position_id        UUID           NOT NULL REFERENCES paper_futures_positions(id) ON DELETE CASCADE,
    account_id         UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch              INTEGER        NOT NULL,
    symbol             TEXT           NOT NULL,
    side               TEXT           NOT NULL CHECK (side IN ('BUY', 'SELL')),
    price              NUMERIC(38,18) NOT NULL CHECK (price > 0),
    quantity           NUMERIC(38,18) NOT NULL CHECK (quantity > 0),
    fee                NUMERIC(38,18) NOT NULL CHECK (fee >= 0),
    fee_rate           NUMERIC(38,18) NOT NULL,
    liquidity          TEXT           NOT NULL CHECK (liquidity IN ('MAKER', 'TAKER')),
    is_liquidation     BOOLEAN        NOT NULL DEFAULT FALSE,
    realized_pnl       NUMERIC(38,18) NOT NULL DEFAULT 0,
    position_amt_after NUMERIC(38,18) NOT NULL CHECK (position_amt_after >= 0),
    reference_price    NUMERIC(38,18) NOT NULL,
    reference_time     BIGINT         NOT NULL,
    filled_at          TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    CHECK (is_liquidation OR order_id IS NOT NULL)
);

CREATE INDEX paper_futures_fills_account_epoch_idx ON paper_futures_fills (account_id, epoch, filled_at DESC);
CREATE INDEX paper_futures_fills_position_time_idx ON paper_futures_fills (position_id, reference_time);

-- Transfers between the spot paper account and the futures wallet. client_ref is unique per
-- account across epochs, like deposits, so an idempotency check can tell a replay from a reuse.
CREATE TABLE paper_transfers (
    id         UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch      INTEGER        NOT NULL,
    direction  TEXT           NOT NULL CHECK (direction IN ('SPOT_TO_FUTURES', 'FUTURES_TO_SPOT')),
    amount     NUMERIC(38,18) NOT NULL CHECK (amount > 0),
    client_ref TEXT           NULL,
    created_at TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, client_ref)
);

-- Binance's income history: every signed movement of futures money with its cause. Funding is
-- unique per position and funding time, which is what makes settlement idempotent: a replay
-- after a worker restart hits the constraint instead of charging twice.
CREATE TABLE paper_futures_income (
    id           UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id   UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch        INTEGER        NOT NULL,
    type         TEXT           NOT NULL CHECK (type IN ('TRANSFER', 'REALIZED_PNL', 'COMMISSION', 'FUNDING_FEE', 'LIQUIDATION')),
    symbol       TEXT           NULL,
    amount       NUMERIC(38,18) NOT NULL,
    position_id  UUID           NULL REFERENCES paper_futures_positions(id) ON DELETE CASCADE,
    fill_id      UUID           NULL REFERENCES paper_futures_fills(id) ON DELETE CASCADE,
    transfer_id  UUID           NULL REFERENCES paper_transfers(id) ON DELETE CASCADE,
    funding_time BIGINT         NULL,
    funding_rate NUMERIC(38,18) NULL,
    mark_price   NUMERIC(38,18) NULL,
    created_at   TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    UNIQUE (position_id, funding_time),
    CHECK (type <> 'FUNDING_FEE' OR (position_id IS NOT NULL AND funding_time IS NOT NULL))
);

CREATE INDEX paper_futures_income_account_epoch_idx ON paper_futures_income (account_id, epoch, created_at DESC);

CREATE TABLE paper_futures_equity_snapshots (
    account_id    UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch         INTEGER        NOT NULL,
    taken_at      TIMESTAMPTZ    NOT NULL,
    equity        NUMERIC(38,18) NOT NULL,
    net_transfers NUMERIC(38,18) NOT NULL,
    PRIMARY KEY (account_id, taken_at)
);

-- One change feed for both markets, sharing the per-account seq, so a client never misses an
-- entry whichever market it polls. market defaults to SPOT so every existing row keeps its
-- meaning; reads filter on it, and TRANSFER and ACCOUNT_RESET entries appear in both.
ALTER TABLE paper_activity
    ADD COLUMN market              TEXT NOT NULL DEFAULT 'SPOT' CHECK (market IN ('SPOT', 'FUTURES')),
    ADD COLUMN transfer_id         UUID NULL REFERENCES paper_transfers(id) ON DELETE CASCADE,
    ADD COLUMN futures_order_id    UUID NULL REFERENCES paper_futures_orders(id) ON DELETE CASCADE,
    ADD COLUMN futures_fill_id     UUID NULL REFERENCES paper_futures_fills(id) ON DELETE CASCADE,
    ADD COLUMN futures_position_id UUID NULL REFERENCES paper_futures_positions(id) ON DELETE CASCADE,
    ADD COLUMN futures_income_id   UUID NULL REFERENCES paper_futures_income(id) ON DELETE CASCADE,
    DROP CONSTRAINT paper_activity_type_check,
    ADD CONSTRAINT paper_activity_type_check CHECK (type IN (
        'ORDER_CREATED', 'ORDER_FILLED', 'ORDER_CANCELED', 'ORDER_TRIGGERED', 'ORDER_EXPIRED',
        'ACCOUNT_RESET', 'ACCOUNT_DEPOSIT', 'TRANSFER', 'POSITION_LIQUIDATED', 'FUNDING_FEE'
    ));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Only run when the feature is abandoned. Before the futures tables go, whatever the current
-- epoch holds in the futures wallet (free balance, isolated margin, order reservations) is
-- returned to the spot account's free USDT, so dropping the tables does not destroy money a
-- user transferred out of spot. Unrealized PnL is not settled: there is no price to settle it
-- at inside a migration, and the margin returned is what the user put up.
WITH held AS (
    SELECT fa.account_id, fa.balance AS amount
    FROM paper_futures_accounts fa
    UNION ALL
    SELECT p.account_id, p.isolated_margin
    FROM paper_futures_positions p
    JOIN paper_accounts a ON a.id = p.account_id AND a.epoch = p.epoch
    WHERE p.closed_at IS NULL
    UNION ALL
    SELECT o.account_id, o.locked_amount
    FROM paper_futures_orders o
    JOIN paper_accounts a ON a.id = o.account_id AND a.epoch = o.epoch
    WHERE o.status = 'NEW'
), returned AS (
    SELECT account_id, SUM(amount) AS amount
    FROM held
    GROUP BY account_id
    HAVING SUM(amount) > 0
)
INSERT INTO paper_balances (account_id, asset, free, locked)
SELECT account_id, 'USDT', amount, 0 FROM returned
ON CONFLICT (account_id, asset) DO UPDATE SET free = paper_balances.free + EXCLUDED.free;

DELETE FROM paper_activity
WHERE market = 'FUTURES' OR type IN ('TRANSFER', 'POSITION_LIQUIDATED', 'FUNDING_FEE');

ALTER TABLE paper_activity
    DROP CONSTRAINT paper_activity_type_check,
    ADD CONSTRAINT paper_activity_type_check CHECK (type IN (
        'ORDER_CREATED', 'ORDER_FILLED', 'ORDER_CANCELED', 'ORDER_TRIGGERED', 'ORDER_EXPIRED',
        'ACCOUNT_RESET', 'ACCOUNT_DEPOSIT'
    )),
    DROP COLUMN IF EXISTS futures_income_id,
    DROP COLUMN IF EXISTS futures_position_id,
    DROP COLUMN IF EXISTS futures_fill_id,
    DROP COLUMN IF EXISTS futures_order_id,
    DROP COLUMN IF EXISTS transfer_id,
    DROP COLUMN IF EXISTS market;

DROP TABLE IF EXISTS paper_futures_equity_snapshots;
DROP TABLE IF EXISTS paper_futures_income;
DROP TABLE IF EXISTS paper_transfers;
DROP TABLE IF EXISTS paper_futures_fills;
DROP TABLE IF EXISTS paper_futures_orders;
DROP TABLE IF EXISTS paper_futures_positions;
DROP TABLE IF EXISTS paper_futures_leverage;
DROP TABLE IF EXISTS paper_futures_accounts;
ALTER TABLE paper_equity_snapshots DROP COLUMN IF EXISTS net_transfers;
ALTER TABLE paper_accounts DROP COLUMN IF EXISTS net_transfers;
DROP TABLE IF EXISTS futures_symbols;

-- +goose StatementEnd
