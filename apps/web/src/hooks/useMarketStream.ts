'use client';

import { useEffect, useState, useSyncExternalStore } from 'react';
import type { Timeframe } from '@trade-for-life/contracts';
import { useStableTokenSource } from '@/hooks/useMarketDataClient';
import { createMarketStore, type MarketSnapshot, type MarketStore } from '@/lib/trade/marketStore';
import { openMarketStream } from '@/lib/trade/marketStream';

/**
 * Opens the live market stream for `symbol` at `interval` and feeds it into a per-symbol
 * store. Panels read slices with `useMarketSlice`, so a depth tick re-renders the book and
 * nothing else.
 *
 * The store is replaced when the symbol changes (nothing from the old pair may leak into the
 * new one) but kept across an interval change: the stream reconnects for the new candle
 * interval and its snapshot overwrites the book and tape in place, so they do not blank.
 * Reconnects, backoff and a fresh token per attempt are `openMarketStream`'s job.
 */
export function useMarketStream({
  symbol,
  interval,
  enabled,
  path,
}: {
  symbol: string;
  interval: Timeframe;
  enabled: boolean;
  /** The stream route; defaults to the spot stream. */
  path?: string;
}): MarketStore {
  const getToken = useStableTokenSource();
  const [held, setHeld] = useState(() => ({ symbol, store: createMarketStore(symbol) }));
  // Adjusting state while rendering, React's documented pattern for "reset when a prop changes".
  let store = held.store;
  if (held.symbol !== symbol) {
    store = createMarketStore(symbol);
    setHeld({ symbol, store });
  }

  useEffect(() => {
    if (!enabled) return;
    const handle = openMarketStream({
      symbol,
      interval,
      path,
      getToken,
      onEvent: (event) => store.dispatch(event),
      onStateChange: (state) => store.setConnection(state),
    });
    return () => handle.close();
  }, [store, symbol, interval, enabled, path, getToken]);

  return store;
}

/**
 * One slice of the market store. `select` must return something already in the snapshot (or
 * a primitive), never a fresh object, or React re-renders on every event.
 */
export function useMarketSlice<T>(store: MarketStore, select: (snapshot: MarketSnapshot) => T): T {
  return useSyncExternalStore(
    store.subscribe,
    () => select(store.getSnapshot()),
    () => select(store.getSnapshot()),
  );
}
