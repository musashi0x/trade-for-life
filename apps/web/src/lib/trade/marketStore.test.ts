import { describe, expect, it, vi } from 'vitest';
import type { MarketStreamEvent, MarketTrade } from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import {
  createMarketStore,
  initialSnapshot,
  liveState,
  mergeTrades,
  offReason,
  reduceConnection,
  reduceEvent,
} from './marketStore';

const trade = (id: number, buyerMaker = false): MarketTrade => ({
  id,
  price: `${100 + id}`,
  quantity: '1',
  time: 1_000 + id,
  buyerMaker,
});

const depth = (lastUpdateId: number): MarketStreamEvent => ({
  type: 'depth',
  data: { symbol: 'BTCUSDT', lastUpdateId, bids: [['100', '1']], asks: [['101', '1']], time: 0 },
});

describe('mergeTrades', () => {
  it('replaces the tape with a snapshot batch', () => {
    const merged = mergeTrades([trade(1), trade(2)], {
      symbol: 'BTCUSDT',
      snapshot: true,
      trades: [trade(9), trade(8)],
    });
    expect(merged.map((t) => t.id)).toEqual([9, 8]);
  });

  it('adds a live batch, dedupes the overlap by id, and keeps newest first', () => {
    const merged = mergeTrades([trade(10), trade(9), trade(8)], {
      symbol: 'BTCUSDT',
      snapshot: false,
      trades: [trade(12), trade(11), trade(10)],
    });
    expect(merged.map((t) => t.id)).toEqual([12, 11, 10, 9, 8]);
  });

  it('caps the tape', () => {
    const many = Array.from({ length: 80 }, (_, i) => trade(i));
    expect(mergeTrades([], { symbol: 'BTCUSDT', snapshot: false, trades: many }, 60)).toHaveLength(60);
  });
});

describe('reduceEvent', () => {
  it('ignores events for another symbol', () => {
    const s = initialSnapshot('BTCUSDT');
    const ev: MarketStreamEvent = { ...depth(1), data: { ...depth(1).data, symbol: 'ETHUSDT' } } as MarketStreamEvent;
    expect(reduceEvent(s, ev)).toBe(s);
  });

  it('keeps the newer book when an older depth frame arrives late', () => {
    const s1 = reduceEvent(initialSnapshot('BTCUSDT'), depth(10));
    expect(reduceEvent(s1, depth(9))).toBe(s1);
    expect(reduceEvent(s1, depth(11)).depth!.lastUpdateId).toBe(11);
  });

  it('replaces only the slice that changed, so other selectors keep their reference', () => {
    const s1 = reduceEvent(initialSnapshot('BTCUSDT'), depth(1));
    const s2 = reduceEvent(s1, {
      type: 'trades',
      data: { symbol: 'BTCUSDT', snapshot: true, trades: [trade(1)] },
    });
    expect(s2.depth).toBe(s1.depth);
    expect(s2.trades).not.toBe(s1.trades);
  });
});

describe('liveState', () => {
  const base = initialSnapshot('BTCUSDT');

  it('is connecting before the first event and live once data flows', () => {
    const open = reduceConnection(base, { phase: 'open', attempt: 0 });
    expect(liveState(base)).toBe('connecting');
    expect(liveState(open)).toBe('connecting');
    expect(liveState(reduceEvent(open, depth(1)))).toBe('live');
  });

  it('is stale when the server says so', () => {
    const open = reduceEvent(reduceConnection(base, { phase: 'open', attempt: 0 }), depth(1));
    const stale = reduceEvent(open, {
      type: 'status',
      data: { symbol: 'BTCUSDT', state: 'stale', lastUpdate: 5 },
    });
    expect(liveState(stale)).toBe('stale');
  });

  it('is reconnecting while retrying, and forgets the old status', () => {
    const stale = reduceEvent(reduceConnection(base, { phase: 'open', attempt: 0 }), {
      type: 'status',
      data: { symbol: 'BTCUSDT', state: 'stale', lastUpdate: 5 },
    });
    const retrying = reduceConnection(stale, { phase: 'retrying', attempt: 1, retryInMs: 1000 });
    expect(liveState(retrying)).toBe('reconnecting');
    expect(retrying.status).toBeNull();
    expect(liveState(reduceConnection(base, { phase: 'connecting', attempt: 2 }))).toBe('reconnecting');
  });

  it('is off when the route is absent (404) or the pair is refused (400)', () => {
    const disabled = { phase: 'closed' as const, attempt: 0, error: new ApiError('nf', 404, 'not_found') };
    const refused = { phase: 'closed' as const, attempt: 0, error: new ApiError('bad', 400, 'bad') };
    expect(liveState(reduceConnection(base, disabled))).toBe('off');
    expect(offReason(disabled)).toBe('disabled');
    expect(offReason(refused)).toBe('unavailable');
    expect(offReason({ phase: 'open', attempt: 0 })).toBeNull();
  });
});

describe('createMarketStore', () => {
  it('notifies subscribers only when the snapshot changes', () => {
    const store = createMarketStore('BTCUSDT');
    const listener = vi.fn();
    const unsubscribe = store.subscribe(listener);
    store.dispatch(depth(5));
    store.dispatch(depth(4)); // older: no change
    expect(listener).toHaveBeenCalledTimes(1);
    unsubscribe();
    store.dispatch(depth(6));
    expect(listener).toHaveBeenCalledTimes(1);
    expect(store.getSnapshot().depth!.lastUpdateId).toBe(6);
  });
});
