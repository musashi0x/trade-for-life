'use client';

import { useMemo, useState, useSyncExternalStore } from 'react';
import type { Candle, ScanResult, ScannerSettings, Timeframe } from '@/types';
import { sortResults } from '@/lib/scanner/results';
import { formatChange, formatPrice, formatVolume } from '@/lib/ui/format';
import { primaryAnalysis, rowDirectionColor } from '@/lib/ui/ladder';
import { expiringSoon, noExpiries, remainingLabel, type ExpiryMap } from '@/lib/watchlist/expiry';

const MINUTE_MS = 60 * 1000;
import { TrendBadge } from '../TrendBadge';
import { Select, type SelectOption } from '../ui/Select';
import { Skeleton } from '../ui/Skeleton';
import { RibbonChart } from './RibbonChart';
import { RibbonSpark } from './RibbonSpark';

type DirectionFilter = 'UP' | 'DOWN' | '';

const directionOptions: readonly SelectOption<DirectionFilter>[] = [
  { value: '', label: 'Both' },
  { value: 'UP', label: '▲ UP' },
  { value: 'DOWN', label: '▼ DOWN' },
];

/**
 * Candles behind a row's sparkline.
 *
 * Shorter than the focus chart's window: at 72px the recent shape is all that survives,
 * and a longer window would only flatten it.
 */
const ROW_CANDLES = 60;

/**
 * Shared by the header, the rows, and the loading skeleton — they are one table, and a
 * column list that drifts between them is a misaligned header.
 */
const ROW_GRID = '18px 88px 82px 58px 58px 80px minmax(200px,1.5fr) minmax(140px,1fr)';

/** Placeholder rows drawn during the first sweep. Enough to fill a short viewport. */
const SKELETON_ROWS = 8;

export type ListTab = 'confirmed' | 'forming' | 'watch' | 'all';

const TABS: { id: ListTab; label: string }[] = [
  { id: 'confirmed', label: 'CONFIRMED' },
  { id: 'forming', label: 'FORMING' },
  { id: 'watch', label: 'WATCHLIST' },
  { id: 'all', label: 'ALL' },
];

/**
 * Middle column: dense result list with tab filters, freshness filter, and
 * row selection that drives the focus pane.
 */
export function ResultList({
  results,
  knownResults,
  watchlist,
  watchlistExpiries = noExpiries,
  emptiedByExpiry = false,
  settings,
  selectedSymbol,
  onSelect,
  onToggleWatch,
  onKeepWatch,
  peekCandles,
  progressNote,
  loading = false,
}: {
  /** Forming screener rows (confirmed + unconfirmed). */
  results: ScanResult[];
  /**
   * Last-known rows for every classified symbol. Used by the watchlist tab so a watched
   * pair that is not currently forming still appears with its ladder and ribbon.
   */
  knownResults: ScanResult[];
  watchlist: string[];
  /**
   * When each watched symbol will be swept, for the rows that expire at all. Empty when
   * nothing expires, which is both the default server configuration and every anonymous
   * watchlist, so the countdown simply does not render.
   */
  watchlistExpiries?: ExpiryMap;
  /**
   * True when this account's watchlist went empty while its rows were expiring, so the empty
   * state can say what happened instead of implying nothing was ever added.
   */
  emptiedByExpiry?: boolean;
  settings: ScannerSettings;
  selectedSymbol: string | null;
  onSelect: (symbol: string) => void;
  onToggleWatch: (symbol: string) => void;
  /** Resets a row's retention clock. Absent when nothing expires. */
  onKeepWatch?: (symbol: string) => void;
  /** Cached candles for a row's sparkline. Never fetches — see `useScanner.peekCandles`. */
  peekCandles: (symbol: string, timeframe: Timeframe) => Candle[] | null;
  /** Footer counts from the latest scan cycle. */
  progressNote?: string;
  /**
   * First sweep still running with nothing classified yet. Only gates the placeholder —
   * once any row exists the list shows it, because a partial sweep is real data.
   */
  loading?: boolean;
}) {
  const now = useMinuteClock();
  const [tab, setTab] = useState<ListTab>('confirmed');
  const [freshMax, setFreshMax] = useState<number | null>(null);
  const [search, setSearch] = useState('');
  const [direction, setDirection] = useState<DirectionFilter>('');

  const knownBySymbol = useMemo(() => {
    const map = new Map<string, ScanResult>();
    for (const row of knownResults) map.set(row.symbol, row);
    // Forming list is the freshest view mid-sweep — prefer it when both exist.
    for (const row of results) map.set(row.symbol, row);
    return map;
  }, [knownResults, results]);

  const counts = useMemo(() => {
    const confirmed = results.filter((r) => r.mtf).length;
    const forming = results.filter((r) => !r.mtf).length;
    return {
      confirmed,
      forming,
      watch: watchlist.length,
      all: results.length,
    };
  }, [results, watchlist]);

  const rows = useMemo(() => {
    const q = search.trim().toUpperCase();
    let list: ScanResult[];

    switch (tab) {
      case 'confirmed':
        list = results.filter((r) => r.mtf);
        break;
      case 'forming':
        list = results.filter((r) => !r.mtf);
        break;
      case 'watch': {
        // Every watched symbol that the engine has classified, forming or not.
        list = watchlist
          .map((symbol) => knownBySymbol.get(symbol))
          .filter((row): row is ScanResult => row !== undefined);
        break;
      }
      case 'all':
      default:
        list = results;
        break;
    }

    if (q) list = list.filter((r) => r.symbol.includes(q) || r.baseAsset.includes(q));

    if (direction) {
      list = list.filter((r) => {
        if (r.mtf) return r.mtf.direction === direction;
        const tf = r.formingTimeframes[0];
        if (!tf) return false;
        const a = r.analyses[tf];
        if (!a) return false;
        return direction === 'UP'
          ? a.state === 'FORMING_UP' || a.state === 'ESTABLISHED_UP'
          : a.state === 'FORMING_DOWN' || a.state === 'ESTABLISHED_DOWN';
      });
    }

    if (freshMax !== null) {
      list = list.filter((r) => {
        const age = r.mtf?.freshestCandlesSinceAlignment ?? r.freshestCandlesSinceAlignment;
        return age !== null && age !== undefined && age <= freshMax;
      });
    }

    return sortResults(list, 'recency');
  }, [results, tab, watchlist, search, direction, freshMax, knownBySymbol]);

  return (
    <section className="flex h-full min-h-0 flex-col bg-[var(--color-surface)]">
      <div className="flex shrink-0 flex-wrap items-center gap-1 border-b border-[var(--color-border-subtle)] px-2 py-1.5">
        {TABS.map((t) => {
          const active = tab === t.id;
          const count = counts[t.id];
          return (
            <button
              key={t.id}
              type="button"
              onClick={() => setTab(t.id)}
              className={[
                'inline-flex items-center gap-1.5 rounded px-2 py-1 mono text-[10px]',
                active
                  ? 'bg-[var(--color-surface-hover)] text-[var(--color-text-primary)]'
                  : 'text-[var(--color-text-ghost)] hover:text-[var(--color-text-muted)]',
              ].join(' ')}
            >
              {t.label}
              <span className="text-[var(--color-text-faint)]">{count}</span>
            </button>
          );
        })}

        <div className="ml-auto flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            onClick={() => setFreshMax((v) => (v === 3 ? null : 3))}
            className={[
              'rounded border px-2 py-0.5 mono text-[10px]',
              freshMax === 3
                ? 'border-[var(--color-border-focus)] bg-[var(--color-surface-hover)] text-[var(--color-text-primary)]'
                : 'border-[var(--color-border-subtle)] text-[var(--color-text-ghost)]',
            ].join(' ')}
          >
            FRESH ≤3c
          </button>
          <Select
            size="sm"
            label="Filter by direction"
            value={direction}
            options={directionOptions}
            onValueChange={setDirection}
          />
          <input
            type="search"
            placeholder="Symbol"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            aria-label="Search symbol"
            className="w-24 rounded border border-[var(--color-border-subtle)] bg-[var(--color-panel)] px-2 py-0.5 text-[11px] text-[var(--color-text-primary)] placeholder:text-[var(--color-text-faint)]"
          />
          <span className="mono text-[10px] text-[var(--color-text-dim)]">
            {rows.length} shown · sorted by freshness
          </span>
        </div>
      </div>

      <div
        className="grid shrink-0 items-center gap-2 border-b border-[var(--color-border-subtle)] bg-[var(--color-panel)] px-3 py-1.5 text-[9px] font-semibold tracking-[0.1em] text-[var(--color-text-dim)]"
        style={{ gridTemplateColumns: ROW_GRID }}
      >
        <span />
        <span>SYMBOL</span>
        <span className="text-right">PRICE</span>
        <span className="text-right">24H</span>
        <span className="text-right">VOL</span>
        <span>RIBBON</span>
        <span>FORMING ON</span>
        <span>MULTI-TF</span>
      </div>

      <ul className="min-h-0 flex-1 overflow-y-auto" aria-busy={loading && rows.length === 0}>
        {rows.length === 0 && loading ? (
          // "No pairs match" during the first sweep reads as a verdict on an empty market
          // rather than on an unfinished scan. Skeleton rows say "not yet" instead.
          Array.from({ length: SKELETON_ROWS }, (_, i) => <ResultRowSkeleton key={i} />)
        ) : rows.length === 0 ? (
          <li className="px-4 py-10 text-center text-[12px] text-[var(--color-text-faint)]">
            {tab === 'watch' && watchlist.length === 0 && emptiedByExpiry
              ? 'Your watched symbols expired and were removed. Add them again from the screener; re-adding a symbol resets its clock.'
              : `No pairs match. ${progressNote ?? 'Try another tab or clear filters.'}`}
          </li>
        ) : (
          rows.map((row) => (
            <ResultRow
              key={row.symbol}
              row={row}
              settings={settings}
              watched={watchlist.includes(row.symbol)}
              selected={selectedSymbol === row.symbol}
              onSelect={() => onSelect(row.symbol)}
              onToggleWatch={() => onToggleWatch(row.symbol)}
              // Only on the watchlist tab: a countdown next to a screener row the user has
              // not watched would be reporting on someone else's clock.
              expiresAt={tab === 'watch' ? (watchlistExpiries[row.symbol] ?? null) : null}
              now={now}
              onKeep={onKeepWatch ? () => onKeepWatch(row.symbol) : undefined}
              peekCandles={peekCandles}
            />
          ))
        )}
      </ul>

      {progressNote && (
        <footer className="shrink-0 border-t border-[var(--color-border-subtle)] px-3 py-1.5 mono text-[10px] text-[var(--color-text-faint)]">
          {progressNote}
        </footer>
      )}
    </section>
  );
}

/**
 * One placeholder row on the real row's grid.
 *
 * Heights are the rendered heights of the cells they stand for (a 20px sparkline, an 11px
 * numeric line), so the list does not resize when the first cycle lands.
 */
function ResultRowSkeleton() {
  return (
    <li
      aria-hidden="true"
      className="grid items-center gap-2 border-b border-[var(--color-hairline)] px-3 py-1.5"
      style={{ gridTemplateColumns: ROW_GRID }}
    >
      <Skeleton className="h-3 w-3" />
      <span className="flex flex-col gap-1">
        <Skeleton className="h-3 w-14" />
        <Skeleton className="h-2 w-8" />
      </span>
      <Skeleton className="ml-auto h-3 w-14" />
      <Skeleton className="ml-auto h-3 w-10" />
      <Skeleton className="ml-auto h-3 w-10" />
      <Skeleton className="h-5 w-18" />
      <Skeleton className="h-4 w-28" />
      <Skeleton className="h-4 w-20" />
    </li>
  );
}

function ResultRow({
  row,
  settings,
  watched,
  selected,
  onSelect,
  onToggleWatch,
  expiresAt,
  now = 0,
  onKeep,
  peekCandles,
}: {
  row: ScanResult;
  settings: ScannerSettings;
  watched: boolean;
  selected: boolean;
  onSelect: () => void;
  onToggleWatch: () => void;
  /** When this row will be swept, or null when it does not expire. */
  expiresAt?: string | null;
  /** Wall clock from the list's shared ticker; 0 before the first client tick. */
  now?: number;
  onKeep?: () => void;
  peekCandles: (symbol: string, timeframe: Timeframe) => Candle[] | null;
}) {
  const analysis = primaryAnalysis(row, settings.anchorTimeframe);
  const dirColor = rowDirectionColor(row);

  // Drawn from the same frame the row's other numbers describe, so the sparkline is a
  // picture of this row rather than of some other timeframe's ribbon.
  const candles = analysis ? peekCandles(row.symbol, analysis.timeframe) : null;

  return (
    <li
      className={[
        'grid items-center gap-2 border-b border-[var(--color-hairline)] px-3 py-1.5 transition-colors',
        selected ? 'bg-[var(--color-row-sel)]' : 'hover:bg-[var(--color-row-hover)]',
      ].join(' ')}
      style={{ gridTemplateColumns: ROW_GRID }}
    >
      <button
        type="button"
        onClick={onToggleWatch}
        aria-pressed={watched}
        aria-label={watched ? `Unwatch ${row.symbol}` : `Watch ${row.symbol}`}
        className={[
          'text-[12px]',
          watched
            ? 'text-[var(--color-warn)]'
            : 'text-[var(--color-text-faint)] hover:text-[var(--color-text-muted)]',
        ].join(' ')}
      >
        {watched ? '★' : '☆'}
      </button>

      {/* One grid cell: the badge sits beside the symbol rather than in a column of its own,
          so a row without an expiry keeps the same column alignment as every other row. */}
      <span className="flex min-w-0 items-center gap-1.5">
        <button
          type="button"
          onClick={onSelect}
          className="min-w-0 text-left"
          aria-current={selected ? 'true' : undefined}
        >
          <span className="mono block truncate text-[12px] font-semibold text-[var(--color-text-primary)]">
            {row.baseAsset}
          </span>
          <span className="mono text-[9px] text-[var(--color-text-faint)]">{row.quoteAsset}</span>
        </button>
        {expiresAt ? (
          <ExpiryBadge expiresAt={expiresAt} symbol={row.symbol} now={now} onKeep={onKeep} />
        ) : null}
      </span>

      <button
        type="button"
        onClick={onSelect}
        className="mono text-right text-[11px] tabular text-[var(--color-text-primary)]"
      >
        {formatPrice(row.lastPrice)}
      </button>

      <button
        type="button"
        onClick={onSelect}
        className="mono text-right text-[11px] tabular"
        style={{
          color: row.priceChangePercent24h >= 0 ? 'var(--color-up)' : 'var(--color-down)',
        }}
      >
        {formatChange(row.priceChangePercent24h)}
      </button>

      <button
        type="button"
        onClick={onSelect}
        className="mono text-right text-[11px] tabular text-[var(--color-text-muted)]"
      >
        {formatVolume(row.quoteVolume24h)}
      </button>

      <button
        type="button"
        onClick={onSelect}
        className="flex justify-start"
        title={
          candles
            ? `Last ${ROW_CANDLES} × ${analysis?.timeframe} — close over the EMA ribbon`
            : 'Current EMA levels by period — no cached candles for this frame yet'
        }
      >
        {/* Falls back to the level snapshot rather than an empty cell: a row the sweep has
            classified but whose candles have been evicted still has a ribbon to show. */}
        {candles ? (
          <RibbonChart
            candles={candles}
            periods={settings.emaPeriods}
            color={dirColor}
            limit={ROW_CANDLES}
            compact
            width={72}
            height={20}
          />
        ) : (
          <RibbonSpark
            emaValues={analysis?.emaValues ?? []}
            lastClose={analysis?.lastClose ?? row.lastPrice}
            color={dirColor}
            width={72}
            height={20}
          />
        )}
      </button>

      <button type="button" onClick={onSelect} className="min-w-0 text-left">
        <span className="flex flex-wrap gap-1">
          {row.formingTimeframes.map((tf) => {
            const tfAnalysis = row.analyses[tf];
            return tfAnalysis ? <TrendBadge key={tf} analysis={tfAnalysis} /> : null;
          })}
        </span>
      </button>

      <button type="button" onClick={onSelect} className="min-w-0 text-left">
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
      </button>
    </li>
  );
}

/**
 * How long a watched row has before the retention sweep deletes it, and the one click that
 * resets that clock.
 *
 * Rendered only on the watchlist tab and only while the server says the row expires, so a
 * deployment with retention off shows nothing at all rather than an empty column.
 */
function ExpiryBadge({
  expiresAt,
  symbol,
  now,
  onKeep,
}: {
  expiresAt: string;
  symbol: string;
  now: number;
  onKeep?: () => void;
}) {
  // Zero until the list's clock has ticked on the client. Rendering nothing for that first
  // frame keeps the server and client markup identical, which a wall clock read during
  // render would not.
  if (now === 0) return null;

  const label = remainingLabel(expiresAt, now);
  if (!label) return null;

  const soon = expiringSoon(expiresAt, now);
  const title = `Expires ${new Date(expiresAt).toLocaleString()}`;

  if (!onKeep) {
    return (
      <span
        title={title}
        className="mono text-[9px] text-[var(--color-text-faint)]"
        style={soon ? { color: 'var(--color-warn)' } : undefined}
      >
        {label}
      </span>
    );
  }

  return (
    <button
      type="button"
      onClick={onKeep}
      title={`${title}. Click to keep ${symbol}.`}
      aria-label={`Keep ${symbol}; expires in ${label}`}
      className="mono rounded border border-[var(--color-border-subtle)] px-1 py-0.5 text-[9px] text-[var(--color-text-faint)] hover:text-[var(--color-text-primary)]"
      style={soon ? { color: 'var(--color-warn)' } : undefined}
    >
      {label}
    </button>
  );
}

/**
 * Wall clock for the expiry labels, ticking once a minute.
 *
 * A minute rather than a second because the sweep runs hourly and the labels are coarse: a
 * faster tick would re-render the list to show the same text. Read through
 * useSyncExternalStore because a clock is external state — the snapshot is floored to the
 * minute so it is stable between ticks, and the server snapshot is zero so the first client
 * render matches the markup that was sent.
 */
const minuteClock = {
  subscribe(onChange: () => void): () => void {
    const id = setInterval(onChange, MINUTE_MS);
    return () => clearInterval(id);
  },
  getSnapshot: (): number => Math.floor(Date.now() / MINUTE_MS) * MINUTE_MS,
  getServerSnapshot: (): number => 0,
};

function useMinuteClock(): number {
  return useSyncExternalStore(
    minuteClock.subscribe,
    minuteClock.getSnapshot,
    minuteClock.getServerSnapshot,
  );
}
