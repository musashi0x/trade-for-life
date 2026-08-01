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
