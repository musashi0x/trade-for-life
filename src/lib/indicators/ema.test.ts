import { describe, expect, it } from 'vitest';
import { ema, emaDistance } from './ema';

const TOLERANCE = 1e-8;

describe('ema', () => {
  it('seeds with the SMA and advances with 2/(period+1)', () => {
    // closes 1..10, period 3: SMA(1,2,3) = 2, k = 0.5, then each step lands on the close - 1.
    const { values, insufficientData } = ema([1, 2, 3, 4, 5, 6, 7, 8, 9, 10], 3);

    expect(insufficientData).toBe(false);
    expect(values[0]).toBeUndefined();
    expect(values[1]).toBeUndefined();
    expect(values[2]).toBeCloseTo(2, 12);
    expect(values[3]).toBeCloseTo(3, 12);
    expect(values[4]).toBeCloseTo(4, 12);
    expect(values[9]).toBeCloseTo(9, 12);
  });

  it('matches a hand-computed period-5 case', () => {
    // SMA(2,4,6,8,10) = 6, k = 1/3, next value = (12 - 6)/3 + 6 = 8.
    const { values } = ema([2, 4, 6, 8, 10, 12], 5);
    expect(values[4]).toBeCloseTo(6, 12);
    expect(values[5]).toBeCloseTo(8, 12);
  });

  it('stays index-aligned with the input', () => {
    const input = [10, 11, 12, 13, 14, 15];
    const { values } = ema(input, 4);
    expect(values).toHaveLength(input.length);
    expect(values.slice(0, 3).every((v) => v === undefined)).toBe(true);
  });

  it('reports insufficient data instead of throwing when the series is too short', () => {
    const result = ema([1, 2], 5);
    expect(result.insufficientData).toBe(true);
    expect(result.values).toEqual([]);
  });

  it('treats a series exactly `period` long as sufficient', () => {
    const result = ema([1, 2, 3], 3);
    expect(result.insufficientData).toBe(false);
    expect(result.values[2]).toBeCloseTo(2, 12);
  });

  it('rejects a non-positive or non-integer period', () => {
    expect(() => ema([1, 2, 3], 0)).toThrow(RangeError);
    expect(() => ema([1, 2, 3], 2.5)).toThrow(RangeError);
  });

  it('is pure: identical input yields identical output', () => {
    const input = [5, 7, 3, 9, 11, 4, 8, 12, 6, 10];
    const a = ema(input, 4);
    const b = ema(input, 4);
    expect(a.values).toEqual(b.values);
    a.values.forEach((v, i) => {
      if (v !== undefined) expect(Math.abs(v - b.values[i]!)).toBeLessThan(TOLERANCE);
    });
  });

  it('does not mutate its input', () => {
    const input = [1, 2, 3, 4, 5];
    const snapshot = [...input];
    ema(input, 3);
    expect(input).toEqual(snapshot);
  });
});

describe('emaDistance', () => {
  it('computes the relative gap', () => {
    expect(emaDistance(100.05, 100)).toBeCloseTo(0.0005, 12);
    expect(emaDistance(99.95, 100)).toBeCloseTo(0.0005, 12);
  });

  it('is symmetric in sign', () => {
    expect(emaDistance(110, 100)).toBeCloseTo(emaDistance(90, 100), 12);
  });

  it('guards against a zero denominator', () => {
    expect(emaDistance(1, 0)).toBe(Number.POSITIVE_INFINITY);
  });
});
