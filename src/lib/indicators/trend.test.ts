import { describe, expect, it } from 'vitest';
import { classifyTrend, detectTouch, findLastCross, isForming, stateDirection } from './trend';
import { ema } from './ema';
import { downThenUp, flatCloses, makeCandles, monotonicUp, upThenDown } from './fixtures';
import type { TrendConfig } from './trend';

const CONFIG: TrendConfig = {
  fastPeriod: 8,
  slowPeriod: 21,
  formationWindow: 5,
  touchThreshold: 0.0015,
};

describe('findLastCross', () => {
  it('locates a bullish cross and its recency', () => {
    const closes = downThenUp(100, 12);
    const candles = makeCandles(closes);
    const fast = ema(closes, CONFIG.fastPeriod).values;
    const slow = ema(closes, CONFIG.slowPeriod).values;

    const cross = findLastCross(fast, slow, candles);

    expect(cross).not.toBeNull();
    expect(cross!.direction).toBe('UP');
    expect(cross!.candlesSinceCross).toBeGreaterThanOrEqual(0);
    expect(cross!.crossCloseTime).toBe(candles[cross!.index]!.closeTime);
  });

  it('locates a bearish cross', () => {
    const closes = upThenDown(100, 12);
    const candles = makeCandles(closes);
    const cross = findLastCross(
      ema(closes, CONFIG.fastPeriod).values,
      ema(closes, CONFIG.slowPeriod).values,
      candles,
    );
    expect(cross!.direction).toBe('DOWN');
  });

  it('returns null when the lines never swap order', () => {
    const closes = monotonicUp(150);
    const candles = makeCandles(closes);
    const cross = findLastCross(
      ema(closes, CONFIG.fastPeriod).values,
      ema(closes, CONFIG.slowPeriod).values,
      candles,
    );
    expect(cross).toBeNull();
  });
});

describe('classifyTrend', () => {
  it('reports FORMING_UP for a recent bullish cross confirmed by price', () => {
    // 100 down candles then 8 up candles puts the cross 2 closed candles back.
    const candles = makeCandles(downThenUp(100, 8));
    const analysis = classifyTrend(candles, '1h', CONFIG);

    expect(analysis.state).toBe('FORMING_UP');
    expect(analysis.insufficientHistory).toBe(false);
    expect(analysis.cross?.direction).toBe('UP');
    expect(analysis.cross!.candlesSinceCross).toBe(2);
    expect(analysis.lastClose).toBeGreaterThan(analysis.fastEma);
  });

  it('reports FORMING_DOWN for a recent bearish cross confirmed by price', () => {
    const candles = makeCandles(upThenDown(100, 8));
    const analysis = classifyTrend(candles, '4h', CONFIG);

    expect(analysis.state).toBe('FORMING_DOWN');
    expect(analysis.cross?.direction).toBe('DOWN');
    expect(analysis.cross!.candlesSinceCross).toBe(2);
    expect(analysis.lastClose).toBeLessThan(analysis.fastEma);
  });

  it('keeps a cross exactly at the window boundary in the forming state', () => {
    // 11 up candles puts the cross 5 back, which equals the formation window.
    const analysis = classifyTrend(makeCandles(downThenUp(100, 11)), '1h', CONFIG);

    expect(analysis.cross!.candlesSinceCross).toBe(CONFIG.formationWindow);
    expect(analysis.state).toBe('FORMING_UP');
  });

  it('demotes a cross one candle past the window', () => {
    const analysis = classifyTrend(makeCandles(downThenUp(100, 12)), '1h', CONFIG);

    expect(analysis.cross!.candlesSinceCross).toBe(CONFIG.formationWindow + 1);
    expect(analysis.state).toBe('ESTABLISHED_UP');
  });

  it('demotes a cross older than the formation window to ESTABLISHED_UP', () => {
    const candles = makeCandles(downThenUp(100, 40));
    const analysis = classifyTrend(candles, '1h', CONFIG);

    expect(analysis.state).toBe('ESTABLISHED_UP');
    expect(analysis.cross!.candlesSinceCross).toBeGreaterThan(CONFIG.formationWindow);
  });

  it('reports NEUTRAL when price contradicts a recent bullish cross', () => {
    // Rally far enough to cross the EMAs, then a hard down candle so the last close
    // sits below the fast EMA while the cross is still inside the formation window.
    const closes = [...downThenUp(100, 9), 100];
    const candles = makeCandles(closes);
    const analysis = classifyTrend(candles, '1h', CONFIG);

    expect(analysis.cross?.direction).toBe('UP');
    expect(analysis.cross!.candlesSinceCross).toBe(4);
    expect(analysis.lastClose).toBeLessThan(analysis.fastEma);
    expect(analysis.state).toBe('NEUTRAL');
  });

  it('classifies by current EMA ordering when no cross exists in the history', () => {
    const analysis = classifyTrend(makeCandles(monotonicUp(150)), '1d', CONFIG);

    expect(analysis.state).toBe('ESTABLISHED_UP');
    expect(analysis.cross).toBeUndefined();
  });

  it('flags insufficient history and stays NEUTRAL', () => {
    const analysis = classifyTrend(makeCandles(flatCloses(40)), '5m', CONFIG);

    expect(analysis.insufficientHistory).toBe(true);
    expect(analysis.state).toBe('NEUTRAL');
  });

  it('flags insufficient history when the slow period exceeds the series', () => {
    const analysis = classifyTrend(makeCandles(monotonicUp(120)), '5m', {
      ...CONFIG,
      slowPeriod: 200,
    });

    expect(analysis.insufficientHistory).toBe(true);
    expect(analysis.state).toBe('NEUTRAL');
  });

  it('marks a flat series as inside the touch band', () => {
    const analysis = classifyTrend(makeCandles(flatCloses(150)), '1h', CONFIG);

    expect(analysis.emaDistance).toBeCloseTo(0, 12);
    expect(analysis.inTouchBand).toBe(true);
  });

  it('is pure: identical input yields identical output', () => {
    const candles = makeCandles(downThenUp(100, 12));
    expect(classifyTrend(candles, '1h', CONFIG)).toEqual(classifyTrend(candles, '1h', CONFIG));
  });

  it('does not mutate its input candles', () => {
    const candles = makeCandles(downThenUp(100, 12));
    const snapshot = JSON.stringify(candles);
    classifyTrend(candles, '1h', CONFIG);
    expect(JSON.stringify(candles)).toBe(snapshot);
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
