//go:build integration

package adminapi

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth/authtest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

type noPrices struct{}

func (noPrices) Get(context.Context, string) (prices.Sample, bool, error) {
	return prices.Sample{}, false, nil
}
func (noPrices) GetMany(context.Context, []string) (map[string]prices.Sample, error) {
	return map[string]prices.Sample{}, nil
}

// Through the real paper handler and Postgres: an admin reset moves the target's epoch and
// not the admin's, and an admin read for a user with no paper account creates none.
func TestAdminPaperResetActsOnTarget_Integration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://tfl:tfl@localhost:55432/tfl?sslmode=disable"
	}
	ctx := context.Background()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Skipf("postgres unreachable: %v", err)
	}
	t.Cleanup(db.Close)

	suffix := time.Now().UnixNano()
	admin := fmt.Sprintf("user_itadmin%d", suffix)
	target := fmt.Sprintf("user_ittarget%d", suffix)
	bare := fmt.Sprintf("user_itbare%d", suffix)
	accounts := store.NewAccountStore(db)
	paper := store.NewPaperStore(db)
	start := decimal.NewFromInt(10000)
	for _, owner := range []string{admin, target} {
		if err := accounts.EnsureUserSettings(ctx, owner); err != nil {
			t.Fatal(err)
		}
		if _, err := paper.EnsureAccount(ctx, owner, start); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, owner := range []string{admin, target, bare} {
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM user_settings WHERE clerk_user_id = $1`, owner)
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM admin_audit_log WHERE target = $1`, owner)
		}
	})

	e := httpx.NewEcho(slog.New(slog.NewTextHandler(io.Discard, nil)))
	g := httpx.V1(e).Group("", authtest.OwnerMiddleware(admin))
	New(Options{
		AdminIDs: []string{admin},
		Store:    store.NewAdminStore(db),
		Clerk:    &fakeClerk{calls: &calls{}, known: map[string]bool{target: true, admin: true, bare: true}},
		Reused: Reused{Paper: paperapi.New(paperapi.Options{
			Store: paper, Prices: noPrices{}, Config: paperapi.Config{StartingBalance: start},
		})},
	}).Register(g)
	h := &harness{e: e}

	epoch := func(owner string) int {
		var v int
		if err := db.Pool.QueryRow(ctx, `SELECT epoch FROM paper_accounts WHERE clerk_user_id = $1`, owner).Scan(&v); err != nil {
			t.Fatalf("epoch(%s): %v", owner, err)
		}
		return v
	}
	beforeTarget, beforeAdmin := epoch(target), epoch(admin)

	if rec := h.do(http.MethodPost, "/v1/admin/users/"+target+"/paper/account/reset", ""); rec.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body.String())
	}
	if got := epoch(target); got != beforeTarget+1 {
		t.Errorf("target epoch = %d, want %d", got, beforeTarget+1)
	}
	if got := epoch(admin); got != beforeAdmin {
		t.Errorf("admin epoch moved to %d, want %d", got, beforeAdmin)
	}
	var audits int
	if err := db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM admin_audit_log WHERE target = $1 AND actor = $2 AND action = 'paper.reset'`,
		target, admin).Scan(&audits); err != nil || audits != 1 {
		t.Errorf("audit rows = %d, %v; want 1", audits, err)
	}

	if rec := h.do(http.MethodGet, "/v1/admin/users/"+bare+"/paper/account", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("read without an account = %d, want 404", rec.Code)
	}
	var created int
	if err := db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM paper_accounts WHERE clerk_user_id = $1`, bare).Scan(&created); err != nil || created != 0 {
		t.Errorf("admin read created %d paper accounts (err %v), want none", created, err)
	}
}
