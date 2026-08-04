import type {
  MtfConfirmation,
  ScanResult,
  ScannerSettings,
  Timeframe,
  TimeframeAnalysis,
  TrendState,
} from '@/types';
import { TIMEFRAMES, compareTimeframes } from '@/lib/timeframes';
import { isForming } from '@/lib/indicators/trend';

/** Visual state of one fixed ladder slot. */
export type LadderSlotKind =
  | 'forming_up'
  | 'forming_down'
  | 'established_up'
  | 'established_down'
  | 'neutral'
  | 'missing'
  | 'short';

export interface LadderSlot {
  timeframe: Timeframe;
  kind: LadderSlotKind;
  /** True when this timeframe is at or above the configured anchor. */
  anchorOrAbove: boolean;
  analysis: TimeframeAnalysis | null;
  /** Compact label for the slot (tf only). */
  label: string;
}

function kindFromState(state: TrendState): LadderSlotKind {
  switch (state) {
    case 'FORMING_UP':
      return 'forming_up';
    case 'FORMING_DOWN':
      return 'forming_down';
    case 'ESTABLISHED_UP':
      return 'established_up';
    case 'ESTABLISHED_DOWN':
      return 'established_down';
    default:
      return 'neutral';
  }
}

/**
 * Builds the fixed five-slot ladder. Absent / short-history slots stay as legible as
 * filled ones so the eye can scan the same column positions every row.
 */
export function buildLadder(
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>,
  anchor: Timeframe = '1h',
  slots: readonly Timeframe[] = TIMEFRAMES,
): LadderSlot[] {
  return slots.map((timeframe) => {
    const analysis = analyses[timeframe] ?? null;
    let kind: LadderSlotKind = 'missing';
    if (analysis) {
      kind = analysis.insufficientHistory ? 'short' : kindFromState(analysis.state);
    }
    return {
      timeframe,
      kind,
      anchorOrAbove: compareTimeframes(timeframe, anchor) >= 0,
      analysis,
      label: timeframe,
    };
  });
}

export function ladderSlotStyles(kind: LadderSlotKind): {
  bg: string;
  fg: string;
  bd: string;
} {
  switch (kind) {
    case 'forming_up':
      return {
        bg: 'color-mix(in srgb, var(--color-up) 18%, transparent)',
        fg: 'var(--color-up)',
        bd: 'color-mix(in srgb, var(--color-up) 45%, transparent)',
      };
    case 'forming_down':
      return {
        bg: 'color-mix(in srgb, var(--color-down) 18%, transparent)',
        fg: 'var(--color-down)',
        bd: 'color-mix(in srgb, var(--color-down) 45%, transparent)',
      };
    case 'established_up':
      return {
        bg: 'color-mix(in srgb, var(--color-up) 10%, transparent)',
        fg: 'color-mix(in srgb, var(--color-up) 70%, var(--color-text-muted))',
        bd: 'color-mix(in srgb, var(--color-up) 28%, transparent)',
      };
    case 'established_down':
      return {
        bg: 'color-mix(in srgb, var(--color-down) 10%, transparent)',
        fg: 'color-mix(in srgb, var(--color-down) 70%, var(--color-text-muted))',
        bd: 'color-mix(in srgb, var(--color-down) 28%, transparent)',
      };
    case 'neutral':
      return {
        bg: 'var(--color-surface-hover)',
        fg: 'var(--color-text-dim)',
        bd: 'var(--color-border-subtle)',
      };
    case 'short':
    case 'missing':
    default:
      return {
        bg: 'transparent',
        fg: 'var(--color-text-faint)',
        bd: 'var(--color-hairline)',
      };
  }
}

/** Human-readable state line for the focus agreement ladder. */
export function stateLabel(analysis: TimeframeAnalysis | null | undefined): string {
  if (!analysis) return 'not scanned';
  if (analysis.insufficientHistory) return 'not enough history';

  let base: string;
  switch (analysis.state) {
    case 'FORMING_UP':
      base = 'forming up — ribbon aligned';
      break;
    case 'FORMING_DOWN':
      base = 'forming down — ribbon aligned';
      break;
    case 'ESTABLISHED_UP':
      base = 'up trend, ribbon intact';
      break;
    case 'ESTABLISHED_DOWN':
      base = 'down trend, ribbon intact';
      break;
    default:
      base = 'neutral — ribbon tangled';
  }

  if (analysis.crossedOnLastCandle) return `${base} · 7/25 cross`;
  if (analysis.inTouchBand) return `${base} · touching`;
  return base;
}

export function stateColor(analysis: TimeframeAnalysis | null | undefined): string {
  if (!analysis || analysis.insufficientHistory) return 'var(--color-text-faint)';
  switch (analysis.state) {
    case 'FORMING_UP':
      return 'var(--color-up)';
    case 'FORMING_DOWN':
      return 'var(--color-down)';
    case 'ESTABLISHED_UP':
      return 'color-mix(in srgb, var(--color-up) 66%, var(--color-text-muted))';
    case 'ESTABLISHED_DOWN':
      return 'color-mix(in srgb, var(--color-down) 66%, var(--color-text-muted))';
    default:
      return 'var(--color-text-dim)';
  }
}

/**
 * Pick a representative analysis for the ribbon spark: prefer the freshest forming
 * timeframe, else the anchor, else the first available analysis.
 */
export function primaryAnalysis(
  row: ScanResult,
  anchor: Timeframe,
): TimeframeAnalysis | null {
  for (const tf of row.formingTimeframes) {
    const a = row.analyses[tf];
    if (a) return a;
  }
  return row.analyses[anchor] ?? Object.values(row.analyses)[0] ?? null;
}

/** Direction colour for a row: confirmed MTF wins, else freshest forming, else muted. */
export function rowDirectionColor(row: ScanResult): string {
  if (row.mtf) {
    return row.mtf.direction === 'UP' ? 'var(--color-up)' : 'var(--color-down)';
  }
  const freshest = row.formingTimeframes[0];
  if (freshest) {
    const a = row.analyses[freshest];
    if (a?.state === 'FORMING_UP' || a?.state === 'ESTABLISHED_UP') return 'var(--color-up)';
    if (a?.state === 'FORMING_DOWN' || a?.state === 'ESTABLISHED_DOWN') return 'var(--color-down)';
  }
  return 'var(--color-text-dim)';
}

export function confirmationTag(mtf: MtfConfirmation | null): {
  label: string;
  color: string;
} {
  if (!mtf) {
    return { label: 'NO ALERT', color: 'var(--color-text-dim)' };
  }
  const arrow = mtf.direction === 'UP' ? '▲' : '▼';
  return {
    label: `${arrow} ${mtf.timeframes.join('+')}`,
    color: mtf.direction === 'UP' ? 'var(--color-up)' : 'var(--color-down)',
  };
}

/** Explains why a focus row is confirmed or not, matching the design mock's voice. */
export function buildVerdict(row: ScanResult, settings: ScannerSettings): string {
  const anchor = settings.anchorTimeframe;
  if (row.mtf) {
    const frames = row.mtf.timeframes.join(', ');
    const age = row.mtf.freshestCandlesSinceAlignment;
    return `Confirmed because ${frames} agree and at least one is at or above the ${anchor} anchor. Freshest alignment ${age} candle${age === 1 ? '' : 's'} ago.`;
  }

  const forming = row.formingTimeframes;
  if (forming.length > 0) {
    return `Not confirmed — aligned only on ${forming.join(', ')}, which does not clear the ${anchor} anchor with ${settings.minAlignedTimeframes}+ agreeing frames. No alert was raised. 5m and 15m are shown but never count toward confirmation on their own.`;
  }

  return `Nothing aligned right now. The ribbon is intact on some frames or tangled — nothing in the formation window on the scanned timeframes.`;
}

export function isFormingRow(row: ScanResult): boolean {
  return row.formingTimeframes.some((tf) => {
    const a = row.analyses[tf];
    return a !== undefined && isForming(a.state);
  });
}
