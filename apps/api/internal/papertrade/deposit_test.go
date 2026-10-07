package papertrade

import (
	"errors"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

var testDepositLimits = DepositLimits{TopupMax: d("100000"), BalanceCap: d("1000000")}

func TestDepositLimits_Remaining(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		limits        DepositLimits
		starting, net string
		want          string
	}{
		{name: "fresh account", limits: testDepositLimits, starting: "10000", net: "0", want: "990000"},
		{name: "after top-ups", limits: testDepositLimits, starting: "10000", net: "400000", want: "590000"},
		{name: "exactly at the cap", limits: testDepositLimits, starting: "10000", net: "990000", want: "0"},
		{name: "never below zero", limits: testDepositLimits, starting: "10000", net: "995000", want: "0"},
		{name: "not capped by the per-request maximum", limits: DepositLimits{TopupMax: d("50"), BalanceCap: d("1000")}, starting: "100", net: "0", want: "900"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.limits.Remaining(d(tt.starting), d(tt.net)); !got.Equal(d(tt.want)) {
				t.Errorf("Remaining(%s, %s) = %s, want %s", tt.starting, tt.net, got, tt.want)
			}
		})
	}
}

func TestCheckDeposit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		amount        string
		starting, net string
		limits        DepositLimits
		wantCode      string // "" means accepted
		wantInMessage []string
	}{
		{name: "small top-up", amount: "5000", starting: "10000", net: "0", limits: testDepositLimits},
		{name: "exactly the per-request maximum", amount: "100000", starting: "10000", net: "0", limits: testDepositLimits},
		{
			name: "above the per-request maximum", amount: "100000.01", starting: "10000", net: "0", limits: testDepositLimits,
			wantCode: "PAPER_DEPOSIT_LIMIT", wantInMessage: []string{"100000.01 USDT", "maximum of 100000 USDT"},
		},
		{name: "lands exactly on the account cap", amount: "10000", starting: "10000", net: "980000", limits: testDepositLimits},
		{
			name: "over the account cap", amount: "20000", starting: "10000", net: "980000", limits: testDepositLimits,
			wantCode:      "PAPER_DEPOSIT_LIMIT",
			wantInMessage: []string{"20000 USDT", "1010000 USDT", "limit of 1000000 USDT", "at most 10000 USDT"},
		},
		{
			name: "one unit over the account cap", amount: "10000.000000000000000001", starting: "10000", net: "980000", limits: testDepositLimits,
			wantCode: "PAPER_DEPOSIT_LIMIT",
		},
		{
			name: "no room left", amount: "1", starting: "10000", net: "990000", limits: testDepositLimits,
			wantCode: "PAPER_DEPOSIT_LIMIT", wantInMessage: []string{"already 1000000 USDT", "reset the account"},
		},
		{
			name: "per-request check wins when both limits are broken", amount: "200000", starting: "10000", net: "980000", limits: testDepositLimits,
			wantCode: "PAPER_DEPOSIT_LIMIT", wantInMessage: []string{"per top-up"},
		},
		{name: "zero amount", amount: "0", starting: "10000", net: "0", limits: testDepositLimits, wantCode: "PAPER_INVALID_ORDER"},
		{name: "negative amount", amount: "-5", starting: "10000", net: "0", limits: testDepositLimits, wantCode: "PAPER_INVALID_ORDER"},
		{
			name: "more precision than the tables keep", amount: "1.0000000000000000001", starting: "10000", net: "0", limits: testDepositLimits,
			wantCode: "PAPER_INVALID_ORDER", wantInMessage: []string{"18 decimal places"},
		},
		{name: "eighteen decimals are fine", amount: "0.000000000000000001", starting: "10000", net: "0", limits: testDepositLimits},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckDeposit(d(tt.amount), d(tt.starting), d(tt.net), tt.limits)
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("CheckDeposit = %v, want accepted", err)
				}
				return
			}
			var rejection *Error
			if !errors.As(err, &rejection) || rejection.Code != tt.wantCode {
				t.Fatalf("CheckDeposit = %v, want a %s rejection", err, tt.wantCode)
			}
			for _, want := range tt.wantInMessage {
				if !strings.Contains(rejection.Message, want) {
					t.Errorf("message %q does not contain %q", rejection.Message, want)
				}
			}
		})
	}
}

// Limits that were never configured are a server fault: the client must not be told its
// deposit broke a limit nobody set.
func TestCheckDeposit_UnusableLimitsAreNotARejection(t *testing.T) {
	t.Parallel()

	for _, limits := range []DepositLimits{
		{},
		{TopupMax: d("100"), BalanceCap: decimal.Zero},
		{TopupMax: decimal.Zero, BalanceCap: d("100")},
		{TopupMax: d("-1"), BalanceCap: d("100")},
	} {
		err := CheckDeposit(d("1"), d("10"), decimal.Zero, limits)
		var rejection *Error
		if err == nil || errors.As(err, &rejection) {
			t.Errorf("CheckDeposit with limits %+v = %v, want a non-rejection error", limits, err)
		}
	}
}

func TestApplyDeposit(t *testing.T) {
	t.Parallel()

	before := Balances{
		"USDT": {Free: d("100.5"), Locked: d("20")},
		"BTC":  {Free: d("1"), Locked: d("0")},
	}
	after := ApplyDeposit(before, d("49.5"))

	if got := after["USDT"]; !got.Free.Equal(d("150")) || !got.Locked.Equal(d("20")) {
		t.Errorf("USDT = %+v, want free 150 locked 20", got)
	}
	if got := after["BTC"]; !got.Free.Equal(d("1")) {
		t.Errorf("BTC = %+v, want it untouched", got)
	}
	if got := before["USDT"].Free; !got.Equal(d("100.5")) {
		t.Errorf("input mutated: USDT free = %s, want 100.5", got)
	}

	// An account with no balance rows yet is credited, not skipped.
	fresh := ApplyDeposit(nil, d("7"))
	if got := fresh["USDT"].Free; !got.Equal(d("7")) {
		t.Errorf("nil balances + 7 = %s, want 7", got)
	}
}
