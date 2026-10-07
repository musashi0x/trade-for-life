'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import dynamic from 'next/dynamic';
import type { Timeframe } from '@trade-for-life/contracts';
import { Skeleton } from '@/components/ui/Skeleton';
import { useKlineHistory } from '@/hooks/useKlineHistory';
import { useMarketSlice } from '@/hooks/useMarketStream';
import type { MarketDataClient } from '@/lib/api/marketData';
import { liveState, type MarketStore } from '@/lib/trade/marketStore';
import { FeedBadge } from './FeedStatus';
import { TimeframeTabs } from './TimeframeTabs';

// Canvas charting touches `window` on import and is only needed on /paper: load it in the
// browser, after the rest of the workspace.
const CandleChart = dynamic(() => import('./CandleChart'), {
  ssr: false,
  loading: () => <Skeleton className="absolute inset-0 rounded-none" />,
});

/** History refetch backoff: 2s, 4s, 8s… up to 30s, at most six times per pair and interval. */
const RETRY_BASE_MS = 2_000;
const RETRY_MAX_MS = 30_000;
const RETRY_LIMIT = 6;

/**
 * The chart panel: interval tabs, the feed state, and the candle chart. History comes from
 * `/v1/klines` (500 closed candles); the forming candle from the stream when it is on. When
 * the stream is off the chart still shows closed candles and says the last one is not live.
 *
 * History is fetched again, with backoff, when it failed or when the chart finds it stale (the
 * live candle is more than one interval past it, as with a backend cache still warming up).
 */
export function ChartPanel({
  client,
  store,
  symbol,
  interval,
  onIntervalChange,
  tickSize,
  market = 'spot',
}: {
  client: MarketDataClient;
  /** Which candles to load: spot `/v1/klines` or USDⓈ-M `/v1/futures/klines`. */
  market?: 'spot' | 'futures';
  store: MarketStore;
  symbol: string;
  interval: Timeframe;
  onIntervalChange: (tf: Timeframe) => void;
  tickSize: string | null;
}) {
  // Bumping `reload` gives `load` a new identity, which makes useKlineHistory fetch again.
  const [reload, setReload] = useState(0);
  const load = useCallback(
    (s: string, tf: Timeframe) => {
      void reload;
      return market === 'futures' ? client.fetchFuturesKlines(s, tf) : client.fetchKlines(s, tf);
    },
    [client, market, reload],
  );
  const history = useKlineHistory(symbol, interval, load);
  const state = useMarketSlice(store, liveState);

  const retry = useRef<{ attempts: number; timer: ReturnType<typeof setTimeout> | null }>({
    attempts: 0,
    timer: null,
  });
  const scheduleReload = useCallback(() => {
    const r = retry.current;
    if (r.timer !== null || r.attempts >= RETRY_LIMIT) return;
    const delay = Math.min(RETRY_MAX_MS, RETRY_BASE_MS * 2 ** r.attempts);
    r.attempts += 1;
    r.timer = setTimeout(() => {
      r.timer = null;
      setReload((n) => n + 1);
    }, delay);
  }, []);

  // A new pair or interval starts with a fresh retry budget; leaving drops a pending retry.
  useEffect(() => {
    const r = retry.current;
    r.attempts = 0;
    return () => {
      if (r.timer !== null) clearTimeout(r.timer);
      r.timer = null;
    };
  }, [symbol, interval]);

  // A failed fetch (a cold backend, an upstream hiccup) is retried rather than left blank.
  useEffect(() => {
    if (history.status === 'error') scheduleReload();
  }, [history.status, history.candles, scheduleReload]);

  return (
    <section aria-label={`${symbol} chart`} className="flex h-full min-h-0 flex-col">
      <div className="flex h-9 shrink-0 items-center gap-3 border-b border-[var(--color-desk-border)] px-2">
        <TimeframeTabs value={interval} onChange={onIntervalChange} />
        <div className="ml-auto flex items-center gap-2">
          {state === 'off' && (
            <span className="text-[11px] text-[var(--color-text-dim)]">
              Closed candles only · live market data off
            </span>
          )}
          {state !== 'off' && <FeedBadge store={store} />}
        </div>
      </div>
      <div
        className={`relative min-h-0 flex-1 transition-opacity ${history.status === 'loading' ? 'opacity-50' : ''}`}
      >
        <CandleChart
          symbol={symbol}
          interval={interval}
          candles={history.candles}
          historyReady={history.status !== 'loading'}
          store={store}
          tickSize={tickSize}
          onGap={scheduleReload}
        />
        {history.status === 'error' && (
          <p className="pointer-events-none absolute inset-x-0 top-6 text-center text-[12px] text-[var(--color-text-muted)]">
            Could not load {interval} candles for {symbol}.
          </p>
        )}
      </div>
      {/* Apache-2.0 attribution notice for lightweight-charts: the NOTICE text verbatim (its "с" is
          U+0441, as upstream has it) plus the link its README requires on the page. */}
      <p className="shrink-0 border-t border-[var(--color-desk-border)] px-2 py-0.5 text-[10px] leading-4 text-[var(--color-text-muted)]">
        TradingView Lightweight Charts™ Copyright (с) 2025 TradingView, Inc.{' '}
        <a
          href="https://www.tradingview.com/"
          target="_blank"
          rel="noopener noreferrer"
          className="underline hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          https://www.tradingview.com/
        </a>
      </p>
    </section>
  );
}
