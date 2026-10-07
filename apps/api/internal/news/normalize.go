package news

import (
	"html"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// maxTitleRunes caps a stored headline. Real headlines are a fraction of this; the cap only
// stops a broken feed from storing a whole article as its title.
const maxTitleRunes = 500

// futureSkew is how far ahead of now a publish time may be before it is clamped. A few
// minutes of clock drift between a feed and us is normal; an item dated tomorrow is not, and
// would sit on top of the feed until tomorrow.
const futureSkew = 10 * time.Minute

// cleanTitle decodes HTML entities, collapses whitespace and caps the length. It returns ""
// for a title that is empty once cleaned, which the caller drops.
func cleanTitle(raw string) string {
	title := strings.Join(strings.Fields(html.UnescapeString(raw)), " ")
	if utf8.RuneCountInString(title) <= maxTitleRunes {
		return title
	}
	runes := []rune(title)
	return string(runes[:maxTitleRunes-1]) + "…"
}

// cleanLink returns raw as an absolute http(s) URL on one of the source's own domains, with
// utm_* tracking parameters removed. ok is false for anything else.
//
// The domain check is what keeps a broken or hostile feed from planting a javascript: link
// or an off-site redirect in the page: the UI renders these as clickable links.
func cleanLink(raw string, domains []string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !u.IsAbs() || u.User != nil {
		return "", false
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", false
	}
	if !hostAllowed(strings.ToLower(u.Hostname()), domains) {
		return "", false
	}

	if u.RawQuery != "" {
		query := u.Query()
		for key := range query {
			if strings.HasPrefix(strings.ToLower(key), "utm_") {
				query.Del(key)
			}
		}
		u.RawQuery = query.Encode()
	}
	return u.String(), true
}

// hostAllowed reports whether host is one of domains or a subdomain of one.
func hostAllowed(host string, domains []string) bool {
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// rssTimeLayouts are the pubDate forms seen in the wild, most common first. RFC 822 allows a
// two-digit year and a named zone; feeds use both four-digit years and numeric offsets.
var rssTimeLayouts = []string{
	time.RFC1123Z,
	time.RFC1123,
	"Mon, 2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 MST",
	time.RFC822Z,
	time.RFC822,
	time.RFC3339,
}

// parseRSSTime parses a pubDate. ok is false when no known layout fits.
func parseRSSTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range rssTimeLayouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// clampFuture pulls a publish time that is implausibly far ahead back to now.
func clampFuture(t, now time.Time) time.Time {
	if t.After(now.Add(futureSkew)) {
		return now
	}
	return t
}
