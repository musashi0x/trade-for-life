'use client';

import { Suspense, type ReactNode } from 'react';
import Link from 'next/link';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { NewsTab } from '@/components/signals/NewsTab';
import { SignalsTab } from '@/components/signals/SignalsTab';

/**
 * The tabs on this page, in display order. Data rather than markup, so a new tab is one entry
 * here and nothing else.
 */
interface TabSpec {
  id: string;
  label: string;
  render: () => ReactNode;
}

const SIGNALS_TAB: TabSpec = { id: 'signals', label: 'Signals', render: () => <SignalsTab /> };
const NEWS_TAB: TabSpec = { id: 'news', label: 'News', render: () => <NewsTab /> };

/** In display order. Signals is the default, and the one shown for an unknown `?tab=`. */
const TABS: readonly TabSpec[] = [SIGNALS_TAB, NEWS_TAB];

/**
 * Market signals: what the worker found across the USDT market, readable by every visitor.
 *
 * The selected tab lives in `?tab=` so a link can open a tab directly. The search params
 * are read inside a Suspense boundary, which the App Router requires for a client page that
 * reads them.
 */
export default function SignalsPage() {
  return (
    <main className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto max-w-6xl px-4 pb-16 pt-6 sm:px-6">
        <Link
          href="/"
          className="inline-flex items-center gap-1.5 rounded text-sm text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          <svg
            aria-hidden="true"
            viewBox="0 0 16 16"
            className="h-3.5 w-3.5"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
          >
            <path d="M10 3 5 8l5 5" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
          Scanner
        </Link>

        <header className="mt-5 border-b border-[var(--color-border-subtle)] pb-6">
          <h1 className="text-[1.75rem] font-semibold leading-tight tracking-[-0.01em] text-[var(--color-text-primary)]">
            Signals
          </h1>
          <p className="mt-2 max-w-2xl text-[0.9375rem] leading-relaxed text-[var(--color-text-secondary)]">
            Confirmed EMA7 × EMA25 crossovers on 1h, 4h and 1d across Binance USDT spot. A cross
            counts once the next candle closes on the same side. These are screens, not trade
            advice.
          </p>
        </header>

        <Suspense fallback={null}>
          <Tabs />
        </Suspense>
      </div>
    </main>
  );
}

function Tabs() {
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const requested = searchParams.get('tab');
  const active = TABS.find((t) => t.id === requested) ?? SIGNALS_TAB;

  const select = (id: string) => {
    const params = new URLSearchParams(searchParams.toString());
    params.set('tab', id);
    router.replace(`${pathname}?${params.toString()}`, { scroll: false });
  };

  return (
    <>
      <div role="tablist" aria-label="Signals sections" className="mt-6 flex gap-1">
        {TABS.map((tab) => {
          const selected = tab.id === active.id;
          return (
            <button
              key={tab.id}
              type="button"
              role="tab"
              id={`tab-${tab.id}`}
              aria-selected={selected}
              aria-controls={`panel-${tab.id}`}
              onClick={() => select(tab.id)}
              className={`rounded-t px-4 py-2 text-sm font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                selected
                  ? 'border-b-2 border-[var(--color-accent)] text-[var(--color-text-primary)]'
                  : 'text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]'
              }`}
            >
              {tab.label}
            </button>
          );
        })}
      </div>
      <div
        role="tabpanel"
        id={`panel-${active.id}`}
        aria-labelledby={`tab-${active.id}`}
        className="mt-6"
      >
        {active.render()}
      </div>
    </>
  );
}
