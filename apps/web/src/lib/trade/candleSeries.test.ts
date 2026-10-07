import { describe, expect, it } from 'vitest';
import type { Candle, MarketKlineFrame } from '@trade-for-life/contracts';
import {
  DEFAULT_VISIBLE_BARS,
  barsFromCandles,
  classifyFrame,
  composeSeries,
  defaultVisibleRange,
  mergeFrame,
} from './candleSeries';
import real from './testdata/btcusdt-15m.json';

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

// A real payload from a local stack: 499 closed BTCUSDT 15m candles from /v1/klines and the
// first `kline` event of /v1/market/stream for the candle after them.
const realCandles: Candle[] = real.candles.map(([openTime, open, high, low, close, volume]) => ({
  openTime: openTime!,
  open: open!,
  high: high!,
  low: low!,
  close: close!,
  volume: volume!,
  closeTime: openTime! + MIN5 * 3 - 1,
}));
const realFrame = real.frame as MarketKlineFrame;
const real15m = { symbol: 'BTCUSDT', interval: '15m' as const };

describe('composeSeries with the real BTCUSDT 15m payload', () => {
  function assertWholeSeries(bars: { time: number; close: number }[]) {
    // Every closed candle plus the forming one, strictly ascending, in seconds.
    expect(bars).toHaveLength(realCandles.length + 1);
    for (let i = 1; i < bars.length; i++) expect(bars[i]!.time).toBeGreaterThan(bars[i - 1]!.time);
    expect(bars[0]!.time).toBe(realCandles[0]!.openTime / 1000);
    expect(bars.at(-2)!.time).toBe(realCandles.at(-1)!.openTime / 1000);
    // The latest bar is the live candle, so its close is the live price.
    expect(bars.at(-1)!.time).toBe(realFrame.openTime / 1000);
    expect(bars.at(-1)!.close).toBe(Number(realFrame.close));
  }

  it('history arriving after the forming frame: the frame is applied on top of it', () => {
    // The frame reached the store first; the history lands later and the series is composed
    // from both, whatever the order.
    const { bars, gap } = composeSeries(realCandles, realFrame, real15m);
    assertWholeSeries(bars);
    expect(gap).toBe(false);
  });

  it('frames arriving after the history: append, then update in place', () => {
    const first = mergeFrame(barsFromCandles(realCandles), realFrame, real15m);
    expect(first.merge.action).toBe('append');
    assertWholeSeries(first.bars);
    const later = { ...realFrame, close: '86350.00', eventTime: realFrame.eventTime + 500 };
    const moved = mergeFrame(first.bars, later, real15m);
    expect(moved.merge.action).toBe('update');
    expect(moved.bars).toHaveLength(first.bars.length);
    expect(moved.bars.at(-1)!.close).toBe(86350);
  });

  it('drops a frame older than the history instead of reordering the series', () => {
    const stale = { ...realFrame, openTime: realCandles[100]!.openTime, close: '1' };
    const { bars, gap } = composeSeries(realCandles, stale, real15m);
    expect(bars).toHaveLength(realCandles.length);
    expect(bars.at(-1)!.close).toBe(realCandles.at(-1)!.close);
    expect(gap).toBe(false);
  });

  it('flags stale history (a cold cache that ends days ago) so it is fetched again', () => {
    const coldCache = realCandles.slice(0, 210); // ends 2026-10-03 14:15, close 84826
    expect(coldCache.at(-1)!.close).toBe(84826);
    const { bars, gap } = composeSeries(coldCache, realFrame, real15m);
    expect(gap).toBe(true);
    expect(bars.at(-1)!.close).toBe(Number(realFrame.close));
  });

  it('draws history alone without a frame, or with one for another interval', () => {
    expect(composeSeries(realCandles, null, real15m).bars).toHaveLength(realCandles.length);
    expect(composeSeries(realCandles, { ...realFrame, interval: '1h' }, real15m).bars).toHaveLength(
      realCandles.length,
    );
  });

  it('starts a series from the frame alone when history failed, without calling it a gap', () => {
    expect(composeSeries([], realFrame, real15m)).toEqual({
      bars: [expect.objectContaining({ close: Number(realFrame.close) })],
      gap: false,
    });
  });
});

describe('defaultVisibleRange', () => {
  it('shows the last 120 bars of the real series with the live candle at the right', () => {
    const { bars } = composeSeries(realCandles, realFrame, real15m);
    const range = defaultVisibleRange(bars.length)!;
    expect(range.to - range.from).toBe(DEFAULT_VISIBLE_BARS - 1 + 4);
    expect(range.from).toBe(bars.length - DEFAULT_VISIBLE_BARS);
    expect(range.to).toBeGreaterThan(bars.length - 1);
  });

  it('starts a short series at its first bar and is null for none', () => {
    expect(defaultVisibleRange(30)).toEqual({ from: 0, to: 33 });
    expect(defaultVisibleRange(0)).toBeNull();
  });
});
