package alertapi_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/alertapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

type fakePruner struct {
	cutoffs []time.Time
	err     error
}

func (p *fakePruner) PruneAlerts(_ context.Context, cutoff time.Time) (int, error) {
	p.cutoffs = append(p.cutoffs, cutoff)
	if p.err != nil {
		return 0, p.err
	}
	return 3, nil
}

func testSweeper(t *testing.T, pruner alertapi.Pruner, retention time.Duration, now time.Time) *alertapi.Sweeper {
	t.Helper()
	sweeper, err := alertapi.NewSweeper(alertapi.SweeperOptions{
		Pruner:    pruner,
		Retention: retention,
		Logger:    logging.New(logging.Options{Service: "test", Level: slog.LevelError, Writer: io.Discard}),
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("build sweeper: %v", err)
	}
	return sweeper
}

func TestTheSweepCutoffIsOneRetentionWindowBack(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)
	pruner := &fakePruner{}

	testSweeper(t, pruner, 30*24*time.Hour, now).Sweep(context.Background())

	if len(pruner.cutoffs) != 1 {
		t.Fatalf("swept %d times, want 1", len(pruner.cutoffs))
	}
	want := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if !pruner.cutoffs[0].Equal(want) {
		t.Errorf("cutoff = %s, want %s", pruner.cutoffs[0], want)
	}
}

// A retention window of zero would delete everything raised before this instant, which is
// the entire table. It has to be refused at construction rather than defaulted, because a
// default would hide the misconfiguration behind working behaviour.
func TestASweeperWithoutARetentionWindowIsRefused(t *testing.T) {
	for _, retention := range []time.Duration{0, -time.Hour} {
		_, err := alertapi.NewSweeper(alertapi.SweeperOptions{
			Pruner:    &fakePruner{},
			Retention: retention,
		})
		if !errors.Is(err, alertapi.ErrNoRetentionWindow) {
			t.Errorf("retention %s: err = %v, want ErrNoRetentionWindow", retention, err)
		}
	}
}

// A failed sweep leaves rows in the table and nothing else: the endpoints keep serving, so
// the next tick simply tries again rather than the process treating it as fatal.
func TestAFailedSweepDoesNotStopTheSweeper(t *testing.T) {
	now := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)
	pruner := &fakePruner{err: errors.New("database is unreachable")}

	sweeper := testSweeper(t, pruner, 30*24*time.Hour, now)
	sweeper.Sweep(context.Background())
	sweeper.Sweep(context.Background())

	if len(pruner.cutoffs) != 2 {
		t.Errorf("swept %d times, want 2", len(pruner.cutoffs))
	}
}

func TestRunStopsWithTheContext(t *testing.T) {
	sweeper, err := alertapi.NewSweeper(alertapi.SweeperOptions{
		Pruner:    &fakePruner{},
		Retention: time.Hour,
		Interval:  time.Millisecond,
		Logger:    logging.New(logging.Options{Service: "test", Level: slog.LevelError, Writer: io.Discard}),
	})
	if err != nil {
		t.Fatalf("build sweeper: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := sweeper.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Run returned %v, want context.Canceled", err)
	}
}
