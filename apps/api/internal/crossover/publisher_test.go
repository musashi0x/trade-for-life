package crossover

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// newTestPublisher wires a Publisher to an in-process miniredis and captures its log output.
func newTestPublisher(t *testing.T) (*Publisher, *miniredis.Miniredis, *redis.Client, *bytes.Buffer) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	return NewPublisher(PublisherOptions{Redis: rdb, Logger: logger}), mr, rdb, &logs
}

// subscribe opens a subscription and waits for the server to confirm it, so a publish that
// follows cannot race ahead of the subscriber.
func subscribe(t *testing.T, rdb *redis.Client) *redis.PubSub {
	t.Helper()
	ctx := context.Background()
	sub := rdb.Subscribe(ctx, ChannelName)
	t.Cleanup(func() { _ = sub.Close() })
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatalf("subscribe to %s: %v", ChannelName, err)
	}
	return sub
}

// receiveWithin reads one message, or reports none arrived before the deadline.
func receiveWithin(t *testing.T, sub *redis.PubSub, d time.Duration) (*redis.Message, bool) {
	t.Helper()
	select {
	case msg := <-sub.Channel():
		return msg, true
	case <-time.After(d):
		return nil, false
	}
}

// TestPublisher_PublishesConfirmedCross is the end-to-end producer contract: a confirmed
// cross reaches the channel as JSON that round-trips back to the same event.
func TestPublisher_PublishesConfirmedCross(t *testing.T) {
	p, _, rdb, _ := newTestPublisher(t)
	sub := subscribe(t, rdb)

	candles := crossSeries()
	ctx := context.Background()

	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:31])
	if msg, ok := receiveWithin(t, sub, 100*time.Millisecond); ok {
		t.Fatalf("the cross candle must not publish: %s", msg.Payload)
	}

	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:32])
	msg, ok := receiveWithin(t, sub, 2*time.Second)
	if !ok {
		t.Fatal("no event reached the channel")
	}

	var got Event
	if err := json.Unmarshal([]byte(msg.Payload), &got); err != nil {
		t.Fatalf("payload is not an Event: %v", err)
	}
	if got.Symbol != "BTCUSDT" {
		t.Errorf("symbol = %q, want BTCUSDT", got.Symbol)
	}
	if got.Timeframe != "4h" {
		t.Errorf("timeframe = %q, want 4h", got.Timeframe)
	}
	if got.Direction != string(DirUp) {
		t.Errorf("direction = %q, want UP", got.Direction)
	}
	if got.ConfirmClose != candles[31].Close {
		t.Errorf("confirm close = %v, want %v", got.ConfirmClose, candles[31].Close)
	}
	if got.EventID != EventID("BTCUSDT", "4h", candles[31].OpenTime) {
		t.Errorf("event id = %q, does not match the confirm candle", got.EventID)
	}
}

// TestPublisher_CatchUpPublishesHistoricalConfirm: the worker's first look
// at a series that already contains a confirmed cross (producer was off)
// must still reach the channel.
func TestPublisher_CatchUpPublishesHistoricalConfirm(t *testing.T) {
	p, _, rdb, _ := newTestPublisher(t)
	sub := subscribe(t, rdb)

	candles := appendCloses(crossSeries(), []float64{130, 131, 132})
	p.Cross(context.Background(), "COMPUSDT", indicators.TF1h, candles)

	msg, ok := receiveWithin(t, sub, 2*time.Second)
	if !ok {
		t.Fatal("catch-up confirm did not reach the channel")
	}
	var got Event
	if err := json.Unmarshal([]byte(msg.Payload), &got); err != nil {
		t.Fatalf("payload is not an Event: %v", err)
	}
	if got.Symbol != "COMPUSDT" || got.ConfirmClose != 120 {
		t.Fatalf("unexpected catch-up event: %+v", got)
	}
	if msg, ok := receiveWithin(t, sub, 200*time.Millisecond); ok {
		t.Fatalf("catch-up published extra events: %s", msg.Payload)
	}
}

// TestPublisher_RepeatedEvaluationPublishesOnce joins the detector's idempotency guard to the
// publish path. The scan loop hands the same closed candle over on every sweep and every
// candle close, and each repeat must be silent.
func TestPublisher_RepeatedEvaluationPublishesOnce(t *testing.T) {
	p, _, rdb, _ := newTestPublisher(t)
	sub := subscribe(t, rdb)

	candles := crossSeries()
	ctx := context.Background()

	p.Cross(ctx, "ETHUSDT", indicators.TF1h, candles[:31])
	for i := 0; i < 4; i++ {
		p.Cross(ctx, "ETHUSDT", indicators.TF1h, candles[:32])
	}

	if _, ok := receiveWithin(t, sub, 2*time.Second); !ok {
		t.Fatal("the first confirmation did not publish")
	}
	if msg, ok := receiveWithin(t, sub, 200*time.Millisecond); ok {
		t.Fatalf("re-evaluating the same candle published again: %s", msg.Payload)
	}

	summaries := p.Snapshot()
	if len(summaries) != 1 {
		t.Fatalf("snapshot returned %d summaries, want 1", len(summaries))
	}
	if summaries[0].CrossesConfirmed != 1 {
		t.Errorf("crosses_confirmed = %d, want 1", summaries[0].CrossesConfirmed)
	}
	if summaries[0].SymbolsScanned != 5 {
		t.Errorf("symbols_scanned = %d, want 5", summaries[0].SymbolsScanned)
	}
	if summaries[0].PublishFailures != 0 {
		t.Errorf("publish_failures = %d, want 0", summaries[0].PublishFailures)
	}
}

// TestPublisher_RedisFailureIsCountedNotFatal covers the sink contract: the producer swallows
// its own faults, counts them for the cycle summary, and returns normally so the scan cycle
// that called it carries on.
func TestPublisher_RedisFailureIsCountedNotFatal(t *testing.T) {
	p, mr, _, logs := newTestPublisher(t)
	mr.SetError("redis is down")

	p.Cross(context.Background(), "SOLUSDT", indicators.TF1d, crossSeries()[:31])

	summaries := p.Snapshot()
	if len(summaries) != 1 {
		t.Fatalf("snapshot returned %d summaries, want 1", len(summaries))
	}
	if summaries[0].PublishFailures != 1 {
		t.Errorf("publish_failures = %d, want 1", summaries[0].PublishFailures)
	}
	if summaries[0].CrossesConfirmed != 0 {
		t.Errorf("crosses_confirmed = %d, want 0", summaries[0].CrossesConfirmed)
	}
	if !bytes.Contains(logs.Bytes(), []byte("crossover.detector.failed")) {
		t.Error("the failure was counted but never logged")
	}
}

// TestPublisher_CancelledContextIsNotAFault keeps shutdown quiet: a cancelled worker must not
// spray warnings across every symbol still in flight.
func TestPublisher_CancelledContextIsNotAFault(t *testing.T) {
	p, _, _, logs := newTestPublisher(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p.Cross(ctx, "SOLUSDT", indicators.TF1d, crossSeries()[:31])

	if bytes.Contains(logs.Bytes(), []byte(`"level":"WARN"`)) {
		t.Errorf("shutdown produced a warning: %s", logs.String())
	}
	summaries := p.Snapshot()
	if len(summaries) != 1 {
		t.Fatalf("snapshot returned %d summaries, want 1", len(summaries))
	}
	if summaries[0].PublishFailures != 0 {
		t.Errorf("publish_failures = %d, want 0 on cancellation", summaries[0].PublishFailures)
	}
}

// TestPublisher_SnapshotResets keeps successive cycle summaries from double-counting.
func TestPublisher_SnapshotResets(t *testing.T) {
	p, _, _, _ := newTestPublisher(t)

	p.Cross(context.Background(), "BTCUSDT", indicators.TF4h, crossSeries()[:31])
	if got := p.Snapshot(); len(got) != 1 || got[0].SymbolsScanned != 1 {
		t.Fatalf("first snapshot = %+v", got)
	}
	if got := p.Snapshot(); len(got) != 0 {
		t.Fatalf("second snapshot should be empty, got %+v", got)
	}
}

// TestPublisher_CountsDetections proves the detected-but-not-yet-confirmed number reaches the
// summary. It is the signal that says the rule is alive when confirmations are still zero.
func TestPublisher_CountsDetections(t *testing.T) {
	p, _, _, _ := newTestPublisher(t)

	p.Cross(context.Background(), "BTCUSDT", indicators.TF4h, crossSeries()[:31])

	summaries := p.Snapshot()
	if len(summaries) != 1 {
		t.Fatalf("snapshot returned %d summaries, want 1", len(summaries))
	}
	if summaries[0].CrossesDetected != 1 {
		t.Errorf("crosses_detected = %d, want 1", summaries[0].CrossesDetected)
	}
	if summaries[0].CrossesConfirmed != 0 {
		t.Errorf("crosses_confirmed = %d, want 0", summaries[0].CrossesConfirmed)
	}
}

// TestPublisher_ReportCycleEmitsNumericSummary pins the log contract a metrics scraper reads:
// one line per timeframe touched, with the counts as JSON numbers rather than strings, and
// carrying the cycle-scoped logger's fields so the counts trace back to the sweep.
func TestPublisher_ReportCycleEmitsNumericSummary(t *testing.T) {
	p, _, _, _ := newTestPublisher(t)

	var logs bytes.Buffer
	cycleLogger := logging.New(logging.Options{
		Service: "worker", Level: slog.LevelDebug, Writer: &logs,
	}).With(slog.String("cycle_id", "cycle-1"))
	ctx := logging.WithLogger(context.Background(), cycleLogger)

	candles := crossSeries()
	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:31])
	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:32])
	p.ReportCycle(ctx)

	var summary map[string]any
	decoder := json.NewDecoder(bytes.NewReader(logs.Bytes()))
	for decoder.More() {
		var line map[string]any
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode log line: %v", err)
		}
		if line["msg"] == "telegram.cross.cycle" {
			if summary != nil {
				t.Fatal("more than one cycle summary for one timeframe")
			}
			summary = line
		}
	}
	if summary == nil {
		t.Fatalf("no cycle summary was emitted: %s", logs.String())
	}

	if summary["cycle_id"] != "cycle-1" {
		t.Errorf("summary is not scoped to the cycle: %v", summary["cycle_id"])
	}
	if summary["timeframe"] != "4h" {
		t.Errorf("timeframe = %v, want 4h", summary["timeframe"])
	}
	for _, key := range []string{
		"symbols_scanned", "crosses_detected", "crosses_confirmed", "publish_failures",
	} {
		if _, ok := summary[key].(float64); !ok {
			t.Errorf("%s = %#v, want a JSON number", key, summary[key])
		}
	}
	if summary["symbols_scanned"] != float64(2) {
		t.Errorf("symbols_scanned = %v, want 2", summary["symbols_scanned"])
	}
	if summary["crosses_detected"] != float64(1) {
		t.Errorf("crosses_detected = %v, want 1", summary["crosses_detected"])
	}
	if summary["crosses_confirmed"] != float64(1) {
		t.Errorf("crosses_confirmed = %v, want 1", summary["crosses_confirmed"])
	}
}

// fakeRecorder captures recorded events and can be told to fail.
type fakeRecorder struct {
	err    error
	events []*Event
}

func (r *fakeRecorder) Record(_ context.Context, event *Event) error {
	r.events = append(r.events, event)
	return r.err
}

// TestPublisher_RecordsConfirmedCross: with a Recorder configured, the confirmed event is
// recorded once and is the same event the channel carries, and re-evaluating the same
// series records nothing more.
func TestPublisher_RecordsConfirmedCross(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rec := &fakeRecorder{}
	p := NewPublisher(PublisherOptions{Redis: rdb, Recorder: rec})
	sub := subscribe(t, rdb)

	candles := crossSeries()
	ctx := context.Background()
	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:31])
	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:32])
	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:32])

	msg, ok := receiveWithin(t, sub, 2*time.Second)
	if !ok {
		t.Fatal("no event reached the channel")
	}
	var published Event
	if err := json.Unmarshal([]byte(msg.Payload), &published); err != nil {
		t.Fatalf("payload is not an Event: %v", err)
	}

	if len(rec.events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(rec.events))
	}
	if rec.events[0].EventID != published.EventID {
		t.Errorf("recorded event id %q, published %q", rec.events[0].EventID, published.EventID)
	}
	if got := p.Snapshot()[0].RecordFailures; got != 0 {
		t.Errorf("record_failures = %d, want 0", got)
	}
}

// TestPublisher_RecordFailureStillPublishes: the feed's database being down must not cost a
// Telegram alert.
func TestPublisher_RecordFailureStillPublishes(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	rec := &fakeRecorder{err: errors.New("database is down")}
	p := NewPublisher(PublisherOptions{Redis: rdb, Recorder: rec, Logger: logger})
	sub := subscribe(t, rdb)

	candles := crossSeries()
	ctx := context.Background()
	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:31])
	p.Cross(ctx, "BTCUSDT", indicators.TF4h, candles[:32])

	if _, ok := receiveWithin(t, sub, 2*time.Second); !ok {
		t.Fatal("a record failure stopped the publish")
	}
	summary := p.Snapshot()[0]
	if summary.RecordFailures != 1 {
		t.Errorf("record_failures = %d, want 1", summary.RecordFailures)
	}
	if summary.PublishFailures != 0 {
		t.Errorf("publish_failures = %d, want 0", summary.PublishFailures)
	}
	if !bytes.Contains(logs.Bytes(), []byte("crossover.record.failed")) {
		t.Error("the record failure was counted but never logged")
	}
}

// TestPublisher_PublishFailureStillRecords: Redis being down at publish time must not keep
// the cross out of the feed. publishOne is driven directly so the detector, which also needs
// Redis, is not in the way.
func TestPublisher_PublishFailureStillRecords(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rec := &fakeRecorder{}
	p := NewPublisher(PublisherOptions{Redis: rdb, Recorder: rec,
		Logger: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))})
	mr.SetError("redis is down")

	event := &Event{EventID: "abc", Symbol: "ETHUSDT", Timeframe: "1h", Direction: string(DirDown)}
	p.publishOne(context.Background(), "ETHUSDT", "1h", event)

	if len(rec.events) != 1 || rec.events[0] != event {
		t.Fatalf("recorded %v, want the one event", rec.events)
	}
	summary := p.Snapshot()[0]
	if summary.PublishFailures != 1 {
		t.Errorf("publish_failures = %d, want 1", summary.PublishFailures)
	}
	if summary.RecordFailures != 0 {
		t.Errorf("record_failures = %d, want 0", summary.RecordFailures)
	}
}

// TestPublisher_ShortTimeframeRecordsWithoutAlert: a 5m confirm is recorded for the signal
// bot and the feed but never reaches the Telegram channel.
func TestPublisher_ShortTimeframeRecordsWithoutAlert(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rec := &fakeRecorder{}
	p := NewPublisher(PublisherOptions{Redis: rdb, Recorder: rec})
	sub := subscribe(t, rdb)

	candles := crossSeries()
	ctx := context.Background()
	p.Cross(ctx, "BTCUSDT", indicators.TF5m, candles[:31])
	p.Cross(ctx, "BTCUSDT", indicators.TF5m, candles[:32])

	if len(rec.events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(rec.events))
	}
	if ev := rec.events[0]; ev.BBMiddle == nil || ev.VolumeRatio == nil {
		t.Errorf("entry context missing: bbMiddle %v, volumeRatio %v", ev.BBMiddle, ev.VolumeRatio)
	}
	if msg, ok := receiveWithin(t, sub, 300*time.Millisecond); ok {
		t.Fatalf("a 5m confirm reached the channel: %s", msg.Payload)
	}
}
