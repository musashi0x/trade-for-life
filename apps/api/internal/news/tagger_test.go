package news

import (
	"slices"
	"testing"
)

func TestTagger_Tag(t *testing.T) {
	tagger := NewTagger(map[string]string{
		"BTC": "BTCUSDT", "ETH": "ETHUSDT", "SOL": "SOLUSDT", "ONE": "ONEUSDT", "ETF": "ETFUSDT",
		"FOO": "FOOUSDT", "AI": "AIUSDT", "1INCH": "1INCHUSDT", "NEAR": "NEARUSDT", "SHIB": "SHIBUSDT",
		"BAR": "BARUSDT",
	})
	tests := []struct {
		name    string
		title   string
		binance bool
		want    []string
	}{
		{name: "uppercase ticker", title: "SOL rallies as ETF filings pile up", want: []string{"SOLUSDT"}},
		{name: "dollar prefix", title: "Why $ETH could double", want: []string{"ETHUSDT"}},
		{name: "ticker with digits", title: "1INCH unlocks tokens", want: []string{"1INCHUSDT"}},
		{name: "ambiguous word in any case", title: "One year after the halving, ONE thing changed", want: []string{}},
		{name: "mixed case is not a ticker", title: "Near the top? Analysts disagree", want: []string{}},
		{name: "stoplisted acronym", title: "AI tokens surge", want: []string{}},
		{name: "binance parentheses override the stoplist", title: "Binance Will List Artificial (AI)", binance: true, want: []string{"AIUSDT"}},
		{name: "binance listing", title: "Binance Will List Foo Network (FOO)", binance: true, want: []string{"FOOUSDT"}},
		{name: "parentheses outside binance use the normal rules", title: "Exchange adds Artificial (AI)", want: []string{}},
		{name: "binance comma list", title: "Binance Will Delist FOO, BAR (BAR) on 2026-10-10", binance: true, want: []string{"BARUSDT", "FOOUSDT"}},
		{name: "major by name", title: "Bitcoin slips below $60K", want: []string{"BTCUSDT"}},
		{name: "two-word name", title: "Shiba Inu burn rate jumps", want: []string{"SHIBUSDT"}},
		{name: "name and ticker deduplicated", title: "Ethereum (ETH) gas fees fall", want: []string{"ETHUSDT"}},
		{name: "unknown ticker", title: "XYZ moons", want: []string{}},
		{name: "several, sorted", title: "SOL and BTC lead; Ether lags", want: []string{"BTCUSDT", "ETHUSDT", "SOLUSDT"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tagger.Tag(tt.title, tt.binance)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Tag(%q) = %v, want %v", tt.title, got, tt.want)
			}
		})
	}
}

func TestTagger_NameWithoutPair(t *testing.T) {
	// A curated name whose asset is not in the universe tags nothing.
	if got := NewTagger(map[string]string{}).Tag("Bitcoin rallies", false); len(got) != 0 {
		t.Errorf("tagged %v with an empty universe", got)
	}
}
