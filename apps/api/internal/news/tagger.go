package news

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// stoplist holds base assets that are also ordinary words or acronyms in crypto headlines.
// Rule 1 (an uppercase token) never matches them; a ticker in parentheses in a Binance title
// still does, because there the context is unambiguous.
var stoplist = map[string]bool{
	"A": true, "AI": true, "ALL": true, "AN": true, "API": true, "AS": true, "AT": true,
	"ACT": true, "BE": true, "BIG": true, "BY": true, "CAT": true, "CEO": true, "CPI": true,
	"DAO": true, "DEX": true, "DOG": true, "ETF": true, "EU": true, "FED": true, "FOR": true,
	"FUN": true, "GAS": true, "GDP": true, "GO": true, "HIGH": true, "HOT": true, "ID": true,
	"IN": true, "IPO": true, "IS": true, "IT": true, "KEY": true, "LOW": true, "ME": true,
	"NEW": true, "NFT": true, "NOT": true, "NOW": true, "OF": true, "OK": true, "ON": true,
	"ONE": true, "OP": true, "OR": true, "OUT": true, "PEOPLE": true, "SEC": true, "SUN": true,
	"TO": true, "TVL": true, "UK": true, "UP": true, "US": true, "USA": true, "USD": true,
	"USDC": true, "WIN": true,
}

// names maps the common names of major assets to their tickers. Curated on purpose: a list
// generated from every asset's name tags headlines with "Gas", "Celo" and worse.
var names = map[string]string{
	"bitcoin":   "BTC",
	"ethereum":  "ETH",
	"ether":     "ETH",
	"solana":    "SOL",
	"ripple":    "XRP",
	"dogecoin":  "DOGE",
	"cardano":   "ADA",
	"litecoin":  "LTC",
	"polkadot":  "DOT",
	"avalanche": "AVAX",
	"chainlink": "LINK",
	"tron":      "TRX",
	"toncoin":   "TON",
	"shiba inu": "SHIB",
}

var parenthesised = regexp.MustCompile(`\(([^()]{1,80})\)`)

// Tagger finds the USDT pairs a headline names.
type Tagger struct {
	// pairs maps a base asset to its USDT pair, BTC → BTCUSDT.
	pairs map[string]string
}

// NewTagger builds a tagger over a base-asset → pair map.
func NewTagger(pairs map[string]string) *Tagger {
	return &Tagger{pairs: pairs}
}

// Empty reports whether the tagger knows no pairs at all.
func (t *Tagger) Empty() bool { return len(t.pairs) == 0 }

// Tag returns the sorted, de-duplicated USDT pairs a headline names. binanceTitle enables
// the parenthesised-ticker rule, which applies to Binance announcement titles only.
func (t *Tagger) Tag(title string, binanceTitle bool) []string {
	found := map[string]bool{}
	add := func(base string) {
		if pair, ok := t.pairs[base]; ok {
			found[pair] = true
		}
	}

	// Rule 1: an all-uppercase token, optionally prefixed with $, that is not a stopword.
	for _, token := range splitTokens(title) {
		base := strings.TrimPrefix(token, "$")
		if isTickerShaped(base) && !stoplist[base] {
			add(base)
		}
	}

	// Rule 3: tickers in parentheses in a Binance title, "Will List Foo (FOO)" or
	// "Will Delist A, B (B), C". The stoplist does not apply here.
	if binanceTitle {
		for _, match := range parenthesised.FindAllStringSubmatch(title, -1) {
			for _, part := range strings.FieldsFunc(match[1], func(r rune) bool {
				return r == ',' || r == '/' || unicode.IsSpace(r)
			}) {
				base := strings.TrimPrefix(part, "$")
				if isTickerShaped(base) {
					add(base)
				}
			}
		}
	}

	// Rule 4: curated names of majors, any case, on word boundaries.
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for i, word := range words {
		if base, ok := names[word]; ok {
			add(base)
		}
		if i+1 < len(words) {
			if base, ok := names[word+" "+words[i+1]]; ok {
				add(base)
			}
		}
	}

	if len(found) == 0 {
		return []string{}
	}
	pairs := make([]string, 0, len(found))
	for pair := range found {
		pairs = append(pairs, pair)
	}
	slices.Sort(pairs)
	return pairs
}

// splitTokens splits on anything that cannot be part of a ticker, keeping a leading $.
func splitTokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !(r == '$' || (r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))))
	})
}

// isTickerShaped reports whether s looks like a ticker: two or more ASCII characters, all
// uppercase letters or digits, with at least one letter.
func isTickerShaped(s string) bool {
	if len(s) < 2 {
		return false
	}
	hasLetter := false
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return hasLetter
}
