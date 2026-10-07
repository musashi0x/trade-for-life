-- +goose Up
-- +goose StatementBegin

-- Headlines the worker collects from public news sources, tagged with the USDT pairs they
-- name. Public market data: no owner, readable by everyone.
--
-- Only the headline, link, time, source and category are kept. Article bodies are never
-- stored; the original lives at url.
--
-- Numbered 00008 because 00007 is reserved by the in-flight paper-trading-parity change.
-- cmd/migrate runs goose without allowMissing, so whichever of the two merges second must
-- renumber its migration to be the highest.
CREATE TABLE news_items (
    id           BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- One of the source ids the worker knows (binance, decrypt, ...).
    source       TEXT        NOT NULL,
    -- The source's own id for the item: a Binance article code, an RSS guid or link.
    external_id  TEXT        NOT NULL,
    title        TEXT        NOT NULL,
    url          TEXT        NOT NULL,
    category     TEXT        NOT NULL,
    -- USDT pairs the headline names, sorted. Empty when it names none.
    symbols      TEXT[]      NOT NULL DEFAULT '{}',
    published_at TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- Every poll re-offers a feed's recent items; this makes the repeat a no-op.
    CONSTRAINT news_items_source_external_id_key UNIQUE (source, external_id),
    CONSTRAINT news_items_category_valid CHECK (category IN ('news', 'listing', 'delisting'))
);

-- The feed's order and keyset. Also serves the retention sweep, which deletes by
-- published_at.
CREATE INDEX news_items_published_idx ON news_items (published_at DESC, id DESC);

-- Serves the symbol and watchlist filters (symbols && $1).
CREATE INDEX news_items_symbols_idx ON news_items USING GIN (symbols);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS news_items;
-- +goose StatementEnd
