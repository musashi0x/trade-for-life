import type {
  Candle,
  CrossInfo,
  RibbonAlignment,
  TimeframeAnalysis,
  Timeframe,
  TrendDirection,
} from '@/types';
import { requiredCandles } from '@/lib/constants';
import { alignmentDirectionAt, emaDistance, emaRibbon } from './ema';

export interface TrendConfig {
  /** Ordered, strictly ascending EMA periods. Index 0 is the trigger, index 1 the signal. */
  emaPeriods: number[];
  /** An alignment this many closed candles old or newer still counts as forming. */
  formationWindow: number;
  touchThreshold: number;
  /**
   * How far back the alignment search may walk. Defaults to the whole series; the scan
   * engine lowers it when a cycle is over budget, at the cost of saturating the count.
   */
  alignmentLookback?: number;
}

export interface EmaPeriodsValidation {
  ok: boolean;
  message?: string;
}

/**
 * Checks a candidate period set before it reaches the classifier.
 *
 * Returns rather than throws: the settings panel needs to show the problem inline and
 * keep the last valid set running, which an exception would turn into a crash.
 */
export function validateEmaPeriods(periods: readonly number[]): EmaPeriodsValidation {
  if (periods.length < 2) {
    return { ok: false, message: 'At least two EMA periods are required.' };
  }

  for (const period of periods) {
    if (!Number.isInteger(period) || period < 1) {
      return { ok: false, message: `EMA periods must be positive integers; got ${period}.` };
    }
  }

  for (let i = 1; i < periods.length; i++) {
    if (periods[i - 1]! >= periods[i]!) {
      return {
        ok: false,
        message: `EMA periods must ascend strictly; ${periods[i - 1]} is not below ${periods[i]}.`,
      };
    }
  }

  return { ok: true };
}

/**
 * Finds the most recent point where the trigger EMA crossed the signal EMA.
 *
 * Returns `null` when the two lines never swap order anywhere in the series. Crossovers no
 * longer decide the trend state — that is the whole ribbon's job — but they still drive
 * the watchlist crossover alert.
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

const NO_ALIGNMENT: RibbonAlignment = {
  direction: null,
  candlesSinceAlignment: 0,
  alignedSinceCloseTime: null,
  saturated: false,
};

/**
 * Measures how long the ribbon has held its current ordering.
 *
 * Walking back until the ordering breaks is what separates a trend that just formed from
 * one that formed weeks ago — the distinction the whole screener is sorted by. When the
 * walk runs out of lookback or of defined EMA values without ever seeing the ordering
 * break, the count is reported as `saturated`: a lower bound rather than an exact age.
 */
export function findAlignment(
  series: readonly (number | undefined)[][],
  candles: readonly Candle[],
  maxLookback: number,
): RibbonAlignment {
  const lastIndex = Math.min(...series.map((s) => s.length), candles.length) - 1;
  if (lastIndex < 0) return NO_ALIGNMENT;

  const direction = alignmentDirectionAt(series, lastIndex);
  if (direction === null) return NO_ALIGNMENT;

  const floor = Math.max(0, lastIndex - Math.max(0, maxLookback));
  let alignedSince = lastIndex;
  let saturated = true;

  for (let i = lastIndex - 1; i >= floor; i--) {
    // Running out of defined EMA values is not the ordering breaking — the longest line
    // simply does not exist that far back. Reporting that as an exact age would date every
    // long-standing trend to the candle its 200 EMA was seeded on.
    if (!series.every((line) => line[i] !== undefined)) break;

    if (alignmentDirectionAt(series, i) !== direction) {
      // The ordering broke here, so the candle after it is where this alignment began.
      saturated = false;
      break;
    }
    alignedSince = i;
  }

  // Reaching the floor or the start of the defined range without a break leaves the count
  // a lower bound, not a known start.
  return {
    direction,
    candlesSinceAlignment: lastIndex - alignedSince,
    alignedSinceCloseTime: candles[alignedSince]?.closeTime ?? null,
    saturated,
  };
}

function insufficientAnalysis(
  timeframe: Timeframe,
  lastCandle: Candle | undefined,
): TimeframeAnalysis {
  return {
    timeframe,
    state: 'NEUTRAL',
    emaValues: [],
    alignment: NO_ALIGNMENT,
    crossedOnLastCandle: false,
    emaDistance: Number.POSITIVE_INFINITY,
    inTouchBand: false,
    lastClose: lastCandle?.close ?? Number.NaN,
    lastCandleOpenTime: lastCandle?.openTime ?? 0,
    insufficientHistory: true,
  };
}

/**
 * Classifies one symbol/timeframe from its closed candles.
 *
 * A trend is the whole ribbon agreeing, not one crossover: the state is `FORMING_*` only
 * when every EMA is in strict order, that order is recent (within `formationWindow`
 * closed candles), and the last close confirms on the same side of the trigger line. A
 * tangled ribbon is `NEUTRAL` however fresh its 7/25 cross is, which is what keeps chop
 * out of the screener.
 */
export function classifyTrend(
  candles: readonly Candle[],
  timeframe: Timeframe,
  config: TrendConfig,
): TimeframeAnalysis {
  const lastCandle = candles[candles.length - 1];

  if (!lastCandle || candles.length < requiredCandles(config.emaPeriods)) {
    return insufficientAnalysis(timeframe, lastCandle);
  }

  const closes = candles.map((c) => c.close);
  const ribbon = emaRibbon(closes, config.emaPeriods);
  if (ribbon.insufficientData) return insufficientAnalysis(timeframe, lastCandle);

  const i = candles.length - 1;
  const emaValues: number[] = [];
  for (const line of ribbon.series) {
    const value = line[i];
    if (value === undefined) return insufficientAnalysis(timeframe, lastCandle);
    emaValues.push(value);
  }

  const trigger = emaValues[0]!;
  const signal = emaValues[1]!;
  const distance = emaDistance(trigger, signal);

  const alignment = findAlignment(
    ribbon.series,
    candles,
    config.alignmentLookback ?? candles.length,
  );
  const cross = findLastCross(ribbon.series[0]!, ribbon.series[1]!, candles);
  const lastClose = lastCandle.close;

  let state: TimeframeAnalysis['state'];

  if (alignment.direction === null) {
    // Tangled ribbon: no trend claim, regardless of any recent trigger-pair cross.
    state = 'NEUTRAL';
  } else if (alignment.candlesSinceAlignment > config.formationWindow) {
    state = alignment.direction === 'UP' ? 'ESTABLISHED_UP' : 'ESTABLISHED_DOWN';
  } else if (alignment.direction === 'UP') {
    // Price must confirm the fresh alignment, otherwise it is chop rather than a formation.
    state = lastClose > trigger ? 'FORMING_UP' : 'NEUTRAL';
  } else {
    state = lastClose < trigger ? 'FORMING_DOWN' : 'NEUTRAL';
  }

  return {
    timeframe,
    state,
    emaValues,
    alignment,
    cross: cross ?? undefined,
    crossedOnLastCandle: cross !== null && cross.candlesSinceCross === 0,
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

/**
 * Whether a crossover on this candle agrees with the two longest ribbon EMAs.
 *
 * Recorded rather than enforced: a cross against the long ordering is the earliest
 * reversal signal the ribbon produces, so it is flagged for display, never suppressed.
 */
export function crossAgreesWithStructure(
  analysis: Pick<TimeframeAnalysis, 'emaValues'>,
  direction: TrendDirection,
): boolean {
  const { emaValues } = analysis;
  if (emaValues.length < 2) return false;

  const longest = emaValues[emaValues.length - 1]!;
  const secondLongest = emaValues[emaValues.length - 2]!;
  return direction === 'UP' ? secondLongest > longest : secondLongest < longest;
}
