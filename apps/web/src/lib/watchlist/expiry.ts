import type { WatchlistRow } from '@trade-for-life/contracts';

/**
 * Per-symbol expiry, keyed by symbol, holding the ISO timestamp the server says the row
 * will be swept at.
 *
 * Empty means nothing expires: either retention is off on the server, or this device is in
 * anonymous mode, where rows live in localStorage and the sweep cannot reach them.
 */
export type ExpiryMap = Readonly<Record<string, string>>;

export const noExpiries: ExpiryMap = Object.freeze({});

/**
 * Builds the expiry map from a watchlist response.
 *
 * Rows without an expiry are left out rather than stored as null, so "has an entry" and
 * "expires" are the same question everywhere downstream.
 */
export function expiryMapFromRows(rows: readonly WatchlistRow[] | undefined): ExpiryMap {
  if (!rows || rows.length === 0) return noExpiries;

  const map: Record<string, string> = {};
  for (const row of rows) {
    if (row.expiresAt) map[row.symbol] = row.expiresAt;
  }
  return map;
}

/** Milliseconds until a row is swept; negative once it is due. */
export function remainingMs(expiresAt: string, now: number): number {
  return Date.parse(expiresAt) - now;
}

const HOUR_MS = 60 * 60 * 1000;
const DAY_MS = 24 * HOUR_MS;

/**
 * A short label for how long a row has left: `6d`, `23h`, `45m`, or `due`.
 *
 * Coarse on purpose. The sweep runs hourly, so a row's exact second of death is not knowable
 * and showing one would be a precision the system does not have. `due` covers a row past its
 * window that the next sweep has not reached yet, which is a real state a user can see.
 */
export function remainingLabel(expiresAt: string, now: number): string {
  const ms = remainingMs(expiresAt, now);
  if (Number.isNaN(ms)) return '';
  if (ms <= 0) return 'due';
  if (ms >= DAY_MS) return `${Math.floor(ms / DAY_MS)}d`;
  if (ms >= HOUR_MS) return `${Math.floor(ms / HOUR_MS)}h`;
  return `${Math.max(1, Math.floor(ms / (60 * 1000)))}m`;
}

/** True when a row is inside its last day and worth drawing attention to. */
export function expiringSoon(expiresAt: string, now: number): boolean {
  const ms = remainingMs(expiresAt, now);
  return !Number.isNaN(ms) && ms < DAY_MS;
}
