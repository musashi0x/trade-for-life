'use client';

// The feed loads on filter changes and from an interval, and React 19's
// `set-state-in-effect` rule cannot see that those setState calls are guarded by a request
// sequence and do not cascade. Same reason as src/app/paper/page.tsx.
/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import Link from 'next/link';
import type {
  MarketSignal,
  SignalDirection,
  SignalKind,
  SignalTimeframe,
} from '@trade-for-life/contracts';
import { ChartLinks } from '@/components/ChartLinks';
import { Notice } from '@/components/signals/Notice';
import { Select, type SelectOption } from '@/components/ui/Select';
import { Skeleton } from '@/components/ui/Skeleton';
import { useAccountSync } from '@/hooks/useAccountSync';
import { useSessionToken } from '@/hooks/useSessionToken';
import { SignalsClient, SignalsDisabledError } from '@/lib/api/signalsClient';
import { formatPrice } from '@/lib/paper/decimal';
import {
  SIGNALS_PAGE_SIZE,
  SIGNALS_POLL_MS,
  SIGNAL_KIND_LABELS,
  appendOlder,
  buildSignalsQuery,
  mergeNewest,
  signalKindLabel,
  splitUsdtSymbol,
  summarizeSignal,
  timeAgo,
} from '@/lib/signals/feed';
import { accountStore } from '@/lib/storage/accountStore';

type Status = 'loading' | 'ready' | 'disabled' | 'failed' | 'empty-watchlist';

const kindOptions: readonly SelectOption<'' | SignalKind>[] = [
  { value: '', label: 'All kinds' },
  ...(Object.keys(SIGNAL_KIND_LABELS) as SignalKind[]).map((kind) => ({
    value: kind,
    label: SIGNAL_KIND_LABELS[kind],
  })),
];

const timeframeOptions: readonly SelectOption<'' | SignalTimeframe>[] = [
  { value: '', label: 'All timeframes' },
  { value: '5m', label: '5m' },
  { value: '15m', label: '15m' },
  { value: '1h', label: '1h' },
  { value: '4h', label: '4h' },
  { value: '1d', label: '1d' },
];

const directionOptions: readonly SelectOption<'' | SignalDirection>[] = [
  { value: '', label: 'Up and down' },
  { value: 'UP', label: 'Up' },
  { value: 'DOWN', label: 'Down' },
];

const BUTTON =
  'rounded border border-[var(--color-border-subtle)] px-3 py-1.5 text-sm hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

/**
 * The Signals tab: market signals of every kind (crossovers, volume spikes, range breakouts
 * and squeeze breakouts) across the whole USDT market.
 *
 * The first page loads whenever a filter changes. While the page is visible the newest page
 * is polled and folded in by event id, and rows that arrive after the first load are
 * marked. "Watchlist only" sends the visitor's watchlist as a symbol filter, read from the
 * same store the screener uses, so it is the server watchlist when signed in and this
 * browser's when not.
 */
export function SignalsTab() {
  useAccountSync();
  const account = useSyncExternalStore(
    accountStore.subscribe,
    accountStore.getSnapshot,
    accountStore.getServerSnapshot,
  );
  const watchlist = account.state.symbols;

  const getToken = useSessionToken();
  const client = useMemo(() => new SignalsClient({ getToken }), [getToken]);

  const [kind, setKind] = useState<'' | SignalKind>('');
  const [timeframe, setTimeframe] = useState<'' | SignalTimeframe>('');
  const [direction, setDirection] = useState<'' | SignalDirection>('');
  const [watchlistOnly, setWatchlistOnly] = useState(false);

  const [status, setStatus] = useState<Status>('loading');
  const [rows, setRows] = useState<MarketSignal[]>([]);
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

  // Joined so an equal watchlist arriving as a new array does not restart the feed.
  const symbolsKey = watchlistOnly ? [...watchlist].sort().join(',') : '';
  const waitingForWatchlist = watchlistOnly && account.loading;

  const query = useMemo(
    () =>
      buildSignalsQuery({
        kind,
        timeframe,
        direction,
        symbols: symbolsKey ? symbolsKey.split(',') : [],
        limit: SIGNALS_PAGE_SIZE,
      }),
    [kind, timeframe, direction, symbolsKey],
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
    if (watchlistOnly && !symbolsKey) {
      setStatus('empty-watchlist');
      return;
    }

    setStatus('loading');
    const controller = new AbortController();
    client
      .list(query, controller.signal)
      .then((page) => {
        if (ticket !== seq.current) return;
        setRows(page.signals);
        setNextBefore(page.nextBefore);
        setNow(Date.now());
        setStatus('ready');
      })
      .catch((err: unknown) => {
        if (ticket !== seq.current || controller.signal.aborted) return;
        setStatus(err instanceof SignalsDisabledError ? 'disabled' : 'failed');
      });
    return () => controller.abort();
  }, [client, query, watchlistOnly, symbolsKey, waitingForWatchlist, reloadKey]);

  const poll = useCallback(async () => {
    const ticket = seq.current;
    try {
      const page = await client.list(query);
      if (ticket !== seq.current) return;
      setNow(Date.now());
      const { merged, added } = mergeNewest(rowsRef.current, page.signals);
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
      if (timer === null) timer = setInterval(() => void poll(), SIGNALS_POLL_MS);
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
      const merged = appendOlder(rowsRef.current, page.signals);
      rowsRef.current = merged;
      setRows(merged);
      setNextBefore(page.nextBefore);
    } catch {
      if (ticket === seq.current) setOlderError(true);
    } finally {
      if (ticket === seq.current) setLoadingOlder(false);
    }
  }, [client, query, nextBefore]);

  return (
    <section aria-label="Signals">
      <div className="flex flex-wrap items-center gap-3">
        <Select
          value={kind}
          options={kindOptions}
          onValueChange={setKind}
          label="Kind"
          className="w-44"
        />
        <Select
          value={timeframe}
          options={timeframeOptions}
          onValueChange={setTimeframe}
          label="Timeframe"
          className="w-40"
        />
        <Select
          value={direction}
          options={directionOptions}
          onValueChange={setDirection}
          label="Direction"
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
        <span className="ml-auto text-xs text-[var(--color-text-dim)]">
          Market signals · updates every 30s
        </span>
      </div>

      <div className="mt-5">
        {status === 'loading' && <Skeleton className="h-64" />}
        {status === 'disabled' && (
          <Notice title="Signals are not enabled on this server">
            This deployment has the signals feed switched off. Nothing is wrong on your side.
          </Notice>
        )}
        {status === 'failed' && (
          <div className="flex items-center gap-3 text-sm text-[var(--color-text-muted)]">
            Could not load signals.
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
          <Notice title="No signals yet">
            Signals appear here as 1h, 4h and 1d candles close.
          </Notice>
        )}
        {status === 'ready' && rows.length > 0 && (
          <>
            <SignalsTable rows={rows} newIds={newIds} now={now} />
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
                  Could not load older signals.
                </span>
              )}
            </div>
          </>
        )}
      </div>
    </section>
  );
}

function SignalsTable({
  rows,
  newIds,
  now,
}: {
  rows: readonly MarketSignal[];
  newIds: ReadonlySet<string>;
  now: number;
}) {
  return (
    <div className="overflow-x-auto rounded-md border border-[var(--color-border-subtle)]">
      <table className="w-full min-w-[48rem] text-sm">
        <thead className="text-left text-xs uppercase tracking-wide text-[var(--color-text-dim)]">
          <tr className="border-b border-[var(--color-border-subtle)]">
            <th className="px-3 py-2 font-medium">Time</th>
            <th className="px-3 py-2 font-medium">Symbol</th>
            <th className="px-3 py-2 font-medium">Kind</th>
            <th className="px-3 py-2 font-medium">TF</th>
            <th className="px-3 py-2 font-medium">Direction</th>
            <th className="px-3 py-2 text-right font-medium">Price</th>
            <th className="px-3 py-2 font-medium">Summary</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((s) => {
            const { baseAsset, quoteAsset } = splitUsdtSymbol(s.symbol);
            const isNew = newIds.has(s.eventId);
            return (
              <tr
                key={s.eventId}
                data-new={isNew || undefined}
                className={`border-b border-[var(--color-border-subtle)] last:border-0 ${
                  isNew ? 'bg-[color-mix(in_srgb,var(--color-accent)_10%,transparent)]' : ''
                }`}
              >
                <td className="whitespace-nowrap px-3 py-2 text-[var(--color-text-muted)]">
                  <time dateTime={s.detectedAt} title={new Date(s.detectedAt).toLocaleString()}>
                    {timeAgo(s.detectedAt, now)}
                  </time>
                  {isNew && (
                    <span className="ml-2 rounded bg-[var(--color-accent)] px-1.5 py-0.5 text-[0.625rem] font-semibold uppercase text-white">
                      New
                    </span>
                  )}
                </td>
                <td className="px-3 py-2">
                  <div className="font-medium text-[var(--color-text-primary)]">{s.symbol}</div>
                  <ChartLinks
                    symbol={s.symbol}
                    baseAsset={baseAsset}
                    quoteAsset={quoteAsset}
                    timeframe={s.timeframe}
                  />
                  <Link
                    href={`/signals?tab=news&symbol=${s.symbol}`}
                    className="ml-2 text-xs text-[var(--color-accent)] underline-offset-2 hover:underline focus:underline"
                  >
                    News
                  </Link>
                </td>
                <td className="whitespace-nowrap px-3 py-2">{signalKindLabel(s.kind)}</td>
                <td className="px-3 py-2 tabular-nums">{s.timeframe}</td>
                <td className="px-3 py-2">
                  <DirectionBadge direction={s.direction} />
                  {s.catchUp && (
                    <span
                      className="ml-2 text-xs text-[var(--color-text-dim)]"
                      title="Recorded after a gap rather than live"
                    >
                      recovered
                    </span>
                  )}
                </td>
                <td className="px-3 py-2 text-right tabular-nums">{formatPrice(s.price)}</td>
                <td className="px-3 py-2 text-[var(--color-text-secondary)]">
                  {summarizeSignal(s) ?? '—'}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

/** Arrow plus word, so the direction does not depend on colour alone. */
function DirectionBadge({ direction }: { direction: SignalDirection }) {
  const up = direction === 'UP';
  return (
    <span
      className={`inline-flex items-center gap-1 font-medium ${
        up ? 'text-[var(--color-up)]' : 'text-[var(--color-down)]'
      }`}
    >
      <span aria-hidden="true">{up ? '▲' : '▼'}</span>
      {up ? 'Up' : 'Down'}
    </span>
  );
}
