'use client';

import type { Timeframe } from '@trade-for-life/contracts';
import { TIMEFRAMES } from '@/lib/timeframes';

/** The chart's interval picker: the five timeframes the backend serves and streams. */
export function TimeframeTabs({
  value,
  onChange,
}: {
  value: Timeframe;
  onChange: (tf: Timeframe) => void;
}) {
  return (
    <div role="radiogroup" aria-label="Chart interval" className="flex items-center gap-0.5">
      {TIMEFRAMES.map((tf) => {
        const active = tf === value;
        return (
          <button
            key={tf}
            type="button"
            role="radio"
            aria-checked={active}
            onClick={() => onChange(tf)}
            className={`rounded px-2 py-0.5 text-[12px] tabular-nums focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
              active
                ? 'bg-[var(--color-desk-field)] font-semibold text-[var(--color-text-primary)]'
                : 'text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)]'
            }`}
          >
            {tf}
          </button>
        );
      })}
    </div>
  );
}
