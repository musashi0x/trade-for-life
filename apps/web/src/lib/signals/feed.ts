import type { MarketSignal } from '@trade-for-life/contracts';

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
