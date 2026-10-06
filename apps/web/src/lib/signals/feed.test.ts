import { describe, it, expect } from 'vitest';
import type { MarketSignal } from '@trade-for-life/contracts';
import {
  appendOlder,
  emaSpreadPercent,
  formatSpread,
  mergeNewest,
  splitUsdtSymbol,
  timeAgo,
} from './feed';

function signal(eventId: string, symbol = 'BTCUSDT'): MarketSignal {
  return {
    eventId,
    kind: 'CROSSOVER_CONFIRMED',
    symbol,
    timeframe: '4h',
    direction: 'UP',
    price: '100',
    emaFast: '101',
    emaSlow: '100',
    candleOpenTime: '2026-08-20T08:00:00Z',
    crossOpenTime: '2026-08-20T04:00:00Z',
    detectedAt: '2026-08-20T12:00:01Z',
    catchUp: false,
  };
}

const ids = (rows: MarketSignal[]) => rows.map((r) => r.eventId);

describe('mergeNewest', () => {
  it('puts unseen rows on top in server order and reports them', () => {
    const shown = [signal('b'), signal('a')];
    const { merged, added } = mergeNewest(shown, [signal('d'), signal('c'), signal('b')]);
    expect(ids(merged)).toEqual(['d', 'c', 'b', 'a']);
    expect(added).toEqual(['d', 'c']);
  });

  it('changes nothing when the poll holds only known rows', () => {
    const shown = [signal('b'), signal('a')];
    const { merged, added } = mergeNewest(shown, [signal('b')]);
    expect(ids(merged)).toEqual(['b', 'a']);
    expect(added).toEqual([]);
  });

  it('keeps older rows that fell off the polled page', () => {
    const shown = Array.from({ length: 3 }, (_, i) => signal(`old${i}`));
    const { merged } = mergeNewest(shown, [signal('new')]);
    expect(merged).toHaveLength(4);
  });
});

describe('appendOlder', () => {
  it('appends below and drops rows already shown', () => {
    const merged = appendOlder([signal('c'), signal('b')], [signal('b'), signal('a')]);
    expect(ids(merged)).toEqual(['c', 'b', 'a']);
  });
});

describe('emaSpreadPercent', () => {
  it('is the fast-minus-slow gap as a percentage of slow', () => {
    expect(emaSpreadPercent('101', '100')).toBeCloseTo(1);
    expect(emaSpreadPercent('99.5', '100')).toBeCloseTo(-0.5);
  });

  it('is null for a zero or unparsable slow EMA', () => {
    expect(emaSpreadPercent('1', '0')).toBeNull();
    expect(emaSpreadPercent('x', '100')).toBeNull();
  });
});

describe('formatSpread', () => {
  it('signs positive values and keeps two decimals', () => {
    expect(formatSpread(0.1234)).toBe('+0.12%');
    expect(formatSpread(-0.5)).toBe('-0.50%');
    expect(formatSpread(null)).toBe('—');
  });
});

describe('timeAgo', () => {
  const now = Date.parse('2026-08-20T12:00:00Z');
  it.each([
    ['2026-08-20T11:59:30Z', 'just now'],
    ['2026-08-20T11:48:00Z', '12m ago'],
    ['2026-08-20T07:00:00Z', '5h ago'],
    ['2026-08-17T12:00:00Z', '3d ago'],
    ['2026-08-20T12:05:00Z', 'just now'],
    ['not a date', '—'],
  ])('%s reads as %s', (iso, want) => {
    expect(timeAgo(iso, now)).toBe(want);
  });
});

describe('splitUsdtSymbol', () => {
  it('splits a USDT pair', () => {
    expect(splitUsdtSymbol('SOLUSDT')).toEqual({ baseAsset: 'SOL', quoteAsset: 'USDT' });
  });
});
