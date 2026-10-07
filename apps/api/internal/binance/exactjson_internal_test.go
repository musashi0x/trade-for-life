package binance

import "testing"

func TestIsDecimalString(t *testing.T) {
	valid := []string{"0", "1", "0.00100000", "63250.01", "100", "0.0"}
	invalid := []string{"", ".", "1.", ".5", "-1", "+1", "1e5", "1.2.3", "1,5", " 1", "NaN", "0x10"}
	for _, s := range valid {
		if !isDecimalString(s) {
			t.Errorf("isDecimalString(%q) = false, want true", s)
		}
	}
	for _, s := range invalid {
		if isDecimalString(s) {
			t.Errorf("isDecimalString(%q) = true, want false", s)
		}
	}
}

func TestExactFieldsRefusesNonObjects(t *testing.T) {
	for _, payload := range []string{`null`, `[]`, `"x"`, `1`, `{`} {
		if _, err := exactFields([]byte(payload)); err == nil {
			t.Errorf("exactFields(%s) accepted a non-object", payload)
		}
	}
}
