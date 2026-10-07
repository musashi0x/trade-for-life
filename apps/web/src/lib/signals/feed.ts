import type {
  MarketSignal,
  SignalDirection,
  SignalKind,
  SignalTimeframe,
} from '@trade-for-life/contracts';
import type { SignalsQuery } from '@/lib/api/signalsClient';
import { formatPrice } from '@/lib/paper/decimal';

/** How often the open page asks for new signals while it is visible. */
export const SIGNALS_POLL_MS = 30_000;

/** Rows per request. Matches the API default, so a poll and a first load see the same page. */
export const SIGNALS_PAGE_SIZE = 50;

/**
 * Folds a freshly polled newest page into what is already on screen.
 *
 * Rows already shown keep their place; rows not seen before go on top in the server's order,
 * which is newest first. The ids of those new rows are returned so the page can mark them.
 * Keyed on `eventId`, which the producer derives from the confirm candle, so the same signal
 * arriving in two polls is one row.
 */
export function mergeNewest(
  shown: readonly MarketSignal[],
  polled: readonly MarketSignal[],
): { merged: MarketSignal[]; added: string[] } {
  const known = new Set(shown.map((s) => s.eventId));
  const fresh = polled.filter((s) => !known.has(s.eventId));
  if (fresh.length === 0) return { merged: [...shown], added: [] };
  return { merged: [...fresh, ...shown], added: fresh.map((s) => s.eventId) };
}

/**
 * Appends an older page under what is shown, dropping any row already present. A row can
 * repeat when a new signal arrived between the two requests and pushed the boundary down.
 */
export function appendOlder(
  shown: readonly MarketSignal[],
  older: readonly MarketSignal[],
): MarketSignal[] {
  const known = new Set(shown.map((s) => s.eventId));
  return [...shown, ...older.filter((s) => !known.has(s.eventId))];
}

/**
 * The gap between the fast and slow EMA as a percentage of the slow one, for display only.
 * Null when either value is not a finite number or the slow EMA is zero.
 */
export function emaSpreadPercent(emaFast: string, emaSlow: string): number | null {
  const fast = Number(emaFast);
  const slow = Number(emaSlow);
  if (!Number.isFinite(fast) || !Number.isFinite(slow) || slow === 0) return null;
  return ((fast - slow) / slow) * 100;
}

/** Formats a spread as a signed percentage with two decimals, for example `+0.12%`. */
export function formatSpread(percent: number | null): string {
  if (percent === null) return '—';
  const sign = percent > 0 ? '+' : '';
  return `${sign}${percent.toFixed(2)}%`;
}

/** "just now", "12m ago", "5h ago", "3d ago". Future times read as "just now". */
export function timeAgo(iso: string, now: number): string {
  const then = Date.parse(iso);
  if (Number.isNaN(then)) return '—';
  const seconds = Math.max(0, Math.round((now - then) / 1000));
  if (seconds < 60) return 'just now';
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `${hours}h ago`;
  return `${Math.floor(hours / 24)}d ago`;
}

/** Splits a USDT pair into base and quote for the chart links. */
export function splitUsdtSymbol(symbol: string): { baseAsset: string; quoteAsset: string } {
  return symbol.endsWith('USDT')
    ? { baseAsset: symbol.slice(0, -4), quoteAsset: 'USDT' }
    : { baseAsset: symbol, quoteAsset: '' };
}

/** The kinds the page can filter by, in the order the filter lists them. */
export const SIGNAL_KIND_LABELS: Readonly<Record<SignalKind, string>> = {
  CROSSOVER_CONFIRMED: 'EMA crossover',
  RVOL_SPIKE: 'Volume spike',
  DONCHIAN_BREAKOUT: 'Range breakout',
  SQUEEZE_BREAKOUT: 'Squeeze breakout',
};

/**
 * The name shown for a kind. A kind this build has no label for (a newer API serving a kind
 * the page predates) is shown as its own name, so the row is still listed.
 */
export function signalKindLabel(kind: string): string {
  return (SIGNAL_KIND_LABELS as Record<string, string>)[kind] ?? kind;
}

function numberDetail(signal: MarketSignal, key: string): number | null {
  const value = signal.details?.[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function stringDetail(signal: MarketSignal, key: string): string | null {
  const value = signal.details?.[key];
  return typeof value === 'string' && value !== '' ? value : null;
}

/**
 * The one-line summary of what a signal measured, specific to its kind: the EMA spread for a
 * crossover, the volume multiple for a spike, the broken level and whether volume confirmed it
 * for a Donchian breakout, and the band-width percentile for a squeeze breakout.
 *
 * Null for a kind this page has no summary for, and for a known kind whose details are missing
 * or malformed, so a row never fails to render over its summary.
 */
export function summarizeSignal(signal: MarketSignal): string | null {
  switch (signal.kind) {
    case 'CROSSOVER_CONFIRMED': {
      if (signal.emaFast === null || signal.emaSlow === null) return null;
      const spread = emaSpreadPercent(signal.emaFast, signal.emaSlow);
      return spread === null ? null : `EMA spread ${formatSpread(spread)}`;
    }
    case 'RVOL_SPIKE': {
      const rvol = numberDetail(signal, 'rvol');
      return rvol === null ? null : `${rvol.toFixed(1)}× average volume`;
    }
    case 'DONCHIAN_BREAKOUT': {
      const level = stringDetail(signal, 'level');
      if (level === null) return null;
      const side = signal.direction === 'UP' ? 'high' : 'low';
      const period = numberDetail(signal, 'period') ?? 20;
      const volume =
        signal.details?.volumeConfirmed === true ? 'volume confirmed' : 'no volume confirmation';
      return `Broke ${period}-bar ${side} ${formatPrice(level)} · ${volume}`;
    }
    case 'SQUEEZE_BREAKOUT': {
      const percentile = numberDetail(signal, 'bandwidthPercentile');
      if (percentile === null) return null;
      // The narrowest of the window scores 1/120, so "lowest N%" is never below 1.
      const lowest = Math.max(1, Math.round(percentile * 100));
      return `Band width in lowest ${lowest}% of 120 bars`;
    }
    default:
      return null;
  }
}

/** The filter controls as the page holds them: an empty string is "any". */
export interface SignalFilters {
  kind: '' | SignalKind;
  timeframe: '' | SignalTimeframe;
  direction: '' | SignalDirection;
  /** The watchlist symbols to restrict to, already sorted; empty means the whole market. */
  symbols: readonly string[];
  limit?: number;
}

/** Turns the page's filter controls into one feed request, leaving every "any" unset. */
export function buildSignalsQuery(filters: SignalFilters): SignalsQuery {
  return {
    kind: filters.kind || undefined,
    timeframe: filters.timeframe || undefined,
    direction: filters.direction || undefined,
    symbols: filters.symbols.length > 0 ? filters.symbols : undefined,
    limit: filters.limit,
  };
}
