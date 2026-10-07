package news

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testNow = time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)

const rssFixture = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Feed</title>
<item>
  <title>Bitcoin &amp; Solana rally</title>
  <link>https://cointelegraph.com/news/rally?utm_source=rss_feed&amp;utm_medium=rss</link>
  <guid isPermaLink="false">ct-1</guid>
  <pubDate>Tue, 06 Oct 2026 09:30:00 +0000</pubDate>
  <description>Body that must never be stored</description>
</item>
<item>
  <title>No guid here</title>
  <link>https://cointelegraph.com/news/no-guid</link>
  <pubDate>Tue, 06 Oct 2026 08:00:00 +0000</pubDate>
</item>
<item>
  <title>Script link</title>
  <link>javascript:alert(1)</link>
  <guid>ct-3</guid>
  <pubDate>Tue, 06 Oct 2026 08:00:00 +0000</pubDate>
</item>
<item>
  <title>Bad date</title>
  <link>https://cointelegraph.com/news/bad-date</link>
  <guid>ct-4</guid>
  <pubDate>sometime</pubDate>
</item>
</channel></rss>`

func TestParseRSS(t *testing.T) {
	items, dropped, err := parseRSS([]byte(rssFixture), SourceCointelegraph, []string{"cointelegraph.com"}, testNow)
	if err != nil {
		t.Fatalf("parseRSS: %v", err)
	}
	if dropped != 2 {
		t.Errorf("dropped = %d, want 2 (script link, bad date)", dropped)
	}
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
	first := items[0]
	if first.ExternalID != "ct-1" || first.Title != "Bitcoin & Solana rally" ||
		first.URL != "https://cointelegraph.com/news/rally" || first.Category != CategoryNews {
		t.Errorf("first item = %+v", first)
	}
	if !first.PublishedAt.Equal(time.Date(2026, 10, 6, 9, 30, 0, 0, time.UTC)) {
		t.Errorf("published = %v", first.PublishedAt)
	}
	if items[1].ExternalID != "https://cointelegraph.com/news/no-guid" {
		t.Errorf("an item without a guid should key on its link, got %q", items[1].ExternalID)
	}
}

func TestParseRSS_RejectsNonRSS(t *testing.T) {
	for _, body := range []string{`<html><body>blocked</body></html>`, `not xml`, `<?xml version="1.0" encoding="ISO-8859-1"?><rss/>`} {
		if _, _, err := parseRSS([]byte(body), SourceDecrypt, []string{"decrypt.co"}, testNow); err == nil {
			t.Errorf("parseRSS accepted %q", body)
		}
	}
}

func TestRSSSource_ConditionalFetch(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("User-Agent") == "" {
			t.Error("request without a User-Agent")
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = fmt.Fprint(w, rssFixture)
	}))
	defer srv.Close()

	source := &RSSSource{id: SourceCointelegraph, feedURL: srv.URL, domains: []string{"cointelegraph.com"},
		fetch: newFetcher(srv.Client())}
	ctx := context.Background()

	items, _, err := source.Fetch(ctx, testNow)
	if err != nil || len(items) != 2 {
		t.Fatalf("first fetch = %d items, %v", len(items), err)
	}
	if _, _, err := source.Fetch(ctx, testNow); !errors.Is(err, ErrNotModified) {
		t.Fatalf("second fetch err = %v, want ErrNotModified", err)
	}
	source.Invalidate()
	if items, _, err := source.Fetch(ctx, testNow); err != nil || len(items) != 2 {
		t.Fatalf("fetch after Invalidate = %d items, %v; want a full fetch", len(items), err)
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("requests = %d, want 3", got)
	}
}

func TestRSSSource_HTTPErrorAndOversize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			_, _ = w.Write([]byte(strings.Repeat("x", maxBodyBytes+10)))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	for _, path := range []string{"/forbidden", "/big"} {
		source := &RSSSource{id: SourceDecrypt, feedURL: srv.URL + path, domains: []string{"decrypt.co"},
			fetch: newFetcher(srv.Client())}
		if _, _, err := source.Fetch(context.Background(), testNow); err == nil || errors.Is(err, ErrNotModified) {
			t.Errorf("%s: err = %v, want a failure", path, err)
		}
	}
}

func binanceFixture(code, title string, releaseMs int64) string {
	return fmt.Sprintf(`{"code":"000000","success":true,"data":{"catalogs":[{"catalogId":48,`+
		`"articles":[{"id":1,"code":%q,"title":%q,"type":1,"releaseDate":%d},`+
		`{"id":2,"code":"","title":"no code","releaseDate":1}]}]}}`, code, title, releaseMs)
}

func TestBinanceSource_Fetch(t *testing.T) {
	release := time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC).UnixMilli()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("catalogId") {
		case "48":
			_, _ = fmt.Fprint(w, binanceFixture("abc123", "Binance Will List Foo Network (FOO)", release))
		case "161":
			w.WriteHeader(http.StatusForbidden)
		default:
			_, _ = fmt.Fprint(w, `{"code":"000000","success":true,"data":{"catalogs":[]}}`)
		}
	}))
	defer srv.Close()

	source := &BinanceSource{fetch: newFetcher(srv.Client()), listURL: srv.URL}
	items, dropped, err := source.Fetch(context.Background(), testNow)
	if err == nil || !strings.Contains(err.Error(), "catalog 161") {
		t.Errorf("err = %v, want the delisting catalog's failure", err)
	}
	if dropped != 1 {
		t.Errorf("dropped = %d, want 1 (article without a code)", dropped)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want the listing despite the other catalog failing", len(items))
	}
	got := items[0]
	if got.Category != CategoryListing || got.ExternalID != "abc123" ||
		got.URL != "https://www.binance.com/en/support/announcement/detail/abc123" ||
		!got.PublishedAt.Equal(time.UnixMilli(release).UTC()) {
		t.Errorf("item = %+v", got)
	}
}

func TestBinanceSource_AllUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	source := &BinanceSource{fetch: newFetcher(srv.Client()), listURL: srv.URL}
	if _, _, err := source.Fetch(context.Background(), testNow); !errors.Is(err, ErrNotModified) {
		t.Errorf("err = %v, want ErrNotModified when every catalog is unchanged", err)
	}
}

func TestBinanceSource_ErrorCode(t *testing.T) {
	if _, _, err := parseBinanceCatalog([]byte(`{"code":"000002","message":"illegal parameter"}`),
		CategoryNews, testNow); err == nil {
		t.Error("a non-success code was accepted")
	}
}

func TestNewSources(t *testing.T) {
	sources, err := NewSources([]string{SourceCointelegraph, SourceBinance}, nil)
	if err != nil {
		t.Fatalf("NewSources: %v", err)
	}
	if len(sources) != 2 || sources[0].ID() != SourceBinance || sources[1].ID() != SourceCointelegraph {
		t.Errorf("sources not in canonical order: %v, %v", sources[0].ID(), sources[1].ID())
	}
	if _, err := NewSources([]string{"reddit"}, nil); err == nil {
		t.Error("an unknown source was accepted")
	}
}
