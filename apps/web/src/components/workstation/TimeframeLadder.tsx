'use client';

import type { Timeframe, TimeframeAnalysis } from '@/types';
import { TIMEFRAMES } from '@/lib/timeframes';
import {
  buildLadder,
  ladderSlotStyles,
  type LadderSlot,
} from '@/lib/ui/ladder';

/**
 * Fixed five-slot timeframe ladder with an anchor divider between 15m and 1h.
 *
 * Empty slots stay the same width as filled ones so a missing timeframe is as
 * legible as a present one when scanning down the table.
 */
export function TimeframeLadder({
  analyses,
  anchor = '1h',
  size = 'md',
}: {
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>;
  anchor?: Timeframe;
  size?: 'sm' | 'md';
}) {
  const slots = buildLadder(analyses, anchor, TIMEFRAMES);
  const anchorIndex = slots.findIndex((s) => s.anchorOrAbove);

  return (
    <span className="inline-flex items-center gap-0.5" aria-label="Timeframe ladder">
      {slots.map((slot, i) => (
        <span key={slot.timeframe} className="inline-flex items-center gap-0.5">
          {i === anchorIndex && i > 0 && (
            <span
              aria-hidden="true"
              className="mx-0.5 h-3 w-px bg-[var(--color-border-strong)]"
              title="Anchor divider — frames to the right can confirm"
            />
          )}
          <SlotChip slot={slot} size={size} />
        </span>
      ))}
    </span>
  );
}

function SlotChip({ slot, size }: { slot: LadderSlot; size: 'sm' | 'md' }) {
  const styles = ladderSlotStyles(slot.kind);
  const dim = slot.kind === 'missing' || slot.kind === 'short';
  const w = size === 'sm' ? 'w-[22px] h-[15px] text-[9px]' : 'w-[25px] h-4 text-[9.5px]';

  const title = slot.analysis
    ? slot.analysis.insufficientHistory
      ? `${slot.timeframe}: not enough history`
      : `${slot.timeframe}: ${slot.analysis.state.replaceAll('_', ' ').toLowerCase()}`
    : `${slot.timeframe}: not scanned`;

  return (
    <span
      title={title}
      className={[
        'inline-flex items-center justify-center rounded-[2px] border mono font-semibold',
        w,
        dim ? 'opacity-55' : '',
      ].join(' ')}
      style={{
        background: styles.bg,
        color: styles.fg,
        borderColor: styles.bd,
      }}
    >
      {slot.label}
    </span>
  );
}

/** Header label for the ladder column: `5m 15m │ 1h 4h 1d`. */
export function LadderColumnHeader() {
  return (
    <span className="inline-flex items-center gap-1 mono text-[9px] font-semibold tracking-[0.1em] text-[var(--color-text-dim)]">
      <span>5m 15m</span>
      <span className="text-[var(--color-border-strong)]">│</span>
      <span>1h 4h 1d</span>
    </span>
  );
}
