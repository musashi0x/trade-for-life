import type { PaperOrderType } from '@trade-for-life/contracts';
import { formatDecimal, formatQuantity } from '@/lib/paper/decimal';
import { isPositive, parseFixed } from './fixed';
import { stepDecimals } from './orderMath';

/**
 * Display text for market figures on a symbol's grid: a price with the tick's decimals, an
 * amount with the step's. Binance sends `"62000.01000000"`; the book should read `62,000.01`.
 * Without a known grid it falls back to the account formatters.
 */
export function formatAtTick(
  value: string,
  tickSize: string | null | undefined,
  { group = true, signed = false }: { group?: boolean; signed?: boolean } = {},
): string {
  const tick = parseFixed(tickSize);
  if (!tick || !isPositive(tick)) return formatDecimal(value, { minFrac: 2, maxFrac: 8, group, signed });
  const d = stepDecimals(tickSize);
  return formatDecimal(value, { minFrac: d, maxFrac: d, group, signed });
}

export function formatAtStep(value: string, stepSize: string | null | undefined): string {
  const step = parseFixed(stepSize);
  if (!step || !isPositive(step)) return formatQuantity(value);
  const d = stepDecimals(stepSize);
  return formatDecimal(value, { minFrac: d, maxFrac: d });
}

/** `12.35K`-style volume text, for the header's 24h figures. Float on purpose: it abbreviates. */
export function formatCompact(value: string | number): string {
  const n = typeof value === 'number' ? value : Number(value);
  if (!Number.isFinite(n)) return String(value);
  const abs = Math.abs(n);
  if (abs >= 1e9) return `${(n / 1e9).toFixed(2)}B`;
  if (abs >= 1e6) return `${(n / 1e6).toFixed(2)}M`;
  if (abs >= 1e4) return `${(n / 1e3).toFixed(2)}K`;
  return n.toLocaleString('en-US', { maximumFractionDigits: 2 });
}

/** Base asset of a USDT pair when the universe has not said: `BTCUSDT` → `BTC`. */
export function baseOf(symbol: string, quote = 'USDT'): string {
  return symbol.endsWith(quote) && symbol.length > quote.length ? symbol.slice(0, -quote.length) : symbol;
}

/** `HH:MM:SS` in the viewer's zone, for the trade tape. */
export function formatClock(ms: number): string {
  return new Date(ms).toLocaleTimeString('en-GB', { hour12: false });
}

/** Order types as people read them. */
export const ORDER_TYPE_LABEL: Record<PaperOrderType, string> = {
  LIMIT: 'Limit',
  MARKET: 'Market',
  LIMIT_MAKER: 'Post-only limit',
  STOP_LOSS_LIMIT: 'Stop-loss limit',
  TAKE_PROFIT_LIMIT: 'Take-profit limit',
};

/** Why an order expired; `OCO_TRIGGER` is the losing leg of an OCO list. */
export function expiryText(reason: string | null): string {
  return reason === 'OCO_TRIGGER' ? 'Expired, other OCO leg went first' : 'Expired';
}
