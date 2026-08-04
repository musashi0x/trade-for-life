import { describe, expect, it } from 'vitest';
import { KlineCache } from './klineCache';
import { makeCandles } from '@/lib/indicators/fixtures';
import type { Candle } from '@/types';

const HOUR = 3_600_000;

function hourlyCandles(count: number, endCloseTime: number): Candle[] {
  const candles = makeCandles(
    Array.from({ length: count }, (_, i) => 100 + i),
    HOUR,
  );
  // Re-anchor so the newest candle closes exactly at `endCloseTime`.
  const shift = endCloseTime - candles[candles.length - 1]!.closeTime;
  return candles.map((c) => ({ ...c, openTime: c.openTime + shift, closeTime: c.closeTime + shift }));
}

describe('KlineCache freshness', () => {
  it('treats a missing entry as stale', () => {
    const cache = new KlineCache(() => 0);
    expect(cache.isStale('BTCUSDT', '1h')).toBe(true);
  });

  it('serves a cached series while the next candle is still open', () => {
    let now = 10 * HOUR;
    const cache = new KlineCache(() => now);
    cache.set('BTCUSDT', '4h', hourlyCandles(5, now - 1));

    // Ten minutes later the next 4h candle has not closed.
    now += 10 * 60_000;
    expect(cache.isStale('BTCUSDT', '4h')).toBe(false);
    expect(cache.get('BTCUSDT', '4h')).toHaveLength(5);
  });

  it('goes stale once the next candle has closed', () => {
    let now = 10 * HOUR;
    const cache = new KlineCache(() => now);
    cache.set('BTCUSDT', '1h', hourlyCandles(5, now - 1));

    now += HOUR;
    expect(cache.isStale('BTCUSDT', '1h')).toBe(true);
  });

  it('applies each timeframe its own lifetime', () => {
    let now = 100 * HOUR;
    const cache = new KlineCache(() => now);
    cache.set('BTCUSDT', '5m', hourlyCandles(5, now - 1));
    cache.set('BTCUSDT', '1d', hourlyCandles(5, now - 1));

    now += 2 * HOUR;
    expect(cache.isStale('BTCUSDT', '5m')).toBe(true);
    expect(cache.isStale('BTCUSDT', '1d')).toBe(false);
  });
});

describe('KlineCache append', () => {
  it('appends a newer closed candle', () => {
    const now = 10 * HOUR;
    const cache = new KlineCache(() => now);
    const initial = hourlyCandles(3, now - 1);
    cache.set('BTCUSDT', '1h', initial);

    const next: Candle = {
      openTime: initial[2]!.closeTime + 1,
      open: 1,
      high: 2,
      low: 0.5,
      close: 1.5,
      volume: 10,
      closeTime: initial[2]!.closeTime + HOUR,
    };
    const updated = cache.appendClosedCandle('BTCUSDT', '1h', next);

    expect(updated).toHaveLength(4);
    expect(updated![3]!.openTime).toBe(next.openTime);
  });

  it('overwrites a re-delivered candle instead of duplicating it', () => {
    const now = 10 * HOUR;
    const cache = new KlineCache(() => now);
    const initial = hourlyCandles(3, now - 1);
    cache.set('BTCUSDT', '1h', initial);

    const replaced: Candle = { ...initial[2]!, close: 999 };
    const updated = cache.appendClosedCandle('BTCUSDT', '1h', replaced);

    expect(updated).toHaveLength(3);
    expect(updated![2]!.close).toBe(999);
  });

  it('ignores an out-of-order older candle', () => {
    const now = 10 * HOUR;
    const cache = new KlineCache(() => now);
    const initial = hourlyCandles(3, now - 1);
    cache.set('BTCUSDT', '1h', initial);

    const updated = cache.appendClosedCandle('BTCUSDT', '1h', { ...initial[0]!, close: 1 });

    expect(updated).toHaveLength(3);
    expect(updated![0]!.close).toBe(initial[0]!.close);
  });

  it('returns undefined when nothing is cached for that key', () => {
    const cache = new KlineCache(() => 0);
    expect(cache.appendClosedCandle('BTCUSDT', '1h', hourlyCandles(1, 0)[0]!)).toBeUndefined();
  });
});
