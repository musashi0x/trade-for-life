-- +goose Up
-- +goose StatementBegin

-- Short timeframes, two entry filters and the EMA7 trailing stop. The defaults are what every
-- bot did before they existed: no filter, a fixed stop-loss.
ALTER TABLE signal_bot_config DROP CONSTRAINT signal_bot_config_timeframe_check;
ALTER TABLE signal_bot_config ADD CONSTRAINT signal_bot_config_timeframe_check
    CHECK (timeframe IN ('5m', '15m', '1h', '4h', '1d'));
ALTER TABLE signal_bot_config
    -- Open only when the confirm close is on the trade's side of the Bollinger middle band.
    ADD COLUMN entry_bollinger  BOOLEAN        NOT NULL DEFAULT FALSE,
    -- Open only when the confirm candle's volume exceeds this multiple of the 20-candle mean;
    -- 0 turns the filter off.
    ADD COLUMN min_volume_ratio NUMERIC(38,18) NOT NULL DEFAULT 0 CHECK (min_volume_ratio >= 0),
    ADD COLUMN trailing_stop    TEXT           NOT NULL DEFAULT 'OFF' CHECK (trailing_stop IN ('OFF', 'EMA7'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- A short-timeframe bot cannot be expressed without the option; it is parked on 1h, off.
UPDATE signal_bot_config SET timeframe = '1h', enabled = FALSE WHERE timeframe IN ('5m', '15m');
ALTER TABLE signal_bot_config DROP CONSTRAINT signal_bot_config_timeframe_check;
ALTER TABLE signal_bot_config ADD CONSTRAINT signal_bot_config_timeframe_check
    CHECK (timeframe IN ('1h', '4h', '1d'));
ALTER TABLE signal_bot_config
    DROP COLUMN IF EXISTS trailing_stop,
    DROP COLUMN IF EXISTS min_volume_ratio,
    DROP COLUMN IF EXISTS entry_bollinger;

-- +goose StatementEnd
