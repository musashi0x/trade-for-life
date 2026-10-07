-- +goose Up
-- +goose StatementBegin

-- Paper trading parity with Binance spot: stop-limit, take-profit-limit, post-only and
-- trailing orders, OCO lists, and virtual USDT top-ups. Every schema change the feature needs
-- lands in this one migration so later code changes never wait on another schema deploy.
--
-- Additive for existing rows: every new column is NULL or has a default, and the widened
-- CHECKs accept everything the old ones did.

-- The rest of the trading rules paper trading validates against, parsed from exchangeInfo on
-- each universe refresh like the filters 00005 added. The four TRAILING_DELTA bounds are basis
-- points and are written all together or not at all; NULL means the symbol publishes no
-- usable filter and the documented 10-2000 fallback applies. The two flags are Binance's
-- per-symbol permissions; NULL means exchangeInfo did not say.
ALTER TABLE symbols
    ADD COLUMN min_trailing_above_delta INT     NULL,
    ADD COLUMN max_trailing_above_delta INT     NULL,
    ADD COLUMN min_trailing_below_delta INT     NULL,
    ADD COLUMN max_trailing_below_delta INT     NULL,
    ADD COLUMN allow_trailing_stop      BOOLEAN NULL,
    ADD COLUMN oco_allowed              BOOLEAN NULL;

-- An OCO list. The funds the list reserves live here, not on its two legs (which carry
-- locked_amount = 0): when one leg fills, the other expires, and releasing from the list row
-- is what makes "the reservation is returned exactly once" structural rather than a rule two
-- legs have to cooperate on.
CREATE TABLE paper_order_lists (
    id                   UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id           UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch                INTEGER        NOT NULL,
    list_client_order_id TEXT           NOT NULL,
    contingency_type     TEXT           NOT NULL CHECK (contingency_type IN ('OCO')),
    list_status          TEXT           NOT NULL CHECK (list_status IN ('EXEC_STARTED', 'ALL_DONE')),
    locked_asset         TEXT           NOT NULL,
    locked_amount        NUMERIC(38,18) NOT NULL DEFAULT 0 CHECK (locked_amount >= 0),
    created_at           TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, list_client_order_id)
);

-- New order types and the EXPIRED status (the losing leg of an OCO list). The constraints are
-- the inline ones from 00005 under Postgres's default names, replaced in place.
ALTER TABLE paper_orders
    DROP CONSTRAINT paper_orders_type_check,
    ADD CONSTRAINT paper_orders_type_check
        CHECK (type IN ('MARKET', 'LIMIT', 'LIMIT_MAKER', 'STOP_LOSS_LIMIT', 'TAKE_PROFIT_LIMIT')),
    DROP CONSTRAINT paper_orders_status_check,
    ADD CONSTRAINT paper_orders_status_check
        CHECK (status IN ('NEW', 'FILLED', 'CANCELED', 'EXPIRED'));

-- Trigger state. A stop order stays NEW before and after it triggers, as on Binance;
-- working_time (Binance event ms of the triggering sample) is what records that it has.
-- trailing_time is when trailing tracking became active (Binance's trailingTime), and
-- trailing_extreme / trailing_extreme_time are the worker's monotonic checkpoint of the
-- highest (SELL) or lowest (BUY) price seen since then.
ALTER TABLE paper_orders
    ADD COLUMN stop_price            NUMERIC(38,18) NULL,
    ADD COLUMN trailing_delta        INT            NULL CHECK (trailing_delta > 0),
    ADD COLUMN working_time          BIGINT         NULL,
    ADD COLUMN trailing_time         BIGINT         NULL,
    ADD COLUMN trailing_extreme      NUMERIC(38,18) NULL,
    ADD COLUMN trailing_extreme_time BIGINT         NULL,
    ADD COLUMN order_list_id         UUID           NULL REFERENCES paper_order_lists(id) ON DELETE CASCADE;

-- A stop type needs something to trigger on; every other type carries neither trigger field.
-- Existing MARKET and LIMIT rows pass (both columns are new and NULL).
ALTER TABLE paper_orders
    ADD CONSTRAINT paper_orders_trigger_check CHECK (
        CASE
            WHEN type IN ('STOP_LOSS_LIMIT', 'TAKE_PROFIT_LIMIT')
                THEN stop_price IS NOT NULL OR trailing_delta IS NOT NULL
            ELSE stop_price IS NULL AND trailing_delta IS NULL
        END
    );

-- Finds a list's legs: the sibling to expire when one leg fills or triggers, both legs on a
-- list cancel, and the grouped legs in order history. Partial on IS NOT NULL rather than on
-- status = 'NEW' so it also serves the ON DELETE CASCADE from paper_order_lists, which looks
-- legs up by order_list_id whatever their status; plain orders (NULL) stay out of it.
CREATE INDEX paper_orders_order_list_idx ON paper_orders (order_list_id) WHERE order_list_id IS NOT NULL;

-- Virtual USDT top-ups. client_ref is the idempotency key (generated when the client sends
-- none), unique per account across epochs exactly like paper_orders.client_order_id.
CREATE TABLE paper_deposits (
    id         UUID           PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID           NOT NULL REFERENCES paper_accounts(id) ON DELETE CASCADE,
    epoch      INTEGER        NOT NULL,
    client_ref TEXT           NOT NULL,
    amount     NUMERIC(38,18) NOT NULL CHECK (amount > 0),
    created_at TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, client_ref)
);

-- Total topped up in the current epoch. Kept apart from starting_balance so PnL is
-- equity - starting_balance - net_deposits and a top-up never reads as profit. A reset zeroes it.
ALTER TABLE paper_accounts
    ADD COLUMN net_deposits NUMERIC(38,18) NOT NULL DEFAULT 0;

-- Read in the same snapshot as the balances it is valued from, so each point's PnL is exact.
ALTER TABLE paper_equity_snapshots
    ADD COLUMN net_deposits NUMERIC(38,18) NOT NULL DEFAULT 0;

ALTER TABLE paper_activity
    ADD COLUMN deposit_id    UUID NULL REFERENCES paper_deposits(id) ON DELETE CASCADE,
    ADD COLUMN order_list_id UUID NULL,
    DROP CONSTRAINT paper_activity_type_check,
    ADD CONSTRAINT paper_activity_type_check CHECK (type IN (
        'ORDER_CREATED', 'ORDER_FILLED', 'ORDER_CANCELED', 'ORDER_TRIGGERED', 'ORDER_EXPIRED',
        'ACCOUNT_RESET', 'ACCOUNT_DEPOSIT'
    ));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Only run when the feature is abandoned: rows that use the new types, statuses and activity
-- kinds cannot satisfy the old CHECKs and are deleted. Before that, whatever the doomed open
-- orders and lists still reserve goes back to free, or it would stay locked with no order left
-- to release it. Only current-epoch rows hold a live reservation; a reset recreated the
-- balances of every earlier epoch.
WITH reserved AS (
    SELECT o.account_id, o.locked_asset AS asset, o.locked_amount AS amount
    FROM paper_orders o
    JOIN paper_accounts a ON a.id = o.account_id AND a.epoch = o.epoch
    WHERE o.status = 'NEW'
      AND o.type IN ('LIMIT_MAKER', 'STOP_LOSS_LIMIT', 'TAKE_PROFIT_LIMIT')
      AND o.locked_asset IS NOT NULL
      AND o.locked_amount > 0
    UNION ALL
    SELECT l.account_id, l.locked_asset, l.locked_amount
    FROM paper_order_lists l
    JOIN paper_accounts a ON a.id = l.account_id AND a.epoch = l.epoch
    WHERE l.locked_amount > 0
), released AS (
    SELECT account_id, asset, SUM(amount) AS amount
    FROM reserved
    GROUP BY account_id, asset
)
UPDATE paper_balances b
SET free = b.free + r.amount, locked = b.locked - r.amount
FROM released r
WHERE b.account_id = r.account_id AND b.asset = r.asset;

DELETE FROM paper_activity
WHERE type IN ('ORDER_TRIGGERED', 'ORDER_EXPIRED', 'ACCOUNT_DEPOSIT');
-- Cascades to the orders' fills and remaining activity.
DELETE FROM paper_orders
WHERE status = 'EXPIRED'
   OR type IN ('LIMIT_MAKER', 'STOP_LOSS_LIMIT', 'TAKE_PROFIT_LIMIT');

ALTER TABLE paper_activity
    DROP CONSTRAINT paper_activity_type_check,
    ADD CONSTRAINT paper_activity_type_check
        CHECK (type IN ('ORDER_CREATED', 'ORDER_FILLED', 'ORDER_CANCELED', 'ACCOUNT_RESET')),
    DROP COLUMN IF EXISTS order_list_id,
    DROP COLUMN IF EXISTS deposit_id;

ALTER TABLE paper_equity_snapshots DROP COLUMN IF EXISTS net_deposits;
ALTER TABLE paper_accounts DROP COLUMN IF EXISTS net_deposits;
DROP TABLE IF EXISTS paper_deposits;

DROP INDEX IF EXISTS paper_orders_order_list_idx;
ALTER TABLE paper_orders
    DROP CONSTRAINT IF EXISTS paper_orders_trigger_check,
    DROP COLUMN IF EXISTS order_list_id,
    DROP COLUMN IF EXISTS trailing_extreme_time,
    DROP COLUMN IF EXISTS trailing_extreme,
    DROP COLUMN IF EXISTS trailing_time,
    DROP COLUMN IF EXISTS working_time,
    DROP COLUMN IF EXISTS trailing_delta,
    DROP COLUMN IF EXISTS stop_price,
    DROP CONSTRAINT paper_orders_status_check,
    ADD CONSTRAINT paper_orders_status_check CHECK (status IN ('NEW', 'FILLED', 'CANCELED')),
    DROP CONSTRAINT paper_orders_type_check,
    ADD CONSTRAINT paper_orders_type_check CHECK (type IN ('MARKET', 'LIMIT'));
DROP TABLE IF EXISTS paper_order_lists;

ALTER TABLE symbols
    DROP COLUMN IF EXISTS oco_allowed,
    DROP COLUMN IF EXISTS allow_trailing_stop,
    DROP COLUMN IF EXISTS max_trailing_below_delta,
    DROP COLUMN IF EXISTS min_trailing_below_delta,
    DROP COLUMN IF EXISTS max_trailing_above_delta,
    DROP COLUMN IF EXISTS min_trailing_above_delta;

-- +goose StatementEnd
