package paperfuturesmatch

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

type fakeJobStore struct {
	wallets []store.FuturesWalletSnapshot
	written map[uuid.UUID][2]decimal.Decimal
}

func (f *fakeJobStore) ActiveWallets(_ context.Context, after uuid.UUID, _ int) ([]store.FuturesWalletSnapshot, error) {
	if after != uuid.Nil {
		return nil, nil
	}
	return f.wallets, nil
}

func (f *fakeJobStore) InsertEquitySnapshot(_ context.Context, id uuid.UUID, _ int32, _ time.Time, equity, netTransfers decimal.Decimal) error {
	if f.written == nil {
		f.written = map[uuid.UUID][2]decimal.Decimal{}
	}
	f.written[id] = [2]decimal.Decimal{equity, netTransfers}
	return nil
}

func (f *fakeJobStore) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

type fakeMarks map[string]prices.Mark

func (m fakeMarks) GetMarks(context.Context, []string) (map[string]prices.Mark, error) { return m, nil }

func TestSnapshotValuesPositionsAtFreshMarks(t *testing.T) {
	now := time.UnixMilli(10_000_000)
	fresh, stale := uuid.New(), uuid.New()
	long := store.FuturesPosition{Symbol: "BTCUSDT", Side: paperfutures.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("10"), Leverage: 10}
	st := &fakeJobStore{wallets: []store.FuturesWalletSnapshot{
		{AccountID: fresh, Balance: d("50"), Locked: d("5"), NetTransfers: d("100"), Positions: []store.FuturesPosition{long}},
		{AccountID: stale, Balance: d("50"), Locked: d("0"), NetTransfers: d("100"), Positions: []store.FuturesPosition{{
			Symbol: "ETHUSDT", Side: paperfutures.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("10"), Leverage: 10,
		}}},
	}}
	marks := fakeMarks{
		"BTCUSDT": {MarkPrice: d("105"), EventTime: now.UnixMilli() - 1_000},
		"ETHUSDT": {MarkPrice: d("200"), EventTime: now.UnixMilli() - 60_000},
	}
	jobs := NewJobs(JobsOptions{Store: st, Marks: marks, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), StaleAfter: 10 * time.Second})

	stats := jobs.Snapshot(context.Background(), now)
	if stats.Written != 2 || stats.StaleMarks != 1 || stats.Errors != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	// 50 + 5 locked + (10 margin + 5 uPnL).
	if got := st.written[fresh][0]; !got.Equal(d("70")) {
		t.Errorf("fresh wallet equity = %s, want 70", got)
	}
	// A stale mark values the position at its margin, not at the stale price's 110.
	if got := st.written[stale][0]; !got.Equal(d("60")) {
		t.Errorf("stale wallet equity = %s, want 60", got)
	}
	if got := st.written[fresh][1]; !got.Equal(d("100")) {
		t.Errorf("net transfers = %s, want 100", got)
	}
}
