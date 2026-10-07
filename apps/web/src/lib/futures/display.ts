import type { PaperFuturesOrderType, PaperFuturesRules } from '@trade-for-life/contracts';
import { decimalsOf, divFloor, floorToStep, isPositive, mul, parseFixed, toFixedDigits } from '@/lib/trade/fixed';

/**
 * Display helpers for the futures view. Money that matters is computed by the server; these
 * only format it, or estimate a figure the form shows before an order exists.
 */

/** A countdown to a funding time as `HH:MM:SS`, never negative. */
export function formatCountdown(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  return [h, m, s].map((n) => String(n).padStart(2, '0')).join(':');
}

/** A funding rate as a percent with four decimals: `0.0001` → `0.0100%`. */
export function formatFundingRate(rate: string | null | undefined): string {
  const x = parseFixed(rate);
  if (!x) return '—';
  return `${toFixedDigits(mul(x, { coef: 100n, scale: 0 }), 4)}%`;
}

/** A fraction as a signed percent with two decimals: `0.25` → `+25.00%`. */
export function formatSignedPercent(fraction: string | null | undefined): string {
  const x = parseFixed(fraction);
  if (!x) return '—';
  const pct = toFixedDigits(mul(x, { coef: 100n, scale: 0 }), 2);
  return x.coef > 0n ? `+${pct}%` : `${pct}%`;
}

/**
 * The initial margin an order of this size would need: quantity × price ÷ leverage, floored to
 * cents. An estimate for the form only; the server computes the margin it actually takes.
 */
export function marginCost(qty: string, price: string | null, leverage: number): string | null {
  const q = parseFixed(qty);
  const p = parseFixed(price);
  if (!q || !p || !isPositive(q) || !isPositive(p) || leverage < 1) return null;
  return toFixedDigits(divFloor(mul(q, p), { coef: BigInt(leverage), scale: 0 }, 2), 2);
}

/**
 * The largest size the free balance opens at this leverage: `available × leverage × pct% ÷ price`,
 * floored onto the quantity step. Fees are ignored, so the server may still refuse the full
 * amount; it is a sizing aid for the form and the "Max" readout, never sent as a limit. Null when
 * there is nothing to size by.
 */
export function maxOpenQuantity(input: {
  available: string | null | undefined;
  price: string | null | undefined;
  leverage: number;
  step: string | null | undefined;
  pct?: number;
}): string | null {
  const available = parseFixed(input.available);
  const price = parseFixed(input.price);
  const step = parseFixed(input.step);
  const pct = Math.min(100, Math.max(0, Math.round(input.pct ?? 100)));
  if (!available || !price || !step || !isPositive(price) || !isPositive(step) || input.leverage < 1) return null;
  if (!isPositive(available)) return toFixedDigits({ coef: 0n, scale: 0 }, decimalsOf(step));
  const budget = mul(available, { coef: BigInt(Math.round(input.leverage) * pct), scale: 2 });
  const raw = divFloor(budget, price, decimalsOf(step) + 1);
  return toFixedDigits(floorToStep(raw, step), decimalsOf(step));
}

/** The quantity grid an order of this type obeys: LOT_SIZE for a limit, MARKET_LOT_SIZE otherwise. */
export function quantityStep(type: PaperFuturesOrderType, rules: PaperFuturesRules | null): string | null {
  if (!rules) return null;
  return type === 'LIMIT' ? rules.stepSize : rules.marketStepSize;
}

/** Leverage the form may offer: an integer in [1, max]. */
export function clampLeverage(value: number, max: number): number {
  if (!Number.isFinite(value)) return 1;
  return Math.min(Math.max(1, Math.round(value)), Math.max(1, max));
}

export const FUTURES_ORDER_TYPE_LABEL: Record<PaperFuturesOrderType, string> = {
  MARKET: 'Market',
  LIMIT: 'Limit',
  STOP_MARKET: 'Stop Market',
  TAKE_PROFIT_MARKET: 'Take Profit Market',
};

/** Why an order ended without a fill, in words. */
export function futuresExpiryText(reason: string | null): string {
  switch (reason) {
    case 'REDUCE_ONLY':
      return 'Expired: the position it reduced had closed';
    case 'NO_POSITION':
      return 'Expired: no position to close';
    case 'INSUFFICIENT_MARGIN':
      return 'Expired: not enough margin when it triggered';
    case 'LEVERAGE_NOT_ALLOWED':
      return 'Expired: too large for its leverage';
    default:
      return reason ? `Expired: ${reason}` : 'Expired';
  }
}
