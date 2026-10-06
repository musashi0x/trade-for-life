package news

import (
	"strings"
	"testing"
	"time"
)

func TestCleanTitle(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "entities and whitespace", raw: "  Bitcoin &amp; Ether\n\t rally  ", want: "Bitcoin & Ether rally"},
		{name: "numeric entity", raw: "It&#8217;s up", want: "It’s up"},
		{name: "empty after cleaning", raw: " \n ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cleanTitle(tt.raw); got != tt.want {
				t.Errorf("cleanTitle(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}

	t.Run("long titles are capped", func(t *testing.T) {
		got := cleanTitle(strings.Repeat("é", 600))
		if n := len([]rune(got)); n != maxTitleRunes {
			t.Errorf("rune length = %d, want %d", n, maxTitleRunes)
		}
	})
}

func TestCleanLink(t *testing.T) {
	domains := []string{"cointelegraph.com"}
	tests := []struct {
		name   string
		raw    string
		want   string
		wantOK bool
	}{
		{name: "plain https", raw: "https://cointelegraph.com/news/x", want: "https://cointelegraph.com/news/x", wantOK: true},
		{name: "subdomain", raw: "https://www.cointelegraph.com/news/x", want: "https://www.cointelegraph.com/news/x", wantOK: true},
		{
			name:   "utm stripped, other params kept",
			raw:    "https://cointelegraph.com/news/x?utm_source=rss&utm_medium=rss&id=7",
			want:   "https://cointelegraph.com/news/x?id=7",
			wantOK: true,
		},
		{name: "only utm params", raw: "https://cointelegraph.com/a?utm_source=rss", want: "https://cointelegraph.com/a", wantOK: true},
		{name: "javascript scheme", raw: "javascript:alert(1)"},
		{name: "data scheme", raw: "data:text/html,hi"},
		{name: "relative", raw: "/news/x"},
		{name: "off-site host", raw: "https://evil.example/news/x"},
		{name: "suffix trick", raw: "https://notcointelegraph.com/x"},
		{name: "credentials in URL", raw: "https://user:pw@cointelegraph.com/x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := cleanLink(tt.raw, domains)
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("cleanLink(%q) = (%q, %v), want (%q, %v)", tt.raw, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestParseRSSTime(t *testing.T) {
	want := time.Date(2026, 10, 6, 9, 30, 0, 0, time.UTC)
	for _, raw := range []string{
		"Tue, 06 Oct 2026 09:30:00 +0000",
		"Tue, 06 Oct 2026 09:30:00 GMT",
		"Tue, 6 Oct 2026 09:30:00 +0000",
		"Tue, 6 Oct 2026 16:30:00 +0700",
		"2026-10-06T09:30:00Z",
	} {
		got, ok := parseRSSTime(raw)
		if !ok || !got.Equal(want) {
			t.Errorf("parseRSSTime(%q) = (%v, %v), want %v", raw, got, ok, want)
		}
	}
	if _, ok := parseRSSTime("yesterday"); ok {
		t.Error("parseRSSTime accepted garbage")
	}
}

func TestClampFuture(t *testing.T) {
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	if got := clampFuture(now.Add(5*time.Minute), now); !got.Equal(now.Add(5 * time.Minute)) {
		t.Errorf("small skew was clamped: %v", got)
	}
	if got := clampFuture(now.Add(24*time.Hour), now); !got.Equal(now) {
		t.Errorf("tomorrow was not clamped: %v", got)
	}
}
