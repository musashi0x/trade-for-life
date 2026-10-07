'use client';

import { useState } from 'react';
import { PANEL } from '@/components/trade/Panel';

type MarketTab = 'book' | 'trades';

const MARKET_TABS = [
  ['book', 'Order Book'],
  ['trades', 'Trades'],
] as const;

/**
 * The futures desk, laid out like Binance USDⓈ-M: header; then chart | order book or trades
 * (one column, switched by tabs in its header) | order form; the positions dock runs under the
 * chart and book while the form column keeps the full height, as on Binance.
 *
 * At `lg` and up the desk fills the viewport and the page scrolls only when the window is
 * shorter than its minimum. The book cell is `contain: size` for the same reason as on spot:
 * its rows must not count toward the row height. Only the selected one of book and trades is
 * mounted; both read the same store, so switching loses nothing. Below `lg` the panels stack:
 * chart, book or trades, the form, the dock. Each panel is placed by grid lines and `order`,
 * so crossing the breakpoint remounts nothing and a draft order survives.
 */
export function FuturesLayout({
  header,
  notice,
  chart,
  book,
  trades,
  form,
  dock,
}: {
  header: React.ReactNode;
  notice?: React.ReactNode;
  chart: React.ReactNode;
  /** Each receives the Book/Trades switch to render as its header title. */
  book: (tabs: React.ReactNode) => React.ReactNode;
  trades: (tabs: React.ReactNode) => React.ReactNode;
  form: React.ReactNode;
  dock: React.ReactNode;
}) {
  const [marketTab, setMarketTab] = useState<MarketTab>('book');
  // Rendered as the panel header's title, so the switch sits where Binance puts it.
  const tabs = (
    <span role="radiogroup" aria-label="Market panel" className="flex h-9 items-center gap-4">
      {MARKET_TABS.map(([value, label]) => (
        <button
          key={value}
          type="button"
          role="radio"
          aria-checked={marketTab === value}
          onClick={() => setMarketTab(value)}
          className={`relative h-full text-[13px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
            marketTab === value
              ? 'font-semibold text-[var(--color-text-primary)] after:absolute after:inset-x-0 after:-bottom-px after:h-0.5 after:bg-[var(--color-warn)]'
              : 'font-normal text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)]'
          }`}
        >
          {label}
        </button>
      ))}
    </span>
  );

  return (
    <main className="h-full min-h-0 overflow-y-auto overflow-x-hidden bg-[var(--color-desk)]">
      <div className="flex min-h-full flex-col gap-1 lg:h-full lg:min-h-[50rem]">
        <div className="shrink-0">{header}</div>
        {notice}
        <div className="flex flex-col gap-1 lg:grid lg:min-h-0 lg:flex-1 lg:grid-cols-[minmax(0,1fr)_17rem_19rem] lg:grid-rows-[minmax(22rem,1fr)_16rem] xl:grid-cols-[minmax(0,1fr)_19rem_20rem]">
          <div className={`${PANEL} order-1 h-[22rem] lg:order-none lg:col-start-1 lg:row-start-1 lg:h-auto lg:min-h-0`}>
            {chart}
          </div>

          <div
            className={`${PANEL} order-2 h-[30rem] lg:order-none lg:col-start-2 lg:row-start-1 lg:h-auto lg:min-h-0 lg:[contain:size]`}
          >
            {marketTab === 'book' ? book(tabs) : trades(tabs)}
          </div>

          <div
            className={`${PANEL} order-3 lg:order-none lg:col-start-3 lg:row-start-1 lg:row-end-3 lg:min-h-0 lg:overflow-y-auto`}
          >
            {form}
          </div>

          <div
            className={`${PANEL} order-4 flex min-h-[18rem] flex-col lg:order-none lg:col-start-1 lg:col-end-3 lg:row-start-2 lg:min-h-0`}
          >
            {dock}
          </div>
        </div>
      </div>
    </main>
  );
}
