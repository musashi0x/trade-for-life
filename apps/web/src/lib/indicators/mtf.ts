import type {
  MtfConfirmation,
  ScannerSettings,
  Timeframe,
  TimeframeAnalysis,
  TrendDirection,
} from '@/types';
import { compareTimeframes, longestTimeframe } from '@/lib/timeframes';
import { isForming } from './trend';

export type MtfSettings = Pick<
  ScannerSettings,
  'enabledTimeframes' | 'minAlignedTimeframes' | 'anchorTimeframe'
>;

interface DirectionGroup {
  timeframes: Timeframe[];
  hasForming: boolean;
  freshest: number;
}

/**
 * Resolves the timeframe the anchor rule actually compares against.
 *
 * A user can set the anchor above everything they have enabled — anchor `4h` with only
 * `5m`/`15m`/`1h` on. Falling back to the longest enabled timeframe keeps the rule
 * meaningful (still "the top of what you watch must agree") instead of making
 * confirmation unreachable and the screener permanently silent.
 */
export function effectiveAnchor(settings: MtfSettings): Timeframe | undefined {
  const { enabledTimeframes, anchorTimeframe } = settings;
  const reachable = enabledTimeframes.some((tf) => compareTimeframes(tf, anchorTimeframe) >= 0);
  return reachable ? anchorTimeframe : longestTimeframe(enabledTimeframes);
}

/**
 * Decides whether a symbol's timeframes agree strongly enough to be worth notifying about.
 *
 * Three conditions, each removing a different false positive:
 * - a count floor, so one timeframe alone is never a trend;
 * - at least one `FORMING_*` member, which makes confirmation an *event* rather than a
 *   standing state — a pair aligned for three weeks must not keep re-announcing itself;
 * - an anchor member, because `5m` and `15m` align on the same one-hour impulse and
 *   counting them as two independent agreements is exactly the noise this replaces.
 */
export function evaluateMtf(
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>,
  settings: MtfSettings,
): MtfConfirmation | null {
  const anchor = effectiveAnchor(settings);
  if (anchor === undefined) return null;

  const groups = new Map<TrendDirection, DirectionGroup>();

  for (const timeframe of settings.enabledTimeframes) {
    const analysis = analyses[timeframe];
    if (!analysis || analysis.insufficientHistory) continue;

    const direction = analysis.alignment.direction;
    if (direction === null) continue;

    const group = groups.get(direction) ?? {
      timeframes: [],
      hasForming: false,
      freshest: Number.MAX_SAFE_INTEGER,
    };
    group.timeframes.push(timeframe);
    group.hasForming ||= isForming(analysis.state);
    group.freshest = Math.min(group.freshest, analysis.alignment.candlesSinceAlignment);
    groups.set(direction, group);
  }

  const qualified: { direction: TrendDirection; group: DirectionGroup }[] = [];

  for (const [direction, group] of groups) {
    if (group.timeframes.length < settings.minAlignedTimeframes) continue;
    if (!group.hasForming) continue;
    if (!group.timeframes.some((tf) => compareTimeframes(tf, anchor) >= 0)) continue;
    qualified.push({ direction, group });
  }

  if (qualified.length === 0) return null;

  // Both directions qualifying is possible with enough timeframes. Breadth wins, then
  // freshness, so the outcome never depends on map iteration order.
  qualified.sort((a, b) => {
    if (a.group.timeframes.length !== b.group.timeframes.length) {
      return b.group.timeframes.length - a.group.timeframes.length;
    }
    return a.group.freshest - b.group.freshest;
  });

  const winner = qualified[0]!;

  return {
    direction: winner.direction,
    timeframes: [...winner.group.timeframes].sort(compareTimeframes),
    freshestCandlesSinceAlignment: winner.group.freshest,
  };
}

export type MtfTransition = 'entered' | 'continuing' | 'flipped' | 'lost' | 'none';

/**
 * Classifies the change between two confirmations.
 *
 * `entered` and `flipped` are the alerting transitions; `continuing` is what stops a
 * confirmation from re-announcing itself on every candle close, even as its confirming
 * timeframe set grows.
 */
export function mtfTransition(
  previous: MtfConfirmation | null | undefined,
  current: MtfConfirmation | null | undefined,
): MtfTransition {
  if (!current) return previous ? 'lost' : 'none';
  if (!previous) return 'entered';
  return previous.direction === current.direction ? 'continuing' : 'flipped';
}

/** Convenience for callers that only need to know whether an alert should fire. */
export function isAlertingTransition(transition: MtfTransition): boolean {
  return transition === 'entered' || transition === 'flipped';
}

/** Clamps `minAlignedTimeframes` to a value the enabled set can actually satisfy. */
export function clampMinAlignedTimeframes(value: number, enabledCount: number): number {
  const upper = Math.max(1, enabledCount);
  if (!Number.isInteger(value)) return 1;
  return Math.min(Math.max(value, 1), upper);
}
