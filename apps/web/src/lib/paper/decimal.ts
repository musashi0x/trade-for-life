/**
 * Display helpers for decimal strings from the paper-trading API.
 *
 * The API sends money as strings so nothing is rounded on the way. These helpers format
 * them for the screen using string and BigInt arithmetic only; nothing here is parsed to a
 * JS number, and nothing here is meant to feed a value back to the server. Never derive a
 * balance, PnL or notional from them. Render what the server said.
 */

const DECIMAL = /^([+-])?(\d+)(?:\.(\d+))?$/;
/** What a user may type into a quantity, price or amount box. */
const INPUT = /^(?:\d+\.?\d*|\.\d+)$/;

interface Parts {
  negative: boolean;
  int: string;
  frac: string;
}

function parts(value: string): Parts | null {
  const m = DECIMAL.exec(value.trim());
  if (!m) return null;
  return { negative: m[1] === '-', int: m[2]!, frac: m[3] ?? '' };
}

/** True when `value` is a plain non-negative decimal a user could submit (`1`, `0.5`, `.5`, `2.`). */
export function isDecimalInput(value: string): boolean {
  return INPUT.test(value.trim());
}

/** Sign of a decimal string: -1, 0 or 1. Anything unparsable counts as 0. */
export function decimalSign(value: string | null | undefined): -1 | 0 | 1 {
  if (value == null) return 0;
  const p = parts(value);
  if (!p || /^0*$/.test(p.int + p.frac)) return 0;
  return p.negative ? -1 : 1;
}

export interface FormatDecimalOptions {
  /** Fraction digits always shown (default 0). */
  minFrac?: number;
  /** Fraction digits kept before rounding half away from zero (default 2). */
  maxFrac?: number;
  /** Prefix `+` on positive values (default false). */
  signed?: boolean;
  /** Comma-group the integer part (default true). */
  group?: boolean;
}

/**
 * Formats a decimal string for display, rounding half away from zero at `maxFrac` digits
 * and trimming trailing zeros down to `minFrac`. Returns the input untouched when it is not
 * a plain decimal, so an unexpected value is visible rather than silently wrong.
 */
export function formatDecimal(value: string, options: FormatDecimalOptions = {}): string {
  const { minFrac = 0, maxFrac = 2, signed = false, group = true } = options;
  const p = parts(value);
  if (!p) return value;

  let int = p.int;
  let frac = p.frac;

  if (frac.length > maxFrac) {
    const roundUp = frac.charCodeAt(maxFrac) >= 53; // '5'
    const kept = (int + frac.slice(0, maxFrac)).replace(/^0+(?=\d)/, '');
    let scaled = BigInt(kept);
    if (roundUp) scaled += 1n;
    const digits = scaled.toString().padStart(maxFrac + 1, '0');
    int = digits.slice(0, digits.length - maxFrac);
    frac = digits.slice(digits.length - maxFrac);
  }

  frac = frac.replace(/0+$/, '').padEnd(minFrac, '0');
  int = int.replace(/^0+(?=\d)/, '');
  if (group) int = int.replace(/\B(?=(\d{3})+(?!\d))/g, ',');

  const isZero = /^[0,]*$/.test(int) && /^0*$/.test(frac);
  const sign = isZero ? '' : p.negative ? '-' : signed ? '+' : '';
  return `${sign}${int}${frac ? `.${frac}` : ''}`;
}

/** USDT amounts: two decimals. */
export const formatQuote = (value: string, signed = false): string =>
  formatDecimal(value, { minFrac: 2, maxFrac: 2, signed });

/** Prices: at least two decimals, up to eight so sub-cent assets stay legible. */
export const formatPrice = (value: string): string =>
  formatDecimal(value, { minFrac: 2, maxFrac: 8 });

/** Base-asset quantities: up to eight decimals, no padding. */
export const formatQuantity = (value: string): string =>
  formatDecimal(value, { minFrac: 0, maxFrac: 8 });

/** Fees are small: two decimals minimum, up to eight so a 0.1% fee on a tiny order is not shown as 0.00. */
export const formatFee = (value: string): string =>
  formatDecimal(value, { minFrac: 2, maxFrac: 8 });
