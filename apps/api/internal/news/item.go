// Package news collects headlines from public news sources, tags them with the USDT pairs
// they name, and hands them to a store.
//
// It is the worker-side half of the news feed. The API reads what this package stored
// through internal/newsapi. Nothing here depends on the store package: the poller takes an
// ItemStore and a Universe, so its tests run against fakes.
//
// Only the headline, link, publish time, source and category of an item are kept. Article
// bodies are never fetched beyond the feed itself and never stored.
package news

import (
	"context"
	"time"
)

// Category is what kind of headline an item is.
type Category string

const (
	// CategoryNews is an ordinary headline. Every RSS item is news.
	CategoryNews Category = "news"
	// CategoryListing is a Binance new-listing announcement.
	CategoryListing Category = "listing"
	// CategoryDelisting is a Binance delisting announcement.
	CategoryDelisting Category = "delisting"
)

// Source ids. These are stored in news_items.source and accepted by NEWS_SOURCES and the
// API's source filter, so they never change once shipped.
const (
	SourceBinance         = "binance"
	SourceDecrypt         = "decrypt"
	SourceBitcoinMagazine = "bitcoinmagazine"
	SourceCoinDesk        = "coindesk"
	SourceCointelegraph   = "cointelegraph"
)

// SourceIDs lists every known source in the order the poller visits them.
var SourceIDs = []string{
	SourceBinance, SourceDecrypt, SourceBitcoinMagazine, SourceCoinDesk, SourceCointelegraph,
}

var sourceNames = map[string]string{
	SourceBinance:         "Binance",
	SourceDecrypt:         "Decrypt",
	SourceBitcoinMagazine: "Bitcoin Magazine",
	SourceCoinDesk:        "CoinDesk",
	SourceCointelegraph:   "Cointelegraph",
}

// IsKnownSource reports whether id names a source this package can poll.
func IsKnownSource(id string) bool {
	_, ok := sourceNames[id]
	return ok
}

// SourceName is the display name for a source id, or the id itself when unknown.
func SourceName(id string) string {
	if name, ok := sourceNames[id]; ok {
		return name
	}
	return id
}

// Item is one normalised headline, ready to store.
type Item struct {
	Source     string
	ExternalID string
	Title      string
	URL        string
	Category   Category
	// Symbols are the USDT pairs the headline names, sorted. Filled in by the Tagger.
	Symbols     []string
	PublishedAt time.Time
}

// Source fetches the current items of one news source.
//
// Fetch returns items already normalised (safe link, parsed time, clean title) but not yet
// tagged, and how many it dropped as malformed or unsafe. It may return items together with
// an error when part of the source failed (one of Binance's catalogs, say). A source that had
// nothing new returns ErrNotModified and no items.
//
// Invalidate makes the next Fetch unconditional. The poller calls it when items from the
// last fetch could not be stored, so they are offered again instead of hidden behind a 304.
type Source interface {
	ID() string
	Fetch(ctx context.Context, now time.Time) (items []Item, dropped int, err error)
	Invalidate()
}
