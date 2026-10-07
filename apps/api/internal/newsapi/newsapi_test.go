package newsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/newsapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

type fakeStore struct {
	items []store.NewsItem
	next  store.NewsCursor
	err   error
	got   *store.NewsFilter
}

func (s *fakeStore) ListNews(_ context.Context, filter store.NewsFilter) ([]store.NewsItem, store.NewsCursor, error) {
	s.got = &filter
	return s.items, s.next, s.err
}

func get(t *testing.T, fake *fakeStore, target string) *httptest.ResponseRecorder {
	t.Helper()
	logger := logging.New(logging.Options{Service: "test", Level: slog.LevelError, Writer: io.Discard})
	e := httpx.NewEcho(logger)
	newsapi.New(newsapi.Options{Store: fake, Logger: logger}).Register(httpx.V1(e))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestList_FilterParsing(t *testing.T) {
	at := time.Date(2026, 10, 6, 9, 30, 0, 0, time.UTC)
	tests := []struct {
		name  string
		query string
		want  store.NewsFilter
	}{
		{name: "defaults", want: store.NewsFilter{Limit: 50}},
		{
			name:  "every filter",
			query: "?source=Binance,decrypt,binance&category=listing&symbol=btcusdt,SOLUSDT&limit=10&before=" + "1791279000000_42",
			want: store.NewsFilter{
				Sources: []string{"binance", "decrypt"}, Category: "listing",
				Symbols: []string{"BTCUSDT", "SOLUSDT"}, Limit: 10,
				Before: store.NewsCursor{PublishedAt: at, ID: 42},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeStore{}
			rec := get(t, fake, "/v1/news"+tt.query)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
			if !reflect.DeepEqual(*fake.got, tt.want) {
				t.Errorf("filter = %+v, want %+v", *fake.got, tt.want)
			}
		})
	}
}

func TestList_RejectsBadInput(t *testing.T) {
	tests := []struct {
		name, query, field string
	}{
		{"unknown source", "?source=reddit", "source"},
		{"unknown category", "?category=rumor", "category"},
		{"bad symbol", "?symbol=BTC-USD", "symbol"},
		{"garbage cursor", "?before=garbage", "before"},
		{"cursor without id", "?before=1791279000000_", "before"},
		{"negative cursor", "?before=-5_3", "before"},
		{"limit too large", "?limit=500", "limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeStore{}
			rec := get(t, fake, "/v1/news"+tt.query)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			var body struct {
				Error struct {
					Details map[string]any `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Error.Details["field"] != tt.field {
				t.Errorf("field = %v, want %s", body.Error.Details["field"], tt.field)
			}
			if fake.got != nil {
				t.Error("store called for an invalid request")
			}
		})
	}
}

func TestList_ResponseAndCursorRoundTrip(t *testing.T) {
	at := time.Date(2026, 10, 6, 9, 30, 0, 0, time.UTC)
	fake := &fakeStore{
		items: []store.NewsItem{{ID: 42, Source: "bitcoinmagazine", Title: "Bitcoin rallies",
			URL: "https://bitcoinmagazine.com/x", Category: "news", PublishedAt: at}},
		next: store.NewsCursor{PublishedAt: at, ID: 42},
	}
	rec := get(t, fake, "/v1/news")
	var body struct {
		Items      []map[string]any `json:"items"`
		NextBefore *string          `json:"nextBefore"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	item := body.Items[0]
	if item["id"] != "42" || item["sourceName"] != "Bitcoin Magazine" ||
		item["publishedAt"] != "2026-10-06T09:30:00Z" {
		t.Errorf("item = %v", item)
	}
	if syms, ok := item["symbols"].([]any); !ok || len(syms) != 0 {
		t.Errorf("symbols = %v, want an empty array rather than null", item["symbols"])
	}
	if body.NextBefore == nil {
		t.Fatal("nextBefore is null on a non-last page")
	}

	// The cursor the API hands out must be accepted back unchanged.
	again := &fakeStore{}
	if rec := get(t, again, "/v1/news?before="+*body.NextBefore); rec.Code != http.StatusOK {
		t.Fatalf("cursor round trip status = %d", rec.Code)
	}
	if again.got.Before != fake.next {
		t.Errorf("decoded cursor = %+v, want %+v", again.got.Before, fake.next)
	}
}

func TestList_LastPageAndFailure(t *testing.T) {
	rec := get(t, &fakeStore{}, "/v1/news")
	if !strings.Contains(rec.Body.String(), `"nextBefore":null`) || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("body = %s", rec.Body.String())
	}
	rec = get(t, &fakeStore{err: errors.New("db down")}, "/v1/news")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "db down") {
		t.Errorf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}
