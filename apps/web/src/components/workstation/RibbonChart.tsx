'use client';

import { useMemo } from 'react';
import type { Candle } from '@/types';
import { ribbonHistoryGeometry, ribbonLineColor } from '@/lib/ui/ribbonHistory';

/**
 * Historical EMA ribbon: close price over the last `limit` candles with every configured
 * EMA drawn on the same scale.
 *
 * This is the frame-level view the snapshot spark cannot give — whether the ribbon has
 * been fanning out or folding in, and how long price has held one side of it. The dotted
 * rule marks the candle the ribbon aligned on, so the age reported in the ladder has a
 * place on the chart.
 *
 * `compact` is the list-row size: same geometry, no chrome, hairline strokes, and silence
 * rather than a message when there is nothing to draw — a row is not the place to explain
 * a missing series.
 */
export function RibbonChart({
  candles,
  periods,
  color,
  candlesSinceAlignment = null,
  limit = 120,
  width = 280,
  height = 148,
  status = 'ready',
  compact = false,
  gridLines,
}: {
  candles: readonly Candle[];
  /** EMA periods, shortest first. Same order the ribbon colours ramp in. */
  periods: readonly number[];
  /** Direction colour the fast lines carry. */
  color: string;
  candlesSinceAlignment?: number | null;
  limit?: number;
  width?: number;
  height?: number;
  status?: 'ready' | 'loading' | 'error';
  /** Row-sized rendering: no grid or marker, thinner strokes, no empty-state text. */
  compact?: boolean;
  /** Interior horizontal rules. Defaults to none when compact, three otherwise. */
  gridLines?: number;
}) {
  // Every row in the list draws one of these, so the EMA pass is memoised on the series
  // identity the cache hands out: a scan cycle that changes nothing recomputes nothing.
  const geometry = useMemo(
    () =>
      ribbonHistoryGeometry(candles, periods, {
        width,
        height,
        padX: compact ? 0 : 2,
        padY: compact ? 2 : 6,
        limit,
        gridLines: gridLines ?? (compact ? 0 : 3),
        candlesSinceAlignment: compact ? null : candlesSinceAlignment,
      }),
    [candles, periods, width, height, limit, gridLines, compact, candlesSinceAlignment],
  );

  if (!geometry) {
    if (compact) return <span className="block shrink-0" style={{ width, height }} />;
    return (
      <div
        className="flex items-center justify-center text-[10px] text-[var(--color-text-faint)]"
        style={{ width, height }}
      >
        {status === 'error'
          ? 'candles unavailable'
          : status === 'loading'
            ? 'loading candles…'
            : 'not enough history'}
      </div>
    );
  }

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      className="block shrink-0"
      style={{ opacity: status === 'loading' ? 0.5 : 1 }}
      aria-hidden="true"
    >
      {geometry.gridYs.map((y) => (
        <line
          key={`grid-${y.toFixed(2)}`}
          x1={0}
          y1={y}
          x2={width}
          y2={y}
          stroke="var(--color-hairline)"
          strokeWidth={1}
        />
      ))}

      {geometry.markerX !== null && (
        <line
          x1={geometry.markerX}
          y1={0}
          x2={geometry.markerX}
          y2={height}
          stroke="var(--color-text-faint)"
          strokeWidth={1}
          strokeDasharray="1 3"
          strokeOpacity={0.7}
        />
      )}

      {/* Slowest first, so a fast line crossing a slow one stays visible. */}
      {[...geometry.lines].reverse().map((line) => {
        const index = periods.indexOf(line.period);
        if (!line.d) return null;
        return (
          <path
            key={`ema-${line.period}`}
            d={line.d}
            fill="none"
            stroke={ribbonLineColor(index, periods.length, color)}
            strokeWidth={compact ? 0.75 : 1}
            strokeLinejoin="round"
            strokeLinecap="round"
          />
        );
      })}

      <path
        d={geometry.pricePath}
        fill="none"
        stroke="var(--color-text-strong)"
        strokeWidth={compact ? 1 : 1.25}
        strokeLinejoin="round"
        strokeLinecap="round"
      />
    </svg>
  );
}
