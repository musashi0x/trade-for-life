import { describe, expect, it } from 'vitest';
import type { MarketSignal, SignalBotDecision } from '@trade-for-life/contracts';
import { decisionsCarryEventId, traceSignals, type TraceContext, type TraceRow } from './trace';

const NOW = Date.parse('2026-11-19T12:00:00Z');

function signal(eventId: string, symbol: string, detectedAt: string): MarketSignal {
  return {
    eventId,
    kind: 'CROSSOVER_CONFIRMED',
    symbol,
    timeframe: '4h',
    direction: 'UP',
    price: '1',
    emaFast: '1',
    emaSlow: '1',
    candleOpenTime: detectedAt,
    crossOpenTime: detectedAt,
    detectedAt,
    details: {},
  } as MarketSignal;
}

function decision(eventId: string, createdAt: string): SignalBotDecision {
  return {
    id: `d-${eventId}`,
    eventId,
    symbol: 'BTCUSDT',
    timeframe: '4h',
    direction: 'UP',
    status: 'SKIPPED',
    reason: 'MAX_POSITIONS',
    message: null,
    positionId: null,
    entryPrice: null,
    stopPrice: null,
    takeProfitPrice: null,
    createdAt,
  };
}

const ctx = (over: Partial<TraceContext> = {}): TraceContext => ({
  scope: 'WATCHLIST',
  watchlist: new Set(['BTCUSDT', 'ETHUSDT']),
  now: NOW,
  hasMoreDecisions: false,
  ...over,
});

function label(row: TraceRow | undefined) {
  if (!row) throw new Error('no row');
  return 'label' in row ? row.label : row.decision.status;
}

describe('traceSignals', () => {
  const decisions = [decision('e-btc', '2026-11-19T08:00:05Z')];

  it('matches a signal to its decision by event id', () => {
    const [row] = traceSignals(
      [signal('e-btc', 'BTCUSDT', '2026-11-19T08:00:01Z')],
      decisions,
      ctx(),
    );
    expect(row && 'decision' in row && row.decision.reason).toBe('MAX_POSITIONS');
  });

  it('labels a signal from the last minute as pending', () => {
    const rows = traceSignals(
      [signal('e-new', 'DOGEUSDT', '2026-11-19T11:59:30Z')],
      decisions,
      ctx(),
    );
    expect(label(rows[0])).toBe('PENDING');
  });

  it('labels an off-watchlist symbol when the scope is the watchlist', () => {
    const rows = traceSignals(
      [signal('e-doge', 'DOGEUSDT', '2026-11-19T09:00:00Z')],
      decisions,
      ctx(),
    );
    expect(label(rows[0])).toBe('NOT_ON_WATCHLIST');
  });

  it('does not blame the watchlist when the bot follows every symbol', () => {
    const rows = traceSignals(
      [signal('e-doge', 'DOGEUSDT', '2026-11-19T09:00:00Z')],
      decisions,
      ctx({ scope: 'ALL' }),
    );
    expect(label(rows[0])).toBe('NOT_APPLIED');
  });

  it('prefers "older than loaded" over a watchlist guess while pages remain', () => {
    const rows = traceSignals(
      [signal('e-old', 'DOGEUSDT', '2026-11-18T04:00:00Z')],
      decisions,
      ctx({ hasMoreDecisions: true }),
    );
    expect(label(rows[0])).toBe('OLDER_THAN_LOADED');
  });

  it('says "not applied" for an old signal once every decision is loaded', () => {
    const rows = traceSignals(
      [signal('e-old', 'ETHUSDT', '2026-11-18T04:00:00Z')],
      decisions,
      ctx(),
    );
    expect(label(rows[0])).toBe('NOT_APPLIED');
  });

  it('treats an empty decision list with pages left as older than loaded', () => {
    const rows = traceSignals(
      [signal('e-x', 'ETHUSDT', '2026-11-19T09:00:00Z')],
      [],
      ctx({ hasMoreDecisions: true }),
    );
    expect(label(rows[0])).toBe('OLDER_THAN_LOADED');
  });
});

describe('decisionsCarryEventId', () => {
  it('is false for decisions from an API without the field', () => {
    const old = { ...decision('e', '2026-11-19T08:00:00Z') } as Partial<SignalBotDecision>;
    delete old.eventId;
    expect(decisionsCarryEventId([old as SignalBotDecision])).toBe(false);
    expect(decisionsCarryEventId([decision('e', '2026-11-19T08:00:00Z')])).toBe(true);
  });
});
