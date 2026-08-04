/** Shared display formatters for the workstation UI. */

export function formatPrice(value: number): string {
  if (!Number.isFinite(value)) return '—';
  if (value >= 1000) return value.toFixed(2);
  if (value >= 1) return value.toFixed(4);
  return value.toPrecision(4);
}

export function formatVolume(value: number): string {
  if (value >= 1e9) return `${(value / 1e9).toFixed(1)}B`;
  if (value >= 1e6) return `${(value / 1e6).toFixed(1)}M`;
  if (value >= 1e3) return `${(value / 1e3).toFixed(1)}K`;
  return value.toFixed(0);
}

export function formatChange(value: number): string {
  if (!Number.isFinite(value)) return '—';
  const sign = value >= 0 ? '+' : '';
  return `${sign}${value.toFixed(2)}%`;
}

/** Age label for candles-since-alignment; saturates at ≥8c. */
export function formatAge(candles: number | null | undefined, saturated = false): string {
  if (candles === null || candles === undefined) return '—';
  if (saturated || candles > 7) return `≥${Math.min(candles, 8)}c`;
  return `${candles}c`;
}

/**
 * Greyscale hierarchy for freshness: recent alignments read brighter than stale ones.
 * Colour is reserved for up/down only.
 */
export function ageColor(candles: number | null | undefined): string {
  if (candles === null || candles === undefined) return 'var(--color-text-faint)';
  if (candles <= 2) return 'var(--color-text-strong)';
  if (candles <= 5) return 'var(--color-text-muted)';
  return 'var(--color-text-faint)';
}
