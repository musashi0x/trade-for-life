package paperfuturesmatch

import (
	"context"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
)

// RedisSubscriber subscribes to the futures order channel on a Redis client.
type RedisSubscriber struct {
	client *redis.Client
}

// NewRedisSubscriber builds the subscriber.
func NewRedisSubscriber(client *redis.Client) *RedisSubscriber {
	return &RedisSubscriber{client: client}
}

// Subscribe opens the subscription and waits for Redis to confirm it, so an unreachable Redis
// is an error to back off on rather than a channel that is quiet forever (see papermatch).
func (s *RedisSubscriber) Subscribe(ctx context.Context) (Subscription, error) {
	ps := s.client.Subscribe(ctx, paperbus.FuturesChannelName)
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
