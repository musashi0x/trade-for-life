'use client';

import { formatAge, useNow } from '@/hooks/useNow';
import { useMarketSlice } from '@/hooks/useMarketStream';
import { liveState, offReason, type LiveState, type MarketStore } from '@/lib/trade/marketStore';

const TONE: Record<LiveState, string> = {
  live: 'text-[var(--color-bid)]',
  connecting: 'text-[var(--color-text-dim)]',
  reconnecting: 'text-[var(--color-warn)]',
  stale: 'text-[var(--color-warn)]',
  off: 'text-[var(--color-text-dim)]',
};

/** The feed's state for a panel: live, connecting, reconnecting, stale (with age), or off. */
export function useFeed(store: MarketStore) {
  const state = useMarketSlice(store, liveState);
  const lastUpdate = useMarketSlice(store, (s) => s.status?.lastUpdate ?? null);
  const reason = useMarketSlice(store, (s) => offReason(s.connection));
  return { state, lastUpdate, reason };
}

/** A compact indicator for a panel header. */
export function FeedBadge({ store }: { store: MarketStore }) {
  const { state, lastUpdate } = useFeed(store);
  const now = useNow(state === 'stale');
  const label =
    state === 'live'
      ? 'Live'
      : state === 'connecting'
        ? 'Connecting'
        : state === 'reconnecting'
          ? 'Reconnecting'
          : state === 'stale'
            ? lastUpdate
              ? `Stale · ${formatAge(now - lastUpdate)}`
              : 'Stale'
            : 'Off';
  return (
    <span className={`inline-flex items-center gap-1.5 text-[11px] ${TONE[state]}`} role="status">
      <span
        aria-hidden="true"
        className={`h-1.5 w-1.5 rounded-full bg-current ${state === 'reconnecting' || state === 'connecting' ? 'animate-pulse motion-reduce:animate-none' : ''}`}
      />
      {label}
    </span>
  );
}

/** The empty state a book or tape shows when the stream is off. */
export function FeedOff({ reason }: { reason: 'disabled' | 'unavailable' | null }) {
  return (
    <div className="flex h-full min-h-32 flex-col items-center justify-center gap-1.5 px-4 py-6 text-center">
      <p className="text-[13px] font-medium text-[var(--color-text-secondary)]">
        Live market data off
      </p>
      <p className="max-w-[16rem] text-[11px] leading-relaxed text-[var(--color-text-dim)]">
        {reason === 'unavailable'
          ? 'This pair has no live feed right now. Trading still works and fills use 1-second price samples.'
          : 'The live feed is switched off on this deployment. Trading still works and fills use 1-second price samples.'}
      </p>
    </div>
  );
}
