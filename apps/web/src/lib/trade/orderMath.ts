/**
 * Order-form arithmetic: snapping typed values to a symbol's grid, sizing the percent slider,
 * the estimated total and minimum-order check shown before submit, and the stop helpers (the
 * stop-loss/take-profit choice, trailing bounds, the OCO price rule).
 *
 * A narrow, documented exception to `lib/paper/decimal.ts`. That module forbids deriving a
 * balance, PnL or notional in the browser, and the account views still obey it. The order
 * form cannot: the slider has to turn "50% of my free USDT" into a quantity, and the form has
 * to show "Min order: 5 USDT" before the user clicks. Everything here is an ESTIMATE that
 * becomes a suggested input or a hint. It is snapped DOWN to the step so a suggestion never
 * asks for more than the balance, it is exact BigInt arithmetic (no float rounding), and the
 * server re-validates every order against its own rules, prices and balances.
 *
 * Slider sizing, per design §10:
 * - Market BUY sends `quoteQuantity = free USDT × pct`; no price estimate is involved.
 * - Limit-style BUY: `qty = floor_step(free × pct / (price × (1 + maxFee)))`, so the cost plus
 *   the larger of the two fee rates fits in the slice of the balance.
 * - SELL: `qty = floor_step(freeBase × pct)`.
 */
import {
  ZERO,
  add,
  cmp,
  decimalsOf,
  divFloor,
  floorToStep,
  isPositive,
  max,
  mul,
  parseFixed,
  roundToStep,
  toFixedDigits,
  toNumber,
  toPlain,
  type Fixed,
} from './fixed';

/** USDT amounts the form suggests (Market BUY total) carry two decimals, like the balances. */
export const QUOTE_DECIMALS = 2;

/** Detents the slider snaps to when released within `SLIDER_DETENT_PULL` of them. */
export const SLIDER_DETENTS = [0, 25, 50, 75, 100] as const;
export const SLIDER_DETENT_PULL = 2;

const ONE: Fixed = { coef: 1n, scale: 0 };

/** Fraction digits of a grid step (`"0.01000000"` → 2); 8 when the step is unknown. */
export function stepDecimals(step: string | null | undefined): number {
  const s = parseFixed(step);
  return s && isPositive(s) ? decimalsOf(s) : 8;
}

/**
 * Trims fraction digits a grid cannot hold while the user types (`"1.234"` → `"1.23"` on a
 * 0.01 grid), so the box never shows a value the server would reject for precision. Anything
 * that is not a partial decimal comes back unchanged for the submit check to catch.
 */
export function clampInputDecimals(input: string, decimals: number): string {
  const dot = input.indexOf('.');
  if (dot === -1) return input;
  if (decimals <= 0) return input.slice(0, dot);
  return input.slice(0, dot + 1 + decimals);
}

/**
 * A typed price moved onto the tick grid (nearest tick), printed with the tick's decimals.
 * Empty or unparsable input, or an unknown tick, comes back unchanged.
 */
export function snapPrice(input: string, tickSize: string | null | undefined): string {
  const x = parseFixed(input);
  const tick = parseFixed(tickSize);
  if (!x || !tick || !isPositive(tick)) return input;
  return toFixedDigits(roundToStep(x, tick), decimalsOf(tick));
}

/**
 * A typed quantity floored onto the lot step, printed with the step's decimals. Floored, not
 * rounded, so snapping never asks for more than the user typed.
 */
export function snapQuantity(input: string, stepSize: string | null | undefined): string {
  const x = parseFixed(input);
  const step = parseFixed(stepSize);
  if (!x || !step || !isPositive(step)) return input;
  return toFixedDigits(floorToStep(x, step), decimalsOf(step));
}

/** The larger of the two fee rates: the slider budgets for the worse case. */
export function maxFeeRate(makerFee: string, takerFee: string): string {
  return toPlain(max(parseFixed(makerFee) ?? ZERO, parseFixed(takerFee) ?? ZERO));
}

/** `amount × pct / 100`, exact. `pct` is clamped to 0–100 and rounded to an integer. */
function slice(amount: Fixed, pct: number): Fixed {
  const p = BigInt(Math.round(Math.min(100, Math.max(0, pct))));
  return { coef: amount.coef * p, scale: amount.scale + 2 };
}

/** Market BUY: the USDT to spend, `free × pct`, floored to two decimals. */
export function sliderQuoteBuy(freeQuote: string, pct: number): string {
  const free = parseFixed(freeQuote) ?? ZERO;
  return toFixedDigits(slice(free, pct), QUOTE_DECIMALS);
}

/**
 * Limit-style BUY: the largest step multiple whose cost plus the maximum fee fits in
 * `free × pct`. Null when the price is missing or not positive (there is nothing to size by).
 */
export function sliderQuantityBuy(input: {
  freeQuote: string;
  pct: number;
  price: string;
  stepSize: string;
  maxFee: string;
}): string | null {
  const price = parseFixed(input.price);
  const step = parseFixed(input.stepSize);
  if (!price || !isPositive(price) || !step || !isPositive(step)) return null;
  const budget = slice(parseFixed(input.freeQuote) ?? ZERO, input.pct);
  const unitCost = mul(price, add(ONE, parseFixed(input.maxFee) ?? ZERO));
  // Divide one digit finer than the step needs, then floor onto the step itself.
  const raw = divFloor(budget, unitCost, decimalsOf(step) + 1);
  return toFixedDigits(floorToStep(raw, step), decimalsOf(step));
}

/** SELL: `floor_step(freeBase × pct)`. */
export function sliderQuantitySell(input: { freeBase: string; pct: number; stepSize: string }): string {
  const step = parseFixed(input.stepSize);
  const amount = slice(parseFixed(input.freeBase) ?? ZERO, input.pct);
  if (!step || !isPositive(step)) return toPlain(amount);
  return toFixedDigits(floorToStep(amount, step), decimalsOf(step));
}

/**
 * Where the slider thumb sits for a typed size: `used / available × 100`, clamped to 0–100.
 * A float on purpose: it positions a thumb and is never shown or sent.
 */
export function percentOfBalance(used: string | null, available: string): number {
  const u = parseFixed(used);
  const a = parseFixed(available);
  if (!u || !a || !isPositive(a) || !isPositive(u)) return 0;
  const pct = toNumber(divFloor(mul(u, { coef: 100n, scale: 0 }), a, 4));
  return Math.min(100, Math.max(0, pct));
}

/** What a limit-style BUY of `qty` at `price` reserves: `price × qty × (1 + maxFee)`. */
export function buyReserve(price: string, qty: string, maxFee: string): string | null {
  const p = parseFixed(price);
  const q = parseFixed(qty);
  if (!p || !q) return null;
  return toPlain(mul(mul(p, q), add(ONE, parseFixed(maxFee) ?? ZERO)));
}

/** Snaps a released slider value to the nearest detent when it is within the pull distance. */
export function snapToDetent(pct: number): number {
  for (const d of SLIDER_DETENTS) if (Math.abs(pct - d) <= SLIDER_DETENT_PULL) return d;
  return Math.round(pct);
}

/**
 * `price × qty`, the order value before fees, floored to `decimals` for display. Null when
 * either side is missing or unparsable.
 */
export function orderTotal(
  price: string | null | undefined,
  qty: string | null | undefined,
  decimals = QUOTE_DECIMALS,
): string | null {
  const p = parseFixed(price);
  const q = parseFixed(qty);
  if (!p || !q) return null;
  return toFixedDigits(mul(p, q), decimals);
}

/** The exact `price × qty`, for comparing against the minimum notional. */
export function notional(price: string | null | undefined, qty: string | null | undefined): string | null {
  const p = parseFixed(price);
  const q = parseFixed(qty);
  if (!p || !q) return null;
  return toPlain(mul(p, q));
}

/**
 * True when a positive order value is below the symbol's minimum. An empty or zero value is
 * not "below" anything: the form shows the hint and leaves the submit check to say "enter an
 * amount" instead of flagging a box the user has not reached yet.
 */
export function belowMinNotional(value: string | null, minNotional: string | null | undefined): boolean {
  const v = parseFixed(value);
  const m = parseFixed(minNotional);
  if (!v || !m || !isPositive(v)) return false;
  return cmp(v, m) < 0;
}

// ---------------------------------------------------------------------------------------------
// Stop, trailing and OCO helpers
// ---------------------------------------------------------------------------------------------

export type StopOrderType = 'STOP_LOSS_LIMIT' | 'TAKE_PROFIT_LIMIT';

/**
 * Which stop type a Stop-limit form sends. A stop on the protective side of the last price is a
 * stop-loss (a SELL stop below it, a BUY stop above it); anything else is a take-profit. Null
 * when either price is missing, since the choice cannot be made without both.
 *
 * The last price here is the stream's, which can differ from the server's 1-second sample; a
 * stop placed right at the market may still be refused as "would trigger immediately".
 */
export function stopOrderType(
  side: 'BUY' | 'SELL',
  stopPrice: string | null | undefined,
  lastPrice: string | null | undefined,
): StopOrderType | null {
  const stop = parseFixed(stopPrice);
  const last = parseFixed(lastPrice);
  if (!stop || !last || !isPositive(stop) || !isPositive(last)) return null;
  const protective = side === 'SELL' ? cmp(stop, last) < 0 : cmp(stop, last) > 0;
  return protective ? 'STOP_LOSS_LIMIT' : 'TAKE_PROFIT_LIMIT';
}

export interface TrailingRules {
  minTrailingAboveDelta: number;
  maxTrailingAboveDelta: number;
  minTrailingBelowDelta: number;
  maxTrailingBelowDelta: number;
}

/**
 * The `trailingDelta` bounds (basis points) for a stop: the "above" pair when the stop sits
 * above the market (a stop-loss BUY, a take-profit SELL), the "below" pair otherwise.
 */
export function trailingBounds(
  rules: TrailingRules,
  side: 'BUY' | 'SELL',
  type: StopOrderType,
): { min: number; max: number } {
  const above = (type === 'STOP_LOSS_LIMIT') === (side === 'BUY');
  return above
    ? { min: rules.minTrailingAboveDelta, max: rules.maxTrailingAboveDelta }
    : { min: rules.minTrailingBelowDelta, max: rules.maxTrailingBelowDelta };
}

/** A typed trailing percentage → basis points (`"1.25"` → 125). Null unless it is a whole bip. */
export function percentToBips(percent: string): number | null {
  const x = parseFixed(percent);
  if (!x || !isPositive(x) || decimalsOf(x) > 2) return null;
  const bips = mul(x, { coef: 100n, scale: 0 });
  return Number(toPlain(bips));
}

/** Basis points → a percentage string for display (`125` → `"1.25"`). */
export function bipsToPercent(bips: number): string {
  return toFixedDigits({ coef: BigInt(Math.trunc(bips)), scale: 2 }, 2);
}

/**
 * Whether an OCO's prices straddle the last price the way the server requires: for a SELL the
 * limit leg above the market and the stop below it, for a BUY the reverse. Strict on both
 * sides. Null when a price is missing.
 */
export function ocoPricesValid(
  side: 'BUY' | 'SELL',
  limitPrice: string | null | undefined,
  stopPrice: string | null | undefined,
  lastPrice: string | null | undefined,
): boolean | null {
  const limit = parseFixed(limitPrice);
  const stop = parseFixed(stopPrice);
  const last = parseFixed(lastPrice);
  if (!limit || !stop || !last) return null;
  return side === 'SELL'
    ? cmp(limit, last) > 0 && cmp(last, stop) > 0
    : cmp(limit, last) < 0 && cmp(last, stop) < 0;
}

/** The larger of two decimal strings; the other when one is unparsable. Null when both are. */
export function maxPrice(a: string | null | undefined, b: string | null | undefined): string | null {
  const x = parseFixed(a);
  const y = parseFixed(b);
  if (!x) return y ? (b ?? null) : null;
  if (!y) return a ?? null;
  return cmp(x, y) >= 0 ? (a ?? null) : (b ?? null);
}
