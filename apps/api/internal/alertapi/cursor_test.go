package alertapi

import (
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// A cursor names a row by its exact position. Losing precision on the round trip would
// address the instant beside it, which serves that row again or steps over it.
func TestACursorRoundTripsToTheSameInstant(t *testing.T) {
	cursor := store.AlertCursor{
		// Microseconds, which is Postgres's own timestamptz resolution.
		FiredAt: time.Date(2026, 3, 1, 12, 34, 56, 123_456_000, time.UTC),
		ID:      "7c9e6679-7425-40de-944b-e07fc1f90ae7",
	}

	decoded, ok := decodeCursor(encodeCursor(cursor))
	if !ok {
		t.Fatal("a cursor this package produced was rejected")
	}
	if !decoded.FiredAt.Equal(cursor.FiredAt) {
		t.Errorf("firedAt = %s, want %s", decoded.FiredAt, cursor.FiredAt)
	}
	if decoded.ID != cursor.ID {
		t.Errorf("id = %q, want %q", decoded.ID, cursor.ID)
	}
}

func TestMalformedCursorsAreRejected(t *testing.T) {
	cases := map[string]string{
		"not base64":       "not base64!",
		"no separator":     "MTIzNDU2Nzg5",       // "123456789"
		"empty identifier": "MTIzNDU2Nzg5Og",     // "123456789:"
		"unparsable time":  "d2hlbjo3Yzll",       // "when:7c9e"
		"empty":            "",
	}

	for name, token := range cases {
		if _, ok := decodeCursor(token); ok {
			t.Errorf("%s: %q was accepted", name, token)
		}
	}
}
