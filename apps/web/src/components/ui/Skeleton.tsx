/**
 * Loading placeholders.
 *
 * A skeleton stands in for content whose *shape* is already known — a row grid, a chart
 * box, a price cell — so the layout does not jump when the real values land. When the
 * shape is unknown, a sentence saying what is being waited on is the better placeholder.
 *
 * The shimmer lives in `.skeleton` (globals.css) rather than Tailwind's `animate-pulse`
 * so it can be switched off under `prefers-reduced-motion` in one place.
 */

/** One shimmering block. `className` carries the size — height is required to hold space. */
export function Skeleton({ className = '' }: { className?: string }) {
  return <span aria-hidden="true" className={`skeleton block rounded ${className}`} />;
}

/**
 * Wrapper that marks a whole placeholder region as busy for assistive tech, which reads
 * the label instead of the decorative blocks inside.
 */
export function SkeletonRegion({
  label,
  className = '',
  children,
}: {
  label: string;
  className?: string;
  children: React.ReactNode;
}) {
  return (
    <div role="status" aria-busy="true" aria-label={label} className={className}>
      {children}
    </div>
  );
}
