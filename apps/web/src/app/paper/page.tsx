'use client';

// Same reason as src/app/settings/telegram/page.tsx: this page loads server state on sign-in
// and from an interval, and React 19's `set-state-in-effect` rule cannot see that the
// setState calls are guarded and non-cascading.
/* eslint-disable react-hooks/set-state-in-effect */

import { useCallback, useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useAuth } from '@clerk/nextjs';
import type {
  PaperAccount,
  PaperActivityEntry,
  PaperEquityPoint,
  PaperFill,
  PaperOrder,
} from '@trade-for-life/contracts';
import { EquitySparkline } from '@/components/paper/EquitySparkline';
import { OrderTicket } from '@/components/paper/OrderTicket';
import {
  BalancesTable,
  FillsTable,
  OpenOrdersTable,
  PositionsTable,
} from '@/components/paper/PaperTables';
import { Skeleton } from '@/components/ui/Skeleton';
import { usePaperActivity } from '@/hooks/usePaperActivity';
import { usePaperClient } from '@/hooks/usePaperClient';
import { ApiError } from '@/lib/api/marketData';
import { formatQuote } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';

/** The label the product promises on this page; kept verbatim. */
const SIMULATED_LABEL = 'Simulated — fills use 1-second price samples';

type Availability = 'loading' | 'ready' | 'disabled' | 'failed';

const BUTTON =
  'rounded border border-[var(--color-border-subtle)] px-3 py-1.5 text-sm hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

/**
 * Paper trading: simulated Binance spot orders against live prices with virtual USDT.
 *
 * Server state is the source of truth. The page loads account, open orders, fills and the
 * equity series, then polls the activity feed and refetches whenever an entry arrives, so a
 * limit order that fills while the tab is open shows up without a click. A 404 from the
 * account endpoint means the API has the feature switched off (the route is not mounted),
 * which is a state to explain rather than an error to show.
 */
export default function PaperTradingPage() {
  const { isLoaded, isSignedIn, userId } = useAuth();
  const client = usePaperClient();

  const [availability, setAvailability] = useState<Availability>('loading');
  const [account, setAccount] = useState<PaperAccount | null>(null);
  const [orders, setOrders] = useState<PaperOrder[]>([]);
  const [fills, setFills] = useState<PaperFill[]>([]);
  const [fillsCursor, setFillsCursor] = useState<string | null>(null);
  const [loadingMoreFills, setLoadingMoreFills] = useState(false);
  const [equity, setEquity] = useState<PaperEquityPoint[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [cancelingId, setCancelingId] = useState<string | null>(null);
  const [confirmingReset, setConfirmingReset] = useState(false);
  const [resetting, setResetting] = useState(false);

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
      const [acct, open, recentFills] = await Promise.all([
        client.getAccount(),
        client.listOrders({ status: 'open' }),
        client.listFills(),
      ]);
      if (mine !== refreshSeq.current) return;
      setAccount(acct);
      setOrders(open.orders);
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
      void refresh();
      if (entries.some((e) => e.type === 'ACCOUNT_RESET')) void refreshEquity();
    },
    [refresh, refreshEquity],
  );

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

  const handleReset = useCallback(async () => {
    if (!client) return;
    setResetting(true);
    setError(null);
    try {
      await client.resetAccount();
      setConfirmingReset(false);
      await Promise.all([refresh(), refreshEquity()]);
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setResetting(false);
    }
  }, [client, refresh, refreshEquity]);

  const loading = !isLoaded || availability === 'loading';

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

        <header className="mt-5 flex flex-wrap items-start justify-between gap-4 border-b border-[var(--color-border-subtle)] pb-6">
          <div className="max-w-2xl">
            <h1 className="text-[1.75rem] font-semibold leading-tight tracking-[-0.01em] text-[var(--color-text-primary)]">
              Paper trading
            </h1>
            <p className="mt-2 text-[0.9375rem] leading-relaxed text-[var(--color-text-secondary)]">
              Try a signal with virtual USDT. Orders are matched by our own simulator against live
              Binance spot prices; nothing is ever sent to an exchange.
            </p>
          </div>
          <span
            data-testid="simulated-label"
            className="inline-flex items-center gap-2 rounded-full border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-3 py-1.5 text-sm font-medium text-[var(--color-warn)]"
          >
            {SIMULATED_LABEL}
          </span>
        </header>

        {error && (
          <div
            role="alert"
            className="mt-6 flex items-start justify-between gap-3 rounded-md border border-[color-mix(in_srgb,var(--color-down)_45%,transparent)] bg-[color-mix(in_srgb,var(--color-down)_10%,var(--color-surface))] px-4 py-3 text-sm text-[var(--color-text-primary)]"
          >
            <span>{error}</span>
            <button
              type="button"
              onClick={() => setError(null)}
              className="shrink-0 rounded text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              Dismiss
            </button>
          </div>
        )}

        {availability === 'disabled' ? (
          <NotEnabled />
        ) : availability === 'failed' ? (
          <div className="mt-8">
            <button
              type="button"
              className={BUTTON}
              onClick={() => {
                void refresh();
                void refreshEquity();
              }}
            >
              Retry
            </button>
          </div>
        ) : (
          <div className="mt-8 grid gap-10 lg:grid-cols-[minmax(0,1fr)_20rem] lg:gap-12">
            <div className="min-w-0 space-y-10">
              <section aria-labelledby="pt-equity">
                <SectionHeading id="pt-equity" title="Equity" />
                {loading || !account ? (
                  <Skeleton className="h-36" />
                ) : (
                  <>
                    <p className="mb-3 flex flex-wrap items-baseline gap-x-3 gap-y-1">
                      <span className="text-3xl font-semibold tabular-nums text-[var(--color-text-primary)]">
                        {formatQuote(account.equity)}
                      </span>
                      <span className="text-sm text-[var(--color-text-muted)]">USDT</span>
                      {account.equityStale && (
                        <span
                          title="At least one holding was valued with a price older than the staleness limit."
                          className="rounded border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-1.5 text-xs text-[var(--color-warn)]"
                        >
                          includes stale prices
                        </span>
                      )}
                      <span className="text-sm text-[var(--color-text-dim)]">
                        Started with {formatQuote(account.startingBalance)} USDT
                      </span>
                    </p>
                    <EquitySparkline points={equity} />
                  </>
                )}
              </section>

              <section aria-labelledby="pt-positions">
                <SectionHeading id="pt-positions" title="Positions" />
                {loading || !account ? (
                  <Skeleton className="h-24" />
                ) : (
                  <PositionsTable positions={account.positions} />
                )}
              </section>

              <section aria-labelledby="pt-orders">
                <SectionHeading
                  id="pt-orders"
                  title="Open orders"
                  aside={account ? `${account.openOrderCount} open` : undefined}
                />
                {loading ? (
                  <Skeleton className="h-24" />
                ) : (
                  <OpenOrdersTable
                    orders={orders}
                    cancelingId={cancelingId}
                    onCancel={handleCancel}
                  />
                )}
              </section>

              <section aria-labelledby="pt-fills">
                <SectionHeading id="pt-fills" title="Fill history" />
                {loading ? (
                  <Skeleton className="h-32" />
                ) : (
                  <FillsTable
                    fills={fills}
                    hasMore={fillsCursor !== null}
                    loadingMore={loadingMoreFills}
                    onLoadMore={handleLoadMoreFills}
                  />
                )}
              </section>

              <section aria-labelledby="pt-balances">
                <SectionHeading id="pt-balances" title="Balances" />
                {loading || !account ? (
                  <Skeleton className="h-20" />
                ) : (
                  <BalancesTable balances={account.balances} />
                )}
              </section>
            </div>

            <aside className="space-y-8 lg:sticky lg:top-6 lg:self-start">
              <section aria-labelledby="pt-ticket">
                <SectionHeading id="pt-ticket" title="Order ticket" />
                <OrderTicket client={client} onPlaced={() => void refresh()} />
              </section>

              <section aria-labelledby="pt-reset">
                <SectionHeading id="pt-reset" title="Reset account" />
                {confirmingReset ? (
                  <div
                    role="alertdialog"
                    aria-label="Confirm account reset"
                    className="rounded-md border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] p-3 text-sm"
                  >
                    <p className="text-[var(--color-text-primary)]">
                      This cancels every open order, clears positions and fill history, and restores{' '}
                      {account
                        ? `${formatQuote(account.startingBalance)} USDT`
                        : 'the starting balance'}
                      . It cannot be undone.
                    </p>
                    <div className="mt-3 flex gap-2">
                      <button
                        type="button"
                        onClick={() => void handleReset()}
                        disabled={resetting}
                        className="rounded bg-[var(--color-down)] px-3 py-1.5 text-sm font-semibold text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
                      >
                        {resetting ? 'Resetting…' : 'Yes, reset account'}
                      </button>
                      <button
                        type="button"
                        onClick={() => setConfirmingReset(false)}
                        disabled={resetting}
                        className={BUTTON}
                      >
                        Keep my account
                      </button>
                    </div>
                  </div>
                ) : (
                  <button
                    type="button"
                    onClick={() => setConfirmingReset(true)}
                    disabled={!account}
                    className={BUTTON}
                  >
                    Reset account…
                  </button>
                )}
              </section>
            </aside>
          </div>
        )}
      </div>
    </main>
  );
}

function NotEnabled() {
  return (
    <div className="mt-8 max-w-xl rounded-md border border-[var(--color-border-subtle)] px-5 py-6">
      <h2 className="text-base font-semibold text-[var(--color-text-primary)]">
        Paper trading is not enabled
      </h2>
      <p className="mt-2 text-sm leading-relaxed text-[var(--color-text-muted)]">
        This deployment has paper trading switched off. Nothing is wrong with your account. Come
        back after it has been turned on.
      </p>
    </div>
  );
}

function SectionHeading({ id, title, aside }: { id: string; title: string; aside?: string }) {
  return (
    <div className="mb-4 flex items-baseline justify-between gap-3">
      <h2 id={id} className="text-base font-semibold text-[var(--color-text-primary)]">
        {title}
      </h2>
      {aside && <span className="text-sm text-[var(--color-text-dim)]">{aside}</span>}
    </div>
  );
}
