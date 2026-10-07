package signaldetect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

type fakeRecorder struct {
	mu      sync.Mutex
	records []store.SignalRecord
	// failKinds makes RecordSignal fail for these kinds while they are in it.
	failKinds map[string]bool
	attempts  int
}

func (f *fakeRecorder) RecordSignal(_ context.Context, r store.SignalRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts++
	if f.failKinds[r.Kind] {
		return errors.New("database unavailable")
	}
	f.records = append(f.records, r)
	return nil
}

func (f *fakeRecorder) stored() []store.SignalRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.SignalRecord(nil), f.records...)
}

var allKinds = []string{KindRVOLSpike, KindDonchianBreakout, KindSqueezeBreakout}

func newTestSink(rec Recorder, kinds ...string) (*Sink, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	return NewSink(SinkOptions{
		Kinds: kinds, Recorder: rec, Logger: logger,
		Now: func() time.Time { return time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC) },
	}), &buf
}

// firesTwoKinds is a series whose newest candle is both a volume spike and a Donchian
// breakout, so one evaluation exercises two detectors.
func firesTwoKinds() []indicators.Candle {
	return withLast(flat(40, 100, 1000), 100, 104, 100, 103, 4200)
}

func TestSink_RecordsEachDetectionOnce(t *testing.T) {
	rec := &fakeRecorder{}
	sink, _ := newTestSink(rec, allKinds...)
	series := firesTwoKinds()

	for range 5 {
		sink.Cross(context.Background(), "SOLUSDT", "1h", series)
	}

	got := rec.stored()
	if len(got) != 2 || rec.attempts != 2 {
		t.Fatalf("recorded %d rows in %d attempts for one candle repeated 5 times, want 2 and 2", len(got), rec.attempts)
	}
	if got[0].Kind != KindRVOLSpike || got[1].Kind != KindDonchianBreakout {
		t.Errorf("kinds = %s, %s, want RVOL_SPIKE then DONCHIAN_BREAKOUT", got[0].Kind, got[1].Kind)
	}
	r := got[0]
	last := series[len(series)-1]
	if r.EventID != EventID(KindRVOLSpike, "SOLUSDT", "1h", last.OpenTime) ||
		r.Symbol != "SOLUSDT" || r.Timeframe != "1h" || r.Direction != "UP" || r.Price != 103 ||
		!r.CandleOpenTime.Equal(time.UnixMilli(last.OpenTime)) ||
		!r.DetectedAt.Equal(time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)) ||
		r.EmaFast != nil || r.EmaSlow != nil || r.CrossOpenTime != nil || r.CatchUp {
		t.Errorf("record = %+v", r)
	}
}

func TestSink_OnlyRunsEnabledKinds(t *testing.T) {
	rec := &fakeRecorder{}
	sink, _ := newTestSink(rec, KindDonchianBreakout)
	sink.Cross(context.Background(), "SOLUSDT", "1h", firesTwoKinds())

	got := rec.stored()
	if len(got) != 1 || got[0].Kind != KindDonchianBreakout {
		t.Fatalf("recorded %+v, want only the Donchian signal", got)
	}
}

func TestSink_IgnoresTimeframesTheFeedDoesNotCover(t *testing.T) {
	rec := &fakeRecorder{}
	sink, _ := newTestSink(rec, allKinds...)
	sink.Cross(context.Background(), "SOLUSDT", "5m", firesTwoKinds())
	sink.Cross(context.Background(), "SOLUSDT", "15m", firesTwoKinds())

	if rec.attempts != 0 {
		t.Fatalf("recorded %d signals on 5m/15m, want none", rec.attempts)
	}
	if len(sink.Snapshot()) != 0 {
		t.Error("an uncovered timeframe produced a cycle summary")
	}
}

func TestSink_FailedRecordIsRetriedAndCounted(t *testing.T) {
	rec := &fakeRecorder{failKinds: map[string]bool{KindRVOLSpike: true}}
	sink, logs := newTestSink(rec, allKinds...)
	series := firesTwoKinds()

	sink.Cross(context.Background(), "SOLUSDT", "1h", series)

	// The failing kind did not stop the other one.
	if got := rec.stored(); len(got) != 1 || got[0].Kind != KindDonchianBreakout {
		t.Fatalf("recorded %+v, want the Donchian signal despite the RVOL failure", got)
	}
	if !bytes.Contains(logs.Bytes(), []byte("signaldetect.record.failed")) ||
		!bytes.Contains(logs.Bytes(), []byte(`"level":"WARN"`)) {
		t.Errorf("failure was not logged at warn: %s", logs)
	}
	first := sink.Snapshot()
	if len(first) != 1 || first[0].RecordFailures != 1 || first[0].Recorded != 1 {
		t.Fatalf("summary = %+v, want 1 failure and 1 recorded", first)
	}

	// The database comes back: the next evaluation of the same candle records the signal that
	// failed, and does not record the one that succeeded again.
	rec.failKinds = nil
	sink.Cross(context.Background(), "SOLUSDT", "1h", series)
	got := rec.stored()
	if len(got) != 2 || got[1].Kind != KindRVOLSpike {
		t.Fatalf("after recovery recorded %+v, want the RVOL signal added once", got)
	}
}

func TestSink_SetStaysBounded(t *testing.T) {
	rec := &fakeRecorder{}
	sink, _ := newTestSink(rec, KindDonchianBreakout)

	// A rising market where every candle breaks the 20-candle high: one signal per candle.
	series := flat(25, 100, 1000)
	for i := range 500 {
		p := 102 + float64(i)*2
		series = withLast(series, p-1, p+1, p-1, p, 1000)
		sink.Cross(context.Background(), "BTCUSDT", "1h", series)
	}

	if len(rec.stored()) != 500 {
		t.Fatalf("recorded %d signals, want one per breaking candle (500)", len(rec.stored()))
	}
	if n := sink.recordedCount(); n > 2 {
		t.Errorf("the recorded-id set holds %d ids after 500 candles, want at most the current and previous candle (2)", n)
	}
}

func TestSink_ReportsOneJSONLinePerTimeframe(t *testing.T) {
	rec := &fakeRecorder{}
	sink, _ := newTestSink(rec, allKinds...)
	sink.Cross(context.Background(), "SOLUSDT", "1h", firesTwoKinds())
	sink.Cross(context.Background(), "SOLUSDT", "4h", flat(40, 100, 1000))

	var buf bytes.Buffer
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewJSONHandler(&buf, nil)))
	sink.ReportCycle(ctx)

	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("got %d summary lines, want 2 (1h and 4h): %s", len(lines), buf.String())
	}
	var line map[string]any
	if err := json.Unmarshal(lines[0], &line); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"msg": "signals.detect.cycle", "timeframe": "1h", "evaluated": 1.0,
		"rvol_spike": 1.0, "donchian_breakout": 1.0, "squeeze_breakout": 0.0,
		"recorded": 2.0, "record_failures": 0.0,
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("%s = %#v (%T), want %#v: numeric fields must be JSON numbers", k, line[k], line[k], v)
		}
	}

	buf.Reset()
	sink.ReportCycle(ctx)
	if buf.Len() != 0 {
		t.Errorf("a second report with nothing new logged: %s", buf.String())
	}
}

func TestNewSink_UnknownKindPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("an unknown kind did not panic")
		}
	}()
	NewSink(SinkOptions{Kinds: []string{"MOON_SHOT"}, Recorder: &fakeRecorder{}})
}
