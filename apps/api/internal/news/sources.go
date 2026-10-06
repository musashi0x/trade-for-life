package news

import (
	"fmt"
	"net/http"
)

// NewSources builds the sources named by ids, in the order SourceIDs lists them, sharing one
// fetcher. An unknown id is an error; config validation should already have refused it.
func NewSources(ids []string, client *http.Client) ([]Source, error) {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !IsKnownSource(id) {
			return nil, fmt.Errorf("unknown news source %q", id)
		}
		wanted[id] = true
	}

	f := newFetcher(client)
	sources := make([]Source, 0, len(wanted))
	for _, id := range SourceIDs {
		if !wanted[id] {
			continue
		}
		if id == SourceBinance {
			sources = append(sources, &BinanceSource{fetch: f, listURL: binanceListURL})
			continue
		}
		rss, ok := newRSSSource(id, f)
		if !ok {
			return nil, fmt.Errorf("news source %q has no feed", id)
		}
		sources = append(sources, rss)
	}
	return sources, nil
}
