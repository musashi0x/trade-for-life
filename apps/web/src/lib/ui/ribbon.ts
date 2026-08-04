/**
 * Geometry for the EMA ribbon snapshot.
 *
 * Kept out of the component so the part with actual logic — where the fan doubles back on
 * itself, and where a close outside the ribbon lands — is testable without a renderer.
 */

export interface RibbonPoint {
  x: number;
  y: number;
  value: number;
  /** True when the segment arriving at this point reverses the fan's direction. */
  inverted: boolean;
}

export interface RibbonGeometry {
  points: RibbonPoint[];
  /** Y of the last close, clamped into the plot area, or null when there is no close. */
  priceY: number | null;
  /** True when the close sits outside the ribbon and its rule had to be pinned. */
  priceClamped: boolean;
  /** True when the close is at or below the ribbon on screen. */
  priceBelow: boolean;
  /** Bottom of the plot area, where the shaded body closes. */
  plotBottom: number;
}

export interface RibbonLayout {
  width: number;
  height: number;
  padX: number;
  padY: number;
  /** Reserved under the plot for period labels. */
  labelH: number;
}

/**
 * Lays out EMA levels across the period axis: fastest left, slowest right.
 *
 * The scale covers the EMAs alone. Including the close would let a price far outside the
 * ribbon compress the fan into a flat line, which is the shape the chart exists to tell
 * apart from a tangled one.
 */
export function ribbonGeometry(
  levels: readonly number[],
  lastClose: number | null,
  layout: RibbonLayout,
): RibbonGeometry {
  const { width, height, padX, padY, labelH } = layout;
  const usableH = Math.max(1, height - padY * 2 - labelH);
  const plotBottom = padY + usableH;

  const min = Math.min(...levels);
  const max = Math.max(...levels);
  const span = max - min || 1;

  const yAt = (v: number) => padY + usableH * (1 - (v - min) / span);
  const xAt = (i: number) => padX + (i / Math.max(1, levels.length - 1)) * (width - padX * 2);

  // Which way the ribbon should run across the period axis. In an up trend the fast EMA
  // sits above the slow one, so values fall as the period grows; a down trend is the
  // mirror. Segments that break it are the crossings that make a ribbon tangled.
  const dominant = Math.sign(levels[levels.length - 1]! - levels[0]!);

  const points = levels.map((value, i) => {
    const previous = i === 0 ? null : levels[i - 1]!;
    const direction = previous === null ? 0 : Math.sign(value - previous);
    return {
      x: xAt(i),
      y: yAt(value),
      value,
      inverted: direction !== 0 && direction !== dominant,
    };
  });

  const rawPriceY = lastClose === null ? null : yAt(lastClose);
  const priceY =
    rawPriceY === null ? null : Math.min(plotBottom, Math.max(padY, rawPriceY));

  return {
    points,
    priceY,
    priceClamped: rawPriceY !== null && rawPriceY !== priceY,
    priceBelow: rawPriceY !== null && rawPriceY >= priceY!,
    plotBottom,
  };
}

/**
 * Which end of the fan the close label should sit at.
 *
 * The label goes to whichever end is furthest from the rule vertically, so it does not
 * land on top of the line it annotates.
 */
export function priceLabelOnLeft(points: readonly RibbonPoint[], priceBelow: boolean): boolean {
  const firstY = points[0]!.y;
  const lastY = points[points.length - 1]!.y;
  return priceBelow ? firstY < lastY : firstY > lastY;
}
