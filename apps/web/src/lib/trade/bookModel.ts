import type { MarketBookLevel } from '@trade-for-life/contracts';
import { formatQuote } from '@/lib/paper/decimal';
import { ZERO, add, cmp, isPositive, mul, parseFixed, sub, toNumber, toPlain, type Fixed } from './fixed';

/**
 * Order-book levels → display rows.
 *
 * Each row carries its level's price and amount verbatim (the exact strings Binance printed,
 * so a clicked price is a real tick), the cumulative quote value from the best price out to
 * that level, and a depth-bar ratio. Totals are exact decimal sums: a float sum would print
 * `0.30000000000000004` in a column people read digit by digit. The ratio is a float because it
 * only sizes a bar.
 */

export interface BookRow {
  price: string;
  quantity: string;
  /** Σ price × quantity from the best level to this one, in the quote asset (USDT). */
  total: string;
  /** `total` over the larger side's deepest `total`, 0–1. Both sides share one scale. */
  ratio: number;
}

export interface BookModel {
  /** Asks in display order: highest of the shown levels first, best (lowest) ask last. */
  asks: BookRow[];
  /** Bids in display order: best (highest) bid first. */
  bids: BookRow[];
  bestBid: string | null;
  bestAsk: string | null;
  /** `bestAsk − bestBid`; null when either side is empty. */
  spread: string | null;
}

interface Level {
  price: string;
  quantity: string;
  p: Fixed;
  q: Fixed;
}

/** Valid, non-empty levels in the order given. Malformed levels are dropped, not guessed at. */
function levels(raw: readonly MarketBookLevel[], limit: number): Level[] {
  const out: Level[] = [];
  for (const [price, quantity] of raw) {
    if (out.length >= limit) break;
    const p = parseFixed(price);
    const q = parseFixed(quantity);
    if (!p || !q || !isPositive(p) || !isPositive(q)) continue;
    out.push({ price, quantity, p, q });
  }
  return out;
}

function cumulate(side: readonly Level[]): { rows: Omit<BookRow, 'ratio'>[]; totals: Fixed[] } {
  let running = ZERO;
  const rows: Omit<BookRow, 'ratio'>[] = [];
  const totals: Fixed[] = [];
  for (const l of side) {
    running = add(running, mul(l.p, l.q));
    totals.push(running);
    rows.push({ price: l.price, quantity: l.quantity, total: toPlain(running) });
  }
  return { rows, totals };
}

/**
 * Builds the book from a depth snapshot (bids best-first, asks best-first, as the stream sends
 * them), keeping at most `rows` levels per side.
 */
export function buildBook(
  depth: { bids: readonly MarketBookLevel[]; asks: readonly MarketBookLevel[] } | null,
  rows: number,
): BookModel {
  if (!depth) return { asks: [], bids: [], bestBid: null, bestAsk: null, spread: null };

  const bidLevels = levels(depth.bids, rows);
  const askLevels = levels(depth.asks, rows);
  const bids = cumulate(bidLevels);
  const asks = cumulate(askLevels);

  const deepest = [bids.totals.at(-1), asks.totals.at(-1)].reduce<Fixed>(
    (m, t) => (t && cmp(t, m) > 0 ? t : m),
    ZERO,
  );
  const scale = isPositive(deepest) ? toNumber(deepest) : 0;
  const ratio = (t: Fixed) => (scale > 0 ? Math.min(1, toNumber(t) / scale) : 0);

  const bidRows = bids.rows.map((r, i) => ({ ...r, ratio: ratio(bids.totals[i]!) }));
  const askRows = asks.rows.map((r, i) => ({ ...r, ratio: ratio(asks.totals[i]!) })).reverse();

  const bestBid = bidLevels[0] ?? null;
  const bestAsk = askLevels[0] ?? null;
  return {
    asks: askRows,
    bids: bidRows,
    bestBid: bestBid?.price ?? null,
    bestAsk: bestAsk?.price ?? null,
    spread: bestBid && bestAsk ? toPlain(sub(bestAsk.p, bestBid.p)) : null,
  };
}

/**
 * Compact quote-volume text for the book's Total column: `12.35K`, `4.10M`, `987.65`. Below
 * 10,000 the exact sum is printed (rounded half away from zero); above it, a float abbreviation
 * whose last digit cannot matter.
 */
export function compactTotal(value: string): string {
  const x = parseFixed(value);
  if (!x) return value;
  const n = toNumber(x);
  if (n >= 1e9) return `${(n / 1e9).toFixed(2)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(2)}M`;
  if (n >= 1e4) return `${(n / 1e3).toFixed(2)}K`;
  return formatQuote(toPlain(x));
}
