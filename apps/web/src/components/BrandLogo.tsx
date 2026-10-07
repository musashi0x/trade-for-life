/**
 * Header logo: the ribbon mark from the favicon (`app/icon.tsx`).
 * The mark is decorative; a screen-reader-only label carries the accessible name.
 */
const BARS = [
  { x: 1, h: 7, color: 'var(--color-down)' },
  { x: 5, h: 10, color: 'var(--color-down)' },
  { x: 9, h: 13, color: 'var(--color-warn)' },
  { x: 13, h: 16, color: 'var(--color-up)' },
  { x: 17, h: 18, color: 'var(--color-up)' },
];

export function BrandLogo() {
  return (
    <span className="flex items-center gap-2">
      <svg
        aria-hidden="true"
        viewBox="0 0 22 22"
        className="h-[22px] w-[22px] shrink-0 rounded-[5px] border border-[var(--color-border-subtle)] bg-[var(--color-page)]"
      >
        {BARS.map((bar) => (
          <rect key={bar.x} x={bar.x + 0.5} y={20 - bar.h} width={3} height={bar.h} rx={1} fill={bar.color} />
        ))}
      </svg>
      <span className="sr-only">EMA Trend Scanner</span>
    </span>
  );
}
