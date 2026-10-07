/**
 * Exact base-10 arithmetic on decimal strings, for the trading workspace's display helpers.
 *
 * A value is an integer coefficient and a power-of-ten scale (`coef / 10^scale`), so
 * `"0.1" + "0.2"` is `"0.3"` and a quantity snapped to a `0.001` step prints as typed rather
 * than as `0.30000000000000004`. Nothing here rounds unless a function says so in its name.
 *
 * This is not a money engine. `lib/paper/decimal.ts` forbids deriving balances or PnL in the
 * browser, and that rule stands: these helpers size a suggested input, total a book column or
 * compare a draft against a published limit. The server re-validates every order.
 */

export interface Fixed {
  readonly coef: bigint;
  readonly scale: number;
}

const DECIMAL = /^([+-])?(?:(\d+)(?:\.(\d*))?|\.(\d+))$/;

/** Parses `"12"`, `"-0.5"`, `".5"` or `"2."`; null for anything else, including `""`. */
export function parseFixed(value: string | null | undefined): Fixed | null {
  if (value == null) return null;
  const m = DECIMAL.exec(value.trim());
  if (!m) return null;
  const int = m[2] ?? '0';
  const frac = m[3] ?? m[4] ?? '';
  const coef = BigInt(int + frac);
  return { coef: m[1] === '-' ? -coef : coef, scale: frac.length };
}

export const ZERO: Fixed = { coef: 0n, scale: 0 };

function pow10(n: number): bigint {
  return 10n ** BigInt(n);
}

/** The coefficient of `x` expressed at a larger `scale`. */
function at(x: Fixed, scale: number): bigint {
  return x.coef * pow10(scale - x.scale);
}

export function add(a: Fixed, b: Fixed): Fixed {
  const scale = Math.max(a.scale, b.scale);
  return { coef: at(a, scale) + at(b, scale), scale };
}

export function sub(a: Fixed, b: Fixed): Fixed {
  const scale = Math.max(a.scale, b.scale);
  return { coef: at(a, scale) - at(b, scale), scale };
}

export function mul(a: Fixed, b: Fixed): Fixed {
  return { coef: a.coef * b.coef, scale: a.scale + b.scale };
}

export function cmp(a: Fixed, b: Fixed): -1 | 0 | 1 {
  const scale = Math.max(a.scale, b.scale);
  const d = at(a, scale) - at(b, scale);
  return d < 0n ? -1 : d > 0n ? 1 : 0;
}

export function min(a: Fixed, b: Fixed): Fixed {
  return cmp(a, b) <= 0 ? a : b;
}

export function max(a: Fixed, b: Fixed): Fixed {
  return cmp(a, b) >= 0 ? a : b;
}

export function isPositive(x: Fixed): boolean {
  return x.coef > 0n;
}

/** Integer division rounding toward negative infinity (BigInt `/` truncates toward zero). */
function floorDiv(n: bigint, d: bigint): bigint {
  const q = n / d;
  return (n % d !== 0n) && (n < 0n) !== (d < 0n) ? q - 1n : q;
}

/** `a / b` floored to `scale` fraction digits. Throws on a zero divisor. */
export function divFloor(a: Fixed, b: Fixed, scale: number): Fixed {
  if (b.coef === 0n) throw new RangeError('division by zero');
  // a/b = (a.coef / 10^a.s) / (b.coef / 10^b.s); scaled by 10^scale.
  const num = a.coef * pow10(scale + b.scale);
  const den = b.coef * pow10(a.scale);
  return { coef: floorDiv(num, den), scale };
}

/** Removes trailing fractional zeros: `1.2300` → `1.23`, `5.000` → `5`. */
export function normalize(x: Fixed): Fixed {
  let { coef, scale } = x;
  while (scale > 0 && coef % 10n === 0n) {
    coef /= 10n;
    scale--;
  }
  return { coef, scale };
}

/** Fraction digits a grid step needs: `0.01000000` → 2, `1.00000000` → 0, `0.05` → 2. */
export function decimalsOf(step: Fixed): number {
  return normalize(step).scale;
}

/** The largest multiple of `step` not above `x`. A non-positive step returns `x` unchanged. */
export function floorToStep(x: Fixed, step: Fixed): Fixed {
  if (step.coef <= 0n) return x;
  const s = normalize(step);
  const scale = Math.max(x.scale, s.scale);
  const units = floorDiv(at(x, scale), at(s, scale));
  return { coef: units * s.coef, scale: s.scale };
}

/** The multiple of `step` nearest `x`, halves rounding up. A non-positive step returns `x`. */
export function roundToStep(x: Fixed, step: Fixed): Fixed {
  if (step.coef <= 0n) return x;
  const s = normalize(step);
  const scale = Math.max(x.scale, s.scale);
  const sv = at(s, scale);
  const units = floorDiv(at(x, scale) * 2n + sv, sv * 2n);
  return { coef: units * s.coef, scale: s.scale };
}

/** Plain decimal text with exactly `decimals` fraction digits (padding or flooring). */
export function toFixedDigits(x: Fixed, decimals: number): string {
  const v = decimals >= x.scale ? at(x, decimals) : floorDiv(x.coef, pow10(x.scale - decimals));
  return digits(v, decimals);
}

/** Plain decimal text at the value's own scale, trailing zeros trimmed: `1.50` → `1.5`. */
export function toPlain(x: Fixed): string {
  const n = normalize(x);
  return digits(n.coef, n.scale);
}

function digits(v: bigint, scale: number): string {
  const negative = v < 0n;
  const abs = (negative ? -v : v).toString().padStart(scale + 1, '0');
  const int = abs.slice(0, abs.length - scale);
  const frac = scale > 0 ? abs.slice(abs.length - scale) : '';
  const isZero = /^0*$/.test(int + frac);
  return `${negative && !isZero ? '-' : ''}${int}${frac ? `.${frac}` : ''}`;
}

/** A float for pixel maths (bar widths, slider position). Never for a value that is shown. */
export function toNumber(x: Fixed): number {
  return Number(toPlain(x));
}

/** Compares two decimal strings; unparsable input counts as zero. */
export function compareDecimal(a: string | null | undefined, b: string | null | undefined): -1 | 0 | 1 {
  return cmp(parseFixed(a) ?? ZERO, parseFixed(b) ?? ZERO);
}

/** The smaller of two decimal strings, returned verbatim; unparsable input counts as zero. */
export function minDecimal(a: string, b: string): string {
  return compareDecimal(a, b) <= 0 ? a : b;
}
