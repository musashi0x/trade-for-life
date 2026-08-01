import type { Candle, CrossInfo, TimeframeAnalysis, Timeframe, TrendDirection } from '@/types';
import { MIN_CANDLES_FOR_ANALYSIS } from '@/lib/constants';
import { ema, emaDistance } from './ema';

export interface TrendConfig {
  fastPeriod: number;
  slowPeriod: number;
  /** A cross this many closed candles ago or newer still counts as forming. */
  formationWindow: number;
  touchThreshold: number;
}

/**
 * Finds the most recent point where the fast EMA crossed the slow EMA.
 *
 * Returns `null` when the two lines never swap order anywhere in the series, which
 * happens on long-established trends where the whole window sits on one side.
 */
export function findLastCross(
  fast: readonly (number | undefined)[],
  slow: readonly (number | undefined)[],
  candles: readonly Candle[],
): CrossInfo | null {
  const lastIndex = Math.min(fast.length, slow.length, candles.length) - 1;
  if (lastIndex < 1) return null;

  for (let i = lastIndex; i >= 1; i--) {
    const f = fast[i];
    const s = slow[i];
    const pf = fast[i - 1];
    const ps = slow[i - 1];
    if (f === undefined || s === undefined || pf === undefined || ps === undefined) break;

    const wasAbove = pf > ps;
    const isAbove = f > s;
    if (wasAbove !== isAbove) {
      const direction: TrendDirection = isAbove ? 'UP' : 'DOWN';
      return {
        index: i,
        direction,
        candlesSinceCross: lastIndex - i,
        crossCloseTime: candles[i]!.closeTime,
      };
    }
  }

  return null;
}

/**
 * Classifies one symbol/timeframe from its closed candles.
 *
 * A trend counts as *forming* only when the cross is recent (within
 * `formationWindow` closed candles) AND the last close confirms on the same side of
 * the fast EMA. Same-side-but-older crosses are `ESTABLISHED_*`, which keeps stale
 * multi-week trends out of the screener.
 */
export function classifyTrend(
  candles: readonly Candle[],
  timeframe: Timeframe,
  config: TrendConfig,
): TimeframeAnalysis {
  const lastCandle = candles[candles.length - 1];

  const insufficient =
    candles.length < Math.max(MIN_CANDLES_FOR_ANALYSIS, config.slowPeriod) || !lastCandle;

  if (insufficient || !lastCandle) {
    return {
      timeframe,
      state: 'NEUTRAL',
      fastEma: Number.NaN,
      slowEma: Number.NaN,
      emaDistance: Number.POSITIVE_INFINITY,
      inTouchBand: false,
      lastClose: lastCandle?.close ?? Number.NaN,
      lastCandleOpenTime: lastCandle?.openTime ?? 0,
      insufficientHistory: true,
    };
  }

  const closes = candles.map((c) => c.close);
  const fast = ema(closes, config.fastPeriod);
  const slow = ema(closes, config.slowPeriod);

  const i = candles.length - 1;
  const fastNow = fast.values[i];
  const slowNow = slow.values[i];

  if (fast.insufficientData || slow.insufficientData || fastNow === undefined || slowNow === undefined) {
    return {
      timeframe,
      state: 'NEUTRAL',
      fastEma: Number.NaN,
      slowEma: Number.NaN,
      emaDistance: Number.POSITIVE_INFINITY,
      inTouchBand: false,
      lastClose: lastCandle.close,
      lastCandleOpenTime: lastCandle.openTime,
      insufficientHistory: true,
    };
  }

  const distance = emaDistance(fastNow, slowNow);
  const cross = findLastCross(fast.values, slow.values, candles);
  const fastAbove = fastNow > slowNow;
  const lastClose = lastCandle.close;

  let state: TimeframeAnalysis['state'];

  if (!cross) {
    // No swap anywhere in the window: the trend predates our history.
    state = fastAbove ? 'ESTABLISHED_UP' : 'ESTABLISHED_DOWN';
  } else if (cross.candlesSinceCross > config.formationWindow) {
    state = fastAbove ? 'ESTABLISHED_UP' : 'ESTABLISHED_DOWN';
  } else if (cross.direction === 'UP') {
    // Price must confirm the cross, otherwise it is chop rather than a formation.
    state = lastClose > fastNow ? 'FORMING_UP' : 'NEUTRAL';
  } else {
    state = lastClose < fastNow ? 'FORMING_DOWN' : 'NEUTRAL';
  }

  return {
    timeframe,
    state,
    cross: cross ?? undefined,
    fastEma: fastNow,
    slowEma: slowNow,
    emaDistance: distance,
    inTouchBand: distance <= config.touchThreshold,
    lastClose,
    lastCandleOpenTime: lastCandle.openTime,
    insufficientHistory: false,
  };
}

export interface TouchTransition {
  inBand: boolean;
  /** True only on the candle where the EMAs move from outside the band to inside it. */
  entered: boolean;
}

/**
 * Reports both the current in-band state and whether this candle is the moment of
 * entry. Alerting on entry only stops a pair that hugs the band from re-firing on
 * every close.
 */
export function detectTouch(
  previous: Pick<TimeframeAnalysis, 'emaDistance'> | undefined,
  current: Pick<TimeframeAnalysis, 'emaDistance'>,
  threshold: number,
): TouchTransition {
  const inBand = current.emaDistance <= threshold;
  const wasInBand = previous !== undefined && previous.emaDistance <= threshold;
  return { inBand, entered: inBand && !wasInBand };
}

export function isForming(state: TimeframeAnalysis['state']): boolean {
  return state === 'FORMING_UP' || state === 'FORMING_DOWN';
}

export function stateDirection(state: TimeframeAnalysis['state']): TrendDirection | null {
  if (state === 'FORMING_UP' || state === 'ESTABLISHED_UP') return 'UP';
  if (state === 'FORMING_DOWN' || state === 'ESTABLISHED_DOWN') return 'DOWN';
  return null;
}
