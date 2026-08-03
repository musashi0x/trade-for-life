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

/** A steadily rising series: the whole EMA ribbon stays in strict up order throughout. */
export function monotonicUp(length: number, start = 100, step = 1): number[] {
  return Array.from({ length }, (_, i) => start + i * step);
}

/** The mirror of `monotonicUp`: the ribbon stays in strict down order throughout. */
export function monotonicDown(length: number, start = 2_000, step = 1): number[] {
  return Array.from({ length }, (_, i) => start - i * step);
}

/**
 * A long decline followed by a rally steep enough to flip every ribbon line, so the
 * alignment direction changes a known, small number of candles before the end.
 *
 * The rally has to out-run the 200-period EMA, which is why its step is an order of
 * magnitude larger than the decline's.
 */
export function ribbonFlipUp(downLength = 260, upLength = 28, start = 2_000): number[] {
  const closes: number[] = [];
  let price = start;
  for (let i = 0; i < downLength; i++) {
    price -= 2;
    closes.push(price);
  }
  for (let i = 0; i < upLength; i++) {
    price += 40;
    closes.push(price);
  }
  return closes;
}

/** The mirror of `ribbonFlipUp`: a long rise then a rout that flips the whole ribbon down. */
export function ribbonFlipDown(upLength = 260, downLength = 28, start = 1_000): number[] {
  const closes: number[] = [];
  let price = start;
  for (let i = 0; i < upLength; i++) {
    price += 2;
    closes.push(price);
  }
  for (let i = 0; i < downLength; i++) {
    price -= 40;
    closes.push(price);
  }
  return closes;
}

/**
 * A long decline with a small late bounce: the trigger pair crosses up while the longer
 * EMAs stay in their descending order.
 *
 * This is the shape the whole change exists for — a fresh 7/25 cross that is not a trend,
 * and which the ribbon rule must classify `NEUTRAL`.
 */
export function tangledAfterCross(downLength = 280, bounceLength = 14, start = 2_000): number[] {
  const closes: number[] = [];
  let price = start;
  for (let i = 0; i < downLength; i++) {
    price -= 2;
    closes.push(price);
  }
  for (let i = 0; i < bounceLength; i++) {
    price += 3;
    closes.push(price);
  }
  return closes;
}
