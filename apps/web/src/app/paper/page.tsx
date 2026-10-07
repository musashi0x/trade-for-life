'use client';

// Same reason as src/app/settings/telegram/page.tsx: this page loads server state on sign-in
// and from an interval, and React 19's `set-state-in-effect` rule cannot see that the
// setState calls are guarded and non-cascading.
/* eslint-disable react-hooks/set-state-in-effect */

import { Suspense, useCallback, useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter, useSearchParams } from 'next/navigation';
import { useAuth } from '@clerk/nextjs';
import type {
  PaperAccount,
  PaperActivityEntry,
  PaperEquityPoint,
  PaperFill,
  PaperOrder,
  Timeframe,
} from '@trade-for-life/contracts';
import { BottomTabs } from '@/components/trade/BottomTabs';
import { ChartPanel } from '@/components/trade/ChartPanel';
import { OrderBook } from '@/components/trade/OrderBook';
import { OrderPanel, type OrderPanelHandle } from '@/components/trade/OrderPanel';
import { PairHeader } from '@/components/trade/PairHeader';
import { RecentTrades } from '@/components/trade/RecentTrades';
import { SymbolPicker } from '@/components/trade/SymbolPicker';
import { TopUpDialog } from '@/components/trade/TopUpDialog';
import { TradeLayout } from '@/components/trade/TradeLayout';
import { useFuturesAvailable } from '@/hooks/useFuturesAvailable';
import { useMarketDataClient } from '@/hooks/useMarketDataClient';
import { useMarketStream } from '@/hooks/useMarketStream';
import { usePaperActivity } from '@/hooks/usePaperActivity';
import { usePaperClient } from '@/hooks/usePaperClient';
import { useSymbolRules } from '@/hooks/useSymbolRules';
import { useUniverse } from '@/hooks/useUniverse';
import { ApiError } from '@/lib/api/marketData';
import { describePaperError } from '@/lib/paper/errors';
import { baseOf } from '@/lib/trade/display';

/** The label the product promises on this page; kept verbatim. */
const SIMULATED_LABEL = 'Simulated';

const DEFAULT_SYMBOL = 'BTCUSDT';
const DEFAULT_INTERVAL: Timeframe = '15m';
const SYMBOL_PARAM = /^[A-Z0-9]{2,20}$/;
/** How often open orders are refetched while a trailing stop is open (its high/low moves). */
const TRAILING_REFRESH_MS = 10_000;

type Availability = 'loading' | 'ready' | 'disabled' | 'failed';

/** `?symbol=` normalised; anything that cannot be a Binance symbol falls back to BTCUSDT. */
function symbolFrom(param: string | null): string {
  const s = (param ?? '').trim().toUpperCase();
  return SYMBOL_PARAM.test(s) ? s : DEFAULT_SYMBOL;
}

/**
 * Paper trading: a Binance-style spot workspace for one pair at a time, simulated against live
 * prices with virtual USDT.
 *
 * The pair lives in the URL (`/paper?symbol=ETHUSDT`) so the scanner can link straight to it.
 * Wrapped in Suspense because the URL is read on the client with `useSearchParams`, which a
 * statically rendered route must bail out of.
 */
export default function PaperTradingPage() {
  return (
    <Suspense fallback={null}>
      <PaperWorkspace />
    </Suspense>
  );
}

/**
 * Server state is the source of truth. The page loads the account, open orders, order history,
 * fills and the PnL series, then polls the activity feed and refetches whenever an entry
 * arrives, so a limit order that fills in the worker shows up without a click. A 404 from the
 * account endpoint means the API has the feature switched off (the route is not mounted),
 * which is a state to explain rather than an error to show.
 *
 * Market data (book, tape, ticker, forming candle) comes from the live stream and never blocks
 * trading: with the stream off or stale the panels say so and the forms keep working.
 */
function PaperWorkspace() {
  const { isLoaded, isSignedIn, userId } = useAuth();
  const router = useRouter();
  const symbol = symbolFrom(useSearchParams().get('symbol'));
  const [chartInterval, setChartInterval] = useState<Timeframe>(DEFAULT_INTERVAL);

  const client = usePaperClient();
  const futuresAvailable = useFuturesAvailable();
  const marketClient = useMarketDataClient();
  const universe = useUniverse(marketClient);
  const { rules, status: rulesStatus } = useSymbolRules(client, symbol);

  const [availability, setAvailability] = useState<Availability>('loading');
  const [account, setAccount] = useState<PaperAccount | null>(null);
  const [orders, setOrders] = useState<PaperOrder[]>([]);
  const [history, setHistory] = useState<PaperOrder[]>([]);
  const [historyCursor, setHistoryCursor] = useState<string | null>(null);
  const [loadingMoreHistory, setLoadingMoreHistory] = useState(false);
  const [fills, setFills] = useState<PaperFill[]>([]);
  const [fillsCursor, setFillsCursor] = useState<string | null>(null);
  const [loadingMoreFills, setLoadingMoreFills] = useState(false);
  const [equity, setEquity] = useState<PaperEquityPoint[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [cancelingId, setCancelingId] = useState<string | null>(null);

  const store = useMarketStream({
    symbol,
    interval: chartInterval,
    enabled: isLoaded === true && isSignedIn === true && availability !== 'disabled',
  });
  const orderPanel = useRef<OrderPanelHandle>(null);

  // Overlapping refreshes (a placement, then the activity poll it triggers) can finish out
  // of order; only the newest one is allowed to write state.
  const refreshSeq = useRef(0);

  const refreshEquity = useCallback(async () => {
    if (!client) return;
    try {
      setEquity((await client.getEquity()).points);
    } catch {
      // The curve is decoration; the account refresh reports real failures.
    }
  }, [client]);

  const refresh = useCallback(async () => {
    if (!client) return;
    const mine = (refreshSeq.current += 1);
    try {
      const [acct, open, all, recentFills] = await Promise.all([
        client.getAccount(),
        client.listOrders({ status: 'open' }),
        client.listOrders({ status: 'all' }),
        client.listFills(),
      ]);
      if (mine !== refreshSeq.current) return;
      setAccount(acct);
      setOrders(open.orders);
      setHistory(all.orders);
      setHistoryCursor(all.nextCursor);
      setFills(recentFills.fills);
      setFillsCursor(recentFills.nextCursor);
      setAvailability('ready');
      setError(null);
    } catch (err) {
      if (mine !== refreshSeq.current) return;
      if (err instanceof ApiError && err.status === 404) {
        setAvailability('disabled');
        return;
      }
      // A background refresh failing should not blank a page that already has data.
      setError(describePaperError(err));
      setAvailability((a) => (a === 'loading' ? 'failed' : a));
    }
  }, [client]);

  useEffect(() => {
    if (!isLoaded) return;
    if (!isSignedIn) {
      window.location.href = '/sign-in';
      return;
    }
    void refresh();
    void refreshEquity();
  }, [isLoaded, isSignedIn, refresh, refreshEquity]);

  const onActivity = useCallback(
    (entries: PaperActivityEntry[]) => {
      // Every entry refetches: a fill, a cancel, a stop triggering (ORDER_TRIGGERED, which
      // flips it to working) and the losing OCO leg expiring (ORDER_EXPIRED) all move orders
      // between Open orders and the histories.
      void refresh();
      // A reset restarts the curve and a top-up moves equity (not PnL); both redraw it.
      if (entries.some((e) => e.type === 'ACCOUNT_RESET' || e.type === 'ACCOUNT_DEPOSIT')) {
        void refreshEquity();
      }
    },
    [refresh, refreshEquity],
  );

  // A trailing stop's tracked high or low (`trailingExtreme`) is checkpointed on the server
  // without an activity entry, so the poller never sees it move. While one is open, refetch the
  // open orders on a light interval (visible tab only) so "trail … off high" stays current.
  const hasTrailing = orders.some((o) => o.trailingDelta !== null);
  useEffect(() => {
    if (!client || !hasTrailing) return;
    const id = window.setInterval(async () => {
      if (document.visibilityState === 'hidden') return;
      const seq = refreshSeq.current;
      try {
        const open = await client.listOrders({ status: 'open' });
        // A full refresh that started meanwhile carries these orders too, and is newer.
        if (seq === refreshSeq.current) setOrders(open.orders);
      } catch {
        // The next tick or activity poll tries again; a failed refresh says so already.
      }
    }, TRAILING_REFRESH_MS);
    return () => window.clearInterval(id);
  }, [client, hasTrailing]);

  usePaperActivity({
    client,
    scopeKey: userId,
    enabled: availability === 'ready',
    onChange: onActivity,
  });

  const handleCancel = useCallback(
    async (id: string) => {
      if (!client) return;
      setCancelingId(id);
      setError(null);
      try {
        await client.cancelOrder(id);
      } catch (err) {
        setError(describePaperError(err));
      } finally {
        setCancelingId(null);
        // Refetch on failure too: a 409 means the order is no longer open and the list is stale.
        void refresh();
      }
    },
    [client, refresh],
  );

  const handleCancelList = useCallback(
    async (listId: string) => {
      if (!client) return;
      setCancelingId(listId);
      setError(null);
      try {
        await client.cancelOrderList(listId);
      } catch (err) {
        setError(describePaperError(err));
      } finally {
        setCancelingId(null);
        void refresh();
      }
    },
    [client, refresh],
  );

  const handleLoadMoreFills = useCallback(async () => {
    if (!client || !fillsCursor) return;
    setLoadingMoreFills(true);
    try {
      const next = await client.listFills({ cursor: fillsCursor });
      setFills((prev) => [...prev, ...next.fills]);
      setFillsCursor(next.nextCursor);
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setLoadingMoreFills(false);
    }
  }, [client, fillsCursor]);

  const handleLoadMoreHistory = useCallback(async () => {
    if (!client || !historyCursor) return;
    setLoadingMoreHistory(true);
    try {
      const next = await client.listOrders({ status: 'all', cursor: historyCursor });
      setHistory((prev) => [...prev, ...next.orders]);
      setHistoryCursor(next.nextCursor);
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setLoadingMoreHistory(false);
    }
  }, [client, historyCursor]);

  const handleReset = useCallback(async (): Promise<string | null> => {
    if (!client) return 'Not signed in.';
    try {
      await client.resetAccount();
      await Promise.all([refresh(), refreshEquity()]);
      return null;
    } catch (err) {
      return describePaperError(err);
    }
  }, [client, refresh, refreshEquity]);

  const handleDeposited = useCallback(() => {
    void refresh();
    void refreshEquity();
  }, [refresh, refreshEquity]);

  const handlePlaced = useCallback(() => void refresh(), [refresh]);

  const handlePickPrice = useCallback((price: string) => {
    orderPanel.current?.applyPrice(price);
  }, []);

  const selectSymbol = useCallback(
    (next: string) => router.replace(`/paper?symbol=${encodeURIComponent(next)}`, { scroll: false }),
    [router],
  );

  if (availability === 'disabled') return <NotEnabled />;

  const info = universe.bySymbol.get(symbol);
  const baseAsset = rules?.baseAsset ?? info?.baseAsset ?? baseOf(symbol);
  const quoteAsset = rules?.quoteAsset ?? info?.quoteAsset ?? 'USDT';
  const tickSize = rules?.tickSize ?? null;
  const stepSize = rules?.stepSize ?? null;
  const loading = !isLoaded || availability === 'loading';

  return (
    <TradeLayout
      header={
        <PairHeader
          store={store}
          info={info}
          baseAsset={baseAsset}
          tickSize={tickSize}
          picker={
            <div className="flex items-center gap-1">
              <Link
                href="/"
                aria-label="Back to the scanner"
                className="rounded p-1 text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
              >
                <svg aria-hidden="true" viewBox="0 0 16 16" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.75">
                  <path d="M10 3 5 8l5 5" strokeLinecap="round" strokeLinejoin="round" />
                </svg>
              </Link>
              <SymbolPicker
                symbol={symbol}
                baseAsset={baseAsset}
                quoteAsset={quoteAsset}
                universe={universe.symbols}
                universeStatus={universe.status}
                onSelect={selectSymbol}
              />
            </div>
          }
        >
          <span
            data-testid="simulated-label"
            className="inline-flex items-center rounded-full border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-2.5 py-1 text-[12px] font-medium text-[var(--color-warn)]"
          >
            {SIMULATED_LABEL}
          </span>
          {futuresAvailable && (
            <Link
              href={`/paper/futures?symbol=${encodeURIComponent(symbol)}`}
              className="rounded bg-[var(--color-desk-field)] px-3 py-1.5 text-[12px] font-semibold text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              Futures
            </Link>
          )}
          <TopUpDialog account={account} client={client} onDeposited={handleDeposited} />
        </PairHeader>
      }
      notice={
        error ? (
          <div
            role="alert"
            className="flex shrink-0 items-start justify-between gap-3 border-l-2 border-[var(--color-ask)] bg-[var(--color-desk-panel)] px-3 py-2 text-[13px] text-[var(--color-text-primary)]"
          >
            <span>{error}</span>
            <span className="flex shrink-0 gap-3">
              {availability === 'failed' && (
                <button
                  type="button"
                  onClick={() => {
                    void refresh();
                    void refreshEquity();
                  }}
                  className="rounded text-[var(--color-accent)] hover:text-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
                >
                  Retry
                </button>
              )}
              <button
                type="button"
                onClick={() => setError(null)}
                className="rounded text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
              >
                Dismiss
              </button>
            </span>
          </div>
        ) : null
      }
      chart={
        <ChartPanel
          client={marketClient}
          store={store}
          symbol={symbol}
          interval={chartInterval}
          onIntervalChange={setChartInterval}
          tickSize={tickSize}
        />
      }
      book={
        <OrderBook store={store} tickSize={tickSize} stepSize={stepSize} onPickPrice={handlePickPrice} />
      }
      trades={<RecentTrades store={store} tickSize={tickSize} stepSize={stepSize} />}
      orders={
        <OrderPanel
          key={symbol}
          ref={orderPanel}
          store={store}
          symbol={symbol}
          baseAsset={baseAsset}
          quoteAsset={quoteAsset}
          rules={rules}
          rulesStatus={rulesStatus}
          account={account}
          fallbackPrice={info ? info.lastPrice.toFixed(8) : null}
          client={client}
          onPlaced={handlePlaced}
        />
      }
      dock={
        <BottomTabs
          loading={loading}
          account={account}
          openOrders={orders}
          cancelingId={cancelingId}
          onCancel={handleCancel}
          onCancelList={handleCancelList}
          history={{
            items: history,
            hasMore: historyCursor !== null,
            loadingMore: loadingMoreHistory,
            onLoadMore: handleLoadMoreHistory,
          }}
          fills={{
            items: fills,
            hasMore: fillsCursor !== null,
            loadingMore: loadingMoreFills,
            onLoadMore: handleLoadMoreFills,
          }}
          equity={equity}
          onReset={handleReset}
        />
      }
    />
  );
}

function NotEnabled() {
  return (
    <main className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto max-w-xl px-4 pb-16 pt-10 sm:px-6">
        <Link
          href="/"
          className="inline-flex items-center gap-1.5 rounded text-sm text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          ← Scanner
        </Link>
        <div className="mt-6 rounded-md border border-[var(--color-border-subtle)] px-5 py-6">
          <h1 className="text-base font-semibold text-[var(--color-text-primary)]">
            Paper trading is not enabled
          </h1>
          <p className="mt-2 text-sm leading-relaxed text-[var(--color-text-muted)]">
            This deployment has paper trading switched off. Nothing is wrong with your account. Come
            back after it has been turned on.
          </p>
          <p
            data-testid="simulated-label"
            className="mt-4 inline-flex rounded-full border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-2.5 py-1 text-[12px] font-medium text-[var(--color-warn)]"
          >
            {SIMULATED_LABEL}
          </p>
        </div>
      </div>
    </main>
  );
}
