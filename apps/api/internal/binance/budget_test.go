package binance_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// testRedis connects to a throwaway database on the local Redis.
//
// Skipped rather than failed when Redis is absent, so `go test ./...` still works on a
// machine without the compose stack up. The parity that matters — that the budget is
// genuinely shared — cannot be demonstrated against a fake, which is why these tests use a
// real server rather than a mock.
func testRedis(t *testing.T) *redis.Client {
	t.Helper()

	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		addr = "localhost:56379"
	}

	client := redis.NewClient(&redis.Options{Addr: addr, DB: 15})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		t.Skipf("redis unavailable at %s (%v); run `docker compose up -d`", addr, err)
	}

	if err := client.FlushDB(context.Background()).Err(); err != nil {
		t.Fatalf("flush test db: %v", err)
	}
	t.Cleanup(func() {
		_ = client.FlushDB(context.Background())
		_ = client.Close()
	})
	return client
}

// fixedClock lets a test advance the rolling window without sleeping through it.
type fixedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fixedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newBudget(t *testing.T, client *redis.Client, clock *fixedClock, ceiling int) *binance.Budget {
	t.Helper()
	return binance.NewBudget(client, binance.BudgetOptions{
		Ceiling: ceiling,
		Now:     clock.Now,
		// Waiting is simulated: the test advances the clock instead of sleeping.
		Sleep: func(ctx context.Context, d time.Duration) error {
			clock.Advance(d)
			return ctx.Err()
		},
	})
}

func TestBudgetEnforcesTheCeiling(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	budget := newBudget(t, client, clock, 100)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		release, err := budget.Acquire(ctx, 20)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		release()
	}

	state := budget.State(ctx)
	if state.UsedWeight != 100 {
		t.Fatalf("UsedWeight = %d, want 100", state.UsedWeight)
	}

	// The sixth would exceed the ceiling, so it must wait for weight to age out rather
	// than being sent.
	before := clock.Now()
	release, err := budget.Acquire(ctx, 20)
	if err != nil {
		t.Fatalf("acquire after ceiling: %v", err)
	}
	release()

	if !clock.Now().After(before) {
		t.Error("the over-ceiling request was granted without waiting")
	}
}

// The budget is shared or it is nothing: two processes each holding their own window would
// spend double the ceiling against a per-IP limit.
func TestBudgetIsSharedAcrossProcesses(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	ctx := context.Background()

	processA := newBudget(t, client, clock, 100)
	processB := newBudget(t, client, clock, 100)

	for i := 0; i < 4; i++ {
		release, err := processA.Acquire(ctx, 20)
		if err != nil {
			t.Fatalf("A acquire %d: %v", i, err)
		}
		release()
	}

	// B must see the 80 weight A already spent.
	if used := processB.State(ctx).UsedWeight; used != 80 {
		t.Fatalf("process B sees UsedWeight = %d, want 80", used)
	}

	before := clock.Now()
	release, err := processB.Acquire(ctx, 40)
	if err != nil {
		t.Fatalf("B acquire: %v", err)
	}
	release()

	if !clock.Now().After(before) {
		t.Error("process B spent weight process A had already reserved")
	}
}

// A restart mid-window must resume with the weight already spent, not from zero — that is
// the difference between surviving a deploy and earning a ban right after one.
func TestBudgetSurvivesRestartMidWindow(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	ctx := context.Background()

	before := newBudget(t, client, clock, 100)
	for i := 0; i < 4; i++ {
		release, err := before.Acquire(ctx, 20)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		release()
	}

	// A fresh instance stands in for the restarted process.
	after := newBudget(t, client, clock, 100)
	if used := after.State(ctx).UsedWeight; used != 80 {
		t.Fatalf("after restart UsedWeight = %d, want 80", used)
	}
}

func TestBudgetWindowRolls(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	budget := newBudget(t, client, clock, 100)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		release, err := budget.Acquire(ctx, 20)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		release()
	}

	clock.Advance(61 * time.Second)

	if used := budget.State(ctx).UsedWeight; used != 0 {
		t.Fatalf("UsedWeight = %d after the window rolled, want 0", used)
	}
}

// Concurrency is where a check-then-reserve implementation fails: every caller reads "there
// is room" before any of them writes. If the reservation is not atomic, this over-admits.
func TestConcurrentAcquiresNeverExceedTheCeiling(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const ceiling = 100
	const weight = 10
	const callers = 60

	// errWouldWait turns "you must wait" into an immediate failure, so the test measures
	// exactly how many callers the budget admits rather than how the clock advances.
	errWouldWait := errors.New("would wait")

	newContending := func() *binance.Budget {
		return binance.NewBudget(client, binance.BudgetOptions{
			Ceiling: ceiling,
			Now:     clock.Now,
			Sleep:   func(context.Context, time.Duration) error { return errWouldWait },
		})
	}

	// Several instances, as several processes would be.
	budgets := []*binance.Budget{newContending(), newContending(), newContending()}

	var granted atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			release, err := budgets[i%len(budgets)].Acquire(ctx, weight)
			if err == nil {
				granted.Add(1)
				release()
			}
		}(i)
	}
	wg.Wait()

	// Exactly ceiling/weight callers may be admitted. More means the reservation was not
	// atomic and several callers each read "there is room" before any of them wrote.
	wantGranted := ceiling / weight
	if int(granted.Load()) != wantGranted {
		t.Errorf("granted = %d, want exactly %d", granted.Load(), wantGranted)
	}

	used := budgets[0].State(context.Background()).UsedWeight
	if used > ceiling {
		t.Fatalf("UsedWeight = %d, over the ceiling of %d", used, ceiling)
	}
	if int(granted.Load())*weight != used {
		t.Errorf("granted %d requests worth %d weight, but the window records %d",
			granted.Load(), int(granted.Load())*weight, used)
	}
}

func TestBackoffPausesEveryProcess(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	ctx := context.Background()

	processA := newBudget(t, client, clock, 1000)
	processB := newBudget(t, client, clock, 1000)

	processA.Backoff(ctx, 30*time.Second)

	state := processB.State(ctx)
	if state.BackoffUntil == 0 {
		t.Fatal("process B does not see the backoff process A published")
	}

	before := clock.Now()
	release, err := processB.Acquire(ctx, 10)
	if err != nil {
		t.Fatalf("acquire during backoff: %v", err)
	}
	release()

	if waited := clock.Now().Sub(before); waited < 30*time.Second {
		t.Errorf("process B waited %s, want at least the 30s backoff", waited)
	}
}

// A short backoff arriving after a long one must not shorten the pause — that is the
// opposite of what a rate-limit response is asking for.
func TestBackoffOnlyEverMovesLater(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	budget := newBudget(t, client, clock, 1000)
	ctx := context.Background()

	budget.Backoff(ctx, 60*time.Second)
	longDeadline := budget.State(ctx).BackoffUntil

	budget.Backoff(ctx, 1*time.Second)

	if got := budget.State(ctx).BackoffUntil; got != longDeadline {
		t.Errorf("BackoffUntil = %d after a shorter backoff, want the longer %d", got, longDeadline)
	}
}

// Waiting for a request that can never fit would block forever.
func TestWeightAboveTheCeilingFailsFast(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	budget := newBudget(t, client, clock, 50)

	_, err := budget.Acquire(context.Background(), 80)
	if !errors.Is(err, binance.ErrWeightExceedsCeiling) {
		t.Fatalf("err = %v, want ErrWeightExceedsCeiling", err)
	}
}

// Losing Redis degrades the budget to a local window rather than taking the screener
// offline: the cache holds no authoritative data, and the ingestion worker is
// single-instance, so a per-process window is a safe fallback.
func TestBudgetDegradesWhenRedisIsUnreachable(t *testing.T) {
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	unreachable := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond})
	defer func() { _ = unreachable.Close() }()

	budget := newBudget(t, unreachable, clock, 100)
	ctx := context.Background()

	release, err := budget.Acquire(ctx, 20)
	if err != nil {
		t.Fatalf("acquire with redis down: %v", err)
	}
	release()

	state := budget.State(ctx)
	if !state.Degraded {
		t.Error("Degraded = false with redis unreachable")
	}
	if state.UsedWeight != 20 {
		t.Errorf("UsedWeight = %d, want the local fallback to have recorded 20", state.UsedWeight)
	}
}

func TestInFlightCountDoesNotGoNegativeOnAbandonedAcquires(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	budget := newBudget(t, client, clock, 50)
	ctx := context.Background()

	// Every one of these fails before weight is granted.
	for i := 0; i < 5; i++ {
		if _, err := budget.Acquire(ctx, 80); err == nil {
			t.Fatal("expected an over-ceiling failure")
		}
	}

	if inFlight := budget.State(ctx).InFlight; inFlight != 0 {
		t.Errorf("InFlight = %d after failed acquires, want 0", inFlight)
	}
}
