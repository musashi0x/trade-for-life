package papermatch

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
)

func TestRedisSubscriberDeliversPublishedMessages(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	sub, err := NewRedisSubscriber(client).Subscribe(t.Context())
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	order := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	if err := paperbus.Publish(t.Context(), client, paperbus.Message{Op: paperbus.OpAdd, Order: order}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case msg := <-sub.Messages():
		got, err := paperbus.Decode(msg.Payload)
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		if got.Op != paperbus.OpAdd || got.Order.OrderID != order.OrderID || !got.Order.Price.Equal(order.Price) {
			t.Fatalf("received %+v, want the published add for %s", got, order.OrderID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no message received")
	}
}

func TestRedisSubscriberFailsWhenRedisIsDown(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	mr.Close()

	if _, err := NewRedisSubscriber(client).Subscribe(t.Context()); err == nil {
		t.Fatal("Subscribe reported success against a stopped Redis")
	}
}
