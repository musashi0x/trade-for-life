import type { Timeframe } from '@/types';

export interface TimeframeMeta {
  /** Binance kline interval string. Identical to our own key, kept explicit for clarity. */
  interval: string;
  /** Candle duration in milliseconds. */
  durationMs: number;
  /** TradingView chart interval code. */
  tradingViewInterval: string;
  label: string;
}

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

export const TIMEFRAMES: Timeframe[] = ['5m', '15m', '1h', '4h', '1d'];

export const TIMEFRAME_META: Record<Timeframe, TimeframeMeta> = {
  '5m': { interval: '5m', durationMs: 5 * MINUTE, tradingViewInterval: '5', label: '5m' },
  '15m': { interval: '15m', durationMs: 15 * MINUTE, tradingViewInterval: '15', label: '15m' },
  '1h': { interval: '1h', durationMs: HOUR, tradingViewInterval: '60', label: '1h' },
  '4h': { interval: '4h', durationMs: 4 * HOUR, tradingViewInterval: '240', label: '4h' },
  '1d': { interval: '1d', durationMs: 24 * HOUR, tradingViewInterval: '1D', label: '1D' },
};

export class UnsupportedTimeframeError extends Error {
  constructor(value: string) {
    super(`Unsupported timeframe: ${value}. Supported: ${TIMEFRAMES.join(', ')}`);
    this.name = 'UnsupportedTimeframeError';
  }
}

export function isTimeframe(value: unknown): value is Timeframe {
  return typeof value === 'string' && TIMEFRAMES.includes(value as Timeframe);
}

/**
 * Resolves timeframe metadata, throwing before any network call is issued so that an
 * unsupported timeframe can never reach the Binance client.
 */
export function timeframeMeta(value: string): TimeframeMeta {
  if (!isTimeframe(value)) throw new UnsupportedTimeframeError(value);
  return TIMEFRAME_META[value];
}

export function timeframeDurationMs(value: string): number {
  return timeframeMeta(value).durationMs;
}

/** Sorts timeframes longest-first, which is the order the sweep prioritizes. */
export function byDurationDesc(a: Timeframe, b: Timeframe): number {
  return TIMEFRAME_META[b].durationMs - TIMEFRAME_META[a].durationMs;
}
