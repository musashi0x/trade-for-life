// Package paperbus carries open-order changes from the API to the worker's limit-order
// matcher over Redis pub/sub.
//
// The API places and cancels orders; the worker matches them against live prices. The
// matcher keeps open orders in memory so a price sample never costs a database read, and this
// channel is how that index learns about a change within milliseconds instead of at its next
// full reload. Pub/sub is lossy by design: a message published while the worker is down or
// reconnecting is gone. That is acceptable only because the matcher also reloads every open
// order from Postgres on a fixed interval and the store's fill is conditional on the order
// still being open, so a lost message delays a fill or leaves a stale entry for one reload,
// and never fills an order twice or fills a cancelled one.
package paperbus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// ChannelName is the Redis pub/sub channel for open-order changes.
const ChannelName = "tfl.paper.orders"

// Op says what happened to an order.
type Op string

const (
	// OpAdd announces a newly open order: a resting LIMIT or LIMIT_MAKER, or a stop order
	// waiting for its trigger. Order carries everything the matcher needs, so adding it to the
	// index costs no database read.
	OpAdd Op = "add"
	// OpRemove announces that an order is no longer open (cancelled by the user). Only
	// OrderID and Symbol are meaningful.
	OpRemove Op = "remove"
)

// Message is one open-order change. The JSON shape is private to this API/worker pair and
// versioned only by deploying both together.
type Message struct {
	Op    Op                 `json:"op"`
	Order store.OpenOrderRef `json:"order"`
}

// Publish sends one change. A publish failure is returned so the caller can log it, but it
// must never fail the request that caused it: the order is already committed, and the
// matcher's periodic reload will pick it up.
func Publish(ctx context.Context, rdb *redis.Client, msg Message) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode paper order message: %w", err)
	}
	if err := rdb.Publish(ctx, ChannelName, payload).Err(); err != nil {
		return fmt.Errorf("publish paper order message: %w", err)
	}
	return nil
}

// Decode parses a message received on ChannelName.
func Decode(payload string) (Message, error) {
	var msg Message
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		return Message{}, fmt.Errorf("decode paper order message: %w", err)
	}
	if msg.Op != OpAdd && msg.Op != OpRemove {
		return Message{}, fmt.Errorf("decode paper order message: unknown op %q", msg.Op)
	}
	return msg, nil
}
