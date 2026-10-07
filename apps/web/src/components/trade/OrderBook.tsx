'use client';

import { memo, useMemo } from 'react';
import { useMarketSlice } from '@/hooks/useMarketStream';
import { buildBook, compactTotal, type BookRow } from '@/lib/trade/bookModel';
import { formatAtStep, formatAtTick } from '@/lib/trade/display';
import type { MarketStore } from '@/lib/trade/marketStore';
import { FeedBadge, FeedOff, useFeed } from './FeedStatus';
import { PanelHeader } from './Panel';

/** Levels drawn per side; the stream sends 20 and the panel clips what does not fit. */
const ROWS = 20;

/**
 * The order book: asks above, bids below, the last price and spread between them.
 *
 * Every row carries the level's price, amount and the cumulative USDT total from the best
 * price out, with a depth bar sized by that total. Clicking a row (or pressing Enter on it)
 * puts its price into both order forms. Asks are bottom-aligned so the best ask always sits
 * against the spread, whatever the panel height.
 */
export function OrderBook({
  store,
  tickSize,
  stepSize,
  onPickPrice,
  title = 'Order book',
}: {
  store: MarketStore;
  tickSize: string | null;
  stepSize: string | null;
  onPickPrice: (price: string) => void;
  /** The header's left side; the futures desk puts its Book/Trades tabs here. */
  title?: React.ReactNode;
}) {
  const depth = useMarketSlice(store, (s) => s.depth);
  const last = useMarketSlice(store, (s) => s.trades[0] ?? null);
  const tickerLast = useMarketSlice(store, (s) => s.ticker?.last ?? null);
  const { state, reason } = useFeed(store);
  const book = useMemo(() => buildBook(depth, ROWS), [depth]);

  const dimmed = state === 'stale' || state === 'reconnecting';
  const lastPrice = last?.price ?? tickerLast;
  // The tape's newest trade says which way the market last moved; the ticker cannot.
  const lastTone = last
    ? last.buyerMaker
      ? 'text-[var(--color-ask)]'
      : 'text-[var(--color-bid)]'
    : 'text-[var(--color-text-primary)]';

  return (
    <section aria-label="Order book" className="flex h-full min-h-0 flex-col">
      <PanelHeader title={title}>
        <FeedBadge store={store} />
      </PanelHeader>
      {state === 'off' ? (
        <FeedOff reason={reason} />
      ) : (
        <div
          className={`flex min-h-0 flex-1 flex-col text-[12px] transition-opacity ${dimmed ? 'opacity-45' : ''}`}
        >
          <div className="grid grid-cols-[1fr_1fr_1fr] gap-2 px-3 pb-1 pt-1.5 text-[11px] text-[var(--color-text-dim)]">
            <span>Price (USDT)</span>
            <span className="text-right">Amount</span>
            <span className="text-right">Total</span>
          </div>
          <div className="flex min-h-0 flex-1 flex-col justify-end overflow-hidden">
            {depth ? (
              book.asks.map((r) => (
                <Row
                  key={`a${r.price}`}
                  row={r}
                  side="ask"
                  tickSize={tickSize}
                  stepSize={stepSize}
                  onPick={onPickPrice}
                />
              ))
            ) : (
              <LoadingRows />
            )}
          </div>
          <div className="flex items-baseline gap-2 border-y border-[var(--color-desk-border)] px-3 py-1.5">
            <span className={`text-[16px] font-semibold tabular-nums ${lastTone}`}>
              {lastPrice ? formatAtTick(lastPrice, tickSize) : '—'}
            </span>
            {book.spread && (
              <span className="ml-auto text-[11px] text-[var(--color-text-dim)]">
                Spread {formatAtTick(book.spread, tickSize)}
              </span>
            )}
          </div>
          <div className="min-h-0 flex-1 overflow-hidden">
            {depth ? (
              book.bids.map((r) => (
                <Row
                  key={`b${r.price}`}
                  row={r}
                  side="bid"
                  tickSize={tickSize}
                  stepSize={stepSize}
                  onPick={onPickPrice}
                />
              ))
            ) : (
              <LoadingRows />
            )}
          </div>
        </div>
      )}
    </section>
  );
}

const Row = memo(function Row({
  row,
  side,
  tickSize,
  stepSize,
  onPick,
}: {
  row: BookRow;
  side: 'bid' | 'ask';
  tickSize: string | null;
  stepSize: string | null;
  onPick: (price: string) => void;
}) {
  // The form gets the price on the tick grid without grouping commas, so it parses as typed.
  const pick = () => onPick(formatAtTick(row.price, tickSize, { group: false }));
  return (
    <button
      type="button"
      // Out of the tab order: forty price rows would sit between the chart and the forms for a
      // keyboard user, who can type a price instead. Pointer and screen-reader users keep it.
      tabIndex={-1}
      onClick={pick}
      aria-label={`${side === 'ask' ? 'Ask' : 'Bid'} ${formatAtTick(row.price, tickSize)}: use this price`}
      className="relative grid w-full shrink-0 grid-cols-[1fr_1fr_1fr] gap-2 px-3 py-[2px] text-left tabular-nums hover:bg-[var(--color-row-hover)] focus-visible:bg-[var(--color-row-hover)] focus-visible:outline-none"
    >
      <span
        aria-hidden="true"
        className="absolute inset-y-0 right-0"
        style={{
          width: `${(row.ratio * 100).toFixed(1)}%`,
          backgroundColor: side === 'ask' ? 'var(--color-ask-depth)' : 'var(--color-bid-depth)',
        }}
      />
      <span
        className={`relative ${side === 'ask' ? 'text-[var(--color-ask)]' : 'text-[var(--color-bid)]'}`}
      >
        {formatAtTick(row.price, tickSize)}
      </span>
      <span className="relative text-right text-[var(--color-text-secondary)]">
        {formatAtStep(row.quantity, stepSize)}
      </span>
      <span className="relative text-right text-[var(--color-text-muted)]">
        {compactTotal(row.total)}
      </span>
    </button>
  );
});

function LoadingRows() {
  return (
    <div aria-hidden="true" className="space-y-1.5 px-3 py-1.5">
      {Array.from({ length: 6 }, (_, i) => (
        <span key={i} className="skeleton block h-3 rounded" />
      ))}
    </div>
  );
}
