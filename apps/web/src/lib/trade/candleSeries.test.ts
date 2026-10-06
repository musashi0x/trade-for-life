import { describe, expect, it } from 'vitest';
import type { Candle, MarketKlineFrame } from '@trade-for-life/contracts';
import { barsFromCandles, classifyFrame, mergeFrame } from './candleSeries';

const MIN5 = 5 * 60_000;
const T0 = Date.UTC(2026, 9, 6, 12, 0);

function candle(i: number, close = 100 + i): Candle {
  const openTime = T0 + i * MIN5;
  return { openTime, open: 100, high: 110, low: 90, close, volume: 5, closeTime: openTime + MIN5 - 1 };
}

function frame(i: number, over: Partial<MarketKlineFrame> = {}): MarketKlineFrame {
  const openTime = T0 + i * MIN5;
  return {
    symbol: 'BTCUSDT',
    interval: '5m',
    openTime,
    closeTime: openTime + MIN5 - 1,
    open: '100',
    high: '120',
    low: '95',
    close: '115.5',
    volume: '7.25',
    closed: false,
    eventTime: openTime + 1000,
    ...over,
  };
}

const expected = { symbol: 'BTCUSDT', interval: '5m' as const };

describe('barsFromCandles', () => {
  it('converts open times to seconds, sorts, and keeps one bar per time', () => {
    const bars = barsFromCandles([candle(2), candle(0), candle(1), candle(1, 999)]);
    expect(bars.map((b) => b.time)).toEqual([0, 1, 2].map((i) => (T0 + i * MIN5) / 1000));
    expect(bars[1]!.close).toBe(999);
  });
});

describe('mergeFrame', () => {
  const history = barsFromCandles([candle(0), candle(1), candle(2)]);

  it('appends the forming candle after closed history', () => {
    const { bars, merge } = mergeFrame(history, frame(3), expected);
    expect(merge).toMatchObject({ action: 'append', gap: false });
    expect(bars).toHaveLength(4);
    expect(bars.at(-1)).toEqual({
      time: (T0 + 3 * MIN5) / 1000,
      open: 100,
      high: 120,
      low: 95,
      close: 115.5,
      volume: 7.25,
    });
  });

  it('updates the forming candle in place as trades move its close', () => {
    const first = mergeFrame(history, frame(3), expected).bars;
    const { bars, merge } = mergeFrame(first, frame(3, { close: '118' }), expected);
    expect(merge.action).toBe('update');
    expect(bars).toHaveLength(4);
    expect(bars.at(-1)!.close).toBe(118);
  });

  it('keeps a closed frame and appends the next interval after it', () => {
    let bars = mergeFrame(history, frame(3), expected).bars;
    bars = mergeFrame(bars, frame(3, { closed: true, close: '119' }), expected).bars;
    const next = mergeFrame(bars, frame(4, { close: '120' }), expected);
    expect(next.merge.action).toBe('append');
    expect(next.bars.map((b) => b.close).slice(-2)).toEqual([119, 120]);
  });

  it('ignores a frame older than the last bar, which the chart would reject', () => {
    expect(classifyFrame(history, frame(1), expected).action).toBe('ignore');
  });

  it('ignores frames for another symbol or interval', () => {
    expect(classifyFrame(history, frame(3, { symbol: 'ETHUSDT' }), expected).action).toBe('ignore');
    expect(classifyFrame(history, frame(3, { interval: '1h' }), expected).action).toBe('ignore');
  });

  it('ignores a frame with an unparsable value', () => {
    expect(classifyFrame(history, frame(3, { close: 'NaN' }), expected).action).toBe('ignore');
  });

  it('flags a gap when candles were skipped', () => {
    expect(classifyFrame(history, frame(6), expected)).toMatchObject({ action: 'append', gap: true });
  });

  it('starts a series from a frame alone when history is empty', () => {
    expect(mergeFrame([], frame(0), expected).bars).toHaveLength(1);
  });
});
