package news

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSource struct {
	id          string
	items       []Item
	dropped     int
	err         error
	invalidated int
}

func (s *fakeSource) ID() string { return s.id }
func (s *fakeSource) Fetch(context.Context, time.Time) ([]Item, int, error) {
	return s.items, s.dropped, s.err
}
func (s *fakeSource) Invalidate() { s.invalidated++ }

type fakeStore struct {
	mu        sync.Mutex
	seen      map[string]Item
	insertErr error
	pruned    []time.Time
}

func (s *fakeStore) InsertNewsItem(_ context.Context, item Item) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.insertErr != nil {
		return false, s.insertErr
	}
	key := item.Source + "|" + item.ExternalID
	if _, ok := s.seen[key]; ok {
		return false, nil
	}
	s.seen[key] = item
	return true, nil
}

func (s *fakeStore) PruneNews(_ context.Context, cutoff time.Time) (int, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruned = append(s.pruned, cutoff)
	return 0, true, nil
}

type fakeUniverse struct {
	pairs map[string]string
	err   error
}

func (u fakeUniverse) USDTPairs(context.Context) (map[string]string, error) { return u.pairs, u.err }

func item(source, id, title string, published time.Time) Item {
	return Item{Source: source, ExternalID: id, Title: title, URL: "https://example.com/" + id,
		Category: CategoryNews, PublishedAt: published}
}

func newTestPoller(sources []Source, st *fakeStore, universe Universe, logs *bytes.Buffer) *Poller {
	return NewPoller(PollerOptions{
		Sources:   sources,
		Store:     st,
		Universe:  universe,
		Interval:  time.Minute,
		Retention: 30 * 24 * time.Hour,
		Logger:    slog.New(slog.NewJSONHandler(logs, nil)),
		Now:       func() time.Time { return testNow },
	})
}

func TestPoller_OneFailingSourceDoesNotStopTheRest(t *testing.T) {
	st := &fakeStore{seen: map[string]Item{}}
	failing := &fakeSource{id: SourceBinance, err: errors.New("403")}
	working := &fakeSource{id: SourceDecrypt, items: []Item{
		item(SourceDecrypt, "a", "Bitcoin rallies", testNow.Add(-time.Hour)),
		item(SourceDecrypt, "old", "Ancient news", testNow.Add(-40*24*time.Hour)),
	}, dropped: 1}
	unchanged := &fakeSource{id: SourceCoinDesk, err: ErrNotModified}
	var logs bytes.Buffer
	p := newTestPoller([]Source{failing, working, unchanged}, st,
		fakeUniverse{pairs: map[string]string{"BTC": "BTCUSDT"}}, &logs)

	summaries := p.PollOnce(context.Background())

	if len(summaries) != 3 {
		t.Fatalf("summaries = %d, want 3", len(summaries))
	}
	if summaries[0].Err == nil {
		t.Error("binance failure not reported")
	}
	decrypt := summaries[1]
	if decrypt.Inserted != 1 || decrypt.Dropped != 2 || decrypt.Err != nil {
		t.Errorf("decrypt summary = %+v, want 1 inserted and 2 dropped (malformed + past retention)", decrypt)
	}
	if !summaries[2].NotModified || summaries[2].Err != nil {
		t.Errorf("coindesk summary = %+v, want not modified without error", summaries[2])
	}
	stored := st.seen[SourceDecrypt+"|a"]
	if !slices.Equal(stored.Symbols, []string{"BTCUSDT"}) {
		t.Errorf("stored symbols = %v, want [BTCUSDT]", stored.Symbols)
	}

	var line map[string]any
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
		t.Fatalf("summary is not one JSON line: %v (%s)", err, logs.String())
	}
	if line["msg"] != "news.poll" || line["level"] != "WARN" {
		t.Errorf("summary line = %v", line)
	}
	if got, ok := line["inserted"].(float64); !ok || got != 1 {
		t.Errorf("inserted = %v, want the number 1", line["inserted"])
	}
	if group, ok := line[SourceDecrypt].(map[string]any); !ok || group["inserted"] != float64(1) {
		t.Errorf("per-source group = %v", line[SourceDecrypt])
	}
}

func TestPoller_RepeatPollInsertsNothing(t *testing.T) {
	st := &fakeStore{seen: map[string]Item{}}
	source := &fakeSource{id: SourceDecrypt, items: []Item{item(SourceDecrypt, "a", "x", testNow)}}
	p := newTestPoller([]Source{source}, st, fakeUniverse{pairs: map[string]string{"BTC": "BTCUSDT"}}, &bytes.Buffer{})

	p.PollOnce(context.Background())
	second := p.PollOnce(context.Background())
	if second[0].Inserted != 0 || second[0].Fetched != 1 {
		t.Errorf("second poll = %+v, want the item fetched but not inserted again", second[0])
	}
}

func TestPoller_StoreFailureInvalidatesSource(t *testing.T) {
	st := &fakeStore{seen: map[string]Item{}, insertErr: errors.New("db down")}
	source := &fakeSource{id: SourceDecrypt, items: []Item{item(SourceDecrypt, "a", "x", testNow)}}
	p := newTestPoller([]Source{source}, st, fakeUniverse{pairs: map[string]string{"BTC": "BTCUSDT"}}, &bytes.Buffer{})

	summaries := p.PollOnce(context.Background())
	if summaries[0].Err == nil {
		t.Error("store failure not reported")
	}
	if source.invalidated != 1 {
		t.Errorf("invalidated = %d, want 1 so the items are offered again", source.invalidated)
	}
}

func TestPoller_SkipsWithoutUniverse(t *testing.T) {
	for name, universe := range map[string]fakeUniverse{
		"empty":  {pairs: map[string]string{}},
		"failed": {err: errors.New("db down")},
	} {
		t.Run(name, func(t *testing.T) {
			st := &fakeStore{seen: map[string]Item{}}
			source := &fakeSource{id: SourceDecrypt, items: []Item{item(SourceDecrypt, "a", "x", testNow)}}
			var logs bytes.Buffer
			p := newTestPoller([]Source{source}, st, universe, &logs)

			if got := p.PollOnce(context.Background()); got != nil {
				t.Errorf("summaries = %v, want none", got)
			}
			if len(st.seen) != 0 {
				t.Error("stored items without a universe to tag them")
			}
			if !strings.Contains(logs.String(), "news.poll.skipped_no_universe") {
				t.Errorf("skip not logged: %s", logs.String())
			}
		})
	}
}

func TestPoller_PrunesAtMostEveryInterval(t *testing.T) {
	st := &fakeStore{seen: map[string]Item{}}
	now := testNow
	p := NewPoller(PollerOptions{
		Store: st, Universe: fakeUniverse{}, Interval: time.Minute, Retention: 24 * time.Hour,
		PruneEvery: time.Hour, Logger: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
		Now: func() time.Time { return now },
	})
	ctx := context.Background()

	p.maybePrune(ctx)
	now = now.Add(30 * time.Minute)
	p.maybePrune(ctx)
	now = now.Add(31 * time.Minute)
	p.maybePrune(ctx)

	if len(st.pruned) != 2 {
		t.Fatalf("prunes = %d, want 2 (start, then after an hour)", len(st.pruned))
	}
	if want := testNow.Add(-24 * time.Hour); !st.pruned[0].Equal(want) {
		t.Errorf("cutoff = %v, want %v", st.pruned[0], want)
	}
}
