import { describe, expect, it } from 'vitest';
import {
  classifyTrend,
  crossAgreesWithStructure,
  detectTouch,
  findAlignment,
  findLastCross,
  isForming,
  stateDirection,
  validateEmaPeriods,
} from './trend';
import { ema, emaRibbon } from './ema';
import {
  downThenUp,
  flatCloses,
  makeCandles,
  monotonicDown,
  monotonicUp,
  ribbonFlipDown,
  ribbonFlipUp,
  tangledAfterCross,
  upThenDown,
} from './fixtures';
import type { TrendConfig } from './trend';

const CONFIG: TrendConfig = {
  emaPeriods: [7, 25, 50, 100, 200],
  formationWindow: 5,
  touchThreshold: 0.0015,
};

describe('validateEmaPeriods', () => {
  it('accepts a strictly ascending set of at least two periods', () => {
    expect(validateEmaPeriods([7, 25, 50, 100, 200]).ok).toBe(true);
    expect(validateEmaPeriods([2, 3]).ok).toBe(true);
  });

  it('rejects fewer than two periods', () => {
    const result = validateEmaPeriods([7]);
    expect(result.ok).toBe(false);
    expect(result.message).toMatch(/two/i);
  });

  it('rejects a non-integer period', () => {
    expect(validateEmaPeriods([7, 25.5]).ok).toBe(false);
  });

  it('rejects a non-positive period', () => {
    expect(validateEmaPeriods([0, 25]).ok).toBe(false);
    expect(validateEmaPeriods([-7, 25]).ok).toBe(false);
  });

  it('rejects an unsorted set', () => {
    const result = validateEmaPeriods([25, 7, 50]);
    expect(result.ok).toBe(false);
    expect(result.message).toMatch(/ascend/i);
  });

  it('rejects duplicate periods', () => {
    expect(validateEmaPeriods([25, 25]).ok).toBe(false);
  });
});

describe('findAlignment', () => {
  const candles = makeCandles(monotonicUp(10));

  it('measures how long the current ordering has held', () => {
    //                     idx: 0  1  2  3  4
    const series = [
      [1, 1, 9, 9, 9],
      [2, 2, 8, 8, 8],
      [3, 3, 7, 7, 7],
    ];
    const alignment = findAlignment(series, candles, 10);

    expect(alignment.direction).toBe('UP');
    expect(alignment.candlesSinceAlignment).toBe(2);
    expect(alignment.alignedSinceCloseTime).toBe(candles[2]!.closeTime);
    expect(alignment.saturated).toBe(false);
  });

  it('reports no alignment for a tangled newest candle', () => {
    const series = [
      [9, 9],
      [8, 7],
      [7, 8],
    ];
    expect(findAlignment(series, candles, 10)).toMatchObject({
      direction: null,
      candlesSinceAlignment: 0,
      saturated: false,
    });
  });

  it('saturates rather than dating an alignment to the longest EMA seed', () => {
    // Every candle where the 200 EMA exists is aligned. The trend predates our history,
    // so the count must read as a lower bound, not as an exact age.
    const alignment = findAlignment(
      emaRibbon(monotonicUp(300), CONFIG.emaPeriods).series,
      makeCandles(monotonicUp(300)),
      300,
    );

    expect(alignment.direction).toBe('UP');
    expect(alignment.saturated).toBe(true);
  });

  it('saturates when the lookback runs out before the ordering breaks', () => {
    const series = [
      [1, 9, 9, 9, 9],
      [2, 8, 8, 8, 8],
      [3, 7, 7, 7, 7],
    ];
    const capped = findAlignment(series, candles, 2);

    expect(capped.candlesSinceAlignment).toBe(2);
    expect(capped.saturated).toBe(true);
    // The same series searched fully finds the real break one candle further back.
    expect(findAlignment(series, candles, 10)).toMatchObject({
      candlesSinceAlignment: 3,
      saturated: false,
    });
  });
});

describe('findLastCross', () => {
  const pair = { fast: 8, slow: 21 };

  it('locates a bullish cross and its recency', () => {
    const closes = downThenUp(100, 12);
    const candles = makeCandles(closes);
    const cross = findLastCross(
      ema(closes, pair.fast).values,
      ema(closes, pair.slow).values,
      candles,
    );

    expect(cross).not.toBeNull();
    expect(cross!.direction).toBe('UP');
    expect(cross!.candlesSinceCross).toBeGreaterThanOrEqual(0);
    expect(cross!.crossCloseTime).toBe(candles[cross!.index]!.closeTime);
  });

  it('locates a bearish cross', () => {
    const closes = upThenDown(100, 12);
    const cross = findLastCross(
      ema(closes, pair.fast).values,
      ema(closes, pair.slow).values,
      makeCandles(closes),
    );
    expect(cross!.direction).toBe('DOWN');
  });

  it('returns null when the lines never swap order', () => {
    const closes = monotonicUp(150);
    const cross = findLastCross(
      ema(closes, pair.fast).values,
      ema(closes, pair.slow).values,
      makeCandles(closes),
    );
    expect(cross).toBeNull();
  });
});

describe('classifyTrend', () => {
  it('reports FORMING_UP for a freshly aligned ribbon confirmed by price', () => {
    const analysis = classifyTrend(makeCandles(ribbonFlipUp()), '1h', CONFIG);

    expect(analysis.state).toBe('FORMING_UP');
    expect(analysis.insufficientHistory).toBe(false);
    expect(analysis.alignment.direction).toBe('UP');
    expect(analysis.alignment.candlesSinceAlignment).toBeLessThanOrEqual(CONFIG.formationWindow);
    expect(analysis.lastClose).toBeGreaterThan(analysis.emaValues[0]!);
  });

  it('reports FORMING_DOWN for the mirror case', () => {
    const analysis = classifyTrend(makeCandles(ribbonFlipDown()), '4h', CONFIG);

    expect(analysis.state).toBe('FORMING_DOWN');
    expect(analysis.alignment.direction).toBe('DOWN');
    expect(analysis.lastClose).toBeLessThan(analysis.emaValues[0]!);
  });

  it('demotes an alignment past the formation window to ESTABLISHED_UP', () => {
    const analysis = classifyTrend(makeCandles(ribbonFlipUp(260, 32)), '1h', CONFIG);

    expect(analysis.state).toBe('ESTABLISHED_UP');
    expect(analysis.alignment.candlesSinceAlignment).toBeGreaterThan(CONFIG.formationWindow);
  });

  it('stays NEUTRAL for a tangled ribbon even with a fresh trigger-pair cross', () => {
    // The headline case: 7 crosses 25 on a bounce inside a downtrend while 50/100/200 stay
    // in their old order. A pair-only classifier would call this a new uptrend.
    const analysis = classifyTrend(makeCandles(tangledAfterCross()), '1h', CONFIG);

    expect(analysis.cross?.direction).toBe('UP');
    expect(analysis.cross!.candlesSinceCross).toBeLessThanOrEqual(CONFIG.formationWindow);
    expect(analysis.alignment.direction).toBeNull();
    expect(analysis.state).toBe('NEUTRAL');
  });

  it('reports NEUTRAL when price contradicts a fresh alignment', () => {
    // Same rally, then one hard down candle: the ribbon is still ordered up, but the close
    // has dropped below the trigger line, so the formation is unconfirmed.
    const closes = ribbonFlipUp();
    const analysis = classifyTrend(makeCandles([...closes, closes.at(-1)! * 0.8]), '1h', CONFIG);

    expect(analysis.alignment.direction).toBe('UP');
    expect(analysis.alignment.candlesSinceAlignment).toBeLessThanOrEqual(CONFIG.formationWindow);
    expect(analysis.lastClose).toBeLessThan(analysis.emaValues[0]!);
    expect(analysis.state).toBe('NEUTRAL');
  });

  it('classifies a trend older than the searchable history as established and saturated', () => {
    const analysis = classifyTrend(makeCandles(monotonicUp(300)), '1d', CONFIG);

    expect(analysis.state).toBe('ESTABLISHED_UP');
    expect(analysis.alignment.saturated).toBe(true);
    expect(analysis.cross).toBeUndefined();
  });

  it('classifies the mirror long-running trend as ESTABLISHED_DOWN', () => {
    expect(classifyTrend(makeCandles(monotonicDown(300)), '1d', CONFIG).state).toBe(
      'ESTABLISHED_DOWN',
    );
  });

  it('flags insufficient history below the minimum candle floor', () => {
    const analysis = classifyTrend(makeCandles(monotonicUp(249)), '5m', CONFIG);

    expect(analysis.insufficientHistory).toBe(true);
    expect(analysis.state).toBe('NEUTRAL');
    expect(analysis.emaValues).toEqual([]);
  });

  it('requires a settling margin beyond the longest period', () => {
    // 260 candles clears the 250 floor but not 200 + the 50-candle settling margin.
    const analysis = classifyTrend(makeCandles(monotonicUp(260)), '5m', {
      ...CONFIG,
      emaPeriods: [7, 25, 50, 100, 220],
    });

    expect(analysis.insufficientHistory).toBe(true);
  });

  it('marks a flat series as inside the touch band and unaligned', () => {
    const analysis = classifyTrend(makeCandles(flatCloses(300)), '1h', CONFIG);

    expect(analysis.emaDistance).toBeCloseTo(0, 12);
    expect(analysis.inTouchBand).toBe(true);
    // Every line sits on the same value, which is not a strict ordering.
    expect(analysis.alignment.direction).toBeNull();
    expect(analysis.state).toBe('NEUTRAL');
  });

  it('reports every ribbon value in period order', () => {
    const analysis = classifyTrend(makeCandles(monotonicUp(300)), '1h', CONFIG);

    expect(analysis.emaValues).toHaveLength(CONFIG.emaPeriods.length);
    for (let i = 1; i < analysis.emaValues.length; i++) {
      expect(analysis.emaValues[i - 1]!).toBeGreaterThan(analysis.emaValues[i]!);
    }
  });

  it('honours a capped alignment lookback', () => {
    const candles = makeCandles(ribbonFlipUp(260, 60));
    const full = classifyTrend(candles, '1h', CONFIG);
    const capped = classifyTrend(candles, '1h', { ...CONFIG, alignmentLookback: 6 });

    expect(full.alignment.candlesSinceAlignment).toBeGreaterThan(6);
    expect(capped.alignment.candlesSinceAlignment).toBe(6);
    expect(capped.alignment.saturated).toBe(true);
    // Capping costs precision on the age, never correctness on the state.
    expect(capped.state).toBe(full.state);
  });

  it('sets crossedOnLastCandle only on the crossing candle', () => {
    const closes = tangledAfterCross(280, 14);
    const withCross = closes.slice(0, closes.length - 4);
    const analysis = classifyTrend(makeCandles(withCross), '1h', CONFIG);

    expect(analysis.cross!.candlesSinceCross).toBe(0);
    expect(analysis.crossedOnLastCandle).toBe(true);
    expect(classifyTrend(makeCandles(closes), '1h', CONFIG).crossedOnLastCandle).toBe(false);
  });

  it('is pure: identical input yields identical output', () => {
    const candles = makeCandles(ribbonFlipUp());
    expect(classifyTrend(candles, '1h', CONFIG)).toEqual(classifyTrend(candles, '1h', CONFIG));
  });

  it('does not mutate its input candles', () => {
    const candles = makeCandles(ribbonFlipUp());
    const snapshot = JSON.stringify(candles);
    classifyTrend(candles, '1h', CONFIG);
    expect(JSON.stringify(candles)).toBe(snapshot);
  });
});

describe('crossAgreesWithStructure', () => {
  it('agrees when an up cross happens above a rising long pair', () => {
    expect(crossAgreesWithStructure({ emaValues: [10, 9, 8, 7, 6] }, 'UP')).toBe(true);
  });

  it('disagrees when an up cross happens below a falling long pair', () => {
    expect(crossAgreesWithStructure({ emaValues: [10, 9, 8, 6, 7] }, 'UP')).toBe(false);
  });

  it('mirrors for a down cross', () => {
    expect(crossAgreesWithStructure({ emaValues: [1, 2, 3, 4, 5] }, 'DOWN')).toBe(true);
    expect(crossAgreesWithStructure({ emaValues: [1, 2, 3, 5, 4] }, 'DOWN')).toBe(false);
  });

  it('is false when the ribbon has no values', () => {
    expect(crossAgreesWithStructure({ emaValues: [] }, 'UP')).toBe(false);
  });
});

describe('detectTouch', () => {
  const threshold = 0.0015;

  it('treats a gap inside the band as a touch', () => {
    expect(detectTouch({ emaDistance: 0.004 }, { emaDistance: 0.0005 }, threshold)).toEqual({
      inBand: true,
      entered: true,
    });
  });

  it('does not report a touch outside the band', () => {
    expect(detectTouch({ emaDistance: 0.01 }, { emaDistance: 0.004 }, threshold)).toEqual({
      inBand: false,
      entered: false,
    });
  });

  it('does not re-report entry while the lines stay inside the band', () => {
    expect(detectTouch({ emaDistance: 0.001 }, { emaDistance: 0.0008 }, threshold)).toEqual({
      inBand: true,
      entered: false,
    });
  });

  it('treats the first observation inside the band as an entry', () => {
    expect(detectTouch(undefined, { emaDistance: 0.0009 }, threshold)).toEqual({
      inBand: true,
      entered: true,
    });
  });

  it('includes the threshold boundary in the band', () => {
    expect(detectTouch({ emaDistance: 0.01 }, { emaDistance: threshold }, threshold).inBand).toBe(
      true,
    );
  });
});

describe('state helpers', () => {
  it('identifies forming states', () => {
    expect(isForming('FORMING_UP')).toBe(true);
    expect(isForming('FORMING_DOWN')).toBe(true);
    expect(isForming('ESTABLISHED_UP')).toBe(false);
    expect(isForming('NEUTRAL')).toBe(false);
  });

  it('maps states to a direction', () => {
    expect(stateDirection('FORMING_UP')).toBe('UP');
    expect(stateDirection('ESTABLISHED_DOWN')).toBe('DOWN');
    expect(stateDirection('NEUTRAL')).toBeNull();
  });
});
