package paperbus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// FuturesChannelName carries paper futures index changes from the API to the worker's futures
// matcher. It is lossy like ChannelName, and safe for the same reasons: the matcher reloads
// every open order and position from Postgres each minute, and every action it takes is
// re-checked by the store under the account locks.
const FuturesChannelName = "tfl.paper.futures.orders"

// FuturesOp says what changed.
type FuturesOp string

const (
	// FuturesOpAddOrder announces a newly resting futures order.
	FuturesOpAddOrder FuturesOp = "add_order"
	// FuturesOpRemoveOrder announces an order that is no longer open; Order.OrderID and
	// Order.Symbol are the meaningful fields.
	FuturesOpRemoveOrder FuturesOp = "remove_order"
	// FuturesOpPosition replaces the matcher's view of one position: a new or resized
	// position, or one whose margin changed. A zero Quantity removes it.
	FuturesOpPosition FuturesOp = "position"
)

// FuturesMessage is one change. Exactly one of Order and Position is set.
type FuturesMessage struct {
	Op       FuturesOp                 `json:"op"`
	Order    *store.FuturesOrderRef    `json:"order,omitempty"`
	Position *store.FuturesPositionRef `json:"position,omitempty"`
}

// PublishFutures sends one change. Like Publish, a failure must never fail the request that
// caused it; the matcher's reload catches up.
func PublishFutures(ctx context.Context, rdb *redis.Client, msg FuturesMessage) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode paper futures message: %w", err)
	}
	if err := rdb.Publish(ctx, FuturesChannelName, payload).Err(); err != nil {
		return fmt.Errorf("publish paper futures message: %w", err)
	}
	return nil
}

// DecodeFutures parses a message received on FuturesChannelName. An unknown op is an error the
// matcher counts and skips, so a newer API never stalls an older worker.
func DecodeFutures(payload string) (FuturesMessage, error) {
	var msg FuturesMessage
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		return FuturesMessage{}, fmt.Errorf("decode paper futures message: %w", err)
	}
	switch msg.Op {
	case FuturesOpAddOrder, FuturesOpRemoveOrder:
		if msg.Order == nil {
			return FuturesMessage{}, fmt.Errorf("decode paper futures message: %s without an order", msg.Op)
		}
	case FuturesOpPosition:
		if msg.Position == nil {
			return FuturesMessage{}, fmt.Errorf("decode paper futures message: position op without a position")
		}
	default:
		return FuturesMessage{}, fmt.Errorf("decode paper futures message: unknown op %q", msg.Op)
	}
	return msg, nil
}
