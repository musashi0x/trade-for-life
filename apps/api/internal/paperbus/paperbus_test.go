package paperbus_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

func TestPublishRoundTrip(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sub := rdb.Subscribe(ctx, paperbus.ChannelName)
	t.Cleanup(func() { _ = sub.Close() })
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	want := paperbus.Message{Op: paperbus.OpAdd, Order: store.OpenOrderRef{
		OrderID:           uuid.New(),
		AccountID:         uuid.New(),
		Symbol:            "BTCUSDT",
		Side:              papertrade.SideBuy,
		Price:             decimal.RequireFromString("50000.01"),
		Quantity:          decimal.RequireFromString("0.00120000"),
		AcceptedPriceTime: 1_700_000_000_123,
	}}
	if err := paperbus.Publish(ctx, rdb, want); err != nil {
		t.Fatalf("Publish() = %v", err)
	}

	raw, err := sub.ReceiveMessage(ctx)
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	got, err := paperbus.Decode(raw.Payload)
	if err != nil {
		t.Fatalf("Decode() = %v", err)
	}
	if got.Op != want.Op || got.Order.OrderID != want.Order.OrderID ||
		got.Order.AccountID != want.Order.AccountID || got.Order.Symbol != want.Order.Symbol ||
		got.Order.Side != want.Order.Side || !got.Order.Price.Equal(want.Order.Price) ||
		!got.Order.Quantity.Equal(want.Order.Quantity) ||
		got.Order.AcceptedPriceTime != want.Order.AcceptedPriceTime {
		t.Errorf("round trip = %+v, want %+v", got, want)
	}
}

func TestDecodeRejectsUnknownOp(t *testing.T) {
	tests := []struct {
		name    string
		payload string
	}{
		{name: "unknown op", payload: `{"op":"replace","order":{}}`},
		{name: "missing op", payload: `{"order":{}}`},
		{name: "not json", payload: `add BTCUSDT`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := paperbus.Decode(tt.payload); err == nil {
				t.Errorf("Decode(%q) = nil error, want a rejection", tt.payload)
			}
		})
	}
}
