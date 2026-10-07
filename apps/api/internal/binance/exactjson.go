package binance

import (
	"encoding/json"
	"errors"
)

// errNotObject reports a JSON value that is not an object, including `null`.
var errNotObject = errors.New("payload is not a JSON object")

// jsonFields is an object's members keyed exactly as Binance spelled them.
//
// Binance's stream payloads use single-letter keys whose upper- and lower-case forms mean
// different things (`e` event type vs `E` event time, `m` buyer-is-maker vs `M` ignore,
// `l` low vs `L` last trade id). encoding/json matches struct tags case-insensitively when
// no exact match exists, so a struct only decodes these correctly while every colliding key
// happens to be declared. Looking keys up in a map is exact by construction.
type jsonFields map[string]json.RawMessage

// exactFields splits an object into its members.
func exactFields(payload []byte) (jsonFields, error) {
	var fields jsonFields
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		// `null` decodes into a nil map without error, but it is not an object.
		return nil, errNotObject
	}
	return fields, nil
}

// get decodes one member into target. An absent key is not an error and leaves target
// untouched; a present key with the wrong JSON type is.
func (f jsonFields) get(key string, target any) error {
	raw, ok := f[key]
	if !ok {
		return nil
	}
	return json.Unmarshal(raw, target)
}

// has reports whether the key is present.
func (f jsonFields) has(key string) bool {
	_, ok := f[key]
	return ok
}

// isDecimalString reports whether s is a plain non-negative decimal as Binance prints
// prices and quantities: digits with at most one point, digits on both sides of it.
//
// The stream parsers pass Binance's strings through verbatim rather than parsing them into
// decimals and printing them back, which would cost an allocation per number on the busiest
// path the worker has. This check is what keeps junk from riding along unexamined.
func isDecimalString(s string) bool {
	if s == "" {
		return false
	}
	digitsBefore, digitsAfter, seenPoint := 0, 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			if seenPoint {
				digitsAfter++
			} else {
				digitsBefore++
			}
		case c == '.' && !seenPoint:
			seenPoint = true
		default:
			return false
		}
	}
	return digitsBefore > 0 && (!seenPoint || digitsAfter > 0)
}
