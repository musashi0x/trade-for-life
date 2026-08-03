import type { Candle, Timeframe } from '@/types';
import { timeframeDurationMs } from '@/lib/timeframes';

interface CacheEntry {
  candles: Candle[];
  fetchedAt: number;
}

export function cacheKey(symbol: string, timeframe: Timeframe): string {
  return `${symbol}:${timeframe}`;
}

/**
 * Caches kline series keyed by symbol and timeframe.
 *
 * Freshness is tied to candle lifetime rather than a fixed TTL: a `4h` series cannot
 * change until the next `4h` candle closes, so re-fetching it every scan cycle would
 * burn rate-limit weight for nothing. This is what keeps a whole-market minute-by-minute
 * scan inside the Binance budget.
 */
export class KlineCache {
  private entries = new Map<string, CacheEntry>();

  constructor(private readonly now: () => number = () => Date.now()) {}

  get(symbol: string, timeframe: Timeframe): Candle[] | undefined {
    return this.entries.get(cacheKey(symbol, timeframe))?.candles;
  }

  set(symbol: string, timeframe: Timeframe, candles: Candle[]): void {
    this.entries.set(cacheKey(symbol, timeframe), { candles, fetchedAt: this.now() });
  }

  /**
   * A cached series is stale once the candle after its newest one should have closed.
   * A missing entry is stale by definition.
   */
  isStale(symbol: string, timeframe: Timeframe): boolean {
    const entry = this.entries.get(cacheKey(symbol, timeframe));
    const newest = entry?.candles[entry.candles.length - 1];
    if (!entry || !newest) return true;

    const nextCloseTime = newest.closeTime + timeframeDurationMs(timeframe);
    return this.now() >= nextCloseTime;
  }

  /** Appends a candle that arrived over the WebSocket, replacing it if already present. */
  appendClosedCandle(symbol: string, timeframe: Timeframe, candle: Candle): Candle[] | undefined {
    const key = cacheKey(symbol, timeframe);
    const entry = this.entries.get(key);
    if (!entry) return undefined;

    const newest = entry.candles[entry.candles.length - 1];
    if (newest && candle.openTime <= newest.openTime) {
      // Same candle re-delivered, or an out-of-order message: overwrite in place.
      if (newest.openTime === candle.openTime) {
        entry.candles[entry.candles.length - 1] = candle;
        entry.fetchedAt = this.now();
        return entry.candles;
      }
      return entry.candles;
    }

    entry.candles = [...entry.candles, candle];
    entry.fetchedAt = this.now();
    return entry.candles;
  }

  delete(symbol: string, timeframe: Timeframe): void {
    this.entries.delete(cacheKey(symbol, timeframe));
  }

  clear(): void {
    this.entries.clear();
  }

  get size(): number {
    return this.entries.size;
  }
}
