package news

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"
)

// RSSSource reads one RSS 2.0 feed. Every item is CategoryNews.
type RSSSource struct {
	id      string
	feedURL string
	domains []string
	fetch   *fetcher
}

// rssFeeds are the feeds this package knows, keyed by source id. Each lists the domains its
// item links may point at; a link elsewhere is dropped.
var rssFeeds = map[string]struct {
	url     string
	domains []string
}{
	SourceDecrypt:         {"https://decrypt.co/feed", []string{"decrypt.co"}},
	SourceBitcoinMagazine: {"https://bitcoinmagazine.com/feed", []string{"bitcoinmagazine.com"}},
	SourceCoinDesk:        {"https://www.coindesk.com/arc/outboundfeeds/rss", []string{"coindesk.com"}},
	SourceCointelegraph:   {"https://cointelegraph.com/rss", []string{"cointelegraph.com"}},
}

func newRSSSource(id string, f *fetcher) (*RSSSource, bool) {
	feed, ok := rssFeeds[id]
	if !ok {
		return nil, false
	}
	return &RSSSource{id: id, feedURL: feed.url, domains: feed.domains, fetch: f}, true
}

// ID is the source id.
func (s *RSSSource) ID() string { return s.id }

// Invalidate makes the next fetch unconditional.
func (s *RSSSource) Invalidate() { s.fetch.forget(s.feedURL) }

// Fetch reads the feed and normalises its items.
func (s *RSSSource) Fetch(ctx context.Context, now time.Time) ([]Item, int, error) {
	body, err := s.fetch.get(ctx, s.feedURL, "application/rss+xml, application/xml;q=0.9, */*;q=0.1")
	if err != nil {
		return nil, 0, err
	}
	items, dropped, err := parseRSS(body, s.id, s.domains, now)
	if err != nil {
		// A body we cannot parse should be fetched in full next time, not answered with a
		// 304 for the same broken document.
		s.Invalidate()
		return nil, 0, err
	}
	return items, dropped, nil
}

type rssDocument struct {
	XMLName xml.Name `xml:"rss"`
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
}

type rssItem struct {
	Title   string `xml:"title"`
	Link    string `xml:"link"`
	GUID    string `xml:"guid"`
	PubDate string `xml:"pubDate"`
}

// parseRSS decodes an RSS 2.0 document into normalised items. An item missing a usable
// title, link or date is counted as dropped rather than failing the whole feed.
func parseRSS(body []byte, source string, domains []string, now time.Time) ([]Item, int, error) {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	// Every feed in use is UTF-8. A feed that declares another charset fails loudly rather
	// than being decoded as the wrong one.
	decoder.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "utf-8") || strings.EqualFold(charset, "utf8") {
			return input, nil
		}
		return nil, fmt.Errorf("unsupported charset %q", charset)
	}

	var doc rssDocument
	if err := decoder.Decode(&doc); err != nil {
		return nil, 0, fmt.Errorf("decode rss: %w", err)
	}

	items := make([]Item, 0, len(doc.Channel.Items))
	dropped := 0
	for _, raw := range doc.Channel.Items {
		title := cleanTitle(raw.Title)
		link, linkOK := cleanLink(raw.Link, domains)
		published, timeOK := parseRSSTime(raw.PubDate)
		if title == "" || !linkOK || !timeOK {
			dropped++
			continue
		}

		externalID := strings.TrimSpace(raw.GUID)
		if externalID == "" {
			externalID = link
		}
		items = append(items, Item{
			Source:      source,
			ExternalID:  externalID,
			Title:       title,
			URL:         link,
			Category:    CategoryNews,
			PublishedAt: clampFuture(published, now),
		})
	}
	return items, dropped, nil
}
