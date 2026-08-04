'use client';

import { useId } from 'react';
import { priceLabelOnLeft, ribbonGeometry } from '@/lib/ui/ribbon';

/**
 * Compact EMA ribbon snapshot from current levels (not a historical series).
 *
 * The x axis is EMA period rank, not time: fastest on the left, slowest on the right.
 * A ribbon in a clean trend is monotone across that axis, so the line reads as a fan;
 * a tangled one doubles back, and those segments are drawn in the warning colour rather
 * than left for the eye to find. The dashed rule is the last close, and the shaded body
 * between it and the ribbon is the spread the header reports as a percentage.
 */
export function RibbonSpark({
  emaValues,
  lastClose,
  color = 'var(--color-text-muted)',
  width = 72,
  height = 22,
  showLabels = false,
  periods,
}: {
  /** EMA values on the newest closed candle, shortest period first. */
  emaValues: readonly number[];
  lastClose?: number;
  color?: string;
  width?: number;
  height?: number;
  /** Draws the period under each node. Only legible at the focus-pane size. */
  showLabels?: boolean;
  /** Period of each EMA, same order as `emaValues`. Only used for labels. */
  periods?: readonly number[];
}) {
  const gradientId = useId();
  const levels = emaValues.filter((v) => Number.isFinite(v));

  if (levels.length < 2) {
    return (
      <span
        className="inline-block text-[var(--color-text-faint)]"
        style={{ width, height }}
        aria-hidden="true"
      />
    );
  }

  const price = lastClose !== undefined && Number.isFinite(lastClose) ? lastClose : null;

  const { points, priceY, priceClamped, priceBelow, plotBottom } = ribbonGeometry(
    levels,
    price,
    {
      width,
      height,
      // Room for the node radius at the edges, plus the label row when it is drawn.
      padX: showLabels ? 10 : 3,
      padY: showLabels ? 8 : 4,
      labelH: showLabels ? 11 : 0,
    },
  );

  const priceLabelLeft = priceLabelOnLeft(points, priceBelow);

  const path = points
    .map((p, i) => `${i === 0 ? 'M' : 'L'}${p.x.toFixed(2)},${p.y.toFixed(2)}`)
    .join(' ');

  // Body under the fan. Decoration for the line's shape, not a quantity — the spread is
  // reported as a number beside the chart.
  const bodyPath =
    `${path} L${points[points.length - 1]!.x.toFixed(2)},${plotBottom.toFixed(2)} ` +
    `L${points[0]!.x.toFixed(2)},${plotBottom.toFixed(2)} Z`;

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      className="block shrink-0"
      aria-hidden="true"
    >
      <defs>
        <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stopColor={color} stopOpacity={0.22} />
          <stop offset="100%" stopColor={color} stopOpacity={0.02} />
        </linearGradient>
      </defs>

      <path d={bodyPath} fill={`url(#${gradientId})`} stroke="none" />

      {priceY !== null && (
        <line
          x1={0}
          y1={priceY}
          x2={width}
          y2={priceY}
          stroke="var(--color-text-faint)"
          strokeWidth={1}
          strokeDasharray="2 3"
          strokeOpacity={priceClamped ? 0.4 : 0.75}
        />
      )}

      <path
        d={path}
        fill="none"
        stroke={color}
        strokeWidth={showLabels ? 1.75 : 1.25}
        strokeLinejoin="round"
        strokeLinecap="round"
      />

      {/* Redrawn on top of the line so a crossing is coloured, not merely implied. */}
      {points.slice(1).map((p, i) => {
        if (!p.inverted) return null;
        const prev = points[i]!;
        return (
          <line
            key={`tangle-${i}`}
            x1={prev.x}
            y1={prev.y}
            x2={p.x}
            y2={p.y}
            stroke="var(--color-warn)"
            strokeWidth={showLabels ? 2 : 1.5}
            strokeLinecap="round"
          />
        );
      })}

      {points.map((p, i) => {
        // Nodes grow with the period so the slow end of the ribbon reads as the anchor.
        const t = i / Math.max(1, points.length - 1);
        const r = (showLabels ? 1.8 : 1) + t * (showLabels ? 1.6 : 0.8);
        return (
          <circle
            key={`node-${i}`}
            cx={p.x}
            cy={p.y}
            r={r}
            fill={color}
            stroke="var(--color-surface)"
            strokeWidth={showLabels ? 1 : 0.5}
          />
        );
      })}

      {showLabels && priceY !== null && (
        <text
          // Anchored at whichever end of the fan sits furthest from the rule, so the
          // label does not land on top of the line it is annotating.
          x={priceLabelLeft ? 1 : width - 1}
          y={priceBelow ? priceY - 3 : priceY + 8}
          textAnchor={priceLabelLeft ? 'start' : 'end'}
          fill="var(--color-text-faint)"
          fontSize={7.5}
          className="mono"
        >
          {!priceClamped ? 'close' : priceBelow ? 'close ↓' : 'close ↑'}
        </text>
      )}

      {showLabels &&
        points.map((p, i) => (
          <text
            key={`label-${i}`}
            x={p.x}
            y={height - 1}
            textAnchor="middle"
            fill="var(--color-text-faint)"
            fontSize={8}
            className="mono"
          >
            {periods?.[i] ?? ''}
          </text>
        ))}
    </svg>
  );
}
