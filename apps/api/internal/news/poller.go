package news

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// DefaultPruneEvery is how often the poller runs the retention sweep.
const DefaultPruneEvery = time.Hour

// ItemStore is where the poller writes. store.NewsStore implements it.
type ItemStore interface {
	// InsertNewsItem stores one item and reports whether it was new.
	InsertNewsItem(ctx context.Context, item Item) (bool, error)
	PruneNews(ctx context.Context, cutoff time.Time) (deleted int, swept bool, err error)
}

// Universe supplies the USDT pairs the tagger matches against, as base asset → pair.
type Universe interface {
	USDTPairs(ctx context.Context) (map[string]string, error)
}

// PollerOptions configures a Poller. Logger, Now and PruneEvery are optional.
type PollerOptions struct {
	Sources    []Source
	Store      ItemStore
	Universe   Universe
	Interval   time.Duration
	Retention  time.Duration
	PruneEvery time.Duration
	Logger     *slog.Logger
	Now        func() time.Time
}

// Poller polls every source on an interval and stores what is new.
//
// It runs in the single-instance worker, which is what keeps several replicas from polling
// the same hosts. Sources are visited one after another: seven small requests a cycle need
// no parallelism, and a failing source only costs its own turn.
type Poller struct {
	sources    []Source
	store      ItemStore
	universe   Universe
	interval   time.Duration
	retention  time.Duration
	pruneEvery time.Duration
	logger     *slog.Logger
	now        func() time.Time

	lastPrune time.Time
}

// NewPoller builds a poller.
func NewPoller(opts PollerOptions) *Poller {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PruneEvery <= 0 {
		opts.PruneEvery = DefaultPruneEvery
	}
	return &Poller{
		sources:    opts.Sources,
		store:      opts.Store,
		universe:   opts.Universe,
		interval:   opts.Interval,
		retention:  opts.Retention,
		pruneEvery: opts.PruneEvery,
		logger:     opts.Logger,
		now:        opts.Now,
	}
}

// Run polls at once and then every interval until ctx is cancelled. The retention sweep
// runs after a poll whenever PruneEvery has passed since the last one.
func (p *Poller) Run(ctx context.Context) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		p.PollOnce(ctx)
		p.maybePrune(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// SourceSummary is one source's share of a cycle.
type SourceSummary struct {
	Source      string
	Fetched     int
	Inserted    int
	Dropped     int
	NotModified bool
	Err         error
}

// PollOnce runs one cycle over every source and logs its summary.
func (p *Poller) PollOnce(ctx context.Context) []SourceSummary {
	pairs, err := p.universe.USDTPairs(ctx)
	if err != nil || len(pairs) == 0 {
		if ctx.Err() != nil {
			return nil
		}
		// Storing untagged would be permanent: a stored item is never offered for insert
		// again, so it would never be tagged. Skipping costs one interval; the feeds will
		// re-offer the same items next time.
		attrs := []any{slog.Int("pairs", len(pairs))}
		if err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		p.logger.Warn("news.poll.skipped_no_universe", attrs...)
		return nil
	}
	tagger := NewTagger(pairs)
	now := p.now()
	cutoff := now.Add(-p.retention)

	summaries := make([]SourceSummary, 0, len(p.sources))
	for _, source := range p.sources {
		if ctx.Err() != nil {
			return summaries
		}
		summaries = append(summaries, p.pollSource(ctx, source, tagger, now, cutoff))
	}
	p.emitSummary(ctx, summaries)
	return summaries
}

func (p *Poller) pollSource(
	ctx context.Context, source Source, tagger *Tagger, now, cutoff time.Time,
) SourceSummary {
	summary := SourceSummary{Source: source.ID()}

	items, dropped, err := source.Fetch(ctx, now)
	if errors.Is(err, ErrNotModified) {
		summary.NotModified = true
		return summary
	}
	summary.Fetched = len(items)
	summary.Dropped = dropped
	summary.Err = err

	storeFailed := false
	for _, item := range items {
		if item.PublishedAt.Before(cutoff) {
			// Older than retention: the sweep would delete it at once.
			summary.Dropped++
			continue
		}
		item.Symbols = tagger.Tag(item.Title, item.Source == SourceBinance)
		inserted, err := p.store.InsertNewsItem(ctx, item)
		if err != nil {
			if ctx.Err() != nil {
				return summary
			}
			storeFailed = true
			summary.Err = errors.Join(summary.Err, err)
			continue
		}
		if inserted {
			summary.Inserted++
		}
	}
	if storeFailed {
		source.Invalidate()
	}
	return summary
}

func (p *Poller) emitSummary(ctx context.Context, summaries []SourceSummary) {
	if ctx.Err() != nil {
		return
	}
	attrs := make([]any, 0, len(summaries)+3)
	var fetched, inserted, failed int
	for _, s := range summaries {
		fetched += s.Fetched
		inserted += s.Inserted
		group := []any{
			slog.Int("fetched", s.Fetched),
			slog.Int("inserted", s.Inserted),
			slog.Int("dropped", s.Dropped),
			slog.Bool("not_modified", s.NotModified),
		}
		if s.Err != nil {
			failed++
			group = append(group, slog.String("error", s.Err.Error()))
		}
		attrs = append(attrs, slog.Group(s.Source, group...))
	}
	attrs = append(attrs,
		slog.Int("fetched", fetched),
		slog.Int("inserted", inserted),
		slog.Int("sources_failed", failed),
	)

	// warn = handled degradation: news is advisory, so nothing here needs a human at once.
	level := slog.LevelInfo
	if failed > 0 {
		level = slog.LevelWarn
	}
	p.logger.Log(ctx, level, "news.poll", attrs...)
}

func (p *Poller) maybePrune(ctx context.Context) {
	now := p.now()
	if !p.lastPrune.IsZero() && now.Sub(p.lastPrune) < p.pruneEvery {
		return
	}
	p.lastPrune = now
	cutoff := now.Add(-p.retention)
	deleted, swept, err := p.store.PruneNews(ctx, cutoff)
	if err != nil {
		if ctx.Err() == nil {
			p.logger.Warn("news.retention.failed",
				slog.Int("deleted", deleted), slog.String("error", err.Error()))
		}
		return
	}
	p.logger.Info("news.retention",
		slog.Int("deleted", deleted), slog.Bool("swept", swept), slog.Time("cutoff", cutoff))
}
