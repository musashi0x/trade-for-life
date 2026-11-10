'use client';

// Same reason as src/app/paper/page.tsx: server state loads on sign-in and from intervals, and
// the guarded setState calls are invisible to React 19's `set-state-in-effect` rule.
/* eslint-disable react-hooks/set-state-in-effect */

import { Suspense, useCallback, useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter, useSearchParams } from 'next/navigation';
import { useAuth } from '@clerk/nextjs';
import type {
  FuturesPremiumIndex,
  PaperFuturesAccount,
  PaperFuturesActivityEntry,
  PaperFuturesFill,
  PaperFuturesIncome,
  PaperFuturesOrder,
  PaperFuturesPosition,
  PaperFuturesRules,
  Timeframe,
} from '@trade-for-life/contracts';
import { FuturesAccountPanel } from '@/components/futures/FuturesAccountPanel';
import { FuturesHeader } from '@/components/futures/FuturesHeader';
import { FuturesLayout } from '@/components/futures/FuturesLayout';
import { FuturesOrderForm, type FuturesOrderFormHandle } from '@/components/futures/FuturesOrderForm';
import { FuturesTabs } from '@/components/futures/FuturesTabs';
import { TransferDialog } from '@/components/futures/TransferDialog';
import { ChartPanel } from '@/components/trade/ChartPanel';
import { OrderBook } from '@/components/trade/OrderBook';
import { RecentTrades } from '@/components/trade/RecentTrades';
import { MarketModeSwitch } from '@/components/trade/MarketModeSwitch';
import { useMarketDataClient } from '@/hooks/useMarketDataClient';
import { useMarketStream } from '@/hooks/useMarketStream';
import { useNow } from '@/hooks/useNow';
import { useUniverse } from '@/hooks/useUniverse';
import { usePaperFuturesActivity } from '@/hooks/usePaperFuturesActivity';
import { usePaperFuturesClient } from '@/hooks/usePaperFuturesClient';
import { ApiError } from '@/lib/api/marketData';
import { formatQuote } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import { FUTURES_MARKET_STREAM_PATH } from '@/lib/trade/marketStream';

const DEFAULT_SYMBOL = 'BTCUSDT';
const DEFAULT_INTERVAL: Timeframe = '15m';
const SYMBOL_PARAM = /^[A-Z0-9]{2,20}$/;
/** How often the header's prices refresh while the tab is visible. */
const PREMIUM_REFRESH_MS = 2_000;
/** How often open positions are re-marked while visible; the server computes the PnL. */
const POSITION_REFRESH_MS = 3_000;
/** A premium index older than this is shown as stale. */
const PREMIUM_STALE_MS = 10_000;

type Availability = 'loading' | 'ready' | 'disabled' | 'failed';

function symbolFrom(param: string | null): string {
  const s = (param ?? '').trim().toUpperCase();
  return SYMBOL_PARAM.test(s) ? s : DEFAULT_SYMBOL;
}

/**
 * Paper USDⓈ-M futures: isolated margin, one-way mode, simulated against live futures data, on
 * a Binance-futures-style desk. Chart, book, trades and the 24h ticker come from the futures
 * market stream (`/v1/futures/market/stream`) and `/v1/futures/klines`; mark, index and funding
 * from the premium index. Market data never blocks trading: with the stream off or stale the
 * panels say so and the form keeps working.
 */
export default function PaperFuturesPage() {
  return (
    <Suspense fallback={null}>
      <FuturesWorkspace />
    </Suspense>
  );
}

function FuturesWorkspace() {
  const { isLoaded, isSignedIn, userId } = useAuth();
  const router = useRouter();
  const symbol = symbolFrom(useSearchParams().get('symbol'));
  const client = usePaperFuturesClient();
  const marketClient = useMarketDataClient();
  const universe = useUniverse(marketClient);
  const now = useNow(true, 1000);
  const [chartInterval, setChartInterval] = useState<Timeframe>(DEFAULT_INTERVAL);
  const orderForm = useRef<FuturesOrderFormHandle>(null);

  const [availability, setAvailability] = useState<Availability>('loading');
  const [account, setAccount] = useState<PaperFuturesAccount | null>(null);
  const [rules, setRules] = useState<PaperFuturesRules | null>(null);
  const [premium, setPremium] = useState<FuturesPremiumIndex | null>(null);
  const [openOrders, setOpenOrders] = useState<PaperFuturesOrder[]>([]);
  const [history, setHistory] = useState<PaperFuturesOrder[]>([]);
  const [historyCursor, setHistoryCursor] = useState<string | null>(null);
  const [fills, setFills] = useState<PaperFuturesFill[]>([]);
  const [fillsCursor, setFillsCursor] = useState<string | null>(null);
  const [income, setIncome] = useState<PaperFuturesIncome[]>([]);
  const [incomeCursor, setIncomeCursor] = useState<string | null>(null);
  const [loadingMore, setLoadingMore] = useState<'history' | 'fills' | 'income' | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [closingId, setClosingId] = useState<string | null>(null);
  const [cancelingId, setCancelingId] = useState<string | null>(null);
  const refreshSeq = useRef(0);

  const store = useMarketStream({
    symbol,
    interval: chartInterval,
    path: FUTURES_MARKET_STREAM_PATH,
    enabled: isLoaded === true && isSignedIn === true && availability !== 'disabled',
  });

  const refresh = useCallback(async () => {
    if (!client) return;
    const mine = (refreshSeq.current += 1);
    try {
      const [acct, open, all, recentFills, recentIncome] = await Promise.all([
        client.getAccount(),
        client.listOrders({ status: 'open' }),
        client.listOrders({ status: 'all' }),
        client.listFills(),
        client.listIncome(),
      ]);
      if (mine !== refreshSeq.current) return;
      setAccount(acct);
      setOpenOrders(open.orders);
      setHistory(all.orders);
      setHistoryCursor(all.nextCursor);
      setFills(recentFills.fills);
      setFillsCursor(recentFills.nextCursor);
      setIncome(recentIncome.income);
      setIncomeCursor(recentIncome.nextCursor);
      setAvailability('ready');
      setError(null);
    } catch (err) {
      if (mine !== refreshSeq.current) return;
      if (err instanceof ApiError && err.status === 404) {
        setAvailability('disabled');
        return;
      }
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
  }, [isLoaded, isSignedIn, refresh]);

  // The symbol's rules (filters, fees, brackets) change rarely; one fetch per symbol.
  useEffect(() => {
    if (!client || availability !== 'ready') return;
    let live = true;
    setRules(null);
    client
      .getRules(symbol)
      .then((r) => live && setRules(r))
      .catch((err) => live && setError(describePaperError(err)));
    return () => {
      live = false;
    };
  }, [client, symbol, availability]);

  // The header's prices, on a short interval while visible.
  useEffect(() => {
    if (!client || availability !== 'ready') return;
    let live = true;
    const load = async () => {
      if (document.visibilityState === 'hidden') return;
      try {
        const p = await client.getPremiumIndex(symbol);
        if (live) setPremium(p);
      } catch {
        if (live) setPremium(null);
      }
    };
    void load();
    const id = window.setInterval(load, PREMIUM_REFRESH_MS);
    return () => {
      live = false;
      window.clearInterval(id);
    };
  }, [client, symbol, availability]);

  // Open positions are re-marked by refetching the account; only while there are some.
  const hasPositions = (account?.positions.length ?? 0) > 0;
  useEffect(() => {
    if (!client || !hasPositions) return;
    const id = window.setInterval(async () => {
      if (document.visibilityState === 'hidden') return;
      const seq = refreshSeq.current;
      try {
        const acct = await client.getAccount();
        if (seq === refreshSeq.current) setAccount(acct);
      } catch {
        // The activity poll and the next tick try again.
      }
    }, POSITION_REFRESH_MS);
    return () => window.clearInterval(id);
  }, [client, hasPositions]);

  const onActivity = useCallback(
    (entries: PaperFuturesActivityEntry[]) => {
      void refresh();
      const liquidated = entries.filter((e) => e.type === 'POSITION_LIQUIDATED');
      if (liquidated.length > 0) {
        setNotice(
          liquidated
            .map((e) => {
              const loss = e.income?.amount ?? e.fill?.realizedPnl;
              return `${e.position?.symbol ?? e.fill?.symbol ?? 'A'} position was liquidated${loss ? `; ${formatQuote(loss.replace(/^-/, ''))} USDT of margin was lost` : ''}.`;
            })
            .join(' '),
        );
      }
    },
    [refresh],
  );

  usePaperFuturesActivity({ client, scopeKey: userId, enabled: availability === 'ready', onChange: onActivity });

  const handleClose = useCallback(
    async (position: PaperFuturesPosition) => {
      if (!client) return;
      setClosingId(position.id);
      setError(null);
      try {
        await client.placeOrder({
          symbol: position.symbol,
          side: position.side === 'LONG' ? 'SELL' : 'BUY',
          type: 'MARKET',
          quantity: position.quantity,
          reduceOnly: true,
        });
      } catch (err) {
        setError(describePaperError(err));
      } finally {
        setClosingId(null);
        void refresh();
      }
    },
    [client, refresh],
  );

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
        void refresh();
      }
    },
    [client, refresh],
  );

  const loadMore = useCallback(
    async (kind: 'history' | 'fills' | 'income') => {
      if (!client) return;
      setLoadingMore(kind);
      try {
        if (kind === 'history' && historyCursor) {
          const next = await client.listOrders({ status: 'all', cursor: historyCursor });
          setHistory((prev) => [...prev, ...next.orders]);
          setHistoryCursor(next.nextCursor);
        } else if (kind === 'fills' && fillsCursor) {
          const next = await client.listFills({ cursor: fillsCursor });
          setFills((prev) => [...prev, ...next.fills]);
          setFillsCursor(next.nextCursor);
        } else if (kind === 'income' && incomeCursor) {
          const next = await client.listIncome({ cursor: incomeCursor });
          setIncome((prev) => [...prev, ...next.income]);
          setIncomeCursor(next.nextCursor);
        }
      } catch (err) {
        setError(describePaperError(err));
      } finally {
        setLoadingMore(null);
      }
    },
    [client, historyCursor, fillsCursor, incomeCursor],
  );

  const selectSymbol = useCallback(
    (next: string) => router.replace(`/paper/futures?symbol=${encodeURIComponent(next)}`, { scroll: false }),
    [router],
  );

  if (availability === 'disabled') return <NotEnabled />;

  const stale = premium !== null && now - premium.time > PREMIUM_STALE_MS;
  const message = error ?? notice;

  const tickSize = rules?.tickSize ?? null;
  const stepSize = rules?.stepSize ?? null;
  const pickPrice = (price: string) => orderForm.current?.setPrice(price);

  return (
    <FuturesLayout
      header={
        <FuturesHeader
          symbol={symbol}
          store={store}
          premium={premium}
          stale={stale}
          now={now}
          onSymbol={selectSymbol}
          universe={universe}
          tickSize={tickSize}
        >
          <MarketModeSwitch
            mode="futures"
            symbol={symbol}
            action={
              <TransferDialog account={account} client={client} onTransferred={() => void refresh()} />
            }
          />
        </FuturesHeader>
      }
      notice={
        message && (
          <div
            role={error ? 'alert' : 'status'}
            className={`flex shrink-0 items-start justify-between gap-3 border-l-2 bg-[var(--color-desk-panel)] px-3 py-2 text-[13px] text-[var(--color-text-primary)] ${
              error ? 'border-[var(--color-ask)]' : 'border-[var(--color-warn)]'
            }`}
          >
            <span>{message}</span>
            <button
              type="button"
              onClick={() => (error ? setError(null) : setNotice(null))}
              className="shrink-0 rounded text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              Dismiss
            </button>
          </div>
        )
      }
      chart={
        <ChartPanel
          client={marketClient}
          market="futures"
          store={store}
          symbol={symbol}
          interval={chartInterval}
          onIntervalChange={setChartInterval}
          tickSize={tickSize}
        />
      }
      book={(tabs) => (
        <OrderBook store={store} tickSize={tickSize} stepSize={stepSize} onPickPrice={pickPrice} title={tabs} />
      )}
      trades={(tabs) => <RecentTrades store={store} tickSize={tickSize} stepSize={stepSize} title={tabs} />}
      form={
        <>
          <FuturesOrderForm
            key={symbol}
            ref={orderForm}
            symbol={symbol}
            rules={rules}
            account={account}
            premium={premium}
            client={client}
            hasOpenOrders={openOrders.some((o) => o.symbol === symbol)}
            onPlaced={() => void refresh()}
          />
          <FuturesAccountPanel account={account} />
        </>
      }
      dock={
        <FuturesTabs
          account={account}
          client={client}
          openOrders={openOrders}
          history={{ items: history, hasMore: historyCursor !== null, loadingMore: loadingMore === 'history', onLoadMore: () => void loadMore('history') }}
          fills={{ items: fills, hasMore: fillsCursor !== null, loadingMore: loadingMore === 'fills', onLoadMore: () => void loadMore('fills') }}
          income={{ items: income, hasMore: incomeCursor !== null, loadingMore: loadingMore === 'income', onLoadMore: () => void loadMore('income') }}
          closingId={closingId}
          cancelingId={cancelingId}
          onClose={(p) => void handleClose(p)}
          onCancel={(id) => void handleCancel(id)}
          onChanged={() => void refresh()}
          tickFor={(s) => (s === symbol ? tickSize : null)}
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
          href="/paper"
          className="inline-flex items-center gap-1.5 rounded text-sm text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          ← Spot paper trading
        </Link>
        <div className="mt-6 rounded-md border border-[var(--color-border-subtle)] px-5 py-6">
          <h1 className="text-base font-semibold text-[var(--color-text-primary)]">Paper futures is not enabled</h1>
          <p className="mt-2 text-sm leading-relaxed text-[var(--color-text-muted)]">
            This deployment has paper futures switched off. Nothing is wrong with your account.
          </p>
        </div>
      </div>
    </main>
  );
}
