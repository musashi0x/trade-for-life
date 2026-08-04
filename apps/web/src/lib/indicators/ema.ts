export interface EmaResult {
  /**
   * Index-aligned with the input series. Entries before `period - 1` are `undefined`
   * because the EMA is not yet defined there.
   */
  values: (number | undefined)[];
  /** True when the input was shorter than `period`; `values` is then empty. */
  insufficientData: boolean;
}

/**
 * Exponential moving average, seeded with the simple moving average of the first
 * `period` values and advanced with the multiplier `2 / (period + 1)`.
 *
 * Seeding with an SMA rather than zero avoids the strong downward bias a zero-seeded
 * series carries through its first several periods.
 */
export function ema(values: readonly number[], period: number): EmaResult {
  if (!Number.isInteger(period) || period < 1) {
    throw new RangeError(`EMA period must be a positive integer, received ${period}`);
  }
  if (values.length < period) {
    return { values: [], insufficientData: true };
  }

  const out: (number | undefined)[] = new Array(values.length).fill(undefined);

  let sum = 0;
  for (let i = 0; i < period; i++) sum += values[i]!;
  let prev = sum / period;
  out[period - 1] = prev;

  const k = 2 / (period + 1);
  for (let i = period; i < values.length; i++) {
    prev = (values[i]! - prev) * k + prev;
    out[i] = prev;
  }

  return { values: out, insufficientData: false };
}

/** Relative gap between the two EMA lines, used for touch detection. */
export function emaDistance(fast: number, slow: number): number {
  if (slow === 0) return Number.POSITIVE_INFINITY;
  return Math.abs(fast - slow) / Math.abs(slow);
}

export interface RibbonResult {
  /** One EMA series per configured period, in the same order as `periods`. */
  series: (number | undefined)[][];
  /** True when any period was longer than the input; `series` is then empty. */
  insufficientData: boolean;
}

/**
 * Computes every EMA of the ribbon in one pass over the period list.
 *
 * The result is all-or-nothing: if the longest period cannot be computed, the ribbon has
 * no alignment to read, so a partially populated result would only invite callers to
 * classify on an incomplete ribbon.
 */
export function emaRibbon(values: readonly number[], periods: readonly number[]): RibbonResult {
  const series: (number | undefined)[][] = [];

  for (const period of periods) {
    const result = ema(values, period);
    if (result.insufficientData) return { series: [], insufficientData: true };
    series.push(result.values);
  }

  return { series, insufficientData: false };
}

export type AlignmentDirection = 'UP' | 'DOWN' | null;

/**
 * Reads the ribbon ordering at one index.
 *
 * Strict inequality throughout is deliberate: two lines sitting exactly on top of each
 * other is the ambiguous case a trend claim should not be built on.
 */
export function alignmentDirectionAt(
  series: readonly (number | undefined)[][],
  index: number,
): AlignmentDirection {
  if (series.length < 2) return null;

  const values: number[] = [];
  for (const line of series) {
    const value = line[index];
    if (value === undefined) return null;
    values.push(value);
  }

  let ascending = true;
  let descending = true;
  for (let i = 1; i < values.length; i++) {
    if (!(values[i - 1]! > values[i]!)) ascending = false;
    if (!(values[i - 1]! < values[i]!)) descending = false;
  }

  if (ascending) return 'UP';
  if (descending) return 'DOWN';
  return null;
}
