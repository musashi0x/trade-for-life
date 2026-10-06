'use client';

// The feed loads on filter changes and from an interval, and React 19's
// `set-state-in-effect` rule cannot see that those setState calls are guarded by a request
// sequence and do not cascade. Same reason as src/app/paper/page.tsx.
/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import type { NewsCategory, NewsItem, NewsSource } from '@trade-for-life/contracts';
import { Notice } from '@/components/signals/Notice';
import { Select, type SelectOption } from '@/components/ui/Select';
import { Skeleton } from '@/components/ui/Skeleton';
import { useAccountSync } from '@/hooks/useAccountSync';
import { useSessionToken } from '@/hooks/useSessionToken';
import { NewsClient, NewsDisabledError } from '@/lib/api/newsClient';
import {
  NEWS_PAGE_SIZE,
  NEWS_POLL_MS,
  appendOlderNews,
  mergeNewestNews,
  safeHref,
} from '@/lib/news/feed';
import { timeAgo } from '@/lib/signals/feed';
import { accountStore } from '@/lib/storage/accountStore';

type Status = 'loading' | 'ready' | 'disabled' | 'failed' | 'empty-watchlist';

const sourceOptions: readonly SelectOption<'' | NewsSource>[] = [
  { value: '', label: 'All sources' },
  { value: 'binance', label: 'Binance' },
  { value: 'decrypt', label: 'Decrypt' },
  { value: 'bitcoinmagazine', label: 'Bitcoin Magazine' },
  { value: 'coindesk', label: 'CoinDesk' },
  { value: 'cointelegraph', label: 'Cointelegraph' },
];

const categoryOptions: readonly SelectOption<'' | NewsCategory>[] = [
  { value: '', label: 'All categories' },
  { value: 'listing', label: 'Listings' },
  { value: 'delisting', label: 'Delistings' },
  { value: 'news', label: 'News' },
];

const BUTTON =
  'rounded border border-[var(--color-border-subtle)] px-3 py-1.5 text-sm hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

const CHIP =
  'rounded border border-[var(--color-border-subtle)] px-1.5 py-0.5 text-xs tabular-nums text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]';

/**
 * The News tab: headlines the worker collects from public sources, tagged with the USDT
 * pairs they name.
 *
 * The first page loads whenever a filter changes. While the page is visible the newest page
 * is polled and folded in by id, in publish-time order, and rows that arrive after the first
 * load are marked. "Watchlist only" sends the visitor's watchlist as a symbol filter, read
 * from the same store the screener uses, so it is the server watchlist when signed in and
 * this browser's when not. A `?symbol=` in the URL is the other symbol filter, set by the
 * symbol chips and by the News link on a Signals row.
 */
export function NewsTab() {
  useAccountSync();
  const account = useSyncExternalStore(
    accountStore.subscribe,
    accountStore.getSnapshot,
    accountStore.getServerSnapshot,
  );
  const watchlist = account.state.symbols;

  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  // A hand-edited or stale link can carry anything here. Only a USDT pair the API would
  // accept becomes a filter; anything else is ignored rather than turned into a 400.
  const rawSymbol = (searchParams.get('symbol') ?? '').trim().toUpperCase();
  const urlSymbol = /^[A-Z0-9]{1,16}USDT$/.test(rawSymbol) ? rawSymbol : '';

  const getToken = useSessionToken();
  const client = useMemo(() => new NewsClient({ getToken }), [getToken]);

  const [source, setSource] = useState<'' | NewsSource>('');
  const [category, setCategory] = useState<'' | NewsCategory>('');
  const [watchlistOnly, setWatchlistOnly] = useState(false);

  const [status, setStatus] = useState<Status>('loading');
  const [rows, setRows] = useState<NewsItem[]>([]);
  const [nextBefore, setNextBefore] = useState<string | null>(null);
  const [newIds, setNewIds] = useState<ReadonlySet<string>>(new Set());
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [olderError, setOlderError] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  // Bumped by Retry to re-run the first-page load with the same filter.
  const [reloadKey, setReloadKey] = useState(0);

  // The rows as last rendered, so a poll can merge against them outside a state updater.
  const rowsRef = useRef(rows);
  useEffect(() => {
    rowsRef.current = rows;
  }, [rows]);

  // Only one symbol filter is ever sent. When the URL names a symbol it wins over "Watchlist
  // only": a link to one symbol's news has to show that symbol even with the box ticked, and
  // the two together would otherwise mean "this symbol, if it is also on the watchlist".
  const useWatchlist = watchlistOnly && urlSymbol === '';
  // Joined so an equal watchlist arriving as a new array does not restart the feed.
  const symbolsKey = urlSymbol || (useWatchlist ? [...watchlist].sort().join(',') : '');
  const waitingForWatchlist = useWatchlist && account.loading;

  const query = useMemo(
    () => ({
      sources: source ? [source] : undefined,
      category: category || undefined,
      symbols: symbolsKey ? symbolsKey.split(',') : undefined,
      limit: NEWS_PAGE_SIZE,
    }),
    [source, category, symbolsKey],
  );

  // Every load and poll takes a ticket; only the newest ticket may write state, so a slow
  // response for an old filter cannot overwrite the current one.
  const seq = useRef(0);

  // First page for the current filter.
  useEffect(() => {
    const ticket = ++seq.current;
    setRows([]);
    setNextBefore(null);
    setNewIds(new Set());
    setOlderError(false);

    if (waitingForWatchlist) {
      setStatus('loading');
      return;
    }
    if (useWatchlist && !symbolsKey) {
      setStatus('empty-watchlist');
      return;
    }

    setStatus('loading');
    const controller = new AbortController();
    client
      .list(query, controller.signal)
      .then((page) => {
        if (ticket !== seq.current) return;
        setRows(page.items);
        setNextBefore(page.nextBefore);
        setNow(Date.now());
        setStatus('ready');
      })
      .catch((err: unknown) => {
        if (ticket !== seq.current || controller.signal.aborted) return;
        setStatus(err instanceof NewsDisabledError ? 'disabled' : 'failed');
      });
    return () => controller.abort();
  }, [client, query, useWatchlist, symbolsKey, waitingForWatchlist, reloadKey]);

  const poll = useCallback(async () => {
    const ticket = seq.current;
    try {
      const page = await client.list(query);
      if (ticket !== seq.current) return;
      setNow(Date.now());
      const { merged, added } = mergeNewestNews(rowsRef.current, page.items);
      if (added.length === 0) return;
      rowsRef.current = merged;
      setRows(merged);
      setNewIds((prev) => new Set([...prev, ...added]));
    } catch {
      // A failed poll leaves the rows on screen as they were; the next tick tries again.
    }
  }, [client, query]);

  // Poll only while the first page is on screen and the tab is visible. Coming back to the
  // tab polls at once, so a returning reader is not shown a half-minute-old list.
  useEffect(() => {
    if (status !== 'ready') return;
    let timer: ReturnType<typeof setInterval> | null = null;
    const start = () => {
      if (timer === null) timer = setInterval(() => void poll(), NEWS_POLL_MS);
    };
    const stop = () => {
      if (timer !== null) clearInterval(timer);
      timer = null;
    };
    const onVisibility = () => {
      if (document.visibilityState === 'visible') {
        void poll();
        start();
      } else {
        stop();
      }
    };
    if (document.visibilityState === 'visible') start();
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      stop();
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, [status, poll]);

  const loadOlder = useCallback(async () => {
    if (!nextBefore) return;
    const ticket = seq.current;
    setLoadingOlder(true);
    setOlderError(false);
    try {
      const page = await client.list({ ...query, before: nextBefore });
      if (ticket !== seq.current) return;
      const merged = appendOlderNews(rowsRef.current, page.items);
      rowsRef.current = merged;
      setRows(merged);
      setNextBefore(page.nextBefore);
    } catch {
      if (ticket === seq.current) setOlderError(true);
    } finally {
      if (ticket === seq.current) setLoadingOlder(false);
    }
  }, [client, query, nextBefore]);

  // Sets or clears the URL's symbol filter, keeping the News tab and any other params.
  const setSymbolFilter = useCallback(
    (symbol: string | null) => {
      const params = new URLSearchParams(searchParams.toString());
      params.set('tab', 'news');
      if (symbol) params.set('symbol', symbol);
      else params.delete('symbol');
      router.replace(`${pathname}?${params.toString()}`, { scroll: false });
    },
    [router, pathname, searchParams],
  );

  return (
    <section aria-label="News">
      <div className="flex flex-wrap items-center gap-3">
        <Select
          value={source}
          options={sourceOptions}
          onValueChange={setSource}
          label="Source"
          className="w-48"
        />
        <Select
          value={category}
          options={categoryOptions}
          onValueChange={setCategory}
          label="Category"
          className="w-40"
        />
        <label className="inline-flex cursor-pointer items-center gap-2 text-sm text-[var(--color-text-secondary)]">
          <input
            type="checkbox"
            checked={watchlistOnly}
            onChange={(e) => setWatchlistOnly(e.target.checked)}
            className="h-4 w-4 accent-[var(--color-accent)]"
          />
          Watchlist only
        </label>
        {urlSymbol && (
          <button
            type="button"
            className={`${CHIP} inline-flex items-center gap-1.5 text-sm`}
            aria-label={`Clear ${urlSymbol} filter`}
            onClick={() => setSymbolFilter(null)}
          >
            {urlSymbol}
            <span aria-hidden="true">×</span>
          </button>
        )}
        <span className="ml-auto text-xs text-[var(--color-text-dim)]">
          Headlines from public sources · updates every 60s
        </span>
      </div>

      <div className="mt-5">
        {status === 'loading' && <Skeleton className="h-64" />}
        {status === 'disabled' && (
          <Notice title="News is not enabled on this server">
            This deployment has the news feed switched off. Nothing is wrong on your side.
          </Notice>
        )}
        {status === 'failed' && (
          <div className="flex items-center gap-3 text-sm text-[var(--color-text-muted)]">
            Could not load news.
            <button type="button" className={BUTTON} onClick={() => setReloadKey((k) => k + 1)}>
              Retry
            </button>
          </div>
        )}
        {status === 'empty-watchlist' && (
          <Notice title="Your watchlist is empty">
            Add symbols to your watchlist from the scanner, or turn off &ldquo;Watchlist only&rdquo;
            to see the whole market.
          </Notice>
        )}
        {status === 'ready' && rows.length === 0 && (
          <Notice title="No news yet">Headlines appear here as the sources publish them.</Notice>
        )}
        {status === 'ready' && rows.length > 0 && (
          <>
            <NewsList rows={rows} newIds={newIds} now={now} onSymbol={setSymbolFilter} />
            <div className="mt-4 flex items-center gap-3">
              {nextBefore && (
                <button
                  type="button"
                  className={BUTTON}
                  onClick={() => void loadOlder()}
                  disabled={loadingOlder}
                >
                  {loadingOlder ? 'Loading…' : 'Load older'}
                </button>
              )}
              {olderError && (
                <span className="text-sm text-[var(--color-text-muted)]">
                  Could not load older news.
                </span>
              )}
            </div>
          </>
        )}
      </div>
    </section>
  );
}

function NewsList({
  rows,
  newIds,
  now,
  onSymbol,
}: {
  rows: readonly NewsItem[];
  newIds: ReadonlySet<string>;
  now: number;
  onSymbol: (symbol: string) => void;
}) {
  return (
    <ul className="rounded-md border border-[var(--color-border-subtle)]">
      {rows.map((item) => {
        const isNew = newIds.has(item.id);
        const href = safeHref(item.url);
        return (
          <li
            key={item.id}
            data-new={isNew || undefined}
            className={`border-b border-[var(--color-border-subtle)] px-3 py-3 first:rounded-t-md last:rounded-b-md last:border-0 ${
              isNew ? 'bg-[color-mix(in_srgb,var(--color-accent)_10%,transparent)]' : ''
            }`}
          >
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-[var(--color-text-muted)]">
              <time
                dateTime={item.publishedAt}
                title={new Date(item.publishedAt).toLocaleString()}
                className="whitespace-nowrap"
              >
                {timeAgo(item.publishedAt, now)}
              </time>
              <span aria-hidden="true">·</span>
              <span>{item.sourceName}</span>
              <CategoryBadge category={item.category} />
              {isNew && (
                <span className="rounded bg-[var(--color-accent)] px-1.5 py-0.5 text-[0.625rem] font-semibold uppercase text-white">
                  New
                </span>
              )}
            </div>
            <div className="mt-1 text-sm font-medium leading-snug text-[var(--color-text-primary)]">
              {href ? (
                <a
                  href={href}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="rounded underline-offset-2 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
                >
                  {item.title}
                  <span className="sr-only"> (opens in a new tab)</span>
                </a>
              ) : (
                item.title
              )}
            </div>
            {item.symbols.length > 0 && (
              <ul className="mt-2 flex flex-wrap gap-1.5">
                {item.symbols.map((symbol) => (
                  <li key={symbol}>
                    <button
                      type="button"
                      className={CHIP}
                      aria-label={`Filter news by ${symbol}`}
                      onClick={() => onSymbol(symbol)}
                    >
                      {symbol}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </li>
        );
      })}
    </ul>
  );
}

/** Listings and delistings get a word-and-colour badge; ordinary news gets none. */
function CategoryBadge({ category }: { category: NewsCategory }) {
  if (category === 'news') return null;
  const listing = category === 'listing';
  return (
    <span
      className={`rounded border border-current px-1.5 py-0.5 text-[0.625rem] font-semibold uppercase ${
        listing ? 'text-[var(--color-up)]' : 'text-[var(--color-down)]'
      }`}
    >
      {listing ? 'Listing' : 'Delisting'}
    </span>
  );
}
