import type {
  Alert,
  AlertType,
  MtfConfirmation,
  ScannerSettings,
  Timeframe,
  TimeframeAnalysis,
} from '@/types';
import { ALERT_DEDUP_MAX_KEYS } from '@/lib/constants';
import { crossAgreesWithStructure, detectTouch } from '@/lib/indicators/trend';
import { isAlertingTransition, mtfTransition } from '@/lib/indicators/mtf';
import { compareTimeframes } from '@/lib/timeframes';

export type AlertCandidate = Omit<Alert, 'id' | 'firedAt' | 'suppressed'>;

export interface AlertContext {
  symbol: string;
  /** Per-timeframe analyses from the previous evaluation, for transition detection. */
  previous: Partial<Record<Timeframe, TimeframeAnalysis>>;
  current: Partial<Record<Timeframe, TimeframeAnalysis>>;
  previousMtf: MtfConfirmation | null;
  currentMtf: MtfConfirmation | null;
  isWatched: boolean;
  settings: ScannerSettings;
}

/**
 * The timeframe slot of a dedup key. Multi-timeframe alerts are not scoped to one
 * timeframe, so they occupy a single reserved slot per symbol instead.
 */
export type TimeframeScope = Timeframe | '*';

export function dedupKey(
  symbol: string,
  scope: TimeframeScope,
  type: AlertType,
  candleOpenTime: number,
): string {
  return `${symbol}|${scope}|${type}|${candleOpenTime}`;
}

/** The dedup scope an alert occupies: its own timeframe, or the shared multi slot. */
export function alertScope(alert: Pick<Alert, 'timeframe'>): TimeframeScope {
  return alert.timeframe ?? '*';
}

/**
 * Decides which alerts one symbol update should raise.
 *
 * Every rule is transition-based rather than state-based: a symbol that stays
 * multi-timeframe confirmed for ten candles, or whose EMAs sit inside the touch band for
 * an hour, must alert once, not on every close.
 *
 * The scope split is deliberate. The main screener only ever raises `MTF_TREND`, so a
 * single timeframe forming a trend on its own is silent — that single-timeframe
 * crossover is the noise this engine exists to stop reporting. Watchlist symbols are
 * hand-picked and few, so they additionally get crossover and convergence alerts as an
 * early signal ahead of confirmation.
 */
export function evaluateAlerts(context: AlertContext): AlertCandidate[] {
  const raised: AlertCandidate[] = [];

  raiseMtfTrend(context, raised);
  if (context.isWatched) {
    raiseCrossovers(context, raised);
    raiseTouches(context, raised);
  }

  return raised;
}

function raiseMtfTrend(context: AlertContext, raised: AlertCandidate[]): void {
  const { currentMtf, previousMtf, settings, isWatched, current, symbol } = context;

  if (!isAlertingTransition(mtfTransition(previousMtf, currentMtf)) || !currentMtf) return;
  if (settings.alertsWatchlistOnly && !isWatched) return;

  const confirming = currentMtf.timeframes
    .map((timeframe) => current[timeframe])
    .filter((analysis): analysis is TimeframeAnalysis => analysis !== undefined);
  if (confirming.length === 0) return;

  // The shortest confirming timeframe carries the most current price; the newest candle
  // among all of them is what the dedup key must key on, so one alert covers the set.
  const freshestPrice = confirming[0]!;
  const candleOpenTime = Math.max(...confirming.map((a) => a.lastCandleOpenTime));

  raised.push({
    type: 'MTF_TREND',
    symbol,
    timeframes: currentMtf.timeframes,
    direction: currentMtf.direction,
    candleOpenTime,
    emaDistance: freshestPrice.emaDistance,
    price: freshestPrice.lastClose,
  });
}

function raiseCrossovers(context: AlertContext, raised: AlertCandidate[]): void {
  const { settings, current, symbol } = context;

  for (const timeframe of settings.enabledTimeframes) {
    if (!settings.crossAlertTimeframes.includes(timeframe)) continue;

    const analysis = current[timeframe];
    if (!analysis || analysis.insufficientHistory) continue;
    if (!analysis.crossedOnLastCandle || !analysis.cross) continue;

    const direction = analysis.cross.direction;

    raised.push({
      type: 'EMA_CROSS',
      symbol,
      timeframe,
      timeframes: [timeframe],
      direction,
      candleOpenTime: analysis.lastCandleOpenTime,
      emaDistance: analysis.emaDistance,
      price: analysis.lastClose,
      // Recorded, never enforced: a cross against the long ordering is the earliest
      // reversal signal the ribbon gives, and suppressing it would make this alert a
      // slower duplicate of MTF_TREND.
      withStructure: crossAgreesWithStructure(analysis, direction),
    });
  }
}

function raiseTouches(context: AlertContext, raised: AlertCandidate[]): void {
  const { settings, current, previous, symbol } = context;

  for (const timeframe of settings.enabledTimeframes) {
    const analysis = current[timeframe];
    if (!analysis || analysis.insufficientHistory) continue;

    const touch = detectTouch(previous[timeframe], analysis, settings.touchThreshold);
    if (!touch.entered) continue;

    raised.push({
      type: 'EMA_TOUCH',
      symbol,
      timeframe,
      timeframes: [timeframe],
      direction: analysis.emaValues[0]! >= analysis.emaValues[1]! ? 'UP' : 'DOWN',
      candleOpenTime: analysis.lastCandleOpenTime,
      emaDistance: analysis.emaDistance,
      price: analysis.lastClose,
    });
  }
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
      alertScope(candidate),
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

/** The timeframes an alert covers, shortest interval first, for display. */
export function alertTimeframes(alert: Pick<Alert, 'timeframes'>): string {
  return [...alert.timeframes].sort(compareTimeframes).join(' + ');
}

export function describeAlert(alert: Alert): string {
  const direction = alert.direction === 'UP' ? 'up' : 'down';
  const where = alertTimeframes(alert);

  switch (alert.type) {
    case 'MTF_TREND':
      return `${alert.symbol} ${direction} trend confirmed on ${where}`;
    case 'EMA_CROSS': {
      const structure = alert.withStructure ? '' : ' against the 100/200 trend';
      return `${alert.symbol} EMA cross ${direction} on ${where}${structure}`;
    }
    case 'EMA_TOUCH':
    default:
      return `${alert.symbol} EMAs converging on ${where} (${(alert.emaDistance * 100).toFixed(2)}%)`;
  }
}
