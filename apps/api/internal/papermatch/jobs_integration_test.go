//go:build integration

package papermatch

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// The equity job against the docker-compose Postgres:
//
//	cd apps/api && go test -race -tags=integration -run TestJobsIntegration ./internal/papermatch/...

// A deposit between two hourly runs moves the later snapshot's equity and net deposits by the
// same amount, so the PnL of the two points is identical. A reset then zeroes the baseline and
// hides both points.
func TestJobsIntegrationDepositBetweenSnapshotsLeavesPnLUnchanged(t *testing.T) {
	ps, db, _ := integrationStores(t)
	ctx := t.Context()
	user := "test-papermatch-" + uuid.NewString()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM user_settings WHERE clerk_user_id = $1`, user)
	})
	if _, err := ps.EnsureAccount(ctx, user, dec("10000")); err != nil {
		t.Fatalf("ensure account: %v", err)
	}
	// The job values every active account in the database; no prices are needed because this
	// account holds only USDT, and other accounts' marks do not matter here.
	j := NewJobs(JobsOptions{Store: ps, Prices: &fakePrices{}, Logger: quietLogger(), StaleAfter: 10 * time.Second})

	t0 := time.Now().Add(-2 * time.Hour)
	t1 := t0.Add(time.Hour)
	if _, err := j.SnapshotEquity(ctx, t0); err != nil {
		t.Fatalf("first snapshot run: %v", err)
	}
	if _, err := ps.Deposit(ctx, user, store.DepositParams{
		Amount:    dec("5000"),
		ClientRef: "hourly",
		Limits:    papertrade.DepositLimits{TopupMax: dec("100000"), BalanceCap: dec("1000000")},
	}); err != nil {
		t.Fatalf("deposit: %v", err)
	}
	if _, err := j.SnapshotEquity(ctx, t1); err != nil {
		t.Fatalf("second snapshot run: %v", err)
	}

	from, to := t0.Truncate(time.Hour).Add(-time.Minute), t1.Add(time.Minute)
	points, err := ps.EquityRange(ctx, user, from, to)
	if err != nil || len(points) != 2 {
		t.Fatalf("equity range = %+v (err %v), want two points", points, err)
	}
	for i, want := range []struct{ equity, deposits string }{{"10000", "0"}, {"15000", "5000"}} {
		p := points[i]
		if !p.Equity.Equal(dec(want.equity)) || !p.NetDeposits.Equal(dec(want.deposits)) {
			t.Errorf("point %d equity/net deposits = %s/%s, want %s/%s", i, p.Equity, p.NetDeposits, want.equity, want.deposits)
		}
		if !p.PnL.IsZero() {
			t.Errorf("point %d PnL = %s, want 0: the deposit is not profit", i, p.PnL)
		}
	}

	if _, err := ps.ResetAccount(ctx, user, dec("10000")); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if points, err := ps.EquityRange(ctx, user, from, to); err != nil || len(points) != 0 {
		t.Errorf("equity after reset = %+v (err %v), want the earlier epoch hidden", points, err)
	}
}
