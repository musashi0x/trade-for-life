'use client';

import { useMarketSlice } from '@/hooks/useMarketStream';
import { formatAtStep, formatAtTick, formatClock } from '@/lib/trade/display';
import type { MarketStore } from '@/lib/trade/marketStore';
import { FeedBadge, FeedOff, useFeed } from './FeedStatus';
import { PanelHeader } from './Panel';

/**
 * The trade tape, newest first. Each print is coloured by its aggressor: `buyerMaker` means
 * the buyer was resting and the taker sold, so it prints in the ask colour.
 */
export function RecentTrades({
  store,
  tickSize,
  stepSize,
  title = 'Market trades',
}: {
  store: MarketStore;
  tickSize: string | null;
  stepSize: string | null;
  /** The header's left side; the futures desk puts its Book/Trades tabs here. */
  title?: React.ReactNode;
}) {
  const trades = useMarketSlice(store, (s) => s.trades);
  const receiving = useMarketSlice(store, (s) => s.receiving);
  const { state, reason } = useFeed(store);
  const dimmed = state === 'stale' || state === 'reconnecting';

  return (
    <section aria-label="Recent trades" className="flex h-full min-h-0 flex-col">
      <PanelHeader title={title}>
        <FeedBadge store={store} />
      </PanelHeader>
      {state === 'off' ? (
        <FeedOff reason={reason} />
      ) : (
        <div className={`flex min-h-0 flex-1 flex-col text-[12px] transition-opacity ${dimmed ? 'opacity-45' : ''}`}>
          <div className="grid grid-cols-[1fr_1fr_auto] gap-2 px-3 pb-1 pt-1.5 text-[11px] text-[var(--color-text-dim)]">
            <span>Price (USDT)</span>
            <span className="text-right">Amount</span>
            <span className="w-[4.5rem] text-right">Time</span>
          </div>
          <ol className="min-h-0 flex-1 overflow-y-auto">
            {trades.map((t) => (
              <li
                key={t.id}
                className="grid grid-cols-[1fr_1fr_auto] gap-2 px-3 py-[2px] tabular-nums"
              >
                <span className={t.buyerMaker ? 'text-[var(--color-ask)]' : 'text-[var(--color-bid)]'}>
                  {formatAtTick(t.price, tickSize)}
                </span>
                <span className="text-right text-[var(--color-text-secondary)]">
                  {formatAtStep(t.quantity, stepSize)}
                </span>
                <span className="w-[4.5rem] text-right text-[var(--color-text-muted)]">
                  {formatClock(t.time)}
                </span>
              </li>
            ))}
            {trades.length === 0 && (
              <li className="px-3 py-4 text-[11px] text-[var(--color-text-dim)]">
                {receiving ? 'No trades yet for this pair.' : 'Waiting for trades…'}
              </li>
            )}
          </ol>
        </div>
      )}
    </section>
  );
}
