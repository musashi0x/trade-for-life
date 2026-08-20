package crossover

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestEmitCycleSummary_WritesOneLine(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	EmitCycleSummary(logger, CycleSummary{
		Timeframe:        "4h",
		SymbolsScanned:   100,
		CrossesDetected:  3,
		CrossesConfirmed: 1,
	})
	line := buf.String()
	if line == "" {
		t.Fatal("expected log output")
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(line[:len(line)-1]), &rec); err != nil {
		t.Fatalf("parse log: %v", err)
	}
	if rec["msg"] != "telegram.cross.cycle" {
		t.Errorf("msg: got %v", rec["msg"])
	}
	if rec["timeframe"] != "4h" {
		t.Errorf("timeframe: got %v", rec["timeframe"])
	}
	// JSON numbers are float64 when decoded into map[string]any.
	if v, _ := rec["symbols_scanned"].(float64); v != 100 {
		t.Errorf("symbols_scanned: got %v", rec["symbols_scanned"])
	}
	if v, _ := rec["crosses_confirmed"].(float64); v != 1 {
		t.Errorf("crosses_confirmed: got %v", rec["crosses_confirmed"])
	}
}

func TestEmitStateTransition_DebugLevel(t *testing.T) {
	var buf bytes.Buffer
	// Default level Info: debug lines are filtered out.
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	EmitStateTransition(logger, "save", "BTCUSDT", "4h", &state{LastSign: 1})
	if buf.Len() != 0 {
		t.Errorf("expected no output at info level, got %q", buf.String())
	}

	// Debug level: the line lands.
	buf.Reset()
	logger = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	EmitStateTransition(logger, "save", "BTCUSDT", "4h", &state{LastSign: 1})
	if buf.Len() == 0 {
		t.Error("expected output at debug level")
	}
}

func TestPublish_WritesToChannel(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	sub := rdb.Subscribe(context.Background(), ChannelName)
	defer sub.Close()

	// Wait for the subscription to be active.
	if _, err := sub.Receive(context.Background()); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	ev := &Event{
		EventID:      "test",
		Symbol:       "BTCUSDT",
		Timeframe:    "4h",
		Direction:    "UP",
		ConfirmClose: 100,
	}
	if err := Publish(context.Background(), rdb, ev); err != nil {
		t.Fatalf("publish: %v", err)
	}

	got, err := sub.Receive(context.Background())
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	pm, ok := got.(*redis.Message)
	if !ok {
		t.Fatalf("expected *redis.Message, got %T", got)
	}
	var ev2 Event
	if err := json.Unmarshal([]byte(pm.Payload), &ev2); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if ev2.EventID != "test" || ev2.Symbol != "BTCUSDT" {
		t.Errorf("got %+v", ev2)
	}
}
