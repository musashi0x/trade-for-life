/**
 * Geometry for the historical EMA ribbon chart.
 *
 * Kept out of the component for the same reason as `ribbon.ts`: the parts with actual
 * logic — the warm-up window, the shared price scale, where the alignment marker lands —
 * are worth testing without a renderer.
 *
 * Unlike `ribbonGeometry`, the x axis here is time: one step per closed candle.
 */

import type { Candle } from '@/types';
import { ema } from '@/lib/indicators/ema';

export interface RibbonHistoryLine {
  period: number;
  /** SVG path for the visible window; empty when the period is undefined throughout it. */
  d: string;
}

export interface RibbonHistoryGeometry {
  /** Close price across the window. */
  pricePath: string;
  /** One entry per requested period, same order. */
  lines: RibbonHistoryLine[];
  /** Y of each interior grid rule. */
  gridYs: number[];
  /** X of the candle the ribbon aligned on, or null when it is outside the window. */
  markerX: number | null;
  /** Candles actually drawn, which is fewer than `limit` on a short series. */
  count: number;
}

export interface RibbonHistoryLayout {
  width: number;
  height: number;
  padX: number;
  padY: number;
  /** Candles to draw. EMAs are still seeded from every candle before the window. */
  limit: number;
  /** Interior horizontal rules. */
  gridLines?: number;
  /** Candles since the ribbon aligned, used for the marker rule. */
  candlesSinceAlignment?: number | null;
}

/**
 * Lays out closes and their EMAs over the last `limit` candles.
 *
 * The EMAs are computed on the whole series and only then sliced, so the visible lines
 * carry the same warm-up as the classifier's — cutting first and averaging after would
 * draw a ribbon that disagrees with the state named beside it.
 *
 * Periods are computed independently rather than through `emaRibbon`, because this is a
 * picture and not a classification: a 200 that has no history yet should drop its own
 * line, not blank the four that do.
 */
export function ribbonHistoryGeometry(
  candles: readonly Candle[],
  periods: readonly number[],
  layout: RibbonHistoryLayout,
): RibbonHistoryGeometry | null {
  const { width, height, padX, padY, limit } = layout;

  const closes = candles.map((c) => c.close).filter((v) => Number.isFinite(v));
  if (closes.length < 2 || limit < 2) return null;

  const start = Math.max(0, closes.length - limit);
  const visible = closes.slice(start);
  const count = visible.length;
  if (count < 2) return null;

  const series = periods.map((period) => {
    const result = ema(closes, period);
    return result.insufficientData ? [] : result.values.slice(start);
  });

  // One scale for price and every EMA: the whole point of the chart is where the close
  // sits relative to the ribbon, which a per-line scale would erase.
  let min = Infinity;
  let max = -Infinity;
  const observe = (v: number) => {
    if (v < min) min = v;
    if (v > max) max = v;
  };
  visible.forEach(observe);
  for (const line of series) {
    for (const v of line) if (v !== undefined) observe(v);
  }
  if (!Number.isFinite(min) || !Number.isFinite(max)) return null;

  const span = max - min || Math.abs(max) * 0.001 || 1;
  const usableH = Math.max(1, height - padY * 2);
  const usableW = Math.max(1, width - padX * 2);

  const yAt = (v: number) => padY + usableH * (1 - (v - min) / span);
  const xAt = (i: number) => padX + (i / (count - 1)) * usableW;

  const pathOf = (values: readonly (number | undefined)[]): string => {
    let d = '';
    let pen = false;
    values.forEach((v, i) => {
      if (v === undefined) {
        // A gap re-lifts the pen: the segment across it would be a line the EMA never had.
        pen = false;
        return;
      }
      d += `${pen ? 'L' : 'M'}${xAt(i).toFixed(2)},${yAt(v).toFixed(2)} `;
      pen = true;
    });
    return d.trim();
  };

  const gridLines = layout.gridLines ?? 3;
  const gridYs: number[] = [];
  for (let i = 1; i <= gridLines; i++) {
    gridYs.push(padY + (usableH * i) / (gridLines + 1));
  }

  const since = layout.candlesSinceAlignment;
  const markerIndex =
    since === null || since === undefined || !Number.isFinite(since)
      ? -1
      : count - 1 - Math.max(0, Math.trunc(since));

  return {
    pricePath: pathOf(visible),
    lines: periods.map((period, i) => ({ period, d: pathOf(series[i] ?? []) })),
    gridYs,
    markerX: markerIndex >= 0 && markerIndex < count ? xAt(markerIndex) : null,
    count,
  };
}

/**
 * Colour ramp across the ribbon.
 *
 * The fast lines keep the direction colour and the slow ones fade towards neutral, so
 * speed reads as saturation: the anchor EMAs stay legible without competing with the
 * lines that actually move.
 */
export function ribbonLineColor(index: number, total: number, direction: string): string {
  if (total <= 1) return direction;
  const t = index / (total - 1);
  const mix = Math.round(100 - t * 80);
  return `color-mix(in oklab, ${direction} ${mix}%, var(--color-text-faint))`;
}
