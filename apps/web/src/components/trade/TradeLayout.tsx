'use client';

import { useState } from 'react';
import { PANEL } from './Panel';

type MarketTab = 'book' | 'trades';

/**
 * The workspace grid.
 *
 * At `lg` and up it is a fixed-viewport desk: header; then order book | chart over the order
 * forms | recent trades; then the account dock full width. The chart row never drops below
 * 20rem and the forms always start under it: the main grid may not shrink below its content
 * (no `min-h-0` on it), so when chart, forms and dock do not fit the window (a tall OCO form on
 * a short screen) the page scrolls vertically instead of the forms sliding over the chart. The
 * side columns are narrower between `lg` and `xl` so two forms still fit side by side. The book
 * and tape cells are `contain: size`: forty book rows must not count toward the desk's minimum
 * height, or they would stretch the chart row and push the forms off screen.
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
        <div className="flex flex-col gap-1 lg:grid lg:flex-1 lg:grid-cols-[16rem_minmax(0,1fr)_15rem] lg:grid-rows-[minmax(20rem,1fr)_auto] xl:grid-cols-[18.5rem_minmax(0,1fr)_17.5rem]">
          <div
            className={`${PANEL} order-1 h-[22rem] lg:order-none lg:col-start-2 lg:row-start-1 lg:h-auto lg:min-h-0`}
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
            className={`${PANEL} order-3 h-[27rem] lg:order-none lg:col-start-1 lg:row-start-1 lg:row-end-3 lg:h-auto lg:min-h-0 lg:[contain:size] ${
              marketTab === 'book' ? '' : 'max-lg:hidden'
            }`}
          >
            {book}
          </div>

          <div
            className={`${PANEL} order-3 h-[27rem] lg:order-none lg:col-start-3 lg:row-start-1 lg:row-end-3 lg:h-auto lg:min-h-0 lg:[contain:size] ${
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
