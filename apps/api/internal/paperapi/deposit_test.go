package paperapi

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

var testDepositID = uuid.MustParse("44444444-4444-4444-4444-444444444444")

func newDeposit(amount string) store.PaperDeposit {
	return store.PaperDeposit{ID: testDepositID, ClientRef: "ref-1", Amount: dec(amount), CreatedAt: testNow}
}

// ---- POST /account/deposit ------------------------------------------------------------

func TestDepositCreatesAndReturnsTheDeposit(t *testing.T) {
	ev := newEnv(t)
	ev.store.depositFn = func(owner string, p store.DepositParams) (store.DepositResult, error) {
		if owner != testOwner {
			t.Errorf("Deposit owner = %q, want the session's %q", owner, testOwner)
		}
		return store.DepositResult{Deposit: newDeposit("5000.25"), Created: true}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/account/deposit", testOwner, `{"amount":"5000.25","clientRef":"ref-1"}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	body := res.json(t)
	if body["simulated"] != true || body["id"] != testDepositID.String() || body["clientRef"] != "ref-1" ||
		body["amount"] != "5000.25" || body["createdAt"] == nil {
		t.Errorf("body = %v, want the simulated deposit with its amount as a string", body)
	}

	if len(ev.store.deposited) != 1 {
		t.Fatalf("store saw %d deposits, want 1", len(ev.store.deposited))
	}
	got := ev.store.deposited[0]
	if !got.Amount.Equal(dec("5000.25")) || got.ClientRef != "ref-1" {
		t.Errorf("store params = %+v, want amount 5000.25 and clientRef ref-1", got)
	}
	// The caps are server policy, taken from configuration and never from the request.
	if !got.Limits.TopupMax.Equal(dec("100000")) || !got.Limits.BalanceCap.Equal(dec("1000000")) {
		t.Errorf("limits = %+v, want the configured 100000 / 1000000", got.Limits)
	}
}

func TestDepositWithoutAClientRefLeavesItToTheStore(t *testing.T) {
	ev := newEnv(t)
	ev.store.depositFn = func(string, store.DepositParams) (store.DepositResult, error) {
		return store.DepositResult{Deposit: newDeposit("1"), Created: true}, nil
	}
	if res := ev.do(http.MethodPost, "/v1/paper/account/deposit", testOwner, `{"amount":"1"}`); res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", res.Code, res.Body)
	}
	if got := ev.store.deposited[0].ClientRef; got != "" {
		t.Errorf("clientRef = %q, want empty so the store generates one", got)
	}
}

func TestDepositReplayReturns200WithTheOriginal(t *testing.T) {
	ev := newEnv(t)
	ev.store.depositFn = func(string, store.DepositParams) (store.DepositResult, error) {
		return store.DepositResult{Deposit: newDeposit("5000"), Created: false}, nil
	}

	res := ev.do(http.MethodPost, "/v1/paper/account/deposit", testOwner, `{"amount":"5000","clientRef":"ref-1"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("replay status = %d, want 200; body %s", res.Code, res.Body)
	}
	if body := res.json(t); body["id"] != testDepositID.String() || body["amount"] != "5000" {
		t.Errorf("replay body = %v, want the original deposit", body)
	}
}

func TestDepositRejectsMalformedRequests(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ``},
		{"not JSON", `amount=5`},
		{"an array", `[]`},
		{"two objects", `{"amount":"5"}{"amount":"6"}`},
		{"unknown field", `{"amount":"5","ammount":"6"}`},
		{"a client-supplied owner", `{"amount":"5","userId":"user_b"}`},
		{"missing amount", `{"clientRef":"ref-1"}`},
		{"null amount", `{"amount":null}`},
		{"amount as a JSON number", `{"amount":5}`},
		{"empty amount", `{"amount":""}`},
		{"zero amount", `{"amount":"0"}`},
		{"zero with decimals", `{"amount":"0.000"}`},
		{"negative amount", `{"amount":"-5"}`},
		{"exponent", `{"amount":"1e3"}`},
		{"leading plus", `{"amount":"+5"}`},
		{"leading space", `{"amount":" 5"}`},
		{"comma", `{"amount":"1,000"}`},
		{"more than 18 decimals", `{"amount":"1.0000000000000000001"}`},
		{"more than 20 integer digits", `{"amount":"123456789012345678901"}`},
		{"empty clientRef", `{"amount":"5","clientRef":""}`},
		{"clientRef with spaces", `{"amount":"5","clientRef":"has space"}`},
		{"clientRef over 64 characters", `{"amount":"5","clientRef":"` + strings.Repeat("a", 65) + `"}`},
		{"clientRef as a number", `{"amount":"5","clientRef":7}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			res := ev.do(http.MethodPost, "/v1/paper/account/deposit", testOwner, tt.body)
			if res.Code != http.StatusBadRequest || res.errorCode(t) != "PAPER_INVALID_ORDER" {
				t.Errorf("= %d %s, want 400 PAPER_INVALID_ORDER", res.Code, res.Body)
			}
			if len(ev.store.deposited) != 0 {
				t.Error("a malformed deposit reached the store")
			}
		})
	}
}

func TestDepositOversizedBodyKeeps413(t *testing.T) {
	ev := newEnv(t)
	huge := `{"amount":"5","clientRef":"` + strings.Repeat("a", 1<<20) + `"}`
	res := ev.do(http.MethodPost, "/v1/paper/account/deposit", testOwner, huge)
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413; body %.200s", res.Code, res.Body)
	}
}

func TestDepositMapsStoreErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{
			name:       "over a limit keeps its figures",
			err:        &papertrade.Error{Code: papertrade.ErrDepositLimit.Code, Message: "deposit 20000 USDT would exceed the limit"},
			wantStatus: http.StatusBadRequest, wantCode: "PAPER_DEPOSIT_LIMIT", wantMsg: "deposit 20000 USDT would exceed the limit",
		},
		{
			name:       "clientRef reuse",
			err:        &papertrade.Error{Code: papertrade.ErrInvalidOrder.Code, Message: "clientRef was already used before the account was reset"},
			wantStatus: http.StatusBadRequest, wantCode: "PAPER_INVALID_ORDER", wantMsg: "clientRef was already used before the account was reset",
		},
		{
			name:       "a wrapped rejection",
			err:        errors.Join(errors.New("context"), papertrade.ErrDepositLimit),
			wantStatus: http.StatusBadRequest, wantCode: "PAPER_DEPOSIT_LIMIT",
		},
		{name: "a database failure is a generic 500", err: errors.New("db down: secret-detail"), wantStatus: http.StatusInternalServerError},
		{name: "unusable limits are a server fault", err: errors.New("papertrade: invalid deposit limits"), wantStatus: http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.store.depositFn = func(string, store.DepositParams) (store.DepositResult, error) {
				return store.DepositResult{}, tt.err
			}
			res := ev.do(http.MethodPost, "/v1/paper/account/deposit", testOwner, `{"amount":"20000"}`)
			if res.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", res.Code, tt.wantStatus, res.Body)
			}
			if strings.Contains(res.Body, "secret-detail") {
				t.Errorf("internal cause leaked to the client: %s", res.Body)
			}
			if tt.wantCode != "" && res.errorCode(t) != tt.wantCode {
				t.Errorf("error code = %q, want %q", res.errorCode(t), tt.wantCode)
			}
			if tt.wantMsg != "" {
				errBody, _ := res.json(t)["error"].(map[string]any)
				if errBody["message"] != tt.wantMsg {
					t.Errorf("message = %v, want %q", errBody["message"], tt.wantMsg)
				}
			}
		})
	}
}

// ---- the account view and the feed carry the deposit state -----------------------------

func TestGetAccountReportsTheDepositAllowance(t *testing.T) {
	tests := []struct {
		name          string
		cfg           papertrade.DepositLimits
		net           string
		wantTopupMax  string
		wantRemaining string
	}{
		{"fresh epoch", papertrade.DepositLimits{TopupMax: dec("100000"), BalanceCap: dec("1000000")}, "0", "100000", "990000"},
		{"after top-ups", papertrade.DepositLimits{TopupMax: dec("100000"), BalanceCap: dec("1000000")}, "5000", "100000", "985000"},
		{"remaining is not capped by the request limit", papertrade.DepositLimits{TopupMax: dec("500"), BalanceCap: dec("1000000")}, "0", "500", "990000"},
		{"exactly at the cap", papertrade.DepositLimits{TopupMax: dec("100000"), BalanceCap: dec("1000000")}, "990000", "100000", "0"},
		{"never negative when the cap was lowered later", papertrade.DepositLimits{TopupMax: dec("100"), BalanceCap: dec("12000")}, "5000", "100", "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := newEnv(t)
			cfg := testConfig
			cfg.Deposit = tt.cfg
			ev.mount(cfg)
			state := accountState()
			state.Account.NetDeposits = dec(tt.net)
			ev.store.state = state

			res := ev.do(http.MethodGet, "/v1/paper/account", testOwner, "")
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", res.Code, res.Body)
			}
			body := res.json(t)
			if body["topupMax"] != tt.wantTopupMax || body["depositRemaining"] != tt.wantRemaining {
				t.Errorf("topupMax/depositRemaining = %v/%v, want the strings %s/%s",
					body["topupMax"], body["depositRemaining"], tt.wantTopupMax, tt.wantRemaining)
			}
		})
	}
}

// A reset answers with the account view too, and the allowance starts over with the epoch.
func TestResetAccountReportsAFullDepositAllowance(t *testing.T) {
	ev := newEnv(t)
	ev.store.resetState = store.PaperAccountState{
		Account:  store.PaperAccount{Epoch: 4, StartingBalance: dec("10000"), CreatedAt: testNow},
		Balances: papertrade.Balances{"USDT": {Free: dec("10000")}},
	}
	body := ev.do(http.MethodPost, "/v1/paper/account/reset", testOwner, "").json(t)
	if body["netDeposits"] != "0" || body["depositRemaining"] != "990000" || body["topupMax"] != "100000" {
		t.Errorf("reset response = %v, want netDeposits 0, depositRemaining 990000, topupMax 100000", body)
	}
}

func TestGetActivityCarriesTheDeposit(t *testing.T) {
	filled := newOrder(papertrade.StatusFilled)
	deposit := newDeposit("5000")
	ev := newEnv(t)
	ev.store.activity = []store.PaperActivity{
		{Seq: 4, Type: store.PaperActivityOrderFilled, Order: &filled, Fill: newFill(), CreatedAt: testNow},
		{Seq: 5, Type: store.PaperActivityAccountDeposit, Deposit: &deposit, CreatedAt: testNow},
	}
	ev.store.activityNext = 5

	res := ev.do(http.MethodGet, "/v1/paper/activity?after=3", testOwner, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.Code, res.Body)
	}
	entries, _ := res.json(t)["entries"].([]any)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	order, dep := entries[0].(map[string]any), entries[1].(map[string]any)
	if order["deposit"] != nil {
		t.Errorf("order entry deposit = %v, want null", order["deposit"])
	}
	if dep["type"] != "ACCOUNT_DEPOSIT" || dep["order"] != nil || dep["fill"] != nil {
		t.Errorf("deposit entry = %v, want null order and fill", dep)
	}
	d, _ := dep["deposit"].(map[string]any)
	if d["id"] != testDepositID.String() || d["amount"] != "5000" || d["clientRef"] != "ref-1" || d["simulated"] != true {
		t.Errorf("deposit = %v, want the simulated deposit with amount 5000", d)
	}
}

func TestConfigFromCarriesTheDepositLimits(t *testing.T) {
	cfg := ConfigFrom(&config.Config{
		PaperStartingBalance: dec("10000"),
		PaperPriceStaleAfter: 10 * time.Second,
		PaperTopupMax:        dec("2500"),
		PaperBalanceCap:      dec("50000"),
	})
	if !cfg.Deposit.TopupMax.Equal(dec("2500")) || !cfg.Deposit.BalanceCap.Equal(dec("50000")) {
		t.Errorf("Deposit limits = %+v, want 2500 / 50000", cfg.Deposit)
	}
}
