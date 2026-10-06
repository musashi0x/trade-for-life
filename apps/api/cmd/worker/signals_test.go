package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakePruner records the cutoff of every sweep.
type fakePruner struct {
	mu      sync.Mutex
	cutoffs []time.Time
	err     error
}

func (p *fakePruner) PruneSignals(_ context.Context, cutoff time.Time) (int, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutoffs = append(p.cutoffs, cutoff)
	if p.err != nil {
		return 0, false, p.err
	}
	return 3, true, nil
}

func (p *fakePruner) calls() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]time.Time(nil), p.cutoffs...)
}

func TestRunSignalRetention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const retention = 30 * 24 * time.Hour
		pruner := &fakePruner{}
		var logs bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logs, nil))
		ctx, cancel := context.WithCancel(t.Context())

		done := make(chan struct{})
		start := time.Now()
		go func() {
			defer close(done)
			runSignalRetention(ctx, pruner, retention, time.Hour, logger)
		}()

		synctest.Wait()
		if got := len(pruner.calls()); got != 1 {
			t.Fatalf("sweeps at start = %d, want 1", got)
		}

		time.Sleep(time.Hour)
		synctest.Wait()
		calls := pruner.calls()
		if len(calls) != 2 {
			t.Fatalf("sweeps after one interval = %d, want 2", len(calls))
		}
		if want := start.Add(time.Hour - retention); !calls[1].Equal(want) {
			t.Errorf("second cutoff = %v, want %v", calls[1], want)
		}

		cancel()
		<-done

		if !strings.Contains(logs.String(), `"msg":"signals.retention"`) ||
			!strings.Contains(logs.String(), `"deleted":3`) {
			t.Errorf("summary line missing or deleted not a number: %s", logs.String())
		}
	})
}

func TestSweepSignals(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		cancel   bool
		wantMsg  string
		wantNone bool
	}{
		{name: "success logs a summary", wantMsg: `"msg":"signals.retention"`},
		{name: "failure is a warning", err: errors.New("db down"), wantMsg: `"msg":"signals.retention.failed"`},
		{name: "failure during shutdown is quiet", err: context.Canceled, cancel: true, wantNone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				cancel()
			}

			sweepSignals(ctx, &fakePruner{err: tt.err}, time.Now(), logger)

			if tt.wantNone {
				if logs.Len() != 0 {
					t.Errorf("logged during shutdown: %s", logs.String())
				}
				return
			}
			if !strings.Contains(logs.String(), tt.wantMsg) {
				t.Errorf("log = %s, want %s", logs.String(), tt.wantMsg)
			}
		})
	}
}
