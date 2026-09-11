'use client';

import { useMemo, useState } from 'react';
import type { ScanResult, Timeframe } from '@/types';
import { TIMEFRAMES } from '@/lib/timeframes';
import { filterResults, sortResults, type SortKey } from '@/lib/scanner/results';
import { TrendBadge } from './TrendBadge';
import { ChartLinks } from './ChartLinks';
import { Select, type SelectOption } from './ui/Select';
import { Skeleton } from './ui/Skeleton';

type DirectionFilter = 'UP' | 'DOWN' | '';

// Hoisted: the option lists are constant, and rebuilding them per render would hand the
// memoised `Select` a new array identity on every keystroke in the search box.
const timeframeOptions: readonly SelectOption<Timeframe | ''>[] = [
  { value: '', label: 'All timeframes' },
  ...TIMEFRAMES.map((tf) => ({ value: tf, label: tf })),
];

const directionOptions: readonly SelectOption<DirectionFilter>[] = [
  { value: '', label: 'Both directions' },
  { value: 'UP', label: 'Up only' },
  { value: 'DOWN', label: 'Down only' },
];

const sortOptions: readonly SelectOption<SortKey>[] = [
  { value: 'recency', label: 'Freshest alignment' },
  { value: 'volume', label: '24h volume' },
  { value: 'change', label: '24h change' },
];

function formatPrice(value: number): string {
  if (!Number.isFinite(value)) return '—';
  if (value >= 1000) return value.toFixed(2);
  if (value >= 1) return value.toFixed(4);
  return value.toPrecision(4);
}

function formatVolume(value: number): string {
  if (value >= 1e9) return `${(value / 1e9).toFixed(1)}B`;
  if (value >= 1e6) return `${(value / 1e6).toFixed(1)}M`;
  if (value >= 1e3) return `${(value / 1e3).toFixed(1)}K`;
  return value.toFixed(0);
}

const controlClass =
  'rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface-raised)] px-2 py-1 text-sm';

/** One placeholder row, cell-for-cell with a real one so the header stays aligned. */
function ScreenerRowSkeleton() {
  return (
    <tr aria-hidden="true" className="border-t border-[var(--color-border-subtle)]">
      <td className="px-3 py-2">
        <Skeleton className="h-4 w-4" />
      </td>
      <td className="px-3 py-2">
        <Skeleton className="h-4 w-20" />
      </td>
      <td className="px-3 py-2">
        <Skeleton className="ml-auto h-4 w-16" />
      </td>
      <td className="px-3 py-2">
        <Skeleton className="ml-auto h-4 w-12" />
      </td>
      <td className="px-3 py-2">
        <Skeleton className="ml-auto h-4 w-14" />
      </td>
      <td className="px-3 py-2">
        <Skeleton className="h-5 w-28" />
      </td>
      <td className="px-3 py-2">
        <Skeleton className="h-5 w-20" />
      </td>
      <td className="px-3 py-2">
        <Skeleton className="h-4 w-16" />
      </td>
    </tr>
  );
}

/** Placeholder rows drawn before the first scan cycle lands. */
const SKELETON_ROWS = 8;

export function ScreenerTable({
  results,
  watchlist,
  onToggleWatch,
  loading = false,
}: {
  results: ScanResult[];
  watchlist: string[];
  onToggleWatch: (symbol: string) => void;
  /**
   * No cycle has completed yet. Only gates the placeholder — any result already in
   * `results` is real data and is shown instead.
   */
  loading?: boolean;
}) {
  const [timeframe, setTimeframe] = useState<Timeframe | ''>('');
  const [direction, setDirection] = useState<DirectionFilter>('');
  const [mtfOnly, setMtfOnly] = useState(false);
  const [search, setSearch] = useState('');
  const [sortKey, setSortKey] = useState<SortKey>('recency');

  const rows = useMemo(() => {
    const filtered = filterResults(results, {
      timeframe: timeframe || undefined,
      direction: direction || undefined,
      mtfOnly: mtfOnly || undefined,
      search: search || undefined,
    });
    return sortResults(filtered, sortKey);
  }, [results, timeframe, direction, mtfOnly, search, sortKey]);

  // A filter that legitimately matches nothing still gets the "no pairs" copy — the
  // skeleton is only for the window where there is nothing to filter yet.
  const showSkeleton = loading && results.length === 0;

  return (
    // `min-w-0` stops the grid/flex track from growing to the table's min-content width,
    // which would push the whole page into horizontal scroll on a narrow viewport.
    <section className="flex min-w-0 flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <input
          className={controlClass}
          placeholder="Search symbol"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          aria-label="Search symbol"
        />
        <Select
          size="lg"
          value={timeframe}
          options={timeframeOptions}
          onValueChange={setTimeframe}
          label="Filter by timeframe"
        />
        <Select
          size="lg"
          value={direction}
          options={directionOptions}
          onValueChange={setDirection}
          label="Filter by direction"
        />
        <Select
          size="lg"
          value={sortKey}
          options={sortOptions}
          onValueChange={setSortKey}
          label="Sort results"
        />
        <label className="flex items-center gap-2 text-sm text-[var(--color-text-muted)]">
          <input type="checkbox" checked={mtfOnly} onChange={(e) => setMtfOnly(e.target.checked)} />
          Multi-timeframe only
        </label>
        <span className="ml-auto text-sm text-[var(--color-text-muted)]">
          {showSkeleton ? 'scanning…' : `${rows.length} of ${results.length} forming`}
        </span>
      </div>

      <div className="overflow-x-auto rounded border border-[var(--color-border-subtle)]">
        <table className="w-full min-w-[52rem] border-collapse text-sm">
          <thead className="bg-[var(--color-surface-raised)] text-left text-xs uppercase tracking-wide text-[var(--color-text-muted)]">
            <tr>
              <th className="px-3 py-2 font-medium">Watch</th>
              <th className="px-3 py-2 font-medium">Symbol</th>
              <th className="px-3 py-2 text-right font-medium">Price</th>
              <th className="px-3 py-2 text-right font-medium">24h</th>
              <th className="px-3 py-2 text-right font-medium">Volume</th>
              <th className="px-3 py-2 font-medium">Forming on</th>
              <th className="px-3 py-2 font-medium">Multi-TF</th>
              <th className="px-3 py-2 font-medium">Chart</th>
            </tr>
          </thead>
          <tbody aria-busy={showSkeleton}>
            {showSkeleton &&
              Array.from({ length: SKELETON_ROWS }, (_, i) => <ScreenerRowSkeleton key={i} />)}
            {!showSkeleton && rows.length === 0 && (
              <tr>
                <td colSpan={8} className="px-3 py-8 text-center text-[var(--color-text-muted)]">
                  No pairs are forming a trend under the current filters.
                </td>
              </tr>
            )}
            {!showSkeleton &&
              rows.map((row) => {
                const watched = watchlist.includes(row.symbol);
                const primary = row.formingTimeframes[0] ?? '1h';

                return (
                  <tr
                    key={row.symbol}
                    className="border-t border-[var(--color-border-subtle)] hover:bg-[var(--color-surface-hover)]"
                  >
                    <td className="px-3 py-2">
                      <button
                        type="button"
                        onClick={() => onToggleWatch(row.symbol)}
                        aria-pressed={watched}
                        aria-label={watched ? `Unwatch ${row.symbol}` : `Watch ${row.symbol}`}
                        className={
                          watched
                            ? 'text-[var(--color-warn)]'
                            : 'text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]'
                        }
                      >
                        {watched ? '★' : '☆'}
                      </button>
                    </td>
                    <td className="px-3 py-2 font-medium">{row.symbol}</td>
                    <td className="px-3 py-2 text-right tabular">{formatPrice(row.lastPrice)}</td>
                    <td
                      className={[
                        'px-3 py-2 text-right tabular',
                        row.priceChangePercent24h >= 0
                          ? 'text-[var(--color-up)]'
                          : 'text-[var(--color-down)]',
                      ].join(' ')}
                    >
                      {row.priceChangePercent24h >= 0 ? '+' : ''}
                      {row.priceChangePercent24h.toFixed(2)}%
                    </td>
                    <td className="px-3 py-2 text-right tabular text-[var(--color-text-muted)]">
                      {formatVolume(row.quoteVolume24h)}
                    </td>
                    <td className="px-3 py-2">
                      <span className="flex flex-wrap gap-1">
                        {row.formingTimeframes.map((tf) => {
                          const analysis = row.analyses[tf];
                          return analysis ? <TrendBadge key={tf} analysis={analysis} /> : null;
                        })}
                      </span>
                    </td>
                    <td className="px-3 py-2">
                      {row.mtf ? (
                        <span
                          className={[
                            'inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-xs font-medium',
                            row.mtf.direction === 'UP'
                              ? 'border-[var(--color-up)] text-[var(--color-up)]'
                              : 'border-[var(--color-down)] text-[var(--color-down)]',
                          ].join(' ')}
                          title={`Confirmed ${row.mtf.direction === 'UP' ? 'up' : 'down'} on ${row.mtf.timeframes.join(', ')} — this row alerted`}
                        >
                          <span aria-hidden="true">{row.mtf.direction === 'UP' ? '▲' : '▼'}</span>
                          {row.mtf.timeframes.join('+')}
                        </span>
                      ) : (
                        // Listed but unconfirmed: the row is informational only, and saying
                        // so is what stops "why didn't this notify me?".
                        <span
                          className="text-xs text-[var(--color-text-muted)]"
                          title="Forming on one timeframe only — no alert was raised"
                        >
                          no alert
                        </span>
                      )}
                    </td>
                    <td className="px-3 py-2">
                      <ChartLinks
                        symbol={row.symbol}
                        baseAsset={row.baseAsset}
                        quoteAsset={row.quoteAsset}
                        timeframe={primary}
                      />
                    </td>
                  </tr>
                );
              })}
          </tbody>
        </table>
      </div>
    </section>
  );
}
