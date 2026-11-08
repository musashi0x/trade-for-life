// Package telegram - dispatcher.go
//
// The Dispatcher subscribes to the CROSSOVER_CONFIRMED event stream and
// turns each event into one Telegram message per affected user. It owns:
//
//   - the per-user SETNX idempotency check (tfl:tg:sent:<u>:<eid>),
//   - the global + per-chat token-bucket rate limit,
//   - the join between the event and the user's link/opt-out/direction
//     state, and
//   - the message format and Telegram send.
//
// The dispatcher is the only process that calls the Telegram Bot API for
// outbound messages. A failure here does not affect the scan cycle or
// the in-app feed.
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
)

// DispatcherStore is the slice of store.TelegramStore the dispatcher
// needs. The interface exists so the test can swap a fake.
type DispatcherStore interface {
	ListDeliveryTargets(ctx context.Context, symbol, direction string) ([]DeliveryTargetRow, error)
	// RevokeLinkForChat revokes the user's link only while it still
	// points at chatID, so a re-link to another chat is left alone.
	RevokeLinkForChat(ctx context.Context, userID string, chatID int64) error
	// LinkedChat is the user's chat while their link is active; ok is false when they never
	// linked or revoked.
	LinkedChat(ctx context.Context, userID string) (chatID int64, ok bool, err error)
}

// DeliveryTargetRow is one row the dispatcher turns into a Telegram send.
// Mirrors store.DeliveryTarget without importing the store package
// (which would create a cycle through the rate-limiter tests).
type DeliveryTargetRow struct {
	UserID string
	ChatID int64
	Kind   string
}

// PriceSource is the slice of store.MarketStore the dispatcher needs.
type PriceSource interface {
	PriceChangePercent24h(ctx context.Context, symbol string) (float64, error)
}

// Dispatcher consumes CROSSOVER_CONFIRMED events and sends Telegram
// messages.
type Dispatcher struct {
	rdb        *redis.Client
	store      DispatcherStore
	prices     PriceSource
	client     *Client
	now        func() time.Time
	logger     *slog.Logger
	globalRate int // tokens per second; see rateBucket

	// mu guards the two rate buckets. They are process-local; a second
	// dispatcher process would not see them, which is why the global
	// bucket is sized for "well under Telegram's 30/s limit" — one extra
	// process can be added without a coordinated cluster counter.
	mu             sync.Mutex
	globalBucket   float64
	globalLastFill time.Time
	chatBuckets    map[int64]float64
	chatLastFills  map[int64]time.Time
}

// DispatcherOptions configures a Dispatcher.
type DispatcherOptions struct {
	Redis            *redis.Client
	Store            DispatcherStore
	Prices           PriceSource
	Client           *Client
	Now              func() time.Time
	Logger           *slog.Logger
	GlobalRatePerSec int
}

// NewDispatcher builds a Dispatcher. The rate limiter uses a token
// bucket with refill at GlobalRatePerSec tokens/s, capped at 2x the
// rate so a quiet period does not let one giant burst through.
func NewDispatcher(opts DispatcherOptions) *Dispatcher {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	rate := opts.GlobalRatePerSec
	if rate <= 0 {
		rate = 25
	}
	return &Dispatcher{
		rdb:            opts.Redis,
		store:          opts.Store,
		prices:         opts.Prices,
		client:         opts.Client,
		now:            now,
		logger:         logger,
		globalRate:     rate,
		globalBucket:   float64(rate),
		globalLastFill: now(),
		chatBuckets:    map[int64]float64{},
		chatLastFills:  map[int64]time.Time{},
	}
}

// DispatchOutcome is the structured result of one event-to-message
// delivery. It is logged once per event with the count of each outcome.
type DispatchOutcome struct {
	Sent             int
	SkippedOptOut    int
	SkippedDirection int
	SkippedDedup     int
	SkippedRevoked   int
	Failed           int
	// Revoked counts links the dispatcher revoked because Telegram
	// reported the chat unreachable. Each one is also counted in Failed.
	Revoked int
}

// Run subscribes to the CROSSOVER_CONFIRMED channel and blocks until
// ctx is cancelled. The function is the entry point for the long-
// running dispatcher binary.
func (d *Dispatcher) Run(ctx context.Context) error {
	sub := d.rdb.Subscribe(ctx, crossover.ChannelName, BotChannelName)
	defer func() { _ = sub.Close() }()

	ch := sub.Channel()
	d.logger.Info("telegram.dispatcher.started", "channels", []string{crossover.ChannelName, BotChannelName})

	for {
		select {
		case <-ctx.Done():
			d.logger.Info("telegram.dispatcher.stopped")
			return ctx.Err()
		case msg, ok := <-ch:
			if !ok {
				return errors.New("redis pubsub channel closed")
			}
			if msg.Channel == BotChannelName {
				d.handleBotMessage(ctx, []byte(msg.Payload))
				continue
			}
			ev, err := decodeEvent([]byte(msg.Payload))
			if err != nil {
				d.logger.Warn("telegram.dispatcher.bad_event", "error", err.Error())
				continue
			}
			outcome := d.handleEvent(ctx, ev)
			d.logger.Info("telegram.dispatch.cycle",
				"event_id", ev.EventID,
				"symbol", ev.Symbol,
				"timeframe", ev.Timeframe,
				"sent", outcome.Sent,
				"skipped_opt_out", outcome.SkippedOptOut,
				"skipped_direction", outcome.SkippedDirection,
				"skipped_dedup", outcome.SkippedDedup,
				"skipped_revoked", outcome.SkippedRevoked,
				"failed", outcome.Failed,
				"revoked", outcome.Revoked,
			)
		}
	}
}

// decodeEvent parses the CROSSOVER_CONFIRMED payload from the Redis
// pub/sub channel. A malformed event is logged and dropped — never
// published downstream — so a buggy detector cannot poison the
// dispatcher's per-user dedupe state.
func decodeEvent(raw []byte) (*crossover.Event, error) {
	var ev crossover.Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, fmt.Errorf("decode event: %w", err)
	}
	if ev.EventID == "" || ev.Symbol == "" || ev.Timeframe == "" {
		return nil, errors.New("event missing required fields")
	}
	return &ev, nil
}

// handleEvent is the per-event delivery loop. It joins the event with
// the delivery targets and walks them under the rate limiter.
func (d *Dispatcher) handleEvent(ctx context.Context, ev *crossover.Event) DispatchOutcome {
	var out DispatchOutcome
	targets, err := d.store.ListDeliveryTargets(ctx, ev.Symbol, ev.Direction)
	if err != nil {
		d.logger.Warn("telegram.dispatch.delivery_targets_failed", "error", err.Error())
		out.Failed++
		return out
	}
	if len(targets) == 0 {
		return out
	}

	change24h, err := d.prices.PriceChangePercent24h(ctx, ev.Symbol)
	if err != nil {
		// The 24h line is a nice-to-have; an empty value degrades to
		// "n/a" in the message rather than blocking the send.
		d.logger.Warn("telegram.dispatch.price_lookup_failed", "symbol", ev.Symbol, "error", err.Error())
	}

	text := FormatMessage(MessageFromEvent(ev, change24h))
	for _, target := range targets {
		// The store's join already applied opt-out and direction; the
		// only client-side filter that remains is the dedupe check.
		d.send(ctx, target, "tfl:tg:sent:"+target.UserID+":"+ev.EventID, ev.EventID, text, &out)
	}
	return out
}

// handleBotMessage sends one signal-bot position to its owner's linked chat.
func (d *Dispatcher) handleBotMessage(ctx context.Context, raw []byte) {
	ev, err := decodeBotEvent(raw)
	if err != nil {
		d.logger.Warn("telegram.dispatcher.bad_bot_event", "error", err.Error())
		return
	}
	out := d.handleBotEvent(ctx, ev)
	d.logger.Info("telegram.dispatch.bot",
		"event_id", ev.EventID, "symbol", ev.Symbol, "kind", ev.Kind,
		"sent", out.Sent, "skipped_dedup", out.SkippedDedup, "skipped_unlinked", out.SkippedRevoked,
		"failed", out.Failed, "revoked", out.Revoked,
	)
}

func (d *Dispatcher) handleBotEvent(ctx context.Context, ev *BotPositionEvent) DispatchOutcome {
	var out DispatchOutcome
	chatID, ok, err := d.store.LinkedChat(ctx, ev.UserID)
	if err != nil {
		d.logger.Warn("telegram.dispatch.linked_chat_failed", "error", err.Error())
		out.Failed++
		return out
	}
	if !ok {
		out.SkippedRevoked++
		return out
	}
	// The bot's event id is the crossover's, so its dedupe keys need their own namespaces or a
	// crossover alert for the same signal would swallow them, and an open its close.
	ns := ":bot:"
	if ev.IsClose() {
		ns = ":bot-close:"
	}
	target := DeliveryTargetRow{UserID: ev.UserID, ChatID: chatID, Kind: "BOT"}
	d.send(ctx, target, "tfl:tg:sent:"+ev.UserID+ns+ev.EventID, ev.EventID, FormatBotMessage(ev), &out)
	return out
}

// send delivers text to one target at most once per dedupKey, under the rate limiter, and
// counts the result into out.
func (d *Dispatcher) send(ctx context.Context, target DeliveryTargetRow, dedupKey, eventID, text string, out *DispatchOutcome) {
	ok, err := d.rdb.SetNX(ctx, dedupKey, 1, 24*time.Hour).Result()
	if err != nil {
		d.logger.Warn("telegram.dispatch.dedup_setnx_failed", "error", err.Error())
		out.Failed++
		return
	}
	if !ok {
		out.SkippedDedup++
		return
	}

	// Apply the rate limit. The wait is in-process; the caller's
	// context cancellation aborts the wait and we mark the event
	// as failed. The dedupe key stays set, so a retry from a
	// restarted dispatcher will see "skipped_dedup" rather than
	// double-sending.
	if err := d.waitForToken(ctx, target.ChatID); err != nil {
		out.Failed++
		return
	}

	latencyStart := d.now()
	err = d.client.SendMessage(ctx, target.ChatID, text)
	latencyMs := time.Since(latencyStart).Milliseconds()
	if err != nil {
		out.Failed++
		if IsRateLimited(err) {
			d.logger.Warn("telegram.dispatch.retry_after",
				"chat_id_masked", maskChat(target.ChatID),
				"event_id", eventID,
			)
			return
		}
		d.logger.Warn("telegram.dispatch.failed",
			"chat_id_masked", maskChat(target.ChatID),
			"event_id", eventID,
			"error", err.Error(),
		)
		if errors.Is(err, ErrChatUnreachable) && d.revokeUnreachable(ctx, target, eventID) {
			out.Revoked++
		}
		return
	}
	d.logger.Info("telegram.dispatch.sent",
		"chat_id_masked", maskChat(target.ChatID),
		"event_id", eventID,
		"latency_ms", latencyMs,
	)
	out.Sent++
}

// revokeUnreachable revokes a link whose chat Telegram refused with 403.
// Without it the dispatcher would retry a blocked chat on every event,
// and the settings page would keep showing the account as linked.
// Re-linking from the settings page clears revoked_at and resumes
// delivery. Reports whether the revoke was written.
func (d *Dispatcher) revokeUnreachable(ctx context.Context, target DeliveryTargetRow, eventID string) bool {
	if err := d.store.RevokeLinkForChat(ctx, target.UserID, target.ChatID); err != nil {
		d.logger.Warn("telegram.dispatch.revoke_failed",
			"user_id", target.UserID,
			"chat_id_masked", maskChat(target.ChatID),
			"event_id", eventID,
			"error", err.Error(),
		)
		return false
	}
	d.logger.Warn("telegram.dispatch.link_revoked",
		"user_id", target.UserID,
		"chat_id_masked", maskChat(target.ChatID),
		"event_id", eventID,
	)
	return true
}

// waitForToken blocks until the global and per-chat buckets each have
// a token, or ctx is cancelled. Two refill rates:
//
//   - global: GlobalRatePerSec tokens/s, capped at 2x the rate.
//   - per-chat: 1 token/s, capped at 2.
func (d *Dispatcher) waitForToken(ctx context.Context, chatID int64) error {
	for {
		d.mu.Lock()
		now := d.now()
		d.refillGlobal(now)
		d.refillChat(chatID, now)
		// Both buckets must have at least one token to send. We take
		// the global one first; if the per-chat bucket is empty the
		// global one is restored.
		if d.globalBucket >= 1 && d.chatBuckets[chatID] >= 1 {
			d.globalBucket--
			d.chatBuckets[chatID]--
			d.mu.Unlock()
			return nil
		}
		// Compute the wait until both have at least one. The wait is
		// the larger of the two deficits divided by the rate.
		globalWait := 0.0
		if d.globalBucket < 1 {
			globalWait = (1 - d.globalBucket) / float64(d.globalRate)
		}
		chatWait := 0.0
		if d.chatBuckets[chatID] < 1 {
			chatWait = 1 - d.chatBuckets[chatID] // 1 token/s
		}
		wait := globalWait
		if chatWait > wait {
			wait = chatWait
		}
		d.mu.Unlock()

		t := time.NewTimer(time.Duration(wait * float64(time.Second)))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
			// loop and re-check
		}
	}
}

func (d *Dispatcher) refillGlobal(now time.Time) {
	elapsed := now.Sub(d.globalLastFill).Seconds()
	if elapsed <= 0 {
		return
	}
	d.globalBucket += elapsed * float64(d.globalRate)
	cap := float64(2 * d.globalRate)
	if d.globalBucket > cap {
		d.globalBucket = cap
	}
	d.globalLastFill = now
}

func (d *Dispatcher) refillChat(chatID int64, now time.Time) {
	last, ok := d.chatLastFills[chatID]
	if !ok {
		d.chatBuckets[chatID] = 2
		d.chatLastFills[chatID] = now
		return
	}
	elapsed := now.Sub(last).Seconds()
	if elapsed <= 0 {
		return
	}
	d.chatBuckets[chatID] += elapsed * 1
	if d.chatBuckets[chatID] > 2 {
		d.chatBuckets[chatID] = 2
	}
	d.chatLastFills[chatID] = now
}

// maskChat returns the last 4 digits of the chat_id. Full chat_ids are
// an authentication surface; logs never carry more than the suffix.
func maskChat(id int64) string {
	if id < 0 {
		id = -id
	}
	neg := id < 0
	s := fmt.Sprintf("%d", id)
	if len(s) > 4 {
		s = s[len(s)-4:]
	}
	if neg {
		return "-..." + s
	}
	return "..." + s
}
