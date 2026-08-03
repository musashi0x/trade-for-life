import { describe, expect, it } from 'vitest';
import { priceLabelOnLeft, ribbonGeometry, type RibbonLayout } from './ribbon';

const layout: RibbonLayout = { width: 100, height: 50, padX: 0, padY: 0, labelH: 0 };

describe('ribbonGeometry', () => {
  it('spreads the periods evenly across the width, fastest first', () => {
    const { points } = ribbonGeometry([1, 2, 3], null, layout);
    expect(points.map((p) => p.x)).toEqual([0, 50, 100]);
  });

  it('puts the highest EMA at the top regardless of trend direction', () => {
    const down = ribbonGeometry([1, 2, 3], null, layout);
    expect(down.points[0]!.y).toBe(50);
    expect(down.points[2]!.y).toBe(0);

    const up = ribbonGeometry([3, 2, 1], null, layout);
    expect(up.points[0]!.y).toBe(0);
    expect(up.points[2]!.y).toBe(50);
  });

  it('marks no segment inverted while the fan runs one way', () => {
    const { points } = ribbonGeometry([5, 4, 3, 2, 1], null, layout);
    expect(points.map((p) => p.inverted)).toEqual([false, false, false, false, false]);
  });

  it('marks only the segment that doubles back on a tangled ribbon', () => {
    // Values fall overall, so the 25→50 rise is the crossing.
    const { points } = ribbonGeometry([5, 2, 3, 1], null, layout);
    expect(points.map((p) => p.inverted)).toEqual([false, false, true, false]);
  });

  it('does not treat a flat pair as a crossing', () => {
    const { points } = ribbonGeometry([5, 4, 4, 1], null, layout);
    expect(points.map((p) => p.inverted)).toEqual([false, false, false, false]);
  });

  it('survives a ribbon whose EMAs are all identical', () => {
    const { points } = ribbonGeometry([2, 2, 2], null, layout);
    expect(points.every((p) => Number.isFinite(p.y))).toBe(true);
    expect(points.some((p) => p.inverted)).toBe(false);
  });

  it('places a close inside the ribbon without clamping it', () => {
    const geometry = ribbonGeometry([1, 3], 2, layout);
    expect(geometry.priceY).toBe(25);
    expect(geometry.priceClamped).toBe(false);
  });

  it('pins a close below the ribbon to the bottom of the plot', () => {
    const geometry = ribbonGeometry([1, 3], 0.5, layout);
    expect(geometry.priceY).toBe(geometry.plotBottom);
    expect(geometry.priceClamped).toBe(true);
    expect(geometry.priceBelow).toBe(true);
  });

  it('pins a close above the ribbon to the top of the plot', () => {
    const geometry = ribbonGeometry([1, 3], 9, layout);
    expect(geometry.priceY).toBe(0);
    expect(geometry.priceClamped).toBe(true);
    expect(geometry.priceBelow).toBe(false);
  });

  it('reports no price when there is no close', () => {
    const geometry = ribbonGeometry([1, 3], null, layout);
    expect(geometry.priceY).toBeNull();
    expect(geometry.priceClamped).toBe(false);
  });

  it('reserves the label row out of the plot height', () => {
    const geometry = ribbonGeometry([1, 3], null, { ...layout, labelH: 10 });
    expect(geometry.plotBottom).toBe(40);
  });
});

describe('priceLabelOnLeft', () => {
  it('labels at the high end when the close sits below the ribbon', () => {
    // Down trend: fast EMA lowest on screen, so the free corner is on the right.
    const down = ribbonGeometry([1, 3], 0, layout);
    expect(priceLabelOnLeft(down.points, down.priceBelow)).toBe(false);

    const up = ribbonGeometry([3, 1], 0, layout);
    expect(priceLabelOnLeft(up.points, up.priceBelow)).toBe(true);
  });

  it('labels at the low end when the close sits above the ribbon', () => {
    const down = ribbonGeometry([1, 3], 9, layout);
    expect(priceLabelOnLeft(down.points, down.priceBelow)).toBe(true);

    const up = ribbonGeometry([3, 1], 9, layout);
    expect(priceLabelOnLeft(up.points, up.priceBelow)).toBe(false);
  });
});
