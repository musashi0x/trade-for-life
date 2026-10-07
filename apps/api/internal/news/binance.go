package news

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// binanceListURL is Binance's public CMS list endpoint. It is not a documented API: it is
// what binance.com's own announcement pages call. It needs no key and honours ETags. If it
// changes shape or starts refusing us, this source fails and the others carry on.
const binanceListURL = "https://www.binance.com/bapi/composite/v1/public/cms/article/list/query"

// binanceArticleURL is the public page of one announcement. Linked to, never fetched: the
// HTML is behind a bot challenge.
const binanceArticleURL = "https://www.binance.com/en/support/announcement/detail/"

// binanceCatalogs maps the catalogs we read to the category their articles get.
var binanceCatalogs = []struct {
	id       int
	category Category
}{
	{48, CategoryListing},    // New Cryptocurrency Listing
	{161, CategoryDelisting}, // Delisting
	{49, CategoryNews},       // Latest Binance News
}

// binancePageSize is how many articles each catalog request returns. Listings arrive a few
// a day, so twenty covers far more than one poll interval.
const binancePageSize = 20

// BinanceSource reads Binance's announcement catalogs.
type BinanceSource struct {
	fetch *fetcher
	// listURL is binanceListURL outside tests.
	listURL string
}

// ID is the source id.
func (s *BinanceSource) ID() string { return SourceBinance }

// Invalidate makes the next fetch of every catalog unconditional.
func (s *BinanceSource) Invalidate() {
	for _, catalog := range binanceCatalogs {
		s.fetch.forget(s.catalogURL(catalog.id))
	}
}

func (s *BinanceSource) catalogURL(catalogID int) string {
	q := url.Values{}
	q.Set("type", "1")
	q.Set("catalogId", fmt.Sprint(catalogID))
	q.Set("pageNo", "1")
	q.Set("pageSize", fmt.Sprint(binancePageSize))
	return s.listURL + "?" + q.Encode()
}

// Fetch reads every catalog. A catalog that fails does not stop the others: their items are
// returned together with the joined errors. ErrNotModified only when all were unchanged.
func (s *BinanceSource) Fetch(ctx context.Context, now time.Time) ([]Item, int, error) {
	var (
		items       []Item
		dropped     int
		errs        []error
		notModified int
	)
	for _, catalog := range binanceCatalogs {
		catalogURL := s.catalogURL(catalog.id)
		body, err := s.fetch.get(ctx, catalogURL, "application/json")
		switch {
		case errors.Is(err, ErrNotModified):
			notModified++
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("catalog %d: %w", catalog.id, err))
			continue
		}

		got, d, err := parseBinanceCatalog(body, catalog.category, now)
		if err != nil {
			s.fetch.forget(catalogURL)
			errs = append(errs, fmt.Errorf("catalog %d: %w", catalog.id, err))
			continue
		}
		items = append(items, got...)
		dropped += d
	}

	if notModified == len(binanceCatalogs) {
		return nil, 0, ErrNotModified
	}
	return items, dropped, errors.Join(errs...)
}

type binanceListResponse struct {
	Code    string `json:"code"`
	Success *bool  `json:"success"`
	Data    struct {
		Catalogs []struct {
			Articles []struct {
				Code        string `json:"code"`
				Title       string `json:"title"`
				ReleaseDate int64  `json:"releaseDate"`
			} `json:"articles"`
		} `json:"catalogs"`
	} `json:"data"`
}

// parseBinanceCatalog decodes one catalog response.
func parseBinanceCatalog(body []byte, category Category, now time.Time) ([]Item, int, error) {
	var resp binanceListResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, 0, fmt.Errorf("decode binance catalog: %w", err)
	}
	if resp.Code != "000000" || (resp.Success != nil && !*resp.Success) {
		return nil, 0, fmt.Errorf("binance catalog answered code %q", resp.Code)
	}

	var items []Item
	dropped := 0
	for _, catalog := range resp.Data.Catalogs {
		for _, article := range catalog.Articles {
			title := cleanTitle(article.Title)
			code := article.Code
			if title == "" || code == "" || article.ReleaseDate <= 0 {
				dropped++
				continue
			}
			link, ok := cleanLink(binanceArticleURL+url.PathEscape(code), []string{"binance.com"})
			if !ok {
				dropped++
				continue
			}
			items = append(items, Item{
				Source:      SourceBinance,
				ExternalID:  code,
				Title:       title,
				URL:         link,
				Category:    category,
				PublishedAt: clampFuture(time.UnixMilli(article.ReleaseDate).UTC(), now),
			})
		}
	}
	return items, dropped, nil
}
