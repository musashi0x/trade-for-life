import type { ScannerSettings } from '@/types';

export const STORAGE_KEY = 'tfl.watchlist.v2';
export const STORAGE_VERSION = 2;

/** The key and version the v1 payload was written under, read only to migrate it. */
export const STORAGE_KEY_V1 = 'tfl.watchlist.v1';
export const STORAGE_VERSION_V1 = 1;

export const DEFAULT_SETTINGS: ScannerSettings = {
  /**
   * Five lines rather than a pair: a trend is the whole ribbon agreeing, not one
   * crossover. Index 0 is the trigger line and index 1 the signal line.
   */
  emaPeriods: [7, 25, 50, 100, 200],
  formationWindow: 5,
  touchThreshold: 0.0015,
  enabledTimeframes: ['5m', '15m', '1h', '4h', '1d'],
  minAlignedTimeframes: 2,
  /**
   * `5m` and `15m` align together on a single one-hour impulse, so a bare count of two
   * would confirm one move seen twice. Requiring a frame at or above `1h` in the
   * confirming set is what separates agreement from correlation.
   */
  anchorTimeframe: '1h',
  /**
   * Crossover alerts skip `5m` and `15m` by default: their close cadence, not the
   * crossovers themselves, is what floods a 50-symbol watchlist.
   */
  crossAlertTimeframes: ['1h', '4h', '1d'],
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

/**
 * Candles requested per kline call. 2.5x the longest default EMA period so that line has
 * converged well past its SMA seed. Binance charges the same weight for any limit in
 * 101–500, so this is free relative to the previous 200.
 */
export const KLINE_LIMIT = 500;

/** Below this many closed candles a symbol/timeframe is treated as insufficient history. */
export const MIN_CANDLES_FOR_ANALYSIS = 250;

/**
 * Candles required beyond the longest EMA period before a classification is trusted. A
 * freshly seeded EMA still carries its SMA seed, and reading alignment off it would
 * report a spurious formation on the first candle where the line becomes defined.
 */
export const EMA_SETTLING_MARGIN = 50;

/** Closed candles a symbol/timeframe needs before it can be classified. */
export function requiredCandles(periods: readonly number[]): number {
  const longest = periods.length > 0 ? Math.max(...periods) : 0;
  return Math.max(MIN_CANDLES_FOR_ANALYSIS, longest + EMA_SETTLING_MARGIN);
}

/**
 * Client-side request shaping. Binance request weight is not accounted for here: the
 * backend owns the one shared upstream budget, and a second budget per browser would
 * only mislead whoever found it.
 */
export const MAX_CONCURRENT_REQUESTS = 8;
export const REQUEST_MAX_RETRIES = 3;

/**
 * Sustained pace and burst for requests to the API, kept just under its default per-address
 * limit (600/min, burst 120). Concurrency alone does not bound the rate: most kline reads are
 * Redis hits that return in milliseconds, so eight in flight is hundreds a second, and a
 * cold-start sweep would spend the whole allowance in a second and then stall on 429s.
 */
export const REQUESTS_PER_SECOND = 9;
export const REQUEST_BURST = 60;

/**
 * Symbols per `GET /v1/klines/batch` request — the API's own cap. A cold sweep of the whole
 * universe across every timeframe is then a few dozen requests rather than thousands.
 */
export const KLINES_BATCH_SIZE = 50;

export const SCAN_INTERVAL_MS = 60_000;
/** On refocus, force a cycle if this much time has passed since the last completed one. */
export const RESYNC_THRESHOLD_MS = 90_000;
export const UNIVERSE_REFRESH_MS = 60 * 60_000;

export const WS_MAX_BACKOFF_MS = 30_000;

/** Upper bound on retained dedup keys, so alert memory stays bounded. */
export const ALERT_DEDUP_MAX_KEYS = 5_000;

/**
 * The kline WebSocket is the only Binance host the browser still contacts; every REST
 * path goes through the backend API.
 */
export const BINANCE_WS_BASE = 'wss://stream.binance.com:9443';
