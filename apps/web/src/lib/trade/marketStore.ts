import type {
  MarketDepth,
  MarketKlineFrame,
  MarketStreamEvent,
  MarketStreamStatus,
  MarketTicker24h,
  MarketTrade,
  MarketTrades,
} from '@trade-for-life/contracts';
import { ApiError } from '@/lib/api/marketData';
import type { MarketStreamConnectionState } from './marketStream';

/**
 * The live market state for one symbol, fed by `openMarketStream`.
 *
 * A small external store rather than React state: depth arrives up to five times a second and
 * trades four, and holding that in the page's state would re-render the order forms and the
 * account tables on every tick. Each panel subscribes to the one slice it draws (see
 * `useMarketSlice`), and every update replaces only the slice that changed, so an unrelated
 * panel's selector keeps returning the same reference and React skips it.
 *
 * Pure module: no React, no DOM.
 */

/** How many trades the tape keeps; the stream sends at most 50 per batch. */
export const TRADES_KEPT = 60;

export interface MarketSnapshot {
  symbol: string;
  ticker: MarketTicker24h | null;
  depth: MarketDepth | null;
  /** Newest first, unique by id. */
  trades: readonly MarketTrade[];
  /** The latest frame of whichever interval the stream was opened with. */
  kline: MarketKlineFrame | null;
  status: MarketStreamStatus | null;
  connection: MarketStreamConnectionState;
  /** Whether any data event has arrived on the current connection. */
  receiving: boolean;
}

/** What the panels show about the feed. */
export type LiveState = 'connecting' | 'live' | 'stale' | 'reconnecting' | 'off';

/** Why the feed is off: switched off on the server (404), or not offered for this pair. */
export type OffReason = 'disabled' | 'unavailable';

export function initialSnapshot(symbol: string): MarketSnapshot {
  return {
    symbol,
    ticker: null,
    depth: null,
    trades: [],
    kline: null,
    status: null,
    connection: { phase: 'connecting', attempt: 0 },
    receiving: false,
  };
}

/**
 * Merges a trades batch into the tape. A snapshot batch replaces it; a live batch is added.
 * Batches overlap where the snapshot meets the live stream, so the result is deduplicated on
 * the aggregate-trade id and ordered newest (highest id) first.
 */
export function mergeTrades(
  current: readonly MarketTrade[],
  batch: MarketTrades,
  keep = TRADES_KEPT,
): MarketTrade[] {
  const byId = new Map<number, MarketTrade>();
  for (const t of batch.snapshot ? [] : current) byId.set(t.id, t);
  for (const t of batch.trades) byId.set(t.id, t);
  return [...byId.values()].sort((a, b) => b.id - a.id).slice(0, keep);
}

/** Applies one stream event; returns the same object when the event changes nothing. */
export function reduceEvent(state: MarketSnapshot, event: MarketStreamEvent): MarketSnapshot {
  if (event.data.symbol !== state.symbol) return state;
  switch (event.type) {
    case 'ticker':
      return { ...state, ticker: event.data, receiving: true };
    case 'depth':
      // Older than what is shown: a late frame from before a reconnect. Keep the newer book.
      if (state.depth && event.data.lastUpdateId < state.depth.lastUpdateId) return state;
      return { ...state, depth: event.data, receiving: true };
    case 'trades':
      return { ...state, trades: mergeTrades(state.trades, event.data), receiving: true };
    case 'kline':
      return { ...state, kline: event.data, receiving: true };
    case 'status':
      return { ...state, status: event.data };
    default:
      return state;
  }
}

/** Records a connection change. A new attempt forgets the old status until the server resends it. */
export function reduceConnection(
  state: MarketSnapshot,
  connection: MarketStreamConnectionState,
): MarketSnapshot {
  if (connection.phase === 'connecting' || connection.phase === 'retrying') {
    return { ...state, connection, status: null, receiving: false };
  }
  return { ...state, connection };
}

/** Why a closed stream is off, or null when it is not off. */
export function offReason(connection: MarketStreamConnectionState): OffReason | null {
  if (connection.phase !== 'closed' || !(connection.error instanceof ApiError)) return null;
  return connection.error.status === 404 ? 'disabled' : 'unavailable';
}

export function liveState(state: MarketSnapshot): LiveState {
  const { connection } = state;
  if (offReason(connection)) return 'off';
  if (connection.phase === 'retrying') return 'reconnecting';
  if (connection.phase === 'connecting') return connection.attempt > 0 ? 'reconnecting' : 'connecting';
  if (connection.phase === 'closed') return 'connecting';
  if (state.status?.state === 'stale') return 'stale';
  return state.receiving || state.status?.state === 'live' ? 'live' : 'connecting';
}

export interface MarketStore {
  getSnapshot(): MarketSnapshot;
  subscribe(listener: () => void): () => void;
  dispatch(event: MarketStreamEvent): void;
  setConnection(connection: MarketStreamConnectionState): void;
}

export function createMarketStore(symbol: string): MarketStore {
  let state = initialSnapshot(symbol);
  const listeners = new Set<() => void>();
  const commit = (next: MarketSnapshot) => {
    if (next === state) return;
    state = next;
    for (const l of listeners) l();
  };
  return {
    getSnapshot: () => state,
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    dispatch: (event) => commit(reduceEvent(state, event)),
    setConnection: (connection) => commit(reduceConnection(state, connection)),
  };
}
