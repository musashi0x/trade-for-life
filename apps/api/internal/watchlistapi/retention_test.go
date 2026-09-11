package watchlistapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/watchlistapi"
)

type fakePruner struct {
	cutoffs []time.Time
	deleted int
	swept   bool
	err     error
}

func (p *fakePruner) PruneWatchlists(_ context.Context, cutoff time.Time) (int, bool, error) {
	p.cutoffs = append(p.cutoffs, cutoff)
	if p.err != nil {
		return 0, false, p.err
	}
	return p.deleted, p.swept, nil
}

type fakeCounter struct {
	cutoffs []time.Time
	count   int
	err     error
}

func (c *fakeCounter) CountExpiredWatchlistRows(_ context.Context, cutoff time.Time) (int, error) {
	c.cutoffs = append(c.cutoffs, cutoff)
	if c.err != nil {
		return 0, c.err
	}
	return c.count, nil
}

func discardLogger() *slog.Logger {
	return logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
}

// capturing builds a sweeper whose log lines land in the returned buffer, so a test can
// assert on the summary the operator actually reads.
func capturing(t *testing.T, opts watchlistapi.SweeperOptions) (*watchlistapi.Sweeper, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	opts.Logger = logging.New(logging.Options{
		Service: "test", Level: slog.LevelDebug, Writer: &buf,
	})
	sweeper, err := watchlistapi.NewSweeper(opts)
	if err != nil {
		t.Fatalf("build sweeper: %v", err)
	}
	return sweeper, &buf
}

// lines decodes every JSON log record the sweeper wrote.
func lines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", raw, err)
		}
		out = append(out, record)
	}
	return out
}

func TestTheSweepCutoffIsOneRetentionWindowBack(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)
	pruner := &fakePruner{deleted: 3, swept: true}

	sweeper, _ := capturing(t, watchlistapi.SweeperOptions{
		Pruner:    pruner,
		Retention: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	sweeper.Sweep(context.Background())

	if len(pruner.cutoffs) != 1 {
		t.Fatalf("swept %d times, want 1", len(pruner.cutoffs))
	}
	want := time.Date(2026, 3, 24, 0, 0, 0, 0, time.UTC)
	if !pruner.cutoffs[0].Equal(want) {
		t.Errorf("cutoff = %s, want %s", pruner.cutoffs[0], want)
	}
}

// A retention window of zero would mean a cutoff of "now", which is every row. The caller
// expresses "no expiry" by not building a sweeper at all, so a zero arriving here is a bug
// and is refused rather than defaulted.
func TestASweeperWithoutARetentionWindowIsRefused(t *testing.T) {
	for _, retention := range []time.Duration{0, -time.Hour} {
		_, err := watchlistapi.NewSweeper(watchlistapi.SweeperOptions{
			Pruner:    &fakePruner{},
			Retention: retention,
		})
		if !errors.Is(err, watchlistapi.ErrNoRetentionWindow) {
			t.Errorf("retention %s: err = %v, want ErrNoRetentionWindow", retention, err)
		}
	}
}

// A dry run that silently fell through to the pruner would delete the rows it was asked to
// only count, which is the one mistake this mode exists to prevent.
func TestADryRunSweeperWithoutACounterIsRefused(t *testing.T) {
	_, err := watchlistapi.NewSweeper(watchlistapi.SweeperOptions{
		Pruner:    &fakePruner{},
		Retention: time.Hour,
		DryRun:    true,
	})
	if !errors.Is(err, watchlistapi.ErrNoCounter) {
		t.Errorf("err = %v, want ErrNoCounter", err)
	}
}

func TestADryRunCountsAndNeverPrunes(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)
	pruner := &fakePruner{deleted: 99, swept: true}
	counter := &fakeCounter{count: 42}

	sweeper, buf := capturing(t, watchlistapi.SweeperOptions{
		Pruner:    pruner,
		Counter:   counter,
		Retention: 7 * 24 * time.Hour,
		DryRun:    true,
		Now:       func() time.Time { return now },
	})
	sweeper.Sweep(context.Background())

	if len(pruner.cutoffs) != 0 {
		t.Errorf("the pruner was called %d times in a dry run, want 0", len(pruner.cutoffs))
	}
	if len(counter.cutoffs) != 1 {
		t.Fatalf("the counter was called %d times, want 1", len(counter.cutoffs))
	}

	records := lines(t, buf)
	if len(records) != 1 {
		t.Fatalf("logged %d lines, want 1", len(records))
	}
	if got := records[0]["watchlist_rows_deleted"]; got != float64(42) {
		t.Errorf("watchlist_rows_deleted = %v, want the counted 42", got)
	}
	if got := records[0]["dry_run"]; got != true {
		t.Errorf("dry_run = %v, want true", got)
	}
}

// One line per pass, never one per row: a sweep that deleted five hundred rows must not put
// five hundred lines in front of whoever is reading the logs.
func TestASweepLogsOneSummaryLine(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)

	sweeper, buf := capturing(t, watchlistapi.SweeperOptions{
		Pruner:    &fakePruner{deleted: 500, swept: true},
		Retention: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	sweeper.Sweep(context.Background())

	records := lines(t, buf)
	if len(records) != 1 {
		t.Fatalf("logged %d lines, want exactly 1", len(records))
	}
	if got := records[0]["watchlist_rows_deleted"]; got != float64(500) {
		t.Errorf("watchlist_rows_deleted = %v, want 500", got)
	}
	if got := records[0]["retention_hours"]; got != float64(168) {
		t.Errorf("retention_hours = %v, want 168", got)
	}
	if _, ok := records[0]["cutoff"]; !ok {
		t.Error("the summary does not carry the cutoff it applied")
	}
}

// "Ran and found nothing" and "was never constructed" have to be distinguishable without
// turning on debug, because this sweep deletes rows a user added by hand.
func TestASweepThatDeletedNothingIsStillReported(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)

	sweeper, buf := capturing(t, watchlistapi.SweeperOptions{
		Pruner:    &fakePruner{deleted: 0, swept: true},
		Retention: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	sweeper.Sweep(context.Background())

	records := lines(t, buf)
	if len(records) != 1 {
		t.Fatalf("logged %d lines, want 1", len(records))
	}
	if got := records[0]["watchlist_rows_deleted"]; got != float64(0) {
		t.Errorf("watchlist_rows_deleted = %v, want 0", got)
	}
	if got := records[0]["swept"]; got != true {
		t.Errorf("swept = %v, want true: this instance did sweep, there was nothing to delete", got)
	}
}

// An instance locked out by another replica also deletes zero rows. Reporting that as a
// successful empty sweep would let a wedged deployment look healthy.
func TestBeingLockedOutIsNotReportedAsAnEmptySweep(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)

	sweeper, buf := capturing(t, watchlistapi.SweeperOptions{
		Pruner:    &fakePruner{deleted: 0, swept: false},
		Retention: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	sweeper.Sweep(context.Background())

	records := lines(t, buf)
	if len(records) != 1 {
		t.Fatalf("logged %d lines, want 1", len(records))
	}
	if got := records[0]["swept"]; got != false {
		t.Errorf("swept = %v, want false: another replica held the lock", got)
	}
}

// A failed sweep leaves rows in the table and nothing else: watchlists keep working, so the
// next tick simply tries again rather than the process treating it as fatal.
func TestAFailedSweepIsAWarningAndTheSweeperKeepsGoing(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)
	pruner := &fakePruner{err: errors.New("database is unreachable")}

	sweeper, buf := capturing(t, watchlistapi.SweeperOptions{
		Pruner:    pruner,
		Retention: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	sweeper.Sweep(context.Background())
	sweeper.Sweep(context.Background())

	if len(pruner.cutoffs) != 2 {
		t.Errorf("swept %d times, want 2", len(pruner.cutoffs))
	}
	records := lines(t, buf)
	if len(records) != 2 {
		t.Fatalf("logged %d lines, want 2", len(records))
	}
	for i, record := range records {
		if record["level"] != "WARN" {
			t.Errorf("line %d level = %v, want WARN", i, record["level"])
		}
		if record["effect"] == nil {
			t.Errorf("line %d does not say what the failure costs", i)
		}
	}
}

// A cancelled sweep is a shutdown, not a failure, and must not put a warning in the logs on
// the way out.
func TestACancelledSweepIsSilent(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)

	sweeper, buf := capturing(t, watchlistapi.SweeperOptions{
		Pruner:    &fakePruner{err: context.Canceled},
		Retention: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sweeper.Sweep(ctx)

	if got := lines(t, buf); len(got) != 0 {
		t.Errorf("logged %d lines during shutdown, want none: %v", len(got), got)
	}
}

func TestRunStopsWithTheContext(t *testing.T) {
	sweeper, err := watchlistapi.NewSweeper(watchlistapi.SweeperOptions{
		Pruner:    &fakePruner{},
		Retention: time.Hour,
		Interval:  time.Millisecond,
		Logger:    discardLogger(),
	})
	if err != nil {
		t.Fatalf("build sweeper: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	stopped := make(chan error, 1)
	go func() { stopped <- sweeper.Run(ctx) }()

	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return after its context was cancelled; the goroutine leaked")
	}
}
