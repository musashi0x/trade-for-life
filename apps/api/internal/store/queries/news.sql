-- Records one headline. A repeat of an item already stored for the same source is a no-op:
-- every poll re-offers the feed's recent items.
-- name: InsertNewsItem :execrows
INSERT INTO news_items (source, external_id, title, url, category, symbols, published_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (source, external_id) DO NOTHING;

-- One page of the feed, newest publish time first, keyset-paged on (published_at, id). Every
-- filter is optional: an empty list or a NULL scalar matches everything. The caller asks for
-- one row more than it serves to learn whether an older page exists.
-- name: ListNewsItems :many
SELECT * FROM news_items
WHERE (
        sqlc.narg(cursor_published_at)::TIMESTAMPTZ IS NULL
        OR (published_at, id) < (
            sqlc.narg(cursor_published_at)::TIMESTAMPTZ,
            sqlc.narg(cursor_id)::BIGINT
        )
      )
  AND (cardinality(sqlc.arg(sources)::TEXT[]) = 0 OR source = ANY(sqlc.arg(sources)::TEXT[]))
  AND (sqlc.narg(category)::TEXT IS NULL OR category = sqlc.narg(category)::TEXT)
  AND (cardinality(sqlc.arg(symbols)::TEXT[]) = 0 OR symbols && sqlc.arg(symbols)::TEXT[])
ORDER BY published_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- The USDT universe the tagger matches headlines against. Pairs that stopped being eligible
-- are included: a delisting headline names exactly such a pair.
-- name: ListUSDTBaseAssets :many
SELECT symbol, base_asset FROM symbols WHERE quote_asset = 'USDT';

-- Deletes up to batch_size of the oldest items published before the cutoff.
-- name: DeleteNewsItemsPublishedBefore :execrows
DELETE FROM news_items
WHERE id IN (
    SELECT expired.id FROM news_items AS expired
    WHERE expired.published_at < sqlc.arg(cutoff)
    ORDER BY expired.published_at
    LIMIT sqlc.arg(batch_size)
);

-- Taken by the retention sweep. Transaction-scoped, so a process that dies mid-sweep
-- releases it.
-- name: TryNewsRetentionLock :one
SELECT pg_try_advisory_xact_lock(sqlc.arg(lock_key)::BIGINT);
