// Command worker runs market-data ingestion, the scan loop, and alert evaluation.
//
// It is deliberately single-instance: it holds the Binance WebSocket connections and owns
// the shared request-weight budget, so a second instance would double upstream load against
// a per-IP limit. The API scales horizontally instead.
//
// Alert evaluation lives here rather than in the API for the same reason the dedupe state is
// shared: alerts must be raised whether or not anyone has a browser open.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/cache"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/ingest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
	"github.com/musashi0x/trade-for-life/apps/api/internal/news"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfuturesmatch"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papermatch"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanloop"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signaldetect"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

const serviceName = "worker"

// shutdownTimeout bounds how long ingestion gets to unwind once a signal arrives.
const shutdownTimeout = 20 * time.Second

var version = "dev"

// scanTimeframes are the timeframes evaluated for every eligible symbol.
//
// System-wide rather than per-account: results are computed once and each account's enabled
// set is applied as a filter over them, so two users with different timeframes still share
// one computation.
var scanTimeframes = []indicators.Timeframe{
	indicators.TF5m, indicators.TF15m, indicators.TF1h, indicators.TF4h, indicators.TF1d,
}

// minQuoteVolume24h keeps essentially the whole tradable market while dropping dust.
const minQuoteVolume24h = 100_000

// The system-wide scan settings.
//
// These are not per-account by design: results are computed once and each account's enabled
// timeframes are applied as a filter over them, so two users with different timeframes still
// share one computation. The values match the web app's defaults, which is what makes a
// signed-out browser and the server agree about what they are looking at.
var (
	scanEmaPeriods           = []int{7, 25, 50, 100, 200}
	scanAnchorTimeframe      = indicators.TF1h
	scanFormationWindow      = 5
	scanTouchThreshold       = 0.0015
	scanMinAlignedTimeframes = 2
)

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "%s: %v\n", serviceName, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return err
	}
	if err := cfg.CheckWorker(); err != nil {
		return err
	}

	logger := logging.New(logging.Options{Service: cfg.Service, Level: cfg.LogLevel})
	slog.SetDefault(logger)

	logger.Info("starting", slog.String("version", version), slog.Any("config", cfg))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.MetricsAddr != "" {
		go httpx.ServeMetrics(ctx, cfg.MetricsAddr, logger)
	}

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	redis, err := cache.Open(ctx, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() {
		if err := redis.Close(); err != nil {
			logger.Warn("closing redis", slog.String("error", err.Error()))
		}
	}()

	budget := binance.NewBudget(redis.Client, binance.BudgetOptions{Logger: logger})
	klineCache := binance.NewKlineCache(redis.Client, logger, time.Now)

	client := binance.NewClient(binance.ClientOptions{
		Budget: budget,
		Logger: logger,
	})

	deduper := alerts.NewDeduper(alerts.DeduperOptions{Redis: redis.Client, Logger: logger})

	// The signals feed is recorded by up to two independent sinks, both fed the series the
	// scan loop already loaded: the crossover producer and the detectors named in
	// SIGNAL_KINDS. CheckWorker has already refused signals with neither, and kinds without
	// the feed.
	//
	// The store exists whenever the feed is on, whichever sinks record into it: the retention
	// sweep below needs it even when only SIGNAL_KINDS is set.
	var signalStore *store.SignalStore
	if cfg.SignalsEnabled {
		signalStore = store.NewSignalStore(db)
	}
	var sinks []scanloop.CrossSink

	// The crossover producer is the source of the Telegram alert stream. It is flagged
	// separately from TELEGRAM_ENABLED so a rollout can run the detector against the live
	// market — accumulating state, reporting cycle counts — while the dispatcher is still
	// off and nobody is messaged. Off means no detector at all rather than compute and
	// discard, so the cost of the default is zero.
	//
	// With signals on, the same producer also records each confirmed cross for the public
	// feed.
	if cfg.CrossoverEnabled {
		// Assigned only when the feed is on: a nil *SignalStore stored in the interface would
		// be a non-nil Recorder, and the publisher would call through it.
		var recorder crossover.Recorder
		if signalStore != nil {
			recorder = signalStore
		}
		sinks = append(sinks, crossover.NewPublisher(crossover.PublisherOptions{
			Redis:    redis.Client,
			Recorder: recorder,
			Logger:   logger,
		}))
		logger.Info("crossover producer enabled",
			slog.String("channel", crossover.ChannelName),
			slog.Any("timeframes", crossover.SupportedTimeframes),
			slog.Bool("signals_recorded", cfg.SignalsEnabled),
		)
	} else {
		logger.Info("crossover producer disabled",
			slog.String("enable_with", "CROSSOVER_ENABLED=true"),
		)
	}

	// The signal detectors run beside the producer, not through it: they are stateless,
	// share nothing with its Redis state, and never publish, so nothing they record reaches
	// tfl.alerts.cross or Telegram. They record into the feed only.
	if len(cfg.SignalKinds) > 0 {
		sinks = append(sinks, signaldetect.NewSink(signaldetect.SinkOptions{
			Kinds:    cfg.SignalKinds,
			Recorder: signalStore,
			Logger:   logger,
		}))
		logger.Info("signal detectors enabled", slog.Any("kinds", cfg.SignalKinds))
	}

	// One sink is passed through as it is, so today's single-publisher worker is unchanged.
	crossSink := scanloop.NewFanOutSink(sinks...)

	scanStore := store.NewScanStore(db)
	scan := scanloop.New(scanloop.Options{
		Store:     scanStore,
		Candles:   scanloop.NewCachedCandles(klineCache, client),
		Budget:    budget,
		Logger:    logger,
		Accounts:  store.NewAlertEvalStore(db),
		Deduper:   deduper,
		CrossSink: crossSink,
		// No sink yet: alerts are decided, deduped, and counted in the cycle summary, and
		// discarded after that. The alert store and the SSE fan-out implement AlertSink.
		Settings: scanner.Settings{
			EmaPeriods:           scanEmaPeriods,
			FormationWindow:      scanFormationWindow,
			TouchThreshold:       scanTouchThreshold,
			EnabledTimeframes:    scanTimeframes,
			MinAlignedTimeframes: scanMinAlignedTimeframes,
			AnchorTimeframe:      scanAnchorTimeframe,
		},
		MinQuoteVolume24h: minQuoteVolume24h,
	})

	ingestStore := store.NewIngestStore(db)

	// The live price feed exists for paper trading and the market stream's 24h ticker. With
	// both off there is no connection at all rather than a feed whose prices nobody reads,
	// so the cost of the default is zero.
	var (
		pipeline            *pricePipeline
		matcher             *papermatch.Matcher
		paperJobs           *papermatch.Jobs
		onUniverseRefreshed func(context.Context, []string, []string)
	)
	if cfg.PaperTradingEnabled {
		priceStore := prices.NewStore(redis.Client, time.Now)
		paperStore := store.NewPaperStore(db)

		// The matcher fills resting limit orders from the same feed the writer records, as
		// a second sink, so a limit order and a market order see one stream of prices.
		matcher, err = papermatch.NewMatcher(papermatch.MatcherOptions{
			Store: paperStore,
			Bus:   papermatch.NewRedisSubscriber(redis.Client),
			Fees: papertrade.FeeSchedule{
				Maker:       cfg.PaperMakerFee,
				Taker:       cfg.PaperTakerFee,
				SlippageBps: cfg.PaperSlippageBps,
			},
			Logger: logger,
		})
		if err != nil {
			return err
		}
		paperJobs = papermatch.NewJobs(papermatch.JobsOptions{
			Store:      paperStore,
			Prices:     priceStore,
			Logger:     logger,
			StaleAfter: cfg.PaperPriceStaleAfter,
		})

		pipeline = newPricePipeline(pricePipelineOptions{
			Store:      priceStore,
			Logger:     logger,
			StaleAfter: cfg.PaperPriceStaleAfter,
			Sinks:      []priceSink{matcher.OnSamples},
		})
		// Every eligible symbol, not just the scan set's volume floor: the universe marks
		// eligibility, and paper trading may trade any eligible pair.
		pipeline.Seed(ctx, func(ctx context.Context) ([]string, error) {
			return ingestStore.ScanSymbols(ctx, 0, 0)
		})
		// The pipeline's swap runs first, so prices for a retired symbol stop being recorded
		// before its orders are cancelled. Both return at once; the cancels run on the
		// matcher's own goroutine.
		onUniverseRefreshed = func(ctx context.Context, eligible, retired []string) {
			pipeline.OnUniverseRefreshed(ctx, eligible, retired)
			matcher.OnUniverseRefreshed(ctx, eligible, retired)
		}
		logger.Info("price feed enabled",
			slog.String("stream", binance.MiniTickerStreamPath),
			slog.String("hash", prices.HashKey),
			slog.Int("eligible_symbols", pipeline.eligible.Len()),
		)
	} else if cfg.MarketStreamEnabled {
		// The live market stream's 24h ticker (tfl:t24) comes from the same mini-ticker
		// feed, so the stream starts the feed even with paper trading off. The matcher and
		// the equity jobs stay paper-only.
		pipeline = newPricePipeline(pricePipelineOptions{
			Store:      prices.NewStore(redis.Client, time.Now),
			Logger:     logger,
			StaleAfter: cfg.PaperPriceStaleAfter,
		})
		pipeline.Seed(ctx, func(ctx context.Context) ([]string, error) {
			return ingestStore.ScanSymbols(ctx, 0, 0)
		})
		onUniverseRefreshed = pipeline.OnUniverseRefreshed
		logger.Info("price feed enabled for the market stream",
			slog.String("stream", binance.MiniTickerStreamPath),
			slog.String("ticker_hash", prices.TickerHashKey),
			slog.Int("eligible_symbols", pipeline.eligible.Len()),
		)
	} else {
		logger.Info("price feed disabled",
			slog.String("enable_with", "PAPER_TRADING_ENABLED=true or MARKET_STREAM_ENABLED=true"),
		)
	}

	// Paper futures market data: the futures mark and last-price feed, the futures universe and
	// the daily leverage-bracket refresh. A separate client and budget, because Binance counts
	// futures weight separately from spot. Off means no futures connection at all.
	var (
		futures        *futuresPipeline
		futuresMatcher *paperfuturesmatch.Matcher
		futuresJobs    *paperfuturesmatch.Jobs
		signalBot      *signalbot.Bot
	)
	if cfg.PaperFuturesEnabled {
		futuresClient := binance.NewFuturesClient(binance.ClientOptions{
			Budget: binance.NewBudget(redis.Client, binance.BudgetOptions{
				KeyPrefix: binance.FuturesBudgetKeyPrefix,
				Ceiling:   binance.FuturesWeightSafetyCeiling,
				Logger:    logger,
			}),
			Logger: logger,
		})
		bracketsHTTP := &http.Client{Timeout: futuresRefreshTimeout}
		futuresStore := store.NewPaperFuturesStore(db)
		futuresPrices := prices.NewFuturesStore(redis.Client, time.Now)

		// The matcher fills, triggers, liquidates and settles funding from the same frames the
		// writer records, as a sink, so every futures action sees one stream of prices.
		futuresMatcher, err = paperfuturesmatch.NewMatcher(paperfuturesmatch.MatcherOptions{
			Store:   futuresStore,
			Bus:     paperfuturesmatch.NewRedisSubscriber(redis.Client),
			History: futuresClient,
			Fees: paperfutures.FeeSchedule{
				Maker:       cfg.PaperFuturesMakerFee,
				Taker:       cfg.PaperFuturesTakerFee,
				SlippageBps: cfg.PaperSlippageBps,
			},
			StaleAfter: cfg.PaperPriceStaleAfter,
			Logger:     logger,
		})
		if err != nil {
			return err
		}
		futuresJobs = paperfuturesmatch.NewJobs(paperfuturesmatch.JobsOptions{
			Store:      futuresStore,
			Marks:      futuresPrices,
			Logger:     logger,
			StaleAfter: cfg.PaperPriceStaleAfter,
		})
		futures = newFuturesPipeline(futuresPipelineOptions{
			Exchange: futuresClient,
			Symbols:  store.NewFuturesSymbolStore(db),
			Prices:   futuresPrices,
			FetchBrackets: func(ctx context.Context) ([]binance.SymbolBrackets, int, error) {
				return binance.FetchBrackets(ctx, bracketsHTTP, binance.BracketsURL)
			},
			Sinks:      []futuresSink{futuresMatcher.OnFrame},
			OnRetired:  futuresMatcher.OnRetired,
			Logger:     logger,
			StaleAfter: cfg.PaperPriceStaleAfter,
		})
		futures.Seed(ctx)
		logger.Info("paper futures market data enabled",
			slog.String("stream", binance.FuturesWSBaseURL+binance.FuturesStreamPath),
			slog.String("mark_hash", prices.FuturesMarkHashKey),
			slog.Int("eligible_symbols", futures.eligible.Len()),
		)

		// The signal bot trades stored crossovers through the same order path as the API,
		// announcing to the futures matcher above over the bus. CheckWorker has already
		// refused the flag without signals and the crossover producer.
		if cfg.SignalBotEnabled {
			signalBot = signalbot.New(signalbot.Options{
				Store:    store.NewSignalBotStore(db),
				Accounts: futuresStore,
				// The scan loop keeps every timeframe's series fresh; the trailing stop only reads it.
				Candles: klineCache,
				Trader: paperapi.NewFuturesTrader(paperapi.FuturesOptions{
					Store:     futuresStore,
					Prices:    futuresPrices,
					Publisher: paperapi.NewFuturesBusPublisher(redis.Client),
					Config:    paperapi.FuturesConfigFrom(cfg),
					Logger:    logger,
				}),
				// Published whatever TELEGRAM_ENABLED says: with no dispatcher subscribed it is a no-op.
				Notifier:     telegram.NewBotPublisher(redis.Client),
				PollInterval: cfg.SignalBotPollInterval,
				MaxSignalAge: cfg.SignalBotMaxSignalAge,
				Retention:    cfg.SignalRetention,
				Logger:       logger.With(slog.String("component", "signalbot")),
			})
			logger.Info("signal bot enabled",
				slog.String("poll_interval", cfg.SignalBotPollInterval.String()),
				slog.String("max_signal_age", cfg.SignalBotMaxSignalAge.String()),
			)
		}
	} else {
		logger.Info("paper futures disabled",
			slog.String("enable_with", "PAPER_FUTURES_ENABLED=true"),
		)
	}

	// The live market stream: book, trades, and forming candles for the symbols viewers
	// have open, published through Redis for the API's SSE endpoint. Off means no focus
	// connection at all. It reads the eligible set the price pipeline above maintains.
	var market *marketStreamPipeline
	if cfg.MarketStreamEnabled {
		market = newMarketStreamPipeline(marketStreamPipelineOptions{
			Redis:      redis.Client,
			Eligible:   pipeline.eligible,
			MaxSymbols: cfg.MarketStreamMaxSymbols,
			Logger:     logger,
		})
		logger.Info("market stream enabled",
			slog.String("market", marketstream.SpotKeys.Market),
			slog.Int("max_symbols", cfg.MarketStreamMaxSymbols),
			slog.String("interest_key", marketstream.SpotKeys.InterestKey),
		)
	} else {
		logger.Info("market stream disabled",
			slog.String("enable_with", "MARKET_STREAM_ENABLED=true"),
		)
	}

	// The futures market stream: the same path in its own namespace (tfl:fmd:*), over two
	// fstream sockets because the book is served only on the public path and trades and
	// candles only on the market path. It shares MARKET_STREAM_MAX_SYMBOLS and reads the
	// eligible set the futures pipeline maintains.
	var futuresMarket *marketStreamPipeline
	if cfg.MarketStreamEnabled && futures != nil {
		futuresMarket = newMarketStreamPipeline(marketStreamPipelineOptions{
			Redis:      redis.Client,
			Keys:       marketstream.FuturesKeys,
			Eligible:   futures.eligible,
			MaxSymbols: cfg.MarketStreamMaxSymbols,
			Logger:     logger,
			Focuses:    futuresFocusOptions(),
		})
		logger.Info("market stream enabled",
			slog.String("market", marketstream.FuturesKeys.Market),
			slog.Int("max_symbols", cfg.MarketStreamMaxSymbols),
			slog.String("interest_key", marketstream.FuturesKeys.InterestKey),
			slog.String("depth_stream", binance.FuturesPublicWSBaseURL+"/stream"),
			slog.String("trade_kline_stream", binance.FuturesWSBaseURL+"/stream"),
		)
	} else if cfg.MarketStreamEnabled {
		logger.Info("futures market stream disabled",
			slog.String("enable_with", "PAPER_FUTURES_ENABLED=true"),
		)
	}

	service := ingest.New(ingest.Options{
		Client:            client,
		Cache:             klineCache,
		Budget:            budget,
		Store:             ingestStore,
		Logger:            logger,
		ScanTimeframes:    scanTimeframes,
		MinQuoteVolume24h: minQuoteVolume24h,
		OnCandleClose: func(event binance.CandleCloseEvent) {
			// Handing the close to the scan loop only enqueues it; the analysis and the
			// write happen on the loop's own goroutine, because this runs on a shard's read
			// loop and a shard that blocks stops consuming frames for every stream it
			// carries.
			scan.OnCandleClose(event)

			// Debug because a few thousand streams produce a close every few seconds, and
			// one line each at info would bury everything else.
			logger.Debug("candle closed",
				slog.String("symbol", event.Symbol),
				slog.String("timeframe", string(event.Timeframe)),
				slog.Int64("candle_open_time", event.Candle.OpenTime),
			)
		},
		OnUniverseRefreshed: onUniverseRefreshed,
	})

	logger.Info("ready",
		slog.Int("scan_timeframes", len(scanTimeframes)),
		slog.Int("stream_capacity", service.Stream().Capacity()),
	)

	// Ingestion runs until the signal context is cancelled. The channel is closed by the
	// goroutine when Run returns, so the shutdown path below can wait on it exactly once
	// whether ingestion stopped on its own or because of the signal.
	done := make(chan error, 1)
	go func() {
		done <- service.Run(ctx)
		close(done)
	}()

	// The scan loop runs alongside ingestion rather than after it: its first cycle reads
	// whatever the cache and the stored universe already hold, so a restart puts rows back
	// on the screener without waiting for a full ingestion pass.
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		if err := scan.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("scan loop stopped", slog.String("error", err.Error()))
		}
	}()

	// The price feed is independent of ingestion's own connections. Closed at once when
	// paper trading is off, so the shutdown path waits on it unconditionally.
	priceDone := make(chan struct{})
	go func() {
		defer close(priceDone)
		if pipeline != nil {
			pipeline.Run(ctx)
		}
	}()

	// Paper futures market data, likewise closed at once when its flag is off.
	futuresDone := make(chan struct{})
	go func() {
		defer close(futuresDone)
		if futures == nil {
			return
		}
		var wg sync.WaitGroup
		wg.Go(func() { futures.Run(ctx) })
		wg.Go(func() { futuresMatcher.Run(ctx) })
		wg.Go(func() { futuresJobs.Run(ctx) })
		if signalBot != nil {
			wg.Go(func() { signalBot.Run(ctx) })
		}
		if futuresMarket != nil {
			wg.Go(func() { futuresMarket.Run(ctx) })
		}
		wg.Wait()
	}()

	// The market stream, likewise closed at once when its flag is off.
	marketDone := make(chan struct{})
	go func() {
		defer close(marketDone)
		if market != nil {
			market.Run(ctx)
		}
	}()

	// The matcher and the equity jobs, likewise closed at once when paper trading is off.
	paperDone := make(chan struct{})
	go func() {
		defer close(paperDone)
		if matcher == nil {
			return
		}
		var wg sync.WaitGroup
		wg.Go(func() { matcher.Run(ctx) })
		wg.Go(func() { paperJobs.Run(ctx) })
		wg.Wait()
	}()

	// The news poller. It lives here because the worker is single-instance: one poller, so
	// the sources see one reader no matter how many API replicas run. Closed at once when
	// news is off.
	var newsPoller *news.Poller
	if cfg.NewsEnabled {
		sources, err := news.NewSources(cfg.NewsSources, &http.Client{})
		if err != nil {
			return fmt.Errorf("news sources: %w", err)
		}
		newsStore := store.NewNewsStore(db)
		newsPoller = news.NewPoller(news.PollerOptions{
			Sources:   sources,
			Store:     newsStore,
			Universe:  newsStore,
			Interval:  cfg.NewsPollInterval,
			Retention: cfg.NewsRetention,
			Logger:    logger,
		})
		logger.Info("news poller enabled",
			slog.Any("sources", cfg.NewsSources),
			slog.Int64("interval_s", int64(cfg.NewsPollInterval/time.Second)),
		)
	}
	newsDone := make(chan struct{})
	go func() {
		defer close(newsDone)
		if newsPoller != nil {
			newsPoller.Run(ctx)
		}
	}()

	// The signals retention sweep, likewise closed at once when signals are off.
	signalsDone := make(chan struct{})
	go func() {
		defer close(signalsDone)
		if signalStore == nil {
			return
		}
		runSignalRetention(ctx, signalStore, cfg.SignalRetention, signalSweepInterval, logger)
	}()

	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("ingestion: %w", err)
		}
		logger.Info("stopped")
		return nil

	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	// All eight unwind with the context; this bounds how long that may take before the
	// process exits anyway. One deadline covers them all, because a shutdown that waited the
	// full timeout for each could take eight times as long as the platform allows.
	//
	// A context rather than time.After: its Done channel stays closed once the deadline
	// passes, so every wait below sees it. A time.After channel delivers once, and the wait
	// that consumed it would leave the next one blocked with no deadline at all.
	deadlineCtx, cancelDeadline := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancelDeadline()
	deadline := deadlineCtx.Done()
	select {
	case <-done:
	case <-deadline:
		logger.Warn("ingestion did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}
	select {
	case <-scanDone:
	case <-deadline:
		logger.Warn("the scan loop did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}
	select {
	case <-priceDone:
	case <-deadline:
		logger.Warn("the price feed did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}
	select {
	case <-paperDone:
	case <-deadline:
		logger.Warn("the paper matcher did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}
	select {
	case <-signalsDone:
	case <-deadline:
		logger.Warn("the signals retention sweep did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}
	select {
	case <-newsDone:
	case <-deadline:
		logger.Warn("the news poller did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}
	select {
	case <-marketDone:
	case <-deadline:
		logger.Warn("the market stream did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}
	select {
	case <-futuresDone:
	case <-deadline:
		logger.Warn("the paper futures feed did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}

	logger.Info("stopped")
	return nil
}
