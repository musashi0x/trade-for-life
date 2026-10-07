'use client';

import { useEffect, useMemo, useState } from 'react';
import type { MarketTicker24h } from '@trade-for-life/contracts';
import { useSessionToken } from '@/hooks/useSessionToken';
import { TickersClient, TickersDisabledError, formatPair } from '@/lib/api/tickersClient';
import { decimalSign, formatDecimal, formatPrice } from '@/lib/paper/decimal';

/** How often the strip refreshes while the tab is visible. */
const TICKERS_POLL_MS = 5_000;
const TICKERS_LIMIT = 20;

/**
 * The busiest USDT pairs' last price and 24h change, scrolling across the header.
 *
 * Renders nothing until the first list arrives, and nothing at all when the deployment runs
 * no price feed. A failed poll keeps the last list on screen; the next one replaces it.
 */
export function TickerStrip() {
  const getToken = useSessionToken();
  const client = useMemo(() => new TickersClient({ getToken }), [getToken]);
  const [tickers, setTickers] = useState<MarketTicker24h[]>([]);
  const [disabled, setDisabled] = useState(false);

  useEffect(() => {
    if (disabled) return;
    let controller: AbortController | null = null;
    let timer: ReturnType<typeof setInterval> | null = null;

    const poll = async () => {
      controller?.abort();
      const current = new AbortController();
      controller = current;
      try {
        const response = await client.list(TICKERS_LIMIT, current.signal);
        if (!current.signal.aborted) setTickers(response.tickers);
      } catch (err) {
        if (err instanceof TickersDisabledError) setDisabled(true);
        // Anything else is transient: keep the last list and try again on the next tick.
      }
    };
    const start = () => {
      if (timer === null) timer = setInterval(() => void poll(), TICKERS_POLL_MS);
    };
    const stop = () => {
      if (timer !== null) clearInterval(timer);
      timer = null;
    };
    const onVisibility = () => {
      if (document.visibilityState === 'visible') {
        void poll();
        start();
      } else {
        stop();
      }
    };

    void poll();
    if (document.visibilityState === 'visible') start();
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      stop();
      controller?.abort();
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, [client, disabled]);

  if (disabled || tickers.length === 0) return <div className="min-w-0 flex-1" />;

  return (
    <div
      className="min-w-0 flex-1 overflow-hidden whitespace-nowrap"
      aria-label="24h prices of the busiest USDT pairs"
    >
      <div className="ticker-track inline-flex">
        <TickerItems tickers={tickers} />
        <TickerItems tickers={tickers} hidden />
      </div>
    </div>
  );
}

function TickerItems({ tickers, hidden = false }: { tickers: MarketTicker24h[]; hidden?: boolean }) {
  return (
    <ul className="flex shrink-0 items-center" aria-hidden={hidden || undefined}>
      {tickers.map((ticker) => {
        const sign = decimalSign(ticker.changePercent);
        const tone =
          sign > 0
            ? 'text-[var(--color-up)]'
            : sign < 0
              ? 'text-[var(--color-down)]'
              : 'text-[var(--color-text-dim)]';
        return (
          <li key={ticker.symbol} className="mono flex items-center gap-1.5 pr-5 text-[11px]">
            <span className="text-[var(--color-text-strong)]">{formatPair(ticker.symbol)}</span>
            <span className={tone}>
              {formatDecimal(ticker.changePercent, { minFrac: 2, maxFrac: 2, signed: true })}%
            </span>
            <span className="text-[var(--color-text-muted)]">{formatPrice(ticker.last)}</span>
          </li>
        );
      })}
    </ul>
  );
}
