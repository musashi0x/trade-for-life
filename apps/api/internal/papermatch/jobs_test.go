package papermatch

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// fakeClock is stepped by the test: each After call is handed to the test on waits, and
// fires only when the test sends on it.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan fakeWait
}

type fakeWait struct {
	d  time.Duration
	ch chan time.Time
}

func newFakeClock(now time.Time) *fakeClock {
	// Buffered so a Run being cancelled never blocks registering its last wait.
	return &fakeClock{now: now, waits: make(chan fakeWait, 16)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.waits <- fakeWait{d: d, ch: ch}
	return ch
}

// next takes the pending wait, checks its length, moves the clock past it and fires it.
func (c *fakeClock) next(t *testing.T, want time.Duration) {
	t.Helper()
	select {
	case w := <-c.waits:
		if w.d != want {
			t.Fatalf("waited %v, want %v", w.d, want)
		}
		c.mu.Lock()
		c.now = c.now.Add(w.d)
		now := c.now
		c.mu.Unlock()
		w.ch <- now
	case <-time.After(2 * time.Second):
		t.Fatal("Run never waited")
	}
}

type snapshotWrite struct {
	accountID   uuid.UUID
	epoch       int32
	takenAt     time.Time
	equity      decimal.Decimal
	netDeposits decimal.Decimal
}

type fakeJobStore struct {
	mu        sync.Mutex
	accounts  []store.AccountBalances // sorted by AccountID
	pageCalls []uuid.UUID
	since     []time.Time
	limits    []int
	writes    []snapshotWrite
	writeErr  func(uuid.UUID) error
	prunes    []time.Time
	pruneErr  error
	pruned    chan struct{}
	written   chan struct{}
}

func (f *fakeJobStore) ActiveAccountBalances(
	_ context.Context, since time.Time, afterID uuid.UUID, limit int,
) ([]store.AccountBalances, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageCalls = append(f.pageCalls, afterID)
	f.since = append(f.since, since)
	f.limits = append(f.limits, limit)
	var page []store.AccountBalances
	for _, a := range f.accounts {
		if bytes.Compare(a.AccountID[:], afterID[:]) > 0 && len(page) < limit {
			page = append(page, a)
		}
	}
	return page, nil
}

func (f *fakeJobStore) InsertEquitySnapshot(
	_ context.Context, accountID uuid.UUID, epoch int32, takenAt time.Time, equity, netDeposits, _ decimal.Decimal,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		if err := f.writeErr(accountID); err != nil {
			return err
		}
	}
	f.writes = append(f.writes, snapshotWrite{accountID, epoch, takenAt, equity, netDeposits})
	if f.written != nil {
		f.written <- struct{}{}
	}
	return nil
}

func (f *fakeJobStore) Prune(_ context.Context, olderThan time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prunes = append(f.prunes, olderThan)
	if f.pruned != nil {
		f.pruned <- struct{}{}
	}
	return 7, f.pruneErr
}

type fakePrices struct {
	samples map[string]prices.Sample
	err     error
	calls   [][]string
}

func (f *fakePrices) GetMany(_ context.Context, symbols []string) (map[string]prices.Sample, error) {
	f.calls = append(f.calls, slices.Sorted(slices.Values(symbols)))
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]prices.Sample{}
	for _, s := range symbols {
		if p, ok := f.samples[s]; ok {
			out[s] = p
		}
	}
	return out, nil
}

func accountID(n byte) uuid.UUID {
	var id uuid.UUID
	id[15] = n
	return id
}

func bal(free, locked string) papertrade.Balance {
	return papertrade.Balance{Free: dec(free), Locked: dec(locked)}
}

var jobNow = time.Date(2026, 10, 6, 14, 37, 12, 0, time.UTC)

func TestSnapshotEquityPagesAndWritesEverySnapshot(t *testing.T) {
	st := &fakeJobStore{accounts: []store.AccountBalances{
		// Fresh price: 100 USDT + 1 BTC at 50000.
		// Topped up 40 this epoch: the snapshot must carry it alongside the equity.
		{AccountID: accountID(1), Epoch: 0, NetDeposits: dec("40"), Balances: papertrade.Balances{
			"USDT": bal("90", "10"), "BTC": bal("1", "0"),
		}},
		// Stale price: still marked, at its last value: 2 ETH at 1000.
		{AccountID: accountID(2), Epoch: 3, Balances: papertrade.Balances{
			"USDT": bal("0", "0"), "ETH": bal("1.5", "0.5"),
		}},
		// No price at all: valued at its USDT only. Also holds BTC, already requested.
		{AccountID: accountID(3), Epoch: 1, NetDeposits: dec("0.5"), Balances: papertrade.Balances{
			"USDT": bal("5", "0"), "DOGE": bal("100", "0"), "BTC": bal("0", "0"),
		}},
	}}
	px := &fakePrices{samples: map[string]prices.Sample{
		"BTCUSDT": {Price: dec("50000"), EventTime: jobNow.UnixMilli() - 1000},
		"ETHUSDT": {Price: dec("1000"), EventTime: jobNow.UnixMilli() - time.Hour.Milliseconds()},
	}}
	j := NewJobs(JobsOptions{
		Store: st, Prices: px, Logger: quietLogger(), StaleAfter: 10 * time.Second, PageSize: 2,
	})

	stats, err := j.SnapshotEquity(t.Context(), jobNow)
	if err != nil {
		t.Fatalf("SnapshotEquity: %v", err)
	}

	if want := (SnapshotStats{Pages: 2, Accounts: 3, Written: 3, StaleAccounts: 2}); stats != want {
		t.Fatalf("stats %+v, want %+v", stats, want)
	}
	if want := []uuid.UUID{uuid.Nil, accountID(2)}; !slices.Equal(st.pageCalls, want) {
		t.Fatalf("paged after %v, want %v", st.pageCalls, want)
	}
	for i, since := range st.since {
		if !since.Equal(jobNow.Add(-30 * 24 * time.Hour)) {
			t.Fatalf("page %d since %v, want now-30d", i, since)
		}
		if st.limits[i] != 2 {
			t.Fatalf("page %d limit %d, want 2", i, st.limits[i])
		}
	}
	// One read per page, of the symbols held there; a zero BTC balance is not held.
	if len(px.calls) != 2 ||
		!slices.Equal(px.calls[0], []string{"BTCUSDT", "ETHUSDT"}) ||
		!slices.Equal(px.calls[1], []string{"DOGEUSDT"}) {
		t.Fatalf("price reads %v, want [[BTCUSDT ETHUSDT] [DOGEUSDT]]", px.calls)
	}

	takenAt := time.Date(2026, 10, 6, 14, 0, 0, 0, time.UTC)
	want := []snapshotWrite{
		{accountID(1), 0, takenAt, dec("50100"), dec("40")},
		{accountID(2), 3, takenAt, dec("2000"), dec("0")},
		{accountID(3), 1, takenAt, dec("5"), dec("0.5")},
	}
	if len(st.writes) != len(want) {
		t.Fatalf("wrote %d snapshots, want %d", len(st.writes), len(want))
	}
	for i, w := range want {
		got := st.writes[i]
		if got.accountID != w.accountID || got.epoch != w.epoch || !got.takenAt.Equal(w.takenAt) ||
			!got.equity.Equal(w.equity) || !got.netDeposits.Equal(w.netDeposits) {
			t.Fatalf("write %d = %+v, want %+v", i, got, w)
		}
	}
}

func TestSnapshotEquityStopsWhenPricesCannotBeRead(t *testing.T) {
	st := &fakeJobStore{accounts: []store.AccountBalances{
		{AccountID: accountID(1), Balances: papertrade.Balances{"USDT": bal("1", "0"), "BTC": bal("1", "0")}},
	}}
	j := NewJobs(JobsOptions{Store: st, Prices: &fakePrices{err: errors.New("redis down")}, Logger: quietLogger()})

	if _, err := j.SnapshotEquity(t.Context(), jobNow); err == nil {
		t.Fatal("SnapshotEquity ignored a failed price read")
	}
	if len(st.writes) != 0 {
		t.Fatal("wrote snapshots valued without prices")
	}
}

func TestSnapshotEquityCarriesOnPastAFailedWrite(t *testing.T) {
	st := &fakeJobStore{
		accounts: []store.AccountBalances{
			{AccountID: accountID(1), Balances: papertrade.Balances{"USDT": bal("1", "0")}},
			{AccountID: accountID(2), Balances: papertrade.Balances{"USDT": bal("2", "0")}},
		},
		writeErr: func(id uuid.UUID) error {
			if id == accountID(1) {
				return errors.New("deadlock")
			}
			return nil
		},
	}
	j := NewJobs(JobsOptions{Store: st, Prices: &fakePrices{}, Logger: quietLogger()})

	stats, err := j.SnapshotEquity(t.Context(), jobNow)
	if err != nil {
		t.Fatalf("SnapshotEquity: %v", err)
	}
	if stats.WriteErrors != 1 || stats.Written != 1 || len(st.writes) != 1 || st.writes[0].accountID != accountID(2) {
		t.Fatalf("stats %+v writes %+v, want the second account written past the first's failure", stats, st.writes)
	}
}

func TestSnapshotEquityWithNoActiveAccounts(t *testing.T) {
	st := &fakeJobStore{}
	px := &fakePrices{}
	j := NewJobs(JobsOptions{Store: st, Prices: px, Logger: quietLogger()})

	stats, err := j.SnapshotEquity(t.Context(), jobNow)
	if err != nil || stats.Pages != 1 || stats.Accounts != 0 || len(px.calls) != 0 {
		t.Fatalf("stats %+v err %v price reads %d, want one empty page and no price read", stats, err, len(px.calls))
	}
}

func TestPruneUsesTheNinetyDayCutoff(t *testing.T) {
	st := &fakeJobStore{}
	j := NewJobs(JobsOptions{Store: st, Prices: &fakePrices{}, Logger: quietLogger()})

	deleted, err := j.Prune(t.Context(), jobNow)
	if err != nil || deleted != 7 {
		t.Fatalf("Prune = %d, %v", deleted, err)
	}
	if len(st.prunes) != 1 || !st.prunes[0].Equal(jobNow.Add(-90*24*time.Hour)) {
		t.Fatalf("prune cutoffs %v, want [now-90d]", st.prunes)
	}
}

func TestPageSizeIsCappedAtTheStoreCeiling(t *testing.T) {
	j := NewJobs(JobsOptions{PageSize: 5000})
	if j.pageSize != maxAccountPage {
		t.Fatalf("pageSize = %d, want %d", j.pageSize, maxAccountPage)
	}
}

func TestJobsRunSchedule(t *testing.T) {
	clock := newFakeClock(jobNow)
	st := &fakeJobStore{
		accounts: []store.AccountBalances{{AccountID: accountID(1), Balances: papertrade.Balances{"USDT": bal("1", "0")}}},
		pruned:   make(chan struct{}, 8),
		written:  make(chan struct{}, 8),
	}
	j := NewJobs(JobsOptions{Store: st, Prices: &fakePrices{}, Logger: quietLogger(), Clock: clock, StartDelay: 30 * time.Second})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		j.Run(ctx)
	}()

	expect := func(ch chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("no %s", what)
		}
	}
	none := func(ch chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
			t.Fatalf("unexpected %s", what)
		default:
		}
	}

	// Start: wait out the delay, then snapshot and prune once. 14:37:12 → 14:37:42.
	clock.next(t, 30*time.Second)
	expect(st.written, "start-up snapshot")
	expect(st.pruned, "start-up prune")

	// Next run is a minute past the next hour: 14:37:42 → 15:01:00.
	clock.next(t, 23*time.Minute+18*time.Second)
	expect(st.written, "hourly snapshot")

	// An hour later it snapshots again, but a day has not passed, so no prune.
	clock.next(t, time.Hour)
	expect(st.written, "second hourly snapshot")
	none(st.pruned, "prune within a day")

	// Twenty-two more hours reach 14:01 the next day, still 23h23m after the 14:37:42
	// prune; the 15:01 run after it is the first a full day later.
	for range 22 {
		clock.next(t, time.Hour)
		expect(st.written, "hourly snapshot")
	}
	none(st.pruned, "prune within a day")
	clock.next(t, time.Hour)
	expect(st.written, "hourly snapshot")
	expect(st.pruned, "daily prune")

	st.mu.Lock()
	takenAt := st.writes[1].takenAt
	st.mu.Unlock()
	if !takenAt.Equal(time.Date(2026, 10, 6, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("hourly snapshot filed at %v, want 15:00", takenAt)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestJobsRunRetriesAFailedPruneNextHour(t *testing.T) {
	clock := newFakeClock(jobNow)
	st := &fakeJobStore{pruneErr: errors.New("db down"), pruned: make(chan struct{}, 8)}
	j := NewJobs(JobsOptions{Store: st, Prices: &fakePrices{}, Logger: quietLogger(), Clock: clock})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		j.Run(ctx)
	}()

	clock.next(t, defaultStartDelay)
	<-st.pruned
	clock.next(t, 23*time.Minute+18*time.Second)
	select {
	case <-st.pruned:
	case <-time.After(2 * time.Second):
		t.Fatal("a failed prune was not retried at the next hourly run")
	}
	cancel()
	<-done
}
