import { useId } from 'react';
import type { PaperEquityPoint } from '@trade-for-life/contracts';
import { formatQuote } from '@/lib/paper/decimal';

const W = 640;
const H = 140;
const PAD = 6;

/**
 * Equity over time as a small inline-SVG line.
 *
 * `Number()` appears here for pixel coordinates only. The values shown as text (first, last,
 * high, low) are the server's strings, picked by comparing coordinates but never recomputed.
 */
export function EquitySparkline({ points }: { points: readonly PaperEquityPoint[] }) {
  const titleId = useId();

  if (points.length < 2) {
    return (
      <p className="rounded-md border border-dashed border-[var(--color-border-subtle)] px-4 py-6 text-sm text-[var(--color-text-muted)]">
        The equity curve appears after the first hourly snapshots. Equity right now is shown above.
      </p>
    );
  }

  const ys = points.map((p) => Number(p.equity));
  let lo = 0;
  let hi = 0;
  ys.forEach((y, i) => {
    if (y < ys[lo]!) lo = i;
    if (y > ys[hi]!) hi = i;
  });
  const min = ys[lo]!;
  const span = ys[hi]! - min || 1;
  const x = (i: number) => PAD + (i / (points.length - 1)) * (W - 2 * PAD);
  const y = (v: number) => H - PAD - ((v - min) / span) * (H - 2 * PAD);
  const line = ys.map((v, i) => `${x(i).toFixed(1)},${y(v).toFixed(1)}`).join(' ');
  const rising = ys[ys.length - 1]! >= ys[0]!;
  const tone = rising ? 'var(--color-up)' : 'var(--color-down)';

  return (
    <figure>
      <svg
        role="img"
        aria-labelledby={titleId}
        viewBox={`0 0 ${W} ${H}`}
        preserveAspectRatio="none"
        className="h-36 w-full"
      >
        <title id={titleId}>
          {`Simulated equity from ${formatQuote(points[0]!.equity)} to ${formatQuote(
            points[points.length - 1]!.equity,
          )} USDT over ${points.length} snapshots`}
        </title>
        <line x1={PAD} x2={W - PAD} y1={H - PAD} y2={H - PAD} stroke="var(--color-chart-grid)" />
        <polyline
          points={line}
          fill="none"
          stroke={tone}
          strokeWidth="2"
          strokeLinejoin="round"
          strokeLinecap="round"
          vectorEffect="non-scaling-stroke"
        />
      </svg>
      <figcaption className="mt-1 flex flex-wrap justify-between gap-x-4 text-xs text-[var(--color-text-dim)]">
        <span>{new Date(points[0]!.takenAt).toLocaleDateString()}</span>
        <span>
          Low {formatQuote(points[lo]!.equity)} · High {formatQuote(points[hi]!.equity)} USDT
        </span>
        <span>{new Date(points[points.length - 1]!.takenAt).toLocaleDateString()}</span>
      </figcaption>
    </figure>
  );
}
