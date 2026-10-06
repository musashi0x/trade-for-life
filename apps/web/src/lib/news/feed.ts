import type { NewsItem } from '@trade-for-life/contracts';

/** How often the open page asks for new headlines while it is visible. */
export const NEWS_POLL_MS = 60_000;

/** Rows per request. Matches the API default, so a poll and a first load see the same page. */
export const NEWS_PAGE_SIZE = 50;

/**
 * Orders ids for the newest-first tiebreak. Ids are opaque strings to the contract, so this
 * compares by length and then by characters: that orders unpadded integer ids numerically
 * ("9" before "10") and still gives a stable order for any other string, where `BigInt`
 * would throw inside a sort.
 */
function compareIds(a: string, b: string): number {
  if (a.length !== b.length) return a.length - b.length;
  return a < b ? -1 : a > b ? 1 : 0;
}

/** Milliseconds since the epoch; an unparsable time counts as the epoch, so it sorts last. */
function publishedMs(item: NewsItem): number {
  const ms = Date.parse(item.publishedAt);
  return Number.isNaN(ms) ? 0 : ms;
}

/** Newest first: `publishedAt` descending, then `id` descending. */
function compareNewestFirst(a: NewsItem, b: NewsItem): number {
  return publishedMs(b) - publishedMs(a) || compareIds(b.id, a.id);
}

/**
 * Folds a freshly polled newest page into what is already on screen.
 *
 * The result is the union by `id`, sorted by publish time rather than by arrival: a source
 * can surface an older headline late, and it belongs in its place, not on top. The ids not
 * seen before are returned so the page can mark them.
 */
export function mergeNewestNews(
  shown: readonly NewsItem[],
  polled: readonly NewsItem[],
): { merged: NewsItem[]; added: string[] } {
  const known = new Set(shown.map((n) => n.id));
  const fresh: NewsItem[] = [];
  for (const item of polled) {
    if (known.has(item.id)) continue;
    known.add(item.id);
    fresh.push(item);
  }
  const merged = [...shown, ...fresh].sort(compareNewestFirst);
  return { merged, added: fresh.sort(compareNewestFirst).map((n) => n.id) };
}

/**
 * Appends an older page under what is shown, dropping any row already present. A row can
 * repeat when a new item arrived between the two requests and pushed the boundary down.
 */
export function appendOlderNews(
  shown: readonly NewsItem[],
  older: readonly NewsItem[],
): NewsItem[] {
  const known = new Set(shown.map((n) => n.id));
  return [...shown, ...older.filter((n) => !known.has(n.id))];
}

/**
 * The URL when it is safe to put in an `href`, otherwise null. Only `http:` and `https:`
 * pass. The server already enforces this; the page checks again because it should not trust
 * a stored string with a link (`javascript:` and `data:` URLs parse fine, so the scheme is
 * what is checked, not whether it parses).
 */
export function safeHref(url: string): string | null {
  try {
    const { protocol } = new URL(url);
    return protocol === 'http:' || protocol === 'https:' ? url : null;
  } catch {
    return null;
  }
}
