// Command telegram-dispatcher consumes CROSSOVER_CONFIRMED events and
// turns them into Telegram messages for affected users.
//
// The binary runs two long-lived goroutines:
//
//  1. The dispatcher consumer, which subscribes to tfl.alerts.cross and
//     sends messages. This is the only path that calls the Telegram
//     Bot API for outbound alerts.
//
//  2. The bot long-poll, which receives /start <token> messages from
//     users linking their Telegram account (the handler resolves the
//     user from the token and writes the chat_id to the link row), and
//     the chat commands /pnl, /positions, /bot and /help of linked users.
//
// Single-instance by design: the upstream Telegram rate limit is a
// per-process concern, and a second dispatcher would double-send. A
// future second instance would need either a coordinated cluster
// counter (Redis-backed token bucket) or a per-region partitioning
// scheme.
//
// When TELEGRAM_BOT_TOKEN is empty, the binary logs `telegram.disabled`
// and exits 0. This is the documented rollout posture for environments
// that have not yet been registered with BotFather.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/cache"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

const serviceName = "telegram-dispatcher"

// shutdownTimeout bounds how long the long-poll and the dispatcher
// get to unwind once a signal arrives. The bot's long-poll can take
// up to 30 seconds per call, so the budget is generous.
const shutdownTimeout = 30 * time.Second

var version = "dev"

func main() {
	cfg, err := config.Load(serviceName)
	if err != nil {
		// config.Load already prints every problem; this is the
		// single failure mode where logging is not yet configured.
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(2)
	}
	logger := logging.New(logging.Options{Service: serviceName, Level: cfg.LogLevel})
	slog.SetDefault(logger)
	logger.Info("startup",
		slog.String("env", string(cfg.Env)),
		slog.Any("config", cfg.LogValue()),
		slog.String("version", version),
	)

	// Disabled by default: the binary logs and exits 0 if the bot
	// token is empty. The dispatcher has nothing to consume until
	// the bot is registered with BotFather and the env is set.
	if cfg.TelegramBotToken == "" {
		logger.Info("telegram.disabled",
			"reason", "TELEGRAM_BOT_TOKEN is empty",
		)
		return
	}
	if !cfg.TelegramEnabled {
		logger.Info("telegram.disabled",
			"reason", "TELEGRAM_ENABLED is false",
		)
		return
	}

	ctx, cancel := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("dispatcher exited with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

// run wires the dependencies and blocks until ctx is cancelled. The
// long-poll and the dispatcher are run as parallel goroutines; either
// one failing brings the whole binary down so a supervisor restarts it.
func run(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	cacheClient, err := cache.Open(ctx, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() { _ = cacheClient.Close() }()

	// The store reads from Postgres for delivery targets and the 24h
	// change. The connection is opened lazily on the first query;
	// any failure surfaces as a 500 on the API path, which is the
	// right place to learn about a bad DATABASE_URL.
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	marketStore := store.NewMarketStore(db)
	telegramStore := store.NewTelegramStore(dbgen.New(db.Pool))

	rdbOpts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return fmt.Errorf("parse REDIS_URL for telegram token store: %w", err)
	}
	rdb := redis.NewClient(rdbOpts)
	defer func() { _ = rdb.Close() }()

	botClient := telegram.NewClient(telegram.ClientOptions{
		Token:  cfg.TelegramBotToken,
		Logger: logger,
	})
	tokens := telegram.NewTokenStore(rdb)

	// The bot's LinkStore is the slice of TelegramStore the bot needs.
	botLinkStore := &telegramLinkStoreAdapter{store: telegramStore}

	futuresPrices := prices.NewFuturesStore(rdb, time.Now)
	commands := &commandSource{
		links: telegramStore, marks: futuresPrices, defaultLeverage: cfg.PaperFuturesDefaultLeverage,
		staleAfter: cfg.PaperPriceStaleAfter, now: time.Now,
	}
	if cfg.PaperFuturesEnabled {
		commands.futures = store.NewPaperFuturesStore(db)
		// The same order path as the API and the signal bot; the bus tells the worker's
		// matcher about every order placed or amended from chat.
		commands.trader = paperapi.NewFuturesTrader(paperapi.FuturesOptions{
			Store:     commands.futures,
			Prices:    futuresPrices,
			Publisher: paperapi.NewFuturesBusPublisher(rdb),
			Config:    paperapi.FuturesConfigFrom(cfg),
			Logger:    logger,
		})
		if cfg.SignalBotEnabled {
			commands.bots = store.NewSignalBotStore(db)
		}
	}

	bot := telegram.NewBot(telegram.BotOptions{
		Client:   botClient,
		Tokens:   tokens,
		Store:    botLinkStore,
		Commands: commands,
		Pending:  telegram.NewPendingStore(rdb),
		Logger:   logger,
		BotName:  cfg.TelegramBotUsername,
	})
	// Best effort: without the menu every command still works when typed.
	if err := botClient.SetMyCommands(ctx, telegram.Commands); err != nil {
		logger.Warn("telegram.bot.set_commands_failed", "error", err.Error())
	}

	dispatcher := telegram.NewDispatcher(telegram.DispatcherOptions{
		Redis:            rdb,
		Store:            &telegramStoreAdapter{store: telegramStore},
		Prices:           marketStore,
		Client:           botClient,
		Logger:           logger,
		GlobalRatePerSec: cfg.TelegramDispatchRatePerSecond,
	})

	// Run the long-poll and the dispatcher in parallel. Either
	// goroutine returning an error cancels the other.
	errCh := make(chan error, 2)

	go func() {
		if err := runLongPoll(ctx, botClient, bot, logger); err != nil {
			errCh <- err
		}
	}()

	go func() {
		if err := dispatcher.Run(ctx); err != nil && err != context.Canceled {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		return err
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancelShutdown()
	_ = shutdownCtx
	return nil
}

// runLongPoll calls GetUpdates in a 30-second loop, dispatching each
// update to the bot. A network error or rate-limit response triggers
// an exponential backoff capped at one minute. The loop exits when ctx
// is cancelled.
func runLongPoll(ctx context.Context, client *telegram.Client, bot *telegram.Bot, logger *slog.Logger) error {
	offset := int64(0)
	backoff := time.Second
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		updates, err := client.GetUpdates(ctx, offset, 25)
		if err != nil {
			if telegram.IsRateLimited(err) {
				logger.Warn("telegram.bot.longpoll_rate_limited", "backoff", backoff.String())
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(backoff):
				}
				if backoff < time.Minute {
					backoff *= 2
				}
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			logger.Warn("telegram.bot.longpoll_failed", "error", err.Error())
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			if backoff < time.Minute {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		for _, u := range updates {
			bot.HandleUpdate(ctx, u)
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
		}
	}
}

// telegramStoreAdapter wraps store.TelegramStore to satisfy the
// telegram.DispatcherStore interface. Defining the adapter here keeps
// telegram package free of the store import (which would create a
// cycle through the package tests).
type telegramStoreAdapter struct {
	store *store.TelegramStore
}

func (a *telegramStoreAdapter) ListDeliveryTargets(ctx context.Context, symbol, direction string) ([]telegram.DeliveryTargetRow, error) {
	targets, err := a.store.ListDeliveryTargets(ctx, symbol, direction)
	if err != nil {
		return nil, err
	}
	out := make([]telegram.DeliveryTargetRow, 0, len(targets))
	for _, t := range targets {
		out = append(out, telegram.DeliveryTargetRow{
			UserID: t.UserID,
			ChatID: t.ChatID,
			Kind:   t.Kind,
		})
	}
	return out, nil
}

func (a *telegramStoreAdapter) RevokeLinkForChat(ctx context.Context, userID string, chatID int64) error {
	return a.store.RevokeLinkForChat(ctx, userID, chatID)
}

func (a *telegramStoreAdapter) LinkedChat(ctx context.Context, userID string) (int64, bool, error) {
	link, err := a.store.GetLink(ctx, userID)
	if err != nil || link == nil || link.ChatID == nil || link.RevokedAt != nil {
		return 0, false, err
	}
	return *link.ChatID, true, nil
}

// telegramLinkStoreAdapter wraps store.TelegramStore for the bot's
// link consumption. It implements telegram.LinkStore.
type telegramLinkStoreAdapter struct {
	store *store.TelegramStore
}

func (a *telegramLinkStoreAdapter) ConsumeLinkToken(ctx context.Context, userID, token string, chatID int64) (bool, error) {
	return a.store.ConsumeLinkToken(ctx, userID, token, chatID)
}
