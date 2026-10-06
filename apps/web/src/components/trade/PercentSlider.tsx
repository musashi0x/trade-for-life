'use client';

import { useRef } from 'react';
import { Slider } from 'radix-ui';
import { SLIDER_DETENTS, snapToDetent } from '@/lib/trade/orderMath';

/** Thumb size; Tailwind's h-3.5/w-3.5. */
const THUMB_PX = 14;

/**
 * Sizes an order as a share of the available balance: a Radix Slider that drags continuously
 * and, when a drag is released near 25/50/75/100, settles on it. The diamonds mark the detents.
 * Arrow keys move one percent at a time, Page Up/Down ten.
 */
export function PercentSlider({
  value,
  onChange,
  disabled,
  tone,
  label,
}: {
  value: number;
  onChange: (pct: number) => void;
  disabled?: boolean;
  tone: 'bid' | 'ask';
  label: string;
}) {
  const color = tone === 'bid' ? 'var(--color-bid)' : 'var(--color-ask)';
  // Detents pull a released drag only. Radix also commits on every arrow key, and snapping
  // those would pin a keyboard user at 0 (1% is within the pull of the 0% detent).
  const dragging = useRef(false);
  return (
    <div className="flex items-center gap-3">
      <Slider.Root
        value={[value]}
        min={0}
        max={100}
        step={1}
        disabled={disabled}
        onValueChange={([v]) => onChange(v ?? 0)}
        onPointerDown={() => {
          dragging.current = true;
        }}
        onValueCommit={([v]) => {
          if (!dragging.current) return;
          dragging.current = false;
          onChange(snapToDetent(v ?? 0));
        }}
        className="relative flex h-5 flex-1 touch-none select-none items-center data-[disabled]:opacity-40"
      >
        <Slider.Track className="relative h-[3px] grow rounded-full bg-[var(--color-desk-border)]">
          <Slider.Range className="absolute h-full rounded-full" style={{ backgroundColor: color }} />
        </Slider.Track>
        {SLIDER_DETENTS.map((d) => (
          <span
            key={d}
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 h-2.5 w-2.5 -translate-x-1/2 -translate-y-1/2 rotate-45 rounded-[2px] border-2 border-[var(--color-desk-panel)]"
            style={{
              // Radix insets the thumb by half its width at each end; the diamonds follow it.
              left: `calc(${d}% + ${(THUMB_PX / 2) * (1 - d / 50)}px)`,
              backgroundColor: value >= d ? color : 'var(--color-desk-border)',
            }}
          />
        ))}
        <Slider.Thumb
          aria-label={label}
          className="block h-3.5 w-3.5 rotate-45 rounded-[3px] border-2 bg-[var(--color-desk-panel)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
          style={{ borderColor: color }}
        />
      </Slider.Root>
      <span className="w-9 text-right text-[11px] tabular-nums text-[var(--color-text-dim)]">
        {Math.round(value)}%
      </span>
    </div>
  );
}
