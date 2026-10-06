//go:build integration

package papermatch

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Stop and trailing orders through a real matcher, store, Postgres and Redis:
//
//	cd apps/api && go test -race -tags=integration -run TestMatcherIntegrationStop ./internal/papermatch/...
//
// Assertions are on order state rather than on exact counters: Redis pub/sub is not scoped to
// a database, so another checkout's tests can announce their own orders to this matcher.

var integrationParityFilters = papertrade.Filters{
	TickSize: dec("0.01"), StepSize: dec("0.001"), MinQty: dec("0.001"), MinNotional: dec("5"),
	Trailing: papertrade.DefaultTrailingDeltaBounds, AllowTrailingStop: true, OCOAllowed: true,
}

// stopFixture is a funded account holding 1 base, with a matcher not yet running.
type stopFixture struct {
	ps   *store.PaperStore
	rdb  *redis.Client
	user string
	m    *Matcher
}

func newStopFixture(t *testing.T) *stopFixture {
	t.Helper()
	ps, db, rdb := integrationStores(t)
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO symbols (symbol, base_asset, quote_asset, quote_volume_24h, last_price,
		                     price_change_percent_24h, eligible, tick_size, step_size, min_qty, min_notional)
		VALUES ($1, $2, 'USDT', 0, 100, 0, FALSE, 0.01, 0.001, 0.001, 5)
		ON CONFLICT (symbol) DO UPDATE SET eligible = FALSE, tick_size = 0.01, step_size = 0.001, min_qty = 0.001, min_notional = 5`,
		integrationSymbol, integrationBase); err != nil {
		t.Fatalf("store test symbol: %v", err)
	}
	user := "test-papermatch-" + uuid.NewString()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM user_settings WHERE clerk_user_id = $1`, user)
	})
	if _, err := ps.EnsureAccount(t.Context(), user, dec("10000")); err != nil {
		t.Fatalf("ensure account: %v", err)
	}
	fund := store.PlaceParams{
		Request: papertrade.OrderRequest{
			Symbol: integrationSymbol, BaseAsset: integrationBase,
			Side: papertrade.SideBuy, Type: papertrade.TypeMarket, Quantity: dec("1"),
		},
		Filters:   integrationParityFilters,
		Reference: papertrade.PriceSample{Price: dec("100"), EventTime: 1000},
	}
	if _, err := ps.PlaceOrder(t.Context(), user, fund); err != nil {
		t.Fatalf("fund: %v", err)
	}
	f := &stopFixture{ps: ps, rdb: rdb, user: user}
	f.m = f.newMatcher(t)
	return f
}

// newMatcher builds a matcher on the fixture's store, as a worker process would at start-up.
// Checkpoints are written almost at once, so a test can wait for one.
func (f *stopFixture) newMatcher(t *testing.T) *Matcher {
	t.Helper()
	m, err := NewMatcher(MatcherOptions{
		Store: f.ps, Bus: NewRedisSubscriber(f.rdb), Fees: testFees, Logger: quietLogger(),
		ReloadInterval: time.Hour, CheckpointTick: 10 * time.Millisecond, CheckpointEvery: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// run starts the matcher and returns a stop function that cancels it and waits for it to
// finish, including its shutdown checkpoint flush.
func (f *stopFixture) run(t *testing.T, m *Matcher) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	t.Cleanup(stop)
	waitFor(t, "the start-up reloads", func() bool { return m.reloads.Load() >= 2 })
	return stop
}

func (f *stopFixture) place(t *testing.T, typ papertrade.OrderType, limit, stop string, delta int32) store.PaperOrder {
	t.Helper()
	req := papertrade.OrderRequest{
		Symbol: integrationSymbol, BaseAsset: integrationBase,
		Side: papertrade.SideSell, Type: typ, Price: dec(limit), Quantity: dec("1"), TrailingDelta: delta,
	}
	if stop != "" {
		req.StopPrice = dec(stop)
	}
	res, err := f.ps.PlaceOrder(t.Context(), f.user, store.PlaceParams{
		Request: req, Filters: integrationParityFilters, Fees: testFees,
		Reference: papertrade.PriceSample{Price: dec("100"), EventTime: 1000},
	})
	if err != nil {
		t.Fatalf("place %s: %v", typ, err)
	}
	return res.Order
}

func (f *stopFixture) order(t *testing.T, id uuid.UUID) store.PaperOrder {
	t.Helper()
	orders, _, err := f.ps.ListOrders(t.Context(), f.user, false, "", 200)
	if err != nil {
		t.Fatalf("list orders: %v", err)
	}
	for _, o := range orders {
		if o.ID == id {
			return o
		}
	}
	t.Fatalf("order %s not listed", id)
	return store.PaperOrder{}
}

func (f *stopFixture) feed(m *Matcher, price string, eventTime int64) {
	m.OnSamples(context.Background(), []binance.PriceSample{{Symbol: integrationSymbol, Price: dec(price), EventTime: eventTime}})
}

// Spec: "Stop-loss sell triggers on touch", then fills. The 95 limit equals the stop, so the
// order is not marketable against the touch: it converts, stays indexed as working, and fills
// as maker on the next trade through 95.
func TestMatcherIntegrationStopTriggersOnTouchThenFills(t *testing.T) {
	f := newStopFixture(t)
	f.run(t, f.m)
	order := f.place(t, papertrade.TypeStopLossLimit, "95", "95", 0)
	if err := f.m.reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}

	f.feed(f.m, "95", 2000)
	waitFor(t, "the trigger", func() bool {
		r, ok := f.m.refOf(order.ID)
		return ok && r.WorkingTime == 2000 && !f.m.isPending(order.ID)
	})
	if o := f.order(t, order.ID); o.Status != papertrade.StatusNew || o.WorkingTime == nil || *o.WorkingTime != 2000 {
		t.Fatalf("after the touch: %+v, want NEW and working since 2000", o)
	}

	f.feed(f.m, "95.01", 3000)
	waitFor(t, "the fill", func() bool { return f.order(t, order.ID).Status == papertrade.StatusFilled })
	fills, _, err := f.ps.ListFills(t.Context(), f.user, "", 10)
	if err != nil || len(fills) == 0 || fills[0].OrderID != order.ID {
		t.Fatalf("fills %+v, %v; want the stop's fill first", fills, err)
	}
	if !fills[0].Price.Equal(dec("95")) || fills[0].Liquidity != papertrade.LiquidityMaker {
		t.Fatalf("fill %s %s, want 95 MAKER", fills[0].Price, fills[0].Liquidity)
	}
	waitFor(t, "the index to drop the filled order", func() bool { return !f.m.indexed(order.ID) })
}

// Spec: "Trailing sell follows the price up": 100, 120, then 118.80 (a 1% pullback) triggers,
// and the 110 limit is marketable against it, so it fills at once.
func TestMatcherIntegrationStopTrailingSellAfterPullback(t *testing.T) {
	f := newStopFixture(t)
	f.run(t, f.m)
	order := f.place(t, papertrade.TypeStopLossLimit, "110", "", 100)
	if err := f.m.reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}

	f.feed(f.m, "100", 2000)
	f.feed(f.m, "120", 3000)
	f.feed(f.m, "118.81", 4000)
	if o := f.order(t, order.ID); o.Status != papertrade.StatusNew || o.WorkingTime != nil {
		t.Fatalf("before the full pullback: %+v, want untriggered", o)
	}
	f.feed(f.m, "118.80", 5000)
	waitFor(t, "the trailing fill", func() bool { return f.order(t, order.ID).Status == papertrade.StatusFilled })
	o := f.order(t, order.ID)
	if o.WorkingTime == nil || *o.WorkingTime != 5000 || !o.TrailingExtreme.Decimal.Equal(dec("120")) || *o.TrailingTime != 2000 {
		t.Fatalf("filled order %+v, want working since 5000 from a 120 high tracked since 2000", o)
	}
}

// Spec: "Tracked extreme survives a worker restart". The first matcher tracks a 120 high and
// checkpoints it; a second matcher, built fresh as after a restart, resumes from it, so a
// pullback to 118.80 triggers. Without the checkpoint it would seed at 118.80 and wait.
func TestMatcherIntegrationStopTrailingResumesAfterRestart(t *testing.T) {
	f := newStopFixture(t)
	stopFirst := f.run(t, f.m)
	order := f.place(t, papertrade.TypeStopLossLimit, "110", "", 100)
	if err := f.m.reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	f.feed(f.m, "100", 2000)
	f.feed(f.m, "120", 3000)
	waitFor(t, "the checkpoint", func() bool {
		o := f.order(t, order.ID)
		return o.TrailingExtreme.Valid && o.TrailingExtreme.Decimal.Equal(dec("120"))
	})
	stopFirst()

	second := f.newMatcher(t)
	f.run(t, second)
	f.feed(second, "118.80", 5000)
	waitFor(t, "the trigger after the restart", func() bool { return f.order(t, order.ID).Status == papertrade.StatusFilled })
	if o := f.order(t, order.ID); !o.TrailingExtreme.Decimal.Equal(dec("120")) || *o.TrailingExtremeTime != 3000 {
		t.Fatalf("filled order extreme %v@%v, want the checkpointed 120@3000", o.TrailingExtreme, *o.TrailingExtremeTime)
	}
}
