package news

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// ErrNotModified is returned by a fetch the server answered with 304: nothing new since the
// last poll. It is a successful poll with no items, not a failure.
var ErrNotModified = errors.New("not modified")

const (
	// requestTimeout bounds one request, so a hung host costs one source one cycle rather
	// than stalling the sources after it.
	requestTimeout = 15 * time.Second

	// maxBodyBytes caps a response. The largest feed in use is well under 1 MiB.
	maxBodyBytes = 4 << 20

	userAgent = "trade-for-life-news/1.0 (headline reader; polls every few minutes)"
)

// validator is what a server gave us to make the next request conditional.
type validator struct {
	etag         string
	lastModified string
}

// fetcher performs the GETs for every source. It remembers each URL's validators so repeat
// polls of an unchanged feed cost the host a 304 rather than the whole document.
//
// Only constant source URLs are ever passed in; nothing a caller supplies is fetched.
type fetcher struct {
	client *http.Client

	mu         sync.Mutex
	validators map[string]validator
}

func newFetcher(client *http.Client) *fetcher {
	if client == nil {
		client = &http.Client{}
	}
	return &fetcher{client: client, validators: map[string]validator{}}
}

// get fetches url, conditionally when a validator is known. It returns ErrNotModified for a
// 304 and an error for any other non-2xx status.
func (f *fetcher) get(ctx context.Context, url, accept string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", accept)

	f.mu.Lock()
	v := f.validators[url]
	f.mu.Unlock()
	if v.etag != "" {
		req.Header.Set("If-None-Match", v.etag)
	}
	if v.lastModified != "" {
		req.Header.Set("If-Modified-Since", v.lastModified)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified {
		return nil, ErrNotModified
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// Drained so the connection can be reused; the body of an error page is not useful.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyBytes))
		return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if len(body) > maxBodyBytes {
		return nil, fmt.Errorf("response larger than %d bytes", maxBodyBytes)
	}

	f.mu.Lock()
	f.validators[url] = validator{
		etag:         resp.Header.Get("ETag"),
		lastModified: resp.Header.Get("Last-Modified"),
	}
	f.mu.Unlock()
	return body, nil
}

// forget drops url's validators, so the next fetch is unconditional. The poller calls it
// when items from a fetch could not be stored: a 304 next time would otherwise hide them
// until the feed changed again.
func (f *fetcher) forget(url string) {
	f.mu.Lock()
	delete(f.validators, url)
	f.mu.Unlock()
}
