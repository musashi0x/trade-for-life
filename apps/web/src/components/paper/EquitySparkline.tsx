import { useId } from 'react';
import type { PaperEquityPoint } from '@trade-for-life/contracts';
import { decimalSign, formatQuote } from '@/lib/paper/decimal';

const W = 640;
const H = 140;
const PAD = 6;

/**
 * Profit and loss over time as a small inline-SVG line.
 *
 * It plots each snapshot's server-computed `pnl` (equity minus the starting balance minus net
 * top-ups), not `equity`: a top-up raises equity without being profit, and plotting equity
 * would draw it as a gain. The line is coloured by the sign of the latest PnL, and a zero line
 * is drawn when the range crosses it.
 *
 * `Number()` appears here for pixel coordinates only. The values shown as text (first, last,
 * high, low) are the server's strings, picked by comparing coordinates but never recomputed.
 */
export function EquitySparkline({ points }: { points: readonly Pick<PaperEquityPoint, 'takenAt' | 'pnl'>[] }) {
  const titleId = useId();

  if (points.length < 2) {
    return (
      <p className="px-3 py-6 text-[12px] text-[var(--color-text-dim)]">
        The PnL curve appears after the first hourly snapshots. Total PnL right now is shown above.
      </p>
    );
  }

  const ys = points.map((p) => Number(p.pnl));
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
  const last = points[points.length - 1]!;
  const tone = decimalSign(last.pnl) < 0 ? 'var(--color-down)' : 'var(--color-up)';
  const zeroInRange = min < 0 && ys[hi]! > 0;

  return (
    <figure>
      <svg
        role="img"
        aria-labelledby={titleId}
        viewBox={`0 0 ${W} ${H}`}
        preserveAspectRatio="none"
        className="h-28 w-full"
      >
        <title id={titleId}>
          {`Simulated PnL from ${formatQuote(points[0]!.pnl, true)} to ${formatQuote(
            last.pnl,
            true,
          )} USDT over ${points.length} snapshots`}
        </title>
        <line x1={PAD} x2={W - PAD} y1={H - PAD} y2={H - PAD} stroke="var(--color-chart-grid)" />
        {zeroInRange && (
          <line
            x1={PAD}
            x2={W - PAD}
            y1={y(0)}
            y2={y(0)}
            stroke="var(--color-border-strong)"
            strokeDasharray="4 4"
            vectorEffect="non-scaling-stroke"
          />
        )}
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
      <figcaption className="mt-1 flex flex-wrap justify-between gap-x-4 text-[11px] text-[var(--color-text-dim)]">
        <span>{new Date(points[0]!.takenAt).toLocaleDateString()}</span>
        <span>
          Low {formatQuote(points[lo]!.pnl, true)} · High {formatQuote(points[hi]!.pnl, true)} USDT
        </span>
        <span>{new Date(last.takenAt).toLocaleDateString()}</span>
      </figcaption>
    </figure>
  );
}
