import { describe, expect, it } from 'vitest';
import type { MarketBookLevel } from '@trade-for-life/contracts';
import { buildBook, compactTotal } from './bookModel';

const bids: MarketBookLevel[] = [
  ['100.00', '1.0'],
  ['99.90', '2.0'],
  ['99.80', '0.5'],
];
const asks: MarketBookLevel[] = [
  ['101.20', '0.1'],
  ['101.30', '0.2'],
  ['101.40', '3'],
];

describe('buildBook', () => {
  it('keeps prices verbatim and accumulates quote totals exactly', () => {
    const book = buildBook({ bids, asks }, 20);
    expect(book.bids.map((r) => [r.price, r.quantity, r.total])).toEqual([
      ['100.00', '1.0', '100'],
      ['99.90', '2.0', '299.8'],
      ['99.80', '0.5', '349.7'],
    ]);
    // 0.1 × 101.2 + 0.2 × 101.3 = 10.12 + 20.26: an exact 30.38, not a float tail.
    const bestTwoAsks = book.asks.slice(-2).map((r) => r.total);
    expect(bestTwoAsks).toEqual(['30.38', '10.12']);
  });

  it('puts the best ask last, next to the spread, and the best bid first', () => {
    const book = buildBook({ bids, asks }, 20);
    expect(book.asks.map((r) => r.price)).toEqual(['101.40', '101.30', '101.20']);
    expect(book.bestAsk).toBe('101.20');
    expect(book.bestBid).toBe('100.00');
    expect(book.spread).toBe('1.2');
  });

  it('scales depth bars against the deeper side so both sides compare', () => {
    const book = buildBook({ bids, asks }, 20);
    // Ask side ends at 334.58 (10.12 + 20.26 + 304.2); bid side at 349.7, the deeper one.
    expect(book.bids.at(-1)!.ratio).toBe(1);
    expect(book.asks[0]!.ratio).toBeCloseTo(334.58 / 349.7, 6);
    for (const r of [...book.bids, ...book.asks]) {
      expect(r.ratio).toBeGreaterThanOrEqual(0);
      expect(r.ratio).toBeLessThanOrEqual(1);
    }
  });

  it('limits rows per side and drops malformed or empty levels', () => {
    const book = buildBook(
      {
        bids: [
          ['100', '0'],
          ['x', '1'],
          ['99', '1'],
          ['98', '1'],
        ],
        asks: [],
      },
      1,
    );
    expect(book.bids.map((r) => r.price)).toEqual(['99']);
    expect(book.asks).toEqual([]);
    expect(book.spread).toBeNull();
  });

  it('is empty without depth', () => {
    expect(buildBook(null, 20)).toEqual({
      asks: [],
      bids: [],
      bestBid: null,
      bestAsk: null,
      spread: null,
    });
  });
});

describe('compactTotal', () => {
  it('prints small totals exactly and abbreviates large ones', () => {
    expect(compactTotal('349.705')).toBe('349.71');
    expect(compactTotal('1234.5')).toBe('1,234.50');
    expect(compactTotal('12345.678')).toBe('12.35K');
    expect(compactTotal('4100000')).toBe('4.10M');
  });
});
