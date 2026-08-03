import { describe, expect, it } from 'vitest';
import {
  crossVectors,
  emaVectors,
  makeCandles as goldenMakeCandles,
  meta,
  mtfVectors,
  series as goldenSeries,
  trendVectors,
} from '@trade-for-life/fixtures';
import * as generators from './generators';
import { ema } from './ema';
import { classifyTrend, findLastCross } from './trend';
import { evaluateMtf } from './mtf';

const HOUR = 60 * 60_000;
const TOLERANCE = 1e-8;

/**
 * Guards the golden vectors in `@trade-for-life/fixtures`.
 *
 * The goldens are generated from this implementation and then frozen, which leaves two
 * ways for them to rot silently: someone edits `generators.ts` without regenerating, or
 * someone changes an indicator and regenerates to make a failing test pass. The first is
 * caught here. The second is a review problem, called out in the fixtures README.
 *
 * This is also the TypeScript half of the cross-language parity check — the Go suite runs
 * these same vectors, so a failure here means the two implementations are about to
 * disagree about identical input.
 */

/** Every pinned generator call, matching the map in `fixtures.ts`. */
const PINNED: [string, () => number[]][] = [
  ['flat_300', () => generators.flatCloses(300)],
  ['monotonic_up_10', () => generators.monotonicUp(10)],
  ['monotonic_up_120', () => generators.monotonicUp(120)],
  ['monotonic_up_150', () => generators.monotonicUp(150)],
  ['monotonic_up_249', () => generators.monotonicUp(249)],
  ['monotonic_up_260', () => generators.monotonicUp(260)],
  ['monotonic_up_300', () => generators.monotonicUp(300)],
  ['monotonic_down_300', () => generators.monotonicDown(300)],
  ['monotonic_down_280_step2', () => generators.monotonicDown(280, 2_000, 2)],
  ['monotonic_down_300_step2', () => generators.monotonicDown(300, 2_000, 2)],
  ['down_then_up_100_12', () => generators.downThenUp(100, 12)],
  ['up_then_down_100_12', () => generators.upThenDown(100, 12)],
  ['ribbon_flip_up', () => generators.ribbonFlipUp()],
  ['ribbon_flip_up_260_32', () => generators.ribbonFlipUp(260, 32)],
  ['ribbon_flip_up_260_60', () => generators.ribbonFlipUp(260, 60)],
  ['ribbon_flip_down', () => generators.ribbonFlipDown()],
  ['tangled_after_cross', () => generators.tangledAfterCross()],
];

describe('golden series', () => {
  it.each(PINNED)('%s still matches what the generator produces', (name, generate) => {
    expect(goldenSeries[name]).toBeDefined();
    expect(generate()).toEqual(goldenSeries[name]!.closes);
  });

  it('covers every series the goldens declare', () => {
    // `ribbon_flip_up_then_drop` is derived rather than a plain generator call, so it is
    // the one legitimate exception.
    const pinnedNames = new Set([...PINNED.map(([name]) => name), 'ribbon_flip_up_then_drop']);
    expect(new Set(Object.keys(goldenSeries))).toEqual(pinnedNames);
  });

  it('expands closes to candles the same way in both packages', () => {
    const closes = generators.monotonicUp(300);
    expect(goldenMakeCandles(closes, HOUR)).toEqual(generators.makeCandles(closes, HOUR));
  });

  it('records counts matching the vectors on disk', () => {
    expect(meta.counts).toEqual({
      series: Object.keys(goldenSeries).length,
      ema: emaVectors.length,
      trend: trendVectors.length,
      cross: crossVectors.length,
      mtf: mtfVectors.length,
    });
  });
});

describe('golden ema vectors', () => {
  it.each(emaVectors.map((v) => [v.name, v] as const))('%s', (_name, vector) => {
    const closes = vector.closes ?? goldenSeries[vector.series!]!.closes;
    const result = ema(closes, vector.period);

    expect(result.insufficientData).toBe(vector.insufficientData);
    expect(result.values).toHaveLength(vector.values.length);

    vector.values.forEach((expected, i) => {
      const actual = result.values[i];
      if (expected === null) {
        expect(actual).toBeUndefined();
      } else {
        expect(actual).toBeCloseTo(expected, 8);
      }
    });
  });
});

describe('golden trend vectors', () => {
  it.each(trendVectors.map((v) => [v.name, v] as const))('%s', (_name, vector) => {
    const source = goldenSeries[vector.series]!;
    const actual = classifyTrend(
      goldenMakeCandles(source.closes, source.stepMs),
      vector.timeframe,
      vector.config,
    );
    const { emaValues, emaDistance, ...rest } = vector.expected;

    // Structural fields must match exactly; the floats get a tolerance.
    expect({ ...actual, emaValues: undefined, emaDistance: undefined }).toEqual({
      ...rest,
      emaValues: undefined,
      emaDistance: undefined,
    });
    expect(actual.emaValues).toHaveLength(emaValues.length);
    emaValues.forEach((expected, i) => {
      expect(actual.emaValues[i]).toBeCloseTo(expected, 8);
    });

    if (Number.isFinite(emaDistance)) {
      expect(actual.emaDistance).toBeCloseTo(emaDistance, 8);
    } else {
      // `Infinity` survives the JSON round-trip as a sentinel string; if that decoding
      // ever breaks, this reads as `0` and the assertion catches it.
      expect(actual.emaDistance).toBe(emaDistance);
    }
  });
});

describe('golden cross vectors', () => {
  it.each(crossVectors.map((v) => [v.name, v] as const))('%s', (_name, vector) => {
    const source = goldenSeries[vector.series]!;
    const actual = findLastCross(
      ema(source.closes, vector.fastPeriod).values,
      ema(source.closes, vector.slowPeriod).values,
      goldenMakeCandles(source.closes, source.stepMs),
    );
    expect(actual).toEqual(vector.expected);
  });
});

describe('golden mtf vectors', () => {
  it.each(mtfVectors.map((v) => [v.name, v] as const))('%s', (_name, vector) => {
    expect(evaluateMtf(vector.analyses, vector.settings)).toEqual(vector.expected);
  });
});

describe('non-finite encoding', () => {
  it('round-trips Infinity rather than collapsing it to null', () => {
    const insufficient = trendVectors.find((v) => v.expected.insufficientHistory);
    expect(insufficient).toBeDefined();
    expect(insufficient!.expected.emaDistance).toBe(Number.POSITIVE_INFINITY);
  });

  it('keeps the tolerance the Go suite has to match', () => {
    expect(TOLERANCE).toBe(1e-8);
  });
});
