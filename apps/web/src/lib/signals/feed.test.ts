import { describe, it, expect } from 'vitest';
import type { MarketSignal } from '@trade-for-life/contracts';
import {
  appendOlder,
  buildSignalsQuery,
  emaSpreadPercent,
  formatSpread,
  mergeNewest,
  signalKindLabel,
  splitUsdtSymbol,
  summarizeSignal,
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
    details: {},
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

function ofKind(
  kind: string,
  details: Record<string, unknown>,
  overrides: Partial<MarketSignal> = {},
): MarketSignal {
  return {
    ...signal(`ev-${kind}`),
    kind: kind as MarketSignal['kind'],
    emaFast: null,
    emaSlow: null,
    crossOpenTime: null,
    details,
    ...overrides,
  };
}

describe('summarizeSignal', () => {
  it('shows the EMA spread for a crossover', () => {
    expect(summarizeSignal(signal('a'))).toBe('EMA spread +1.00%');
  });

  it('shows the volume multiple for a volume spike', () => {
    const spike = ofKind('RVOL_SPIKE', { rvol: 4.2, avgVolume: 1000, volume: 4200 });
    expect(summarizeSignal(spike)).toBe('4.2× average volume');
  });

  it('shows the broken level and that volume confirmed a Donchian breakout', () => {
    const breakout = ofKind('DONCHIAN_BREAKOUT', {
      level: '100',
      period: 20,
      rvol: 2,
      volumeConfirmed: true,
    });
    const summary = summarizeSignal(breakout);
    expect(summary).toContain('Broke 20-bar high');
    expect(summary).toContain('100');
    expect(summary).toContain('volume confirmed');
    expect(summary).not.toContain('no volume');
  });

  it('shows the broken low and that volume did not confirm', () => {
    const breakout = ofKind(
      'DONCHIAN_BREAKOUT',
      { level: '90', period: 20, rvol: 0.8, volumeConfirmed: false },
      { direction: 'DOWN' },
    );
    const summary = summarizeSignal(breakout);
    expect(summary).toContain('Broke 20-bar low');
    expect(summary).toContain('90');
    expect(summary).toContain('no volume confirmation');
  });

  it('shows the band-width percentile for a squeeze breakout', () => {
    const squeeze = ofKind('SQUEEZE_BREAKOUT', {
      bandwidth: 0.02,
      bandwidthPercentile: 0.08,
      upperBand: '101.8',
      rvol: 2,
    });
    expect(summarizeSignal(squeeze)).toBe('Band width in lowest 8% of 120 bars');
  });

  it('never reports a squeeze as the lowest 0%', () => {
    const squeeze = ofKind('SQUEEZE_BREAKOUT', { bandwidthPercentile: 1 / 120 });
    expect(summarizeSignal(squeeze)).toBe('Band width in lowest 1% of 120 bars');
  });

  it('has no summary for a kind the page does not know, and does not throw', () => {
    expect(summarizeSignal(ofKind('MOON_SHOT', { rvol: 9 }))).toBeNull();
  });

  it('has no summary when a known kind arrives without its details', () => {
    expect(summarizeSignal(ofKind('RVOL_SPIKE', {}))).toBeNull();
    expect(summarizeSignal(ofKind('DONCHIAN_BREAKOUT', { level: 5 }))).toBeNull();
    expect(summarizeSignal(ofKind('SQUEEZE_BREAKOUT', { bandwidthPercentile: 'low' }))).toBeNull();
    expect(summarizeSignal(ofKind('CROSSOVER_CONFIRMED', {}))).toBeNull();
    const noDetails = {
      ...ofKind('RVOL_SPIKE', {}),
      details: undefined,
    } as unknown as MarketSignal;
    expect(summarizeSignal(noDetails)).toBeNull();
  });
});

describe('signalKindLabel', () => {
  it('names each known kind', () => {
    expect(signalKindLabel('CROSSOVER_CONFIRMED')).toBe('EMA crossover');
    expect(signalKindLabel('RVOL_SPIKE')).toBe('Volume spike');
    expect(signalKindLabel('DONCHIAN_BREAKOUT')).toBe('Range breakout');
    expect(signalKindLabel('SQUEEZE_BREAKOUT')).toBe('Squeeze breakout');
  });

  it('lists an unknown kind by its own name', () => {
    expect(signalKindLabel('MOON_SHOT')).toBe('MOON_SHOT');
  });
});

describe('buildSignalsQuery', () => {
  const any = { kind: '', timeframe: '', direction: '', symbols: [] } as const;

  it('leaves every "any" unset', () => {
    expect(buildSignalsQuery(any)).toEqual({
      kind: undefined,
      timeframe: undefined,
      direction: undefined,
      symbols: undefined,
      limit: undefined,
    });
  });

  it('requests the picked kind alongside the other filters', () => {
    const query = buildSignalsQuery({
      kind: 'RVOL_SPIKE',
      timeframe: '1h',
      direction: 'UP',
      symbols: ['BTCUSDT'],
      limit: 50,
    });
    expect(query).toEqual({
      kind: 'RVOL_SPIKE',
      timeframe: '1h',
      direction: 'UP',
      symbols: ['BTCUSDT'],
      limit: 50,
    });
  });
});
