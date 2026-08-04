package alerts_test

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

const owner = "user_test"

func testRedis(t *testing.T) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: "localhost:56379", DB: 12})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		t.Skipf("redis unavailable (%v); run `docker compose up -d`", err)
	}
	if err := client.FlushDB(context.Background()).Err(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	t.Cleanup(func() {
		_ = client.FlushDB(context.Background())
		_ = client.Close()
	})
	return client
}

func settings() alerts.Settings {
	return alerts.Settings{
		EnabledTimeframes: []indicators.Timeframe{
			indicators.TF5m, indicators.TF15m, indicators.TF1h,
		},
		CrossAlertTimeframes: []indicators.Timeframe{indicators.TF1h},
		TouchThreshold:       0.0015,
	}
}

func analysis(timeframe indicators.Timeframe, distance float64, openTime int64) indicators.TimeframeAnalysis {
	return indicators.TimeframeAnalysis{
		Timeframe:          timeframe,
		State:              indicators.FormingUp,
		EmaValues:          []float64{110, 100, 90},
		EmaDistance:        distance,
		LastClose:          100,
		LastCandleOpenTime: openTime,
	}
}

func confirmation(timeframes ...indicators.Timeframe) *indicators.MtfConfirmation {
	return &indicators.MtfConfirmation{
		Direction:  indicators.DirectionUp,
		Timeframes: timeframes,
	}
}

// A symbol that stays confirmed for ten candles must alert once, not on every close. That
// distinction is the whole reason this engine exists.
func TestConfirmationAlertsOnTheTransitionOnly(t *testing.T) {
	current := map[indicators.Timeframe]indicators.TimeframeAnalysis{
		indicators.TF5m: analysis(indicators.TF5m, 0.01, 1000),
		indicators.TF1h: analysis(indicators.TF1h, 0.01, 2000),
	}
	mtf := confirmation(indicators.TF5m, indicators.TF1h)

	raised := alerts.Evaluate(alerts.Context{
		Symbol: "BTCUSDT", Current: current, PreviousMtf: nil, CurrentMtf: mtf,
		Settings: settings(),
	})
	if len(raised) != 1 || raised[0].Type != alerts.MtfTrend {
		t.Fatalf("raised %+v on the forming transition, want one MTF_TREND", raised)
	}

	// Still confirmed, nothing changed.
	held := alerts.Evaluate(alerts.Context{
		Symbol: "BTCUSDT", Current: current, PreviousMtf: mtf, CurrentMtf: mtf,
		Settings: settings(),
	})
	if len(held) != 0 {
		t.Errorf("raised %+v while the confirmation merely persisted", held)
	}
}

// One confirmation is one alert, so the key uses the newest candle among the confirming
// timeframes rather than firing again as each closes.
func TestConfirmationKeysOnTheNewestConfirmingCandle(t *testing.T) {
	raised := alerts.Evaluate(alerts.Context{
		Symbol: "BTCUSDT",
		Current: map[indicators.Timeframe]indicators.TimeframeAnalysis{
			indicators.TF5m: analysis(indicators.TF5m, 0.01, 5000),
			indicators.TF1h: analysis(indicators.TF1h, 0.01, 3000),
		},
		CurrentMtf: confirmation(indicators.TF5m, indicators.TF1h),
		Settings:   settings(),
	})

	if len(raised) != 1 {
		t.Fatalf("raised %d alerts, want 1", len(raised))
	}
	if raised[0].CandleOpenTime != 5000 {
		t.Errorf("candleOpenTime = %d, want the newest confirming candle (5000)",
			raised[0].CandleOpenTime)
	}
	// The shortest confirming timeframe carries the most current price.
	if raised[0].Price != 100 {
		t.Errorf("price = %v, want the freshest confirming close", raised[0].Price)
	}
}

// A lone timeframe forming a trend is exactly the noise this engine exists to stop
// reporting, so the main screener stays silent about it.
func TestUnwatchedSymbolsRaiseConfirmationsOnly(t *testing.T) {
	crossed := analysis(indicators.TF1h, 0.01, 1000)
	crossed.CrossedOnLastCandle = true
	crossed.Cross = &indicators.CrossInfo{Direction: indicators.DirectionUp}

	raised := alerts.Evaluate(alerts.Context{
		Symbol:    "BTCUSDT",
		Current:   map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF1h: crossed},
		IsWatched: false,
		Settings:  settings(),
	})

	if len(raised) != 0 {
		t.Errorf("raised %+v for an unwatched symbol with a crossover", raised)
	}
}

func TestWatchedSymbolsRaiseCrossovers(t *testing.T) {
	crossed := analysis(indicators.TF1h, 0.01, 1000)
	crossed.CrossedOnLastCandle = true
	crossed.Cross = &indicators.CrossInfo{Direction: indicators.DirectionUp}

	raised := alerts.Evaluate(alerts.Context{
		Symbol:    "BTCUSDT",
		Current:   map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF1h: crossed},
		IsWatched: true,
		Settings:  settings(),
	})

	if len(raised) != 1 || raised[0].Type != alerts.EmaCross {
		t.Fatalf("raised %+v, want one EMA_CROSS", raised)
	}
	if raised[0].WithStructure == nil {
		t.Error("withStructure was not recorded on the crossover")
	}
}

// A crossover on a timeframe outside crossAlertTimeframes is off by default because short
// timeframes close often enough to flood the feed.
func TestCrossoversRespectTheConfiguredTimeframes(t *testing.T) {
	crossed := analysis(indicators.TF5m, 0.01, 1000)
	crossed.CrossedOnLastCandle = true
	crossed.Cross = &indicators.CrossInfo{Direction: indicators.DirectionUp}

	raised := alerts.Evaluate(alerts.Context{
		Symbol:    "BTCUSDT",
		Current:   map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF5m: crossed},
		IsWatched: true,
		Settings:  settings(), // crossAlertTimeframes is 1h only
	})

	if len(raised) != 0 {
		t.Errorf("raised %+v for a timeframe outside crossAlertTimeframes", raised)
	}
}

// Entering the touch band alerts; sitting inside it does not.
func TestTouchAlertsOnEntryOnly(t *testing.T) {
	outside := analysis(indicators.TF1h, 0.01, 1000)
	inside := analysis(indicators.TF1h, 0.0005, 2000)

	entered := alerts.Evaluate(alerts.Context{
		Symbol:    "BTCUSDT",
		Previous:  map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF1h: outside},
		Current:   map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF1h: inside},
		IsWatched: true,
		Settings:  settings(),
	})
	if len(entered) != 1 || entered[0].Type != alerts.EmaTouch {
		t.Fatalf("raised %+v on entering the touch band, want one EMA_TOUCH", entered)
	}

	stayed := alerts.Evaluate(alerts.Context{
		Symbol:    "BTCUSDT",
		Previous:  map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF1h: inside},
		Current:   map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF1h: inside},
		IsWatched: true,
		Settings:  settings(),
	})
	if len(stayed) != 0 {
		t.Errorf("raised %+v while the EMAs merely stayed inside the band", stayed)
	}
}

func TestInsufficientHistoryRaisesNothing(t *testing.T) {
	short := analysis(indicators.TF1h, 0.0001, 1000)
	short.InsufficientHistory = true
	short.CrossedOnLastCandle = true
	short.Cross = &indicators.CrossInfo{Direction: indicators.DirectionUp}

	raised := alerts.Evaluate(alerts.Context{
		Symbol:    "BTCUSDT",
		Current:   map[indicators.Timeframe]indicators.TimeframeAnalysis{indicators.TF1h: short},
		IsWatched: true,
		Settings:  settings(),
	})

	if len(raised) != 0 {
		t.Errorf("raised %+v for a series too short to classify", raised)
	}
}

func TestAlertsWatchlistOnlySuppressesUnwatchedConfirmations(t *testing.T) {
	options := settings()
	options.AlertsWatchlistOnly = true

	raised := alerts.Evaluate(alerts.Context{
		Symbol: "BTCUSDT",
		Current: map[indicators.Timeframe]indicators.TimeframeAnalysis{
			indicators.TF1h: analysis(indicators.TF1h, 0.01, 1000),
		},
		CurrentMtf: confirmation(indicators.TF1h),
		IsWatched:  false,
		Settings:   options,
	})

	if len(raised) != 0 {
		t.Errorf("raised %+v for an unwatched symbol with alertsWatchlistOnly set", raised)
	}
}

// A multi-timeframe alert takes one reserved slot per symbol; keying it per confirming
// timeframe would dedupe one confirmation as several independent alerts.
func TestMultiTimeframeAlertsShareOneDedupeSlot(t *testing.T) {
	candidate := alerts.Candidate{
		Type: alerts.MtfTrend, Symbol: "BTCUSDT",
		Timeframes:     []indicators.Timeframe{indicators.TF5m, indicators.TF1h},
		CandleOpenTime: 1000,
	}

	if candidate.Scope() != alerts.MultiTimeframeScope {
		t.Errorf("scope = %q, want the shared multi slot", candidate.Scope())
	}

	single := alerts.Candidate{
		Type: alerts.EmaCross, Symbol: "BTCUSDT",
		Timeframe: indicators.TF1h, CandleOpenTime: 1000,
	}
	if single.DedupeKey() == candidate.DedupeKey() {
		t.Error("a single-timeframe alert collided with the multi-timeframe slot")
	}
}

func TestDeduperDeliversOncePerCandle(t *testing.T) {
	deduper := alerts.NewDeduper(alerts.DeduperOptions{Redis: testRedis(t)})
	ctx := context.Background()

	candidate := alerts.Candidate{
		Type: alerts.MtfTrend, Symbol: "BTCUSDT", CandleOpenTime: 1000,
	}

	if decision := deduper.Decide(ctx, owner, candidate, false); !decision.Deliver {
		t.Fatalf("the first occurrence was not delivered: %+v", decision)
	}

	second := deduper.Decide(ctx, owner, candidate, false)
	if second.Deliver {
		t.Error("the same alert on the same candle was delivered twice")
	}
	if second.ShouldPersist() {
		t.Error("a duplicate was recorded; it is the same event, not a suppressed one")
	}
}

// Two accounts watching the same symbol are two independent feeds.
func TestDedupeIsPerAccount(t *testing.T) {
	deduper := alerts.NewDeduper(alerts.DeduperOptions{Redis: testRedis(t)})
	ctx := context.Background()

	candidate := alerts.Candidate{
		Type: alerts.MtfTrend, Symbol: "BTCUSDT", CandleOpenTime: 1000,
	}

	if decision := deduper.Decide(ctx, "user_a", candidate, false); !decision.Deliver {
		t.Fatal("the first account was not told")
	}
	if decision := deduper.Decide(ctx, "user_b", candidate, false); !decision.Deliver {
		t.Error("the second account was silenced because the first had been told")
	}
}

// A symbol crossing, touching, and confirming inside one candle is one event to a human.
func TestCooldownHoldsASecondAlertForTheSameSymbol(t *testing.T) {
	deduper := alerts.NewDeduper(alerts.DeduperOptions{
		Redis: testRedis(t), Cooldown: time.Minute,
	})
	ctx := context.Background()

	first := alerts.Candidate{Type: alerts.MtfTrend, Symbol: "BTCUSDT", CandleOpenTime: 1000}
	second := alerts.Candidate{
		Type: alerts.EmaCross, Symbol: "BTCUSDT",
		Timeframe: indicators.TF1h, CandleOpenTime: 1000,
	}

	if decision := deduper.Decide(ctx, owner, first, false); !decision.Deliver {
		t.Fatal("the first alert was not delivered")
	}

	held := deduper.Decide(ctx, owner, second, false)
	if held.Deliver {
		t.Error("a second alert for the same symbol was delivered inside the cooldown")
	}
	if held.Reason != alerts.ReasonCooldown {
		t.Errorf("reason = %q, want %q", held.Reason, alerts.ReasonCooldown)
	}
	// Held back rather than never happened, so it belongs in the history.
	if !held.ShouldPersist() {
		t.Error("a cooldown-suppressed alert was not recorded")
	}
}

func TestMutedAlertsArePersistedButNotDelivered(t *testing.T) {
	deduper := alerts.NewDeduper(alerts.DeduperOptions{Redis: testRedis(t)})

	decision := deduper.Decide(context.Background(), owner, alerts.Candidate{
		Type: alerts.MtfTrend, Symbol: "BTCUSDT", CandleOpenTime: 1000,
	}, true)

	if decision.Deliver {
		t.Error("a muted alert was delivered")
	}
	if decision.Reason != alerts.ReasonMuted || !decision.ShouldPersist() {
		t.Errorf("decision = %+v, want a persisted muted suppression", decision)
	}
}

// Without the grace period a restart re-raises whatever the current candles satisfy, which
// looks to a user like a burst of alerts for moves they already missed.
func TestSeedingRecordsStateWithoutDelivering(t *testing.T) {
	deduper := alerts.NewDeduper(alerts.DeduperOptions{Redis: testRedis(t)})
	ctx := context.Background()
	candidate := alerts.Candidate{
		Type: alerts.MtfTrend, Symbol: "BTCUSDT", CandleOpenTime: 1000,
	}

	deduper.BeginSeeding()
	seeded := deduper.Decide(ctx, owner, candidate, false)
	if seeded.Deliver {
		t.Fatal("an alert was delivered during the startup grace period")
	}
	if seeded.ShouldPersist() {
		t.Error("a seeded alert was recorded; it describes state from before the worker was watching")
	}

	deduper.EndSeeding()

	// The state is warm, so the same candle does not fire once the period ends.
	if decision := deduper.Decide(ctx, owner, candidate, false); decision.Deliver {
		t.Error("the seeded candle fired after the grace period; seeding did not record it")
	}

	// A genuinely new candle is a new event and does fire.
	next := candidate
	next.CandleOpenTime = 2000
	if decision := deduper.Decide(ctx, owner, next, false); !decision.Deliver {
		t.Error("a new candle did not fire after the grace period")
	}
}

// The browser's version held this in memory and re-fired a user's whole feed on refresh.
func TestDedupeStateSurvivesANewDeduper(t *testing.T) {
	client := testRedis(t)
	ctx := context.Background()
	candidate := alerts.Candidate{
		Type: alerts.MtfTrend, Symbol: "BTCUSDT", CandleOpenTime: 1000,
	}

	first := alerts.NewDeduper(alerts.DeduperOptions{Redis: client})
	if decision := first.Decide(ctx, owner, candidate, false); !decision.Deliver {
		t.Fatal("the first delivery did not happen")
	}

	// Stands in for a process restart.
	restarted := alerts.NewDeduper(alerts.DeduperOptions{Redis: client})
	if decision := restarted.Decide(ctx, owner, candidate, false); decision.Deliver {
		t.Error("the alert re-fired after a restart; dedupe state did not survive")
	}
}

// Redis being down is reduced capability, not a broken system: alerts keep deduping.
func TestDedupeFallsBackWhenRedisIsUnavailable(t *testing.T) {
	deduper := alerts.NewDeduper(alerts.DeduperOptions{Redis: nil})
	ctx := context.Background()
	candidate := alerts.Candidate{
		Type: alerts.MtfTrend, Symbol: "BTCUSDT", CandleOpenTime: 1000,
	}

	if decision := deduper.Decide(ctx, owner, candidate, false); !decision.Deliver {
		t.Fatal("the first alert was not delivered without Redis")
	}
	if decision := deduper.Decide(ctx, owner, candidate, false); decision.Deliver {
		t.Error("the duplicate was delivered; the local fallback did not dedupe")
	}
}
