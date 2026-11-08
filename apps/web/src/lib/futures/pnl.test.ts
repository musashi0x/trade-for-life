import { describe, expect, it } from 'vitest';
import type { PaperFuturesEquityPoint, PaperFuturesPosition } from '@trade-for-life/contracts';
import { botUnrealized, cumulativePnl, periodPnl, periodStart } from './pnl';

const pt = (takenAt: string, equity: string, pnl: string): PaperFuturesEquityPoint => ({
  takenAt,
  equity,
  netTransfers: '1000',
  pnl,
});

const NOW = Date.parse('2026-11-08T05:30:00Z');
const TODAY = Date.parse('2026-11-08T00:00:00Z');

describe('futures period PnL', () => {
  it('starts periods at 00:00 UTC, counting today', () => {
    expect(periodStart(NOW, 1)).toBe(TODAY);
    expect(periodStart(NOW, 7)).toBe(Date.parse('2026-11-02T00:00:00Z'));
  });

  it('measures from the last snapshot at or before the start', () => {
    const points = [pt('2026-11-07T23:00:00Z', '1010', '10'), pt('2026-11-08T00:00:00Z', '1020', '20'), pt('2026-11-08T03:00:00Z', '990', '-10')];
    expect(periodPnl(points, TODAY, { totalPnl: '5.5', netTransfers: '1000' })).toEqual({ pnl: '-14.5', fraction: '-0.014216' });
  });

  it('counts from zero when the wallet is younger than the period', () => {
    const points = [pt('2026-11-08T03:00:00Z', '1010', '10')];
    expect(periodPnl(points, TODAY, { totalPnl: '25', netTransfers: '1000' })).toEqual({ pnl: '25', fraction: '0.025' });
    expect(periodPnl([], TODAY, { totalPnl: '0', netTransfers: '0' })).toEqual({ pnl: '0', fraction: null });
  });

  it('rebases the curve on the start and ends at the live total', () => {
    const points = [pt('2026-11-07T23:00:00Z', '1010', '10'), pt('2026-11-08T03:00:00Z', '990', '-10')];
    expect(cumulativePnl(points, TODAY, { totalPnl: '12' }, NOW).map((p) => p.pnl)).toEqual(['0', '-20', '2']);
  });
});

describe('bot unrealized PnL', () => {
  it('sums only positions a bot decision names', () => {
    const pos = (id: string, unrealizedPnl: string | null) => ({ id, unrealizedPnl }) as PaperFuturesPosition;
    const positions = [pos('a', '4.12'), pos('b', '-1.5'), pos('c', null), pos('mine', '100')];
    const decisions = [{ positionId: 'a' }, { positionId: 'b' }, { positionId: 'c' }, { positionId: null }];
    expect(botUnrealized(positions, decisions)).toEqual({ count: 3, pnl: '2.62' });
    expect(botUnrealized([], decisions)).toEqual({ count: 0, pnl: '0' });
  });
});
