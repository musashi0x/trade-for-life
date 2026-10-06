'use client';

import { useState } from 'react';
import { PANEL } from './Panel';

type MarketTab = 'book' | 'trades';

/**
 * The workspace grid.
 *
 * At `lg` and up it is a fixed-viewport desk: header; then order book | chart over the order
 * forms | recent trades; then the account dock full width. The desk has a minimum height, and
 * on a shorter window the page scrolls vertically rather than squeezing the chart flat.
 *
 * Below `lg` (the scanner's breakpoint) the panels stack in reading order: header, chart, a
 * Book/Trades switch, the forms, the dock. Each panel is rendered once and placed by CSS
 * `order` and explicit grid lines, so nothing remounts (and no draft is lost) when the window
 * crosses the breakpoint. Every track is `min-w-0`, so nothing pushes the page sideways at
 * 375px; wide tables scroll inside their own box.
 */
export function TradeLayout({
  header,
  notice,
  chart,
  book,
  trades,
  orders,
  dock,
}: {
  header: React.ReactNode;
  notice?: React.ReactNode;
  chart: React.ReactNode;
  book: React.ReactNode;
  trades: React.ReactNode;
  orders: React.ReactNode;
  dock: React.ReactNode;
}) {
  const [marketTab, setMarketTab] = useState<MarketTab>('book');

  return (
    <main className="h-full min-h-0 overflow-y-auto overflow-x-hidden bg-[var(--color-desk)]">
      <div className="flex min-h-full flex-col gap-1 lg:h-full lg:min-h-[52rem]">
        <div className="shrink-0">{header}</div>
        {notice}
        <div className="flex min-h-0 flex-col gap-1 lg:grid lg:flex-1 lg:grid-cols-[18.5rem_minmax(0,1fr)_17.5rem] lg:grid-rows-[minmax(0,1fr)_auto]">
          <div
            className={`${PANEL} order-1 h-[22rem] lg:order-none lg:col-start-2 lg:row-start-1 lg:h-auto lg:min-h-[15rem]`}
          >
            {chart}
          </div>

          <div
            role="radiogroup"
            aria-label="Market panel"
            className={`${PANEL} order-2 flex gap-5 border-b border-[var(--color-desk-border)] px-3 lg:hidden`}
          >
            {(
              [
                ['book', 'Order book'],
                ['trades', 'Market trades'],
              ] as const
            ).map(([value, label]) => (
              <button
                key={value}
                type="button"
                role="radio"
                aria-checked={marketTab === value}
                onClick={() => setMarketTab(value)}
                className={`relative py-2 text-[13px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                  marketTab === value
                    ? 'font-semibold text-[var(--color-text-primary)] after:absolute after:inset-x-0 after:-bottom-px after:h-0.5 after:bg-[var(--color-warn)]'
                    : 'text-[var(--color-text-dim)]'
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          <div
            className={`${PANEL} order-3 h-[27rem] lg:order-none lg:col-start-1 lg:row-start-1 lg:row-end-3 lg:h-auto ${
              marketTab === 'book' ? '' : 'max-lg:hidden'
            }`}
          >
            {book}
          </div>

          <div
            className={`${PANEL} order-3 h-[27rem] lg:order-none lg:col-start-3 lg:row-start-1 lg:row-end-3 lg:h-auto ${
              marketTab === 'trades' ? '' : 'max-lg:hidden'
            }`}
          >
            {trades}
          </div>

          <div className={`${PANEL} order-4 lg:order-none lg:col-start-2 lg:row-start-2`}>{orders}</div>
        </div>
        <div className={`${PANEL} min-h-[18rem] shrink-0 lg:h-[14rem] lg:min-h-0`}>{dock}</div>
      </div>
    </main>
  );
}
