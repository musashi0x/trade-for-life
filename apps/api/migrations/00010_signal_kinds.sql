-- +goose Up
-- +goose StatementBegin

-- Widens market_signals from one kind (the confirmed EMA crossover) to four.
--
-- The EMA pair and the cross candle describe a crossover and nothing else, so they stop being
-- NOT NULL; each new kind carries its own measurements in details instead. Existing rows are
-- untouched and read back with details = '{}'.
--
-- Numbered above 00009 on purpose: cmd/migrate runs goose without allowMissing, so a database
-- that has applied 00009 refuses a lower number.
ALTER TABLE market_signals
    ALTER COLUMN ema_fast        DROP NOT NULL,
    ALTER COLUMN ema_slow        DROP NOT NULL,
    ALTER COLUMN cross_open_time DROP NOT NULL,
    ADD COLUMN details JSONB NOT NULL DEFAULT '{}';

ALTER TABLE market_signals DROP CONSTRAINT market_signals_kind_valid;
ALTER TABLE market_signals ADD CONSTRAINT market_signals_kind_valid
    CHECK (kind IN ('CROSSOVER_CONFIRMED', 'RVOL_SPIKE', 'DONCHIAN_BREAKOUT', 'SQUEEZE_BREAKOUT'));

-- Loosening the columns must not admit a malformed crossover row: a crossover keeps all three
-- of its fields, enforced here rather than trusted to the writer.
ALTER TABLE market_signals ADD CONSTRAINT market_signals_crossover_fields CHECK (
    kind <> 'CROSSOVER_CONFIRMED'
    OR (ema_fast IS NOT NULL AND ema_slow IS NOT NULL AND cross_open_time IS NOT NULL)
);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- LOSSY: a row of any kind other than CROSSOVER_CONFIRMED has no EMA pair or cross candle, so
-- it cannot satisfy the NOT NULL columns restored below. Those rows are deleted. Run this
-- only if the new kinds are abandoned.
DELETE FROM market_signals WHERE kind <> 'CROSSOVER_CONFIRMED';

ALTER TABLE market_signals DROP CONSTRAINT market_signals_crossover_fields;
ALTER TABLE market_signals DROP CONSTRAINT market_signals_kind_valid;
ALTER TABLE market_signals ADD CONSTRAINT market_signals_kind_valid
    CHECK (kind IN ('CROSSOVER_CONFIRMED'));

ALTER TABLE market_signals
    DROP COLUMN details,
    ALTER COLUMN ema_fast        SET NOT NULL,
    ALTER COLUMN ema_slow        SET NOT NULL,
    ALTER COLUMN cross_open_time SET NOT NULL;

-- +goose StatementEnd
