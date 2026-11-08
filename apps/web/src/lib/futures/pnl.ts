import type { DecimalString, PaperFuturesEquityPoint, PaperFuturesPosition } from '@trade-for-life/contracts';
import { add, divFloor, isPositive, parseFixed, sub, toPlain, ZERO } from '@/lib/trade/fixed';

const DAY_MS = 86_400_000;

/** Binance's PnL analysis counts calendar days from 00:00 UTC; `days` includes today. */
export function periodStart(nowMs: number, days: number): number {
  return Math.floor(nowMs / DAY_MS) * DAY_MS - (days - 1) * DAY_MS;
}

/** The last snapshot at or before `startMs` (points are oldest first). */
function baseAt(points: readonly PaperFuturesEquityPoint[], startMs: number): PaperFuturesEquityPoint | undefined {
  for (let i = points.length - 1; i >= 0; i--) if (Date.parse(points[i]!.takenAt) <= startMs) return points[i];
  return undefined;
}

export interface PeriodPnl {
  pnl: DecimalString;
  /** `pnl` over the equity the period started with, as a fraction; null when that was zero. */
  fraction: DecimalString | null;
}

/**
 * PnL since `startMs`: the live total PnL minus the total at the last hourly snapshot at or
 * before the start. With no snapshot that old the wallet was opened (or reset) inside the
 * period, where total PnL starts at zero, and the base equity is what was transferred in.
 */
export function periodPnl(
  points: readonly PaperFuturesEquityPoint[],
  startMs: number,
  current: { totalPnl: DecimalString; netTransfers: DecimalString },
): PeriodPnl {
  const base = baseAt(points, startMs);
  const pnl = sub(parseFixed(current.totalPnl) ?? ZERO, parseFixed(base?.pnl) ?? ZERO);
  const baseEquity = parseFixed(base ? base.equity : current.netTransfers) ?? ZERO;
  return {
    pnl: toPlain(pnl),
    fraction: isPositive(baseEquity) ? toPlain(divFloor(pnl, baseEquity, 6)) : null,
  };
}

/**
 * The cumulative PnL curve from `startMs` to now, starting at zero: the snapshots inside the
 * period rebased on the start, plus the live total as the last point.
 */
export function cumulativePnl(
  points: readonly PaperFuturesEquityPoint[],
  startMs: number,
  current: { totalPnl: DecimalString },
  nowMs: number,
): { takenAt: string; pnl: DecimalString }[] {
  const base = parseFixed(baseAt(points, startMs)?.pnl) ?? ZERO;
  const rebase = (pnl: DecimalString) => toPlain(sub(parseFixed(pnl) ?? ZERO, base));
  return [
    { takenAt: new Date(startMs).toISOString(), pnl: '0' },
    ...points.filter((p) => Date.parse(p.takenAt) > startMs).map((p) => ({ takenAt: p.takenAt, pnl: rebase(p.pnl) })),
    { takenAt: new Date(nowMs).toISOString(), pnl: rebase(current.totalPnl) },
  ];
}

/**
 * The marked unrealized PnL of the open positions the bot owns: those a decision names. Open
 * bot positions are always among the newest decisions, which the Bot tab loads.
 */
export function botUnrealized(
  positions: readonly PaperFuturesPosition[],
  decisions: readonly { positionId: string | null }[],
): { count: number; pnl: DecimalString } {
  const owned = new Set(decisions.map((d) => d.positionId));
  const mine = positions.filter((p) => owned.has(p.id));
  return { count: mine.length, pnl: toPlain(mine.reduce((sum, p) => add(sum, parseFixed(p.unrealizedPnl) ?? ZERO), ZERO)) };
}
