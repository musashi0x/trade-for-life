package alertapi

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const cursorSeparator = ":"

// encodeCursor renders a keyset position as an opaque token.
//
// Opaque because a client that could read one would be reading the columns history is sorted
// by, and would then be depending on them — which is the thing that has to stay free to
// change. Encoded rather than signed: the position it names is inside the caller's own
// history, and every statement is owner-scoped anyway, so forging one reaches nothing that
// paging cannot already reach.
//
// The timestamp is carried in microseconds because that is Postgres's own timestamptz
// resolution. Anything finer would round-trip to a different instant than the row holds and
// address a position just beside the intended one, which is exactly how a keyset page
// repeats or skips a row.
func encodeCursor(cursor store.AlertCursor) string {
	raw := strconv.FormatInt(cursor.FiredAt.UnixMicro(), 10) + cursorSeparator + cursor.ID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeCursor reads a token back, rejecting anything it did not produce.
func decodeCursor(token string) (store.AlertCursor, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return store.AlertCursor{}, false
	}

	micros, id, found := strings.Cut(string(decoded), cursorSeparator)
	if !found || id == "" {
		return store.AlertCursor{}, false
	}

	firedAt, err := strconv.ParseInt(micros, 10, 64)
	if err != nil {
		return store.AlertCursor{}, false
	}

	return store.AlertCursor{FiredAt: time.UnixMicro(firedAt).UTC(), ID: id}, true
}
