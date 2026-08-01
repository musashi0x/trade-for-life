import type { ScannerSettings } from '@/types';

export const STORAGE_KEY = 'tfl.watchlist.v1';
export const STORAGE_VERSION = 1;

export const DEFAULT_SETTINGS: ScannerSettings = {
  emaFastPeriod: 34,
  emaSlowPeriod: 89,
  formationWindow: 5,
  touchThreshold: 0.0015,
  enabledTimeframes: ['5m', '15m', '1h', '4h', '1d'],
  /**
   * Low enough to keep essentially the whole tradable market (~440 of ~480 USDT spot
   * pairs) while dropping dust. Measured steady-state cost at that size is ~276 weight
   * per minute against a 900 ceiling, because the cache only refetches a series when
   * its candle closes. Raise this to shorten the cold-start sweep.
   */
  minQuoteVolume24h: 100_000,
  alertsWatchlistOnly: false,
  alertCooldownMs: 60_000,
  muted: false,
  notificationsEnabled: false,
};

export const WATCHLIST_MAX_SYMBOLS = 50;

/** Candles requested per kline call. >2x the slow EMA period so the EMA has converged. */
export const KLINE_LIMIT = 200;

/** Below this many closed candles a symbol/timeframe is treated as insufficient history. */
export const MIN_CANDLES_FOR_ANALYSIS = 100;

/** Binance spot REST weight budget per rolling minute, and the ceiling we hold ourselves to. */
export const BINANCE_WEIGHT_LIMIT_PER_MINUTE = 1200;
export const WEIGHT_SAFETY_CEILING = 900;
export const MAX_CONCURRENT_REQUESTS = 8;
export const REQUEST_MAX_RETRIES = 3;

/** Weight cost of a klines call with limit <= 100 is 1; with limit 101-500 it is 2. */
export const KLINE_REQUEST_WEIGHT = 2;
export const EXCHANGE_INFO_WEIGHT = 20;
export const TICKER_24H_ALL_WEIGHT = 80;

export const SCAN_INTERVAL_MS = 60_000;
/** On refocus, force a cycle if this much time has passed since the last completed one. */
export const RESYNC_THRESHOLD_MS = 90_000;
export const UNIVERSE_REFRESH_MS = 60 * 60_000;

export const WS_MAX_BACKOFF_MS = 30_000;

/** Upper bound on retained dedup keys, so alert memory stays bounded. */
export const ALERT_DEDUP_MAX_KEYS = 5_000;

export const BINANCE_REST_BASE = 'https://api.binance.com';
export const BINANCE_WS_BASE = 'wss://stream.binance.com:9443';

/** Base assets ending in one of these are leveraged tokens and are excluded. */
export const LEVERAGED_TOKEN_SUFFIXES = ['UP', 'DOWN', 'BULL', 'BEAR'] as const;
