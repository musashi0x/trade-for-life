package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/musashi0x/trade-for-life/apps/api/internal/news"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// NewsRetentionBatchSize bounds one sweep DELETE.
const NewsRetentionBatchSize = 500

// newsRetentionLockKey is the advisory-lock key the news sweep takes. Distinct from the
// alert, watchlist and signal keys.
const newsRetentionLockKey int64 = 4_820_118

// maxNewsPage is the largest page ListNews serves; it keeps the int32 conversion safe.
const maxNewsPage = 1_000

// NewsStore records headlines and serves the public news feed. Like SignalStore it has no
// owner anywhere: the feed is public market data.
type NewsStore struct {
	db      *DB
	queries *dbgen.Queries
}

// NewNewsStore builds the adapter.
func NewNewsStore(db *DB) *NewsStore {
	return &NewsStore{db: db, queries: dbgen.New(db.Pool)}
}

// NewsItem is one stored headline as the API reads it.
type NewsItem struct {
	ID          int64
	Source      string
	ExternalID  string
	Title       string
	URL         string
	Category    string
	Symbols     []string
	PublishedAt time.Time
}

// NewsCursor is a position in the feed's (published_at, id) order. The zero value means the
// newest page.
type NewsCursor struct {
	PublishedAt time.Time
	ID          int64
}

// IsZero reports whether the cursor points at the newest page.
func (c NewsCursor) IsZero() bool { return c.ID == 0 && c.PublishedAt.IsZero() }

// NewsFilter selects one page of the feed. Empty fields match everything.
type NewsFilter struct {
	Before   NewsCursor
	Sources  []string
	Category string
	Symbols  []string
	Limit    int
}

// InsertNewsItem stores one headline, reporting whether it was new. It satisfies
// news.ItemStore.
func (s *NewsStore) InsertNewsItem(ctx context.Context, item news.Item) (bool, error) {
	symbols := item.Symbols
	if symbols == nil {
		symbols = []string{}
	}
	rows, err := s.queries.InsertNewsItem(ctx, dbgen.InsertNewsItemParams{
		Source:      item.Source,
		ExternalID:  item.ExternalID,
		Title:       item.Title,
		Url:         item.URL,
		Category:    string(item.Category),
		Symbols:     symbols,
		PublishedAt: pgtype.Timestamptz{Time: item.PublishedAt, Valid: true},
	})
	if err != nil {
		return false, fmt.Errorf("insert news item: %w", err)
	}
	return rows == 1, nil
}

// USDTPairs returns the USDT universe as base asset → pair. It satisfies news.Universe.
func (s *NewsStore) USDTPairs(ctx context.Context) (map[string]string, error) {
	rows, err := s.queries.ListUSDTBaseAssets(ctx)
	if err != nil {
		return nil, fmt.Errorf("list usdt base assets: %w", err)
	}
	pairs := make(map[string]string, len(rows))
	for _, row := range rows {
		pairs[row.BaseAsset] = row.Symbol
	}
	return pairs, nil
}

// ListNews returns one page of the feed, newest publish time first, and the cursor for the
// next older page. next is the zero cursor when this page reaches the oldest match.
func (s *NewsStore) ListNews(ctx context.Context, filter NewsFilter) (items []NewsItem, next NewsCursor, err error) {
	if filter.Limit <= 0 || filter.Limit > maxNewsPage {
		return nil, NewsCursor{}, fmt.Errorf("list news: limit %d outside 1..%d", filter.Limit, maxNewsPage)
	}

	params := dbgen.ListNewsItemsParams{
		Sources: nonNil(filter.Sources),
		Symbols: nonNil(filter.Symbols),
		// One more than served, so a full page can tell whether anything older exists.
		RowLimit: int32(filter.Limit + 1),
	}
	if !filter.Before.IsZero() {
		params.CursorPublishedAt = pgtype.Timestamptz{Time: filter.Before.PublishedAt, Valid: true}
		params.CursorID = &filter.Before.ID
	}
	if filter.Category != "" {
		params.Category = &filter.Category
	}

	rows, err := s.queries.ListNewsItems(ctx, params)
	if err != nil {
		return nil, NewsCursor{}, fmt.Errorf("list news: %w", err)
	}
	if len(rows) > filter.Limit {
		rows = rows[:filter.Limit]
		last := rows[len(rows)-1]
		next = NewsCursor{PublishedAt: last.PublishedAt.Time, ID: last.ID}
	}

	items = make([]NewsItem, len(rows))
	for i, row := range rows {
		items[i] = NewsItem{
			ID:          row.ID,
			Source:      row.Source,
			ExternalID:  row.ExternalID,
			Title:       row.Title,
			URL:         row.Url,
			Category:    row.Category,
			Symbols:     row.Symbols,
			PublishedAt: row.PublishedAt.Time,
		}
	}
	return items, next, nil
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// PruneNews deletes items published before the cutoff, one bounded batch at a time. It
// satisfies news.ItemStore. Same shape and swept semantics as PruneSignals.
func (s *NewsStore) PruneNews(ctx context.Context, cutoff time.Time) (deleted int, swept bool, err error) {
	for {
		batch, held, err := s.pruneNewsBatch(ctx, cutoff)
		if err != nil {
			return deleted, swept, err
		}
		swept = swept || held
		deleted += batch
		if !held || batch < NewsRetentionBatchSize {
			return deleted, swept, nil
		}
	}
}

func (s *NewsStore) pruneNewsBatch(ctx context.Context, cutoff time.Time) (int, bool, error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin news retention transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	queries := s.queries.WithTx(tx)
	held, err := queries.TryNewsRetentionLock(ctx, newsRetentionLockKey)
	if err != nil {
		return 0, false, fmt.Errorf("take the news retention lock: %w", err)
	}
	if !held {
		return 0, false, nil
	}

	deleted, err := queries.DeleteNewsItemsPublishedBefore(ctx, dbgen.DeleteNewsItemsPublishedBeforeParams{
		Cutoff:    pgtype.Timestamptz{Time: cutoff, Valid: true},
		BatchSize: NewsRetentionBatchSize,
	})
	if err != nil {
		return 0, false, fmt.Errorf("delete expired news items: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit news retention transaction: %w", err)
	}
	return int(deleted), true, nil
}
