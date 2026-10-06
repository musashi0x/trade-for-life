import type { Candle, MarketKlineFrame, Timeframe } from '@trade-for-life/contracts';
import { timeframeDurationMs } from '@/lib/timeframes';

/**
 * Candle series for the workspace chart: closed history from `/v1/klines` plus the forming
 * candle from the live stream's `kline` frames.
 *
 * The chart library can replace its last bar or append a newer one, and throws on anything
 * older, so every merge resolves to exactly one of `update` (same open time as the last bar),
 * `append` (newer), or `ignore` (older, or for another symbol or interval). A frame's `closed`
 * flag needs no special case: the closed frame replaces the forming bar with its final values,
 * and the next interval's first frame appends after it.
 *
 * Values are floats because the chart draws them; nothing here is shown as text or sent back.
 */

/** One chart bar. `time` is epoch SECONDS, the chart library's `UTCTimestamp`. */
export interface Bar {
  time: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

export type FrameMerge =
  | { action: 'ignore' }
  | {
      action: 'update' | 'append';
      bar: Bar;
      /** True when bars were skipped (a reconnect after a long gap); history is worth reloading. */
      gap: boolean;
    };

const toSeconds = (ms: number) => Math.floor(ms / 1000);

/** Closed candles → bars, ascending by time, one bar per open time (the later one wins). */
export function barsFromCandles(candles: readonly Candle[]): Bar[] {
  const byTime = new Map<number, Bar>();
  for (const c of candles) {
    if (![c.open, c.high, c.low, c.close, c.volume].every(Number.isFinite)) continue;
    const time = toSeconds(c.openTime);
    byTime.set(time, { time, open: c.open, high: c.high, low: c.low, close: c.close, volume: c.volume });
  }
  return [...byTime.values()].sort((a, b) => a.time - b.time);
}

/** A stream frame → bar; null when any value is not a finite number. */
export function barFromFrame(frame: MarketKlineFrame): Bar | null {
  const bar: Bar = {
    time: toSeconds(frame.openTime),
    open: Number(frame.open),
    high: Number(frame.high),
    low: Number(frame.low),
    close: Number(frame.close),
    volume: Number(frame.volume),
  };
  const ok = [bar.open, bar.high, bar.low, bar.close, bar.volume].every(Number.isFinite);
  return ok ? bar : null;
}

/** Decides what a frame does to `bars` without mutating them. */
export function classifyFrame(
  bars: readonly Bar[],
  frame: MarketKlineFrame,
  expected: { symbol: string; interval: Timeframe },
): FrameMerge {
  if (frame.symbol !== expected.symbol || frame.interval !== expected.interval) {
    return { action: 'ignore' };
  }
  const bar = barFromFrame(frame);
  if (!bar) return { action: 'ignore' };

  const last = bars.at(-1);
  if (!last) return { action: 'append', bar, gap: false };
  if (bar.time < last.time) return { action: 'ignore' };
  if (bar.time === last.time) return { action: 'update', bar, gap: false };

  const step = toSeconds(timeframeDurationMs(expected.interval));
  return { action: 'append', bar, gap: bar.time - last.time > step };
}

/** Applies a frame, returning the new bars and what happened (for the chart's `update`). */
export function mergeFrame(
  bars: readonly Bar[],
  frame: MarketKlineFrame,
  expected: { symbol: string; interval: Timeframe },
): { bars: Bar[]; merge: FrameMerge } {
  const merge = classifyFrame(bars, frame, expected);
  if (merge.action === 'ignore') return { bars: [...bars], merge };
  const next = merge.action === 'update' ? bars.slice(0, -1) : bars.slice();
  next.push(merge.bar);
  return { bars: next, merge };
}
