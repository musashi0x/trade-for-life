//go:build integration

package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/news"
)

// These run against a migrated Postgres (see telegramstore_integration_test.go). Each test
// uses its own source ids' external ids and asserts on its own rows only.

func newsTestPrefix(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("it-%d-", time.Now().UnixNano())
}

func cleanupNews(t *testing.T, db *DB, prefix string) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(),
			`DELETE FROM news_items WHERE external_id LIKE $1`, prefix+"%")
	})
}

func newsItem(prefix, id string, published time.Time, symbols ...string) news.Item {
	return news.Item{
		Source: news.SourceDecrypt, ExternalID: prefix + id, Title: "headline " + id,
		URL: "https://decrypt.co/" + id, Category: news.CategoryNews,
		Symbols: symbols, PublishedAt: published,
	}
}

func TestNewsStore_InsertIsIdempotent_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewNewsStore(db)
	ctx := context.Background()
	prefix := newsTestPrefix(t)
	cleanupNews(t, db, prefix)

	item := newsItem(prefix, "a", time.Now().Add(-time.Hour), "BTCUSDT")
	first, err := s.InsertNewsItem(ctx, item)
	if err != nil || !first {
		t.Fatalf("first insert = %v, %v", first, err)
	}
	second, err := s.InsertNewsItem(ctx, item)
	if err != nil || second {
		t.Fatalf("second insert = %v, %v; want not inserted, no error", second, err)
	}
}

func TestNewsStore_KeysetPagingAndFilters_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewNewsStore(db)
	ctx := context.Background()
	prefix := newsTestPrefix(t)
	cleanupNews(t, db, prefix)

	// Five items, two sharing a publish time so the id tie-break is exercised. Tagged with a
	// symbol nothing else uses, so the filter isolates them from other rows.
	tag := "ZZ" + prefix[3:9] + "USDT"
	base := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	times := []time.Time{base, base.Add(time.Hour), base.Add(time.Hour), base.Add(2 * time.Hour), base.Add(3 * time.Hour)}
	for i, at := range times {
		if _, err := s.InsertNewsItem(ctx, newsItem(prefix, fmt.Sprint(i), at, tag)); err != nil {
			t.Fatal(err)
		}
	}

	var seen []int64
	var cursor NewsCursor
	for page := 1; page <= 4; page++ {
		items, next, err := s.ListNews(ctx, NewsFilter{Symbols: []string{tag}, Before: cursor, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			seen = append(seen, item.ID)
		}
		if next.IsZero() {
			break
		}
		cursor = next
	}
	if len(seen) != 5 {
		t.Fatalf("paged through %d items, want 5", len(seen))
	}
	if unique := slices.Compact(slices.Sorted(slices.Values(seen))); len(unique) != 5 {
		t.Fatalf("items repeated across pages: %v", seen)
	}

	// Filters: source and category narrow it to nothing.
	items, _, err := s.ListNews(ctx, NewsFilter{Symbols: []string{tag}, Sources: []string{news.SourceBinance}, Limit: 10})
	if err != nil || len(items) != 0 {
		t.Errorf("source filter returned %d items, %v", len(items), err)
	}
	items, _, err = s.ListNews(ctx, NewsFilter{Symbols: []string{tag, "OTHERUSDT"}, Category: "news", Limit: 10})
	if err != nil || len(items) != 5 {
		t.Errorf("symbol-any + category returned %d items, %v; want 5", len(items), err)
	}
	if !items[0].PublishedAt.Equal(base.Add(3 * time.Hour)) {
		t.Errorf("newest first broken: first item published %v", items[0].PublishedAt)
	}
}

func TestNewsStore_PruneByPublishTime_Integration(t *testing.T) {
	db := openTestDB(t)
	t.Cleanup(db.Close)
	s := NewNewsStore(db)
	ctx := context.Background()
	prefix := newsTestPrefix(t)
	cleanupNews(t, db, prefix)

	now := time.Now()
	for _, item := range []news.Item{
		newsItem(prefix, "old", now.Add(-31*24*time.Hour)),
		newsItem(prefix, "new", now.Add(-24*time.Hour)),
	} {
		if _, err := s.InsertNewsItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}

	if _, swept, err := s.PruneNews(ctx, now.Add(-30*24*time.Hour)); err != nil || !swept {
		t.Fatalf("prune = swept %v, %v", swept, err)
	}

	var left []string
	rows, err := db.Pool.Query(ctx, `SELECT external_id FROM news_items WHERE external_id LIKE $1`, prefix+"%")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []string{prefix + "new"}) {
		t.Errorf("after prune: %v, want only the recent item", left)
	}
}
