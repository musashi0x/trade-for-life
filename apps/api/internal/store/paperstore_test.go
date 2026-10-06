package store

import (
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
)

func TestEncodePaperCursor(t *testing.T) {
	t.Parallel()

	id := uuid.MustParse("6f1c2a9e-0d4b-4c51-9a77-3e1f0b2c8d10")
	// Microsecond precision is what Postgres stores; a cursor must reproduce it exactly or
	// the keyset comparison skips or repeats the boundary row.
	at := time.Date(2026, 10, 6, 12, 34, 56, 123456000, time.UTC)

	tests := []struct {
		name string
		kind string
		at   time.Time
	}{
		{name: "orders cursor", kind: cursorKindOrders, at: at},
		{name: "fills cursor", kind: cursorKindFills, at: at},
		{name: "non-UTC input normalises to the same instant", kind: cursorKindOrders, at: at.In(time.FixedZone("ICT", 7*3600))},
		{name: "before the epoch", kind: cursorKindOrders, at: time.Date(1969, 7, 20, 20, 17, 0, 1000, time.UTC)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cursor := encodePaperCursor(tt.kind, tt.at, id)
			gotAt, gotID, err := decodePaperCursor(tt.kind, cursor)
			if err != nil {
				t.Fatalf("decode(%q) error = %v", cursor, err)
			}
			if !gotAt.Equal(tt.at) {
				t.Errorf("time = %v, want %v", gotAt, tt.at)
			}
			if gotID != id {
				t.Errorf("id = %v, want %v", gotID, id)
			}
		})
	}
}

func TestDecodePaperCursor_Rejects(t *testing.T) {
	t.Parallel()

	valid := encodePaperCursor(cursorKindOrders, time.Unix(1_700_000_000, 0), uuid.New())
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

	tests := []struct {
		name   string
		kind   string
		cursor string
	}{
		{name: "not base64", kind: cursorKindOrders, cursor: "!!!"},
		{name: "padded base64", kind: cursorKindOrders, cursor: valid + "=="},
		{name: "wrong kind", kind: cursorKindFills, cursor: valid},
		{name: "too few parts", kind: cursorKindOrders, cursor: enc("o|123")},
		{name: "too many parts", kind: cursorKindOrders, cursor: enc("o|123|" + uuid.NewString() + "|x")},
		{name: "non-numeric time", kind: cursorKindOrders, cursor: enc("o|abc|" + uuid.NewString())},
		{name: "bad uuid", kind: cursorKindOrders, cursor: enc("o|123|not-a-uuid")},
		{name: "empty payload", kind: cursorKindOrders, cursor: enc("")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if _, _, err := decodePaperCursor(tt.kind, tt.cursor); !errors.Is(err, ErrInvalidPaperCursor) {
				t.Errorf("decode(%q) error = %v, want ErrInvalidPaperCursor", tt.cursor, err)
			}
		})
	}
}

func TestBaseAssetOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		symbol  string
		want    string
		wantErr bool
	}{
		{name: "usdt pair", symbol: "BTCUSDT", want: "BTC"},
		{name: "base containing USDT", symbol: "USDTXUSDT", want: "USDTX"},
		{name: "not a usdt pair", symbol: "BTCETH", wantErr: true},
		{name: "quote only", symbol: "USDT", wantErr: true},
		{name: "empty", symbol: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := baseAssetOf(tt.symbol)
			if (err != nil) != tt.wantErr {
				t.Fatalf("baseAssetOf(%q) error = %v, wantErr %v", tt.symbol, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("baseAssetOf(%q) = %q, want %q", tt.symbol, got, tt.want)
			}
		})
	}
}

func TestClampPage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{name: "zero uses default", limit: 0, want: 50},
		{name: "negative uses default", limit: -3, want: 50},
		{name: "in range kept", limit: 7, want: 7},
		{name: "at max kept", limit: 200, want: 200},
		{name: "above max clamped", limit: 10_000, want: 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := clampPage(tt.limit, paperDefaultPageSize, paperMaxPageSize); got != tt.want {
				t.Errorf("clampPage(%d) = %d, want %d", tt.limit, got, tt.want)
			}
		})
	}
}

// A post-plan engine refusal is a server fault: it must stop matching the PAPER_* sentinel
// so the handler answers 500 rather than telling the client to fix its order. Any other
// error keeps its chain.
func TestEngineFault(t *testing.T) {
	t.Parallel()

	rejection := &papertrade.Error{Code: papertrade.ErrInsufficientBalance.Code, Message: "cannot release"}
	if err := engineFault("release", rejection); errors.Is(err, papertrade.ErrInsufficientBalance) {
		t.Errorf("engineFault kept the rejection in the chain: %v", err)
	} else {
		var pe *papertrade.Error
		if errors.As(err, &pe) {
			t.Errorf("engineFault result still unwraps to *papertrade.Error: %v", err)
		}
	}

	plain := errors.New("boom")
	if err := engineFault("apply", plain); !errors.Is(err, plain) {
		t.Errorf("engineFault dropped a plain error from the chain: %v", err)
	}
}
