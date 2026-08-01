import type {
  Alert,
  AlertType,
  ScannerSettings,
  Timeframe,
  TimeframeAnalysis,
  TrendDirection,
} from '@/types';
import { ALERT_DEDUP_MAX_KEYS } from '@/lib/constants';
import { detectTouch, isForming, stateDirection } from '@/lib/indicators/trend';

export interface AlertContext {
  symbol: string;
  timeframe: Timeframe;
  previous?: TimeframeAnalysis;
  current: TimeframeAnalysis;
  isWatched: boolean;
  settings: ScannerSettings;
}

export function dedupKey(
  symbol: string,
  timeframe: Timeframe,
  type: AlertType,
  candleOpenTime: number,
): string {
  return `${symbol}|${timeframe}|${type}|${candleOpenTime}`;
}

/**
 * Decides which alerts a single classification update should raise.
 *
 * Both rules are transition-based rather than state-based: a symbol that stays
 * `FORMING_UP` for ten candles, or whose EMAs sit inside the touch band for an hour,
 * must alert once, not on every close.
 */
export function evaluateAlerts(context: AlertContext): Omit<Alert, 'id' | 'firedAt' | 'suppressed'>[] {
  const { symbol, timeframe, previous, current, isWatched, settings } = context;
  const raised: Omit<Alert, 'id' | 'firedAt' | 'suppressed'>[] = [];

  if (current.insufficientHistory) return raised;

  // Trend formation: fires on entering a forming state it was not already in.
  const wasForming = previous !== undefined && previous.state === current.state;
  if (isForming(current.state) && !wasForming) {
    const scopeAllows = !settings.alertsWatchlistOnly || isWatched;
    const direction = stateDirection(current.state);
    if (scopeAllows && direction) {
      raised.push({
        type: 'TREND_FORMATION',
        symbol,
        timeframe,
        direction,
        candleOpenTime: current.lastCandleOpenTime,
        emaDistance: current.emaDistance,
        price: current.lastClose,
      });
    }
  }

  // EMA touch: watchlist only, and only on the candle the lines enter the band.
  if (isWatched) {
    const touch = detectTouch(previous, current, settings.touchThreshold);
    if (touch.entered) {
      raised.push({
        type: 'EMA_TOUCH',
        symbol,
        timeframe,
        direction: directionFromEmas(current),
        candleOpenTime: current.lastCandleOpenTime,
        emaDistance: current.emaDistance,
        price: current.lastClose,
      });
    }
  }

  return raised;
}

function directionFromEmas(analysis: TimeframeAnalysis): TrendDirection {
  return analysis.fastEma >= analysis.slowEma ? 'UP' : 'DOWN';
}

export type DeliveryDecision =
  | { deliver: true }
  | { deliver: false; reason: 'duplicate' }
  | { deliver: false; reason: 'cooldown' }
  | { deliver: false; reason: 'muted' };

/**
 * Tracks what has already fired.
 *
 * Dedup keys are bounded by an insertion-ordered eviction so a long session cannot grow
 * the set without limit. The state is deliberately in-memory only: a page reload is a
 * clean slate.
 */
export class AlertDeduper {
  private keys = new Set<string>();
  private lastFiredBySymbol = new Map<string, number>();

  constructor(
    private readonly now: () => number = () => Date.now(),
    private readonly maxKeys: number = ALERT_DEDUP_MAX_KEYS,
  ) {}

  decide(
    candidate: Pick<Alert, 'type' | 'symbol' | 'timeframe' | 'candleOpenTime'>,
    settings: Pick<ScannerSettings, 'alertCooldownMs' | 'muted'>,
  ): DeliveryDecision {
    const key = dedupKey(
      candidate.symbol,
      candidate.timeframe,
      candidate.type,
      candidate.candleOpenTime,
    );

    if (this.keys.has(key)) return { deliver: false, reason: 'duplicate' };

    // Record the key even when delivery is suppressed: a muted or cooled-down alert
    // must not fire later for the same candle once conditions change.
    this.remember(key);

    if (settings.muted) return { deliver: false, reason: 'muted' };

    const lastFired = this.lastFiredBySymbol.get(candidate.symbol);
    if (lastFired !== undefined && this.now() - lastFired < settings.alertCooldownMs) {
      return { deliver: false, reason: 'cooldown' };
    }

    this.lastFiredBySymbol.set(candidate.symbol, this.now());
    return { deliver: true };
  }

  private remember(key: string): void {
    this.keys.add(key);
    if (this.keys.size > this.maxKeys) {
      // Sets iterate in insertion order, so the first entry is the oldest.
      const oldest = this.keys.values().next().value;
      if (oldest !== undefined) this.keys.delete(oldest);
    }
  }

  /** Called when a symbol leaves the watchlist so its pending state does not linger. */
  forget(symbol: string): void {
    this.lastFiredBySymbol.delete(symbol);
    for (const key of [...this.keys]) {
      if (key.startsWith(`${symbol}|`)) this.keys.delete(key);
    }
  }

  get size(): number {
    return this.keys.size;
  }
}

export function describeAlert(alert: Alert): string {
  const direction = alert.direction === 'UP' ? 'up' : 'down';
  return alert.type === 'TREND_FORMATION'
    ? `${alert.symbol} forming ${direction} trend on ${alert.timeframe}`
    : `${alert.symbol} EMAs converging on ${alert.timeframe} (${(alert.emaDistance * 100).toFixed(2)}%)`;
}
