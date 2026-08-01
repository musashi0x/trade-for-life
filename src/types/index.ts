/** A single closed candlestick. All numeric fields are parsed from Binance's string payloads. */
export interface Candle {
  openTime: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
  closeTime: number;
}

/** The timeframes this scanner supports. */
export type Timeframe = '5m' | '15m' | '1h' | '4h' | '1d';

/** A tradable pair that survived the universe filters. */
export interface SymbolInfo {
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  /** 24h quote volume in USDT, used for the volume floor and for sorting. */
  quoteVolume24h: number;
  lastPrice: number;
  priceChangePercent24h: number;
}

/**
 * Trend classification for one symbol on one timeframe.
 * `FORMING_*` means the EMA cross is recent enough to still count as a forming trend;
 * `ESTABLISHED_*` means the same EMA ordering but an older cross.
 */
export type TrendState =
  | 'FORMING_UP'
  | 'FORMING_DOWN'
  | 'ESTABLISHED_UP'
  | 'ESTABLISHED_DOWN'
  | 'NEUTRAL';

export type TrendDirection = 'UP' | 'DOWN';

/** Where the fast EMA crossed the slow EMA, if it did so within the available history. */
export interface CrossInfo {
  /** Index into the candle series at which the cross completed. */
  index: number;
  direction: TrendDirection;
  /** Closed candles elapsed between the cross and the newest closed candle. */
  candlesSinceCross: number;
  /** Close time of the candle on which the cross completed. */
  crossCloseTime: number;
}

/** The result of classifying one symbol on one timeframe. */
export interface TimeframeAnalysis {
  timeframe: Timeframe;
  state: TrendState;
  /** Undefined when no cross exists anywhere in the available history. */
  cross?: CrossInfo;
  fastEma: number;
  slowEma: number;
  /** `abs(fastEma - slowEma) / slowEma` on the newest closed candle. */
  emaDistance: number;
  /** True when the EMAs sit inside the configured touch band. */
  inTouchBand: boolean;
  lastClose: number;
  lastCandleOpenTime: number;
  /** True when the series was too short to classify; `state` is then `NEUTRAL`. */
  insufficientHistory: boolean;
}

/** One row of the screener: a symbol plus its per-timeframe analyses. */
export interface ScanResult {
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  lastPrice: number;
  priceChangePercent24h: number;
  quoteVolume24h: number;
  /** Keyed by timeframe; only enabled timeframes are present. */
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>;
  /** Timeframes currently in a `FORMING_*` state, freshest cross first. */
  formingTimeframes: Timeframe[];
  /** `candlesSinceCross` of the freshest forming timeframe; used for default ordering. */
  freshestCandlesSinceCross: number | null;
  updatedAt: number;
}

export type AlertType = 'TREND_FORMATION' | 'EMA_TOUCH';

export interface Alert {
  id: string;
  type: AlertType;
  symbol: string;
  timeframe: Timeframe;
  direction: TrendDirection;
  /** Open time of the candle that triggered this alert; part of the dedup key. */
  candleOpenTime: number;
  emaDistance: number;
  price: number;
  firedAt: number;
  /** True when the alert was recorded but not delivered (cooldown or mute). */
  suppressed: boolean;
  suppressedReason?: 'cooldown' | 'muted';
}

/** Everything the user can tune. Persisted alongside the watchlist. */
export interface ScannerSettings {
  emaFastPeriod: number;
  emaSlowPeriod: number;
  /** A cross this many closed candles ago or newer still counts as `FORMING_*`. */
  formationWindow: number;
  /** Relative EMA distance at or below which the EMAs count as touching. */
  touchThreshold: number;
  enabledTimeframes: Timeframe[];
  minQuoteVolume24h: number;
  /** When true, trend-formation alerts fire only for watchlist symbols. */
  alertsWatchlistOnly: boolean;
  alertCooldownMs: number;
  muted: boolean;
  notificationsEnabled: boolean;
}

/** The shape persisted to localStorage. */
export interface PersistedState {
  version: number;
  symbols: string[];
  settings: ScannerSettings;
}

export type ScanPhase = 'idle' | 'scanning' | 'paused';

export interface ScanProgress {
  phase: ScanPhase;
  processed: number;
  total: number;
  errored: number;
  lastCompletedAt: number | null;
}
