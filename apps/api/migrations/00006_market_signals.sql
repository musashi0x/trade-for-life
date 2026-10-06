-- +goose Up
-- +goose StatementBegin

-- Market-wide trading signals: one row per signal the worker raises, readable by everyone.
--
-- Unlike alerts, a signal has no owner. It is a fact about the market (BTCUSDT crossed up on
-- 4h at this candle), not a notification to anyone, so it carries no read state, no dedupe
-- window and no suppression. Today the only kind is a confirmed EMA7×EMA25 crossover; kind is
-- a column so a later kind is a widened CHECK rather than a rewrite of existing rows.
CREATE TABLE market_signals (
    -- Paging cursor for the newest-first feed.
    --
    -- Same caveat as alerts.seq: identity values are assigned before commit, so with
    -- concurrent writers a lower seq can become visible after a higher one. Safe today
    -- because the single-instance worker is the only writer. If signal writing is ever
    -- sharded, revisit the cursor before it starts skipping rows.
    seq              BIGINT         GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- The producer's idempotency key. The detector can hand the same confirm over again
    -- after a restart; the unique constraint turns that into a no-op instead of a duplicate.
    event_id         TEXT           NOT NULL UNIQUE,
    kind             TEXT           NOT NULL,
    symbol           TEXT           NOT NULL,
    timeframe        TEXT           NOT NULL,
    direction        TEXT           NOT NULL,
    -- Close of the confirm candle.
    price            NUMERIC(38,18) NOT NULL,
    -- The trigger pair at the confirm candle (EMA7 and EMA25 for a crossover).
    ema_fast         NUMERIC(38,18) NOT NULL,
    ema_slow         NUMERIC(38,18) NOT NULL,
    candle_open_time TIMESTAMPTZ    NOT NULL,
    cross_open_time  TIMESTAMPTZ    NOT NULL,
    detected_at      TIMESTAMPTZ    NOT NULL,
    -- True when the detector replayed this confirm after a gap rather than seeing it live.
    catch_up         BOOLEAN        NOT NULL DEFAULT FALSE,
    created_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    CONSTRAINT market_signals_kind_valid CHECK (kind IN ('CROSSOVER_CONFIRMED')),
    CONSTRAINT market_signals_direction_valid CHECK (direction IN ('UP', 'DOWN'))
);

-- Serves the "watchlist only" and per-symbol reads, which filter on a symbol list and page
-- by seq. The unfiltered feed walks the primary key backwards and needs nothing extra.
CREATE INDEX market_signals_symbol_seq_idx ON market_signals (symbol, seq DESC);

-- Serves the retention sweep, which deletes the oldest rows first in bounded batches.
CREATE INDEX market_signals_created_at_idx ON market_signals (created_at);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS market_signals;
-- +goose StatementEnd
