// Package papermatch is the worker side of paper trading: it fills resting limit orders and
// triggers stop orders against the live price feed, cancels orders on symbols that leave the
// universe, and runs the hourly equity snapshot and daily prune.
//
// Market orders never reach this package. The API fills them synchronously against the
// shared price hash; only orders that rest on the book wait for a later price, and only the
// worker sees every price as it arrives.
//
// The matcher's hot path is the price feed's read goroutine, which must never wait on
// Postgres. So matching is split in two: OnSamples evaluates each sample against an
// in-memory index and hands triggered orders to a bounded queue, and one consumer goroutine
// does the database work. The store re-checks every fill under the account lock, so the
// index is allowed to be stale — a stale entry costs one no-op transaction, never a wrong
// fill.
package papermatch

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// CancelReasonSymbolUnavailable is recorded on orders cancelled because their symbol left
// the universe. It matches the API's PAPER_SYMBOL_UNAVAILABLE error, so the user sees one
// name for one cause.
const CancelReasonSymbolUnavailable = "SYMBOL_UNAVAILABLE"

// OrderStore is the part of store.PaperStore the matcher uses, so tests can supply a fake.
type OrderStore interface {
	ListOpenOrders(ctx context.Context) ([]store.OpenOrderRef, error)
	ListOpenOrdersForSymbols(ctx context.Context, symbols []string) ([]store.OpenOrderRef, error)
	FillOrder(
		ctx context.Context, orderID uuid.UUID, sample papertrade.PriceSample, fees papertrade.FeeSchedule,
	) (store.FillResult, error)
	TriggerOrder(
		ctx context.Context,
		orderID uuid.UUID,
		sample papertrade.PriceSample,
		tracked *papertrade.TrailingState,
		fees papertrade.FeeSchedule,
	) (store.TriggerResult, error)
	CheckpointTrailing(ctx context.Context, orderID uuid.UUID, st papertrade.TrailingState) (bool, error)
	CancelOrderSystem(ctx context.Context, orderID uuid.UUID, reason string) (store.PaperOrder, bool, error)
}

// JobStore is the part of store.PaperStore the equity and prune jobs use.
type JobStore interface {
	ActiveAccountBalances(
		ctx context.Context, since time.Time, afterID uuid.UUID, limit int,
	) ([]store.AccountBalances, error)
	InsertEquitySnapshot(
		ctx context.Context, accountID uuid.UUID, epoch int32, takenAt time.Time, equity, netDeposits, netTransfers decimal.Decimal,
	) error
	Prune(ctx context.Context, olderThan time.Time) (int64, error)
}

// PriceReader is the part of prices.Store the equity job uses.
type PriceReader interface {
	GetMany(ctx context.Context, symbols []string) (map[string]prices.Sample, error)
}

// Subscriber opens a subscription to paperbus.ChannelName. A returned Subscription is
// confirmed live: messages published after Subscribe returns are delivered.
type Subscriber interface {
	Subscribe(ctx context.Context) (Subscription, error)
}

// Subscription is one open subscription. Messages is closed only by Close, or when the
// subscription fails in a way it cannot recover from on its own.
type Subscription interface {
	Messages() <-chan *redis.Message
	Close() error
}

// Clock is the time source for the jobs. Tests supply one they can step by hand.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// RedisSubscriber subscribes to the paper order channel on a Redis client.
type RedisSubscriber struct {
	client *redis.Client
}

// NewRedisSubscriber builds the subscriber.
func NewRedisSubscriber(client *redis.Client) *RedisSubscriber {
	return &RedisSubscriber{client: client}
}

// Subscribe opens the subscription and waits for Redis to confirm it.
//
// go-redis's Subscribe never fails by itself: it connects lazily, so an unreachable Redis
// would look like a quiet channel. Receiving the confirmation turns that into an error the
// caller can back off on. After this, go-redis reconnects and resubscribes on its own; what
// it cannot do is replay messages published during the gap, which is what the matcher's
// periodic reload is for.
func (s *RedisSubscriber) Subscribe(ctx context.Context) (Subscription, error) {
	ps := s.client.Subscribe(ctx, paperbus.ChannelName)
	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		return nil, err
	}
	return &redisSubscription{ps: ps, ch: ps.Channel()}, nil
}

type redisSubscription struct {
	ps *redis.PubSub
	ch <-chan *redis.Message
}

func (s *redisSubscription) Messages() <-chan *redis.Message { return s.ch }
func (s *redisSubscription) Close() error                    { return s.ps.Close() }
