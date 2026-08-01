import type { Candle } from '@/types';

const MINUTE = 60_000;

/**
 * Builds a closed-candle series from a list of closes. Open/high/low are derived so the
 * candles are internally consistent; only `close` drives the indicators under test.
 */
export function makeCandles(closes: readonly number[], stepMs = 60 * MINUTE): Candle[] {
  return closes.map((close, i) => {
    const openTime = i * stepMs;
    const open = i === 0 ? close : closes[i - 1]!;
    return {
      openTime,
      open,
      high: Math.max(open, close) * 1.001,
      low: Math.min(open, close) * 0.999,
      close,
      volume: 1_000,
      closeTime: openTime + stepMs - 1,
    };
  });
}

/** A flat series long enough to clear the minimum-history gate. */
export function flatCloses(length: number, value = 100): number[] {
  return new Array(length).fill(value);
}

/**
 * A series that declines for `downLength` candles and then rallies for `upLength`,
 * producing a bullish EMA cross a known distance from the end.
 */
export function downThenUp(downLength: number, upLength: number, start = 200): number[] {
  const closes: number[] = [];
  let price = start;
  for (let i = 0; i < downLength; i++) {
    price -= 1;
    closes.push(price);
  }
  for (let i = 0; i < upLength; i++) {
    price += 4;
    closes.push(price);
  }
  return closes;
}

/** The mirror of `downThenUp`: a rally followed by a decline. */
export function upThenDown(upLength: number, downLength: number, start = 100): number[] {
  const closes: number[] = [];
  let price = start;
  for (let i = 0; i < upLength; i++) {
    price += 1;
    closes.push(price);
  }
  for (let i = 0; i < downLength; i++) {
    price -= 4;
    closes.push(price);
  }
  return closes;
}

/** A steadily rising series: the fast EMA sits above the slow one for the whole window. */
export function monotonicUp(length: number, start = 100, step = 1): number[] {
  return Array.from({ length }, (_, i) => start + i * step);
}
