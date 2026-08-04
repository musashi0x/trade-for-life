import { describe, expect, it } from 'vitest';
import { makeCandles, monotonicUp } from '@/lib/indicators/generators';
import { ribbonHistoryGeometry, ribbonLineColor, type RibbonHistoryLayout } from './ribbonHistory';

const layout: RibbonHistoryLayout = {
  width: 100,
  height: 50,
  padX: 0,
  padY: 0,
  limit: 10,
  gridLines: 3,
};

/** First coordinate of a path, as [x, y]. */
function firstPoint(d: string): [number, number] {
  const match = /M([\d.-]+),([\d.-]+)/.exec(d);
  return [Number(match![1]), Number(match![2])];
}

function pointCount(d: string): number {
  return d ? d.trim().split(' ').length : 0;
}

describe('ribbonHistoryGeometry', () => {
  it('spreads the visible window evenly across the width', () => {
    const candles = makeCandles(monotonicUp(10));
    const geometry = ribbonHistoryGeometry(candles, [], layout)!;

    expect(geometry.count).toBe(10);
    expect(firstPoint(geometry.pricePath)[0]).toBe(0);
    expect(geometry.pricePath.endsWith('100.00,0.00')).toBe(true);
  });

  it('draws only the last `limit` candles', () => {
    const candles = makeCandles(monotonicUp(60));
    const geometry = ribbonHistoryGeometry(candles, [], { ...layout, limit: 10 })!;

    expect(geometry.count).toBe(10);
    expect(pointCount(geometry.pricePath)).toBe(10);
  });

  it('seeds the EMA from candles before the window, so the visible line is complete', () => {
    const candles = makeCandles(monotonicUp(60));
    const geometry = ribbonHistoryGeometry(candles, [25], { ...layout, limit: 10 })!;

    // A 25-period EMA over a 10-candle window is only drawable because the 50 candles
    // ahead of it were averaged first.
    expect(pointCount(geometry.lines[0]!.d)).toBe(10);
  });

  it('drops a period with no history instead of blanking the chart', () => {
    const candles = makeCandles(monotonicUp(30));
    const geometry = ribbonHistoryGeometry(candles, [7, 200], layout)!;

    expect(pointCount(geometry.lines[0]!.d)).toBe(10);
    expect(geometry.lines[1]!.d).toBe('');
    expect(geometry.pricePath).not.toBe('');
  });

  it('scales price and EMAs together so their vertical order survives', () => {
    const candles = makeCandles(monotonicUp(60));
    const geometry = ribbonHistoryGeometry(candles, [7], { ...layout, limit: 10 })!;

    // Rising series: the close leads its own EMA, so it must sit above it on screen.
    expect(firstPoint(geometry.pricePath)[1]).toBeLessThan(firstPoint(geometry.lines[0]!.d)[1]);
  });

  it('places the alignment marker that many candles back from the newest', () => {
    const candles = makeCandles(monotonicUp(10));
    const geometry = ribbonHistoryGeometry(candles, [], {
      ...layout,
      candlesSinceAlignment: 9,
    })!;

    expect(geometry.markerX).toBe(0);
  });

  it('omits the marker when the alignment predates the window', () => {
    const candles = makeCandles(monotonicUp(10));
    const geometry = ribbonHistoryGeometry(candles, [], {
      ...layout,
      candlesSinceAlignment: 40,
    })!;

    expect(geometry.markerX).toBeNull();
  });

  it('omits the marker when nothing has aligned', () => {
    const candles = makeCandles(monotonicUp(10));
    const geometry = ribbonHistoryGeometry(candles, [], {
      ...layout,
      candlesSinceAlignment: null,
    })!;

    expect(geometry.markerX).toBeNull();
  });

  it('returns null when there is nothing to draw a line between', () => {
    expect(ribbonHistoryGeometry(makeCandles([100]), [], layout)).toBeNull();
    expect(ribbonHistoryGeometry([], [], layout)).toBeNull();
  });

  it('keeps a flat series inside the plot rather than dividing by a zero span', () => {
    const candles = makeCandles([100, 100, 100, 100]);
    const geometry = ribbonHistoryGeometry(candles, [], layout)!;

    const ys = geometry.pricePath
      .split(' ')
      .map((point) => Number(point.slice(1).split(',')[1]));

    expect(ys).toHaveLength(4);
    for (const y of ys) expect(y).toBe(50);
  });

  it('places interior grid rules evenly', () => {
    const geometry = ribbonHistoryGeometry(makeCandles(monotonicUp(10)), [], layout)!;
    expect(geometry.gridYs).toEqual([12.5, 25, 37.5]);
  });
});

describe('ribbonLineColor', () => {
  it('gives the fastest line the direction colour undiluted', () => {
    expect(ribbonLineColor(0, 5, 'var(--color-up)')).toContain('var(--color-up) 100%');
  });

  it('fades towards neutral as the period grows', () => {
    const fast = ribbonLineColor(1, 5, 'var(--color-up)');
    const slow = ribbonLineColor(4, 5, 'var(--color-up)');
    expect(fast).toContain('80%');
    expect(slow).toContain('20%');
  });

  it('returns the direction colour outright for a single-line ribbon', () => {
    expect(ribbonLineColor(0, 1, 'var(--color-down)')).toBe('var(--color-down)');
  });
});
