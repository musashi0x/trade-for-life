//go:build integration

package papermatch

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// These drive the matcher against the docker-compose Postgres and Redis:
//
//	cd apps/api && go test -race -tags=integration -run TestMatcherIntegration ./internal/papermatch/...
//
// The symbol is unique to this file so the delisting step, which cancels every open order
// on it, cannot touch orders other packages' integration tests place concurrently.
const (
	integrationSymbol = "ZZMATCHUSDT"
	integrationBase   = "ZZMATCH"
)

func integrationStores(t *testing.T) (*store.PaperStore, *store.DB, *redis.Client) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable"
	}
	db, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Skipf("postgres unreachable: %v", err)
	}
	t.Cleanup(db.Close)

	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		addr = "localhost:56379"
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = rdb.Close() })
	if err := rdb.Ping(t.Context()).Err(); err != nil {
		t.Skipf("redis unreachable: %v", err)
	}
	return store.NewPaperStore(db), db, rdb
}

func placeRestingBuy(t *testing.T, s *store.PaperStore, user, limit string) store.PaperOrder {
	t.Helper()
	res, err := s.PlaceOrder(t.Context(), user, store.PlaceParams{
		Request: papertrade.OrderRequest{
			Symbol: integrationSymbol, BaseAsset: integrationBase,
			Side: papertrade.SideBuy, Type: papertrade.TypeLimit,
			Price: dec(limit), Quantity: dec("1"),
		},
		Filters: papertrade.Filters{
			TickSize: dec("0.01"), StepSize: dec("0.001"), MinQty: dec("0.001"), MinNotional: dec("5"),
		},
		Fees:      testFees,
		Reference: papertrade.PriceSample{Price: dec("100"), EventTime: 1000},
	})
	if err != nil {
		t.Fatalf("place: %v", err)
	}
	if res.Order.Status != papertrade.StatusNew {
		t.Fatalf("placed order status %s, want NEW", res.Order.Status)
	}
	return res.Order
}

func orderStatus(t *testing.T, s *store.PaperStore, user string, id uuid.UUID) papertrade.OrderStatus {
	t.Helper()
	orders, _, err := s.ListOrders(t.Context(), user, false, "", 200)
	if err != nil {
		t.Fatalf("list orders: %v", err)
	}
	for _, o := range orders {
		if o.ID == id {
			return o.Status
		}
	}
	t.Fatalf("order %s not listed", id)
	return ""
}

func TestMatcherIntegrationFillAndDelist(t *testing.T) {
	ps, db, rdb := integrationStores(t)
	user := "test-papermatch-" + uuid.NewString()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM user_settings WHERE clerk_user_id = $1`, user)
	})
	if _, err := ps.EnsureAccount(t.Context(), user, dec("10000")); err != nil {
		t.Fatalf("ensure account: %v", err)
	}

	m, err := NewMatcher(MatcherOptions{
		Store: ps, Bus: NewRedisSubscriber(rdb), Fees: testFees, Logger: quietLogger(),
		ReloadInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		m.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})
	waitFor(t, "the start-up reloads", func() bool { return m.reloads.Load() >= 2 })

	// An order announced over the bus is matched and filled through the real store.
	filled := placeRestingBuy(t, ps, user, "50")
	ref := store.OpenOrderRef{
		OrderID: filled.ID, AccountID: filled.AccountID, Symbol: filled.Symbol, Side: filled.Side,
		Price: filled.Price.Decimal, Quantity: filled.Quantity, AcceptedPriceTime: filled.AcceptedPriceTime,
	}
	if err := paperbus.Publish(t.Context(), rdb, paperbus.Message{Op: paperbus.OpAdd, Order: ref}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	waitFor(t, "the bus add", func() bool { return m.indexed(filled.ID) })

	m.OnSamples(ctx, []binance.PriceSample{{Symbol: integrationSymbol, Price: dec("49.5"), EventTime: 2000}})
	waitFor(t, "the fill", func() bool { return m.fills.Load() == 1 && !m.indexed(filled.ID) })
	if got := orderStatus(t, ps, user, filled.ID); got != papertrade.StatusFilled {
		t.Fatalf("order status %s, want FILLED", got)
	}

	// A second resting order on the same symbol is cancelled when the symbol retires.
	resting := placeRestingBuy(t, ps, user, "40")
	if err := m.reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !m.indexed(resting.ID) {
		t.Fatal("reload did not index the resting order")
	}
	m.OnUniverseRefreshed(t.Context(), nil, []string{integrationSymbol})
	waitFor(t, "the delisting cancel", func() bool {
		return orderStatus(t, ps, user, resting.ID) == papertrade.StatusCanceled
	})
	if m.indexed(resting.ID) {
		t.Fatal("a cancelled order stayed indexed")
	}

	state, err := ps.AccountState(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	if usdt := state.Balances.Get(papertrade.QuoteAsset); !usdt.Locked.IsZero() {
		t.Fatalf("locked USDT %s after fill and cancel, want 0", usdt.Locked)
	}
	if base := state.Balances.Get(integrationBase); !base.Free.Equal(dec("1")) {
		t.Fatalf("free %s %s, want 1", integrationBase, base.Free)
	}
}
