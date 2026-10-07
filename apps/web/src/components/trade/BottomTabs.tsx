'use client';

import { Tabs } from 'radix-ui';
import type {
  PaperAccount,
  PaperEquityPoint,
  PaperFill,
  PaperOrder,
} from '@trade-for-life/contracts';
import { EquitySparkline } from '@/components/paper/EquitySparkline';
import {
  BalancesTable,
  FillsTable,
  OpenOrdersTable,
  OrderHistoryTable,
  PositionsTable,
} from '@/components/paper/PaperTables';
import { Skeleton } from '@/components/ui/Skeleton';
import { decimalSign, formatQuote } from '@/lib/paper/decimal';
import { ResetAccountDialog } from './ResetAccountDialog';

export interface Paged<T> {
  items: readonly T[];
  hasMore: boolean;
  loadingMore: boolean;
  onLoadMore: () => void;
}

const TRIGGER =
  'relative shrink-0 py-2 text-[13px] text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] data-[state=active]:font-semibold data-[state=active]:text-[var(--color-text-primary)] data-[state=active]:after:absolute data-[state=active]:after:inset-x-0 data-[state=active]:after:-bottom-px data-[state=active]:after:h-0.5 data-[state=active]:after:bg-[var(--color-warn)]';
const CONTENT = 'min-h-0 flex-1 overflow-y-auto focus-visible:outline-none';

/**
 * The account dock under the workspace: open orders, order history, trade history, and
 * balances & positions. Everything here is server state, refreshed by the page whenever the
 * activity feed reports a change, so a worker fill moves an order from Open orders to the
 * histories within one poll.
 */
export function BottomTabs({
  loading,
  account,
  openOrders,
  cancelingId,
  onCancel,
  onCancelList,
  history,
  fills,
  equity,
  onReset,
}: {
  loading: boolean;
  account: PaperAccount | null;
  openOrders: readonly PaperOrder[];
  cancelingId: string | null;
  onCancel: (id: string) => void;
  onCancelList: (listId: string) => void;
  history: Paged<PaperOrder>;
  fills: Paged<PaperFill>;
  equity: readonly PaperEquityPoint[];
  onReset: () => Promise<string | null>;
}) {
  const placeholder = <Skeleton className="m-3 h-24" />;
  return (
    <Tabs.Root defaultValue="open" className="flex h-full min-h-0 flex-col">
      <Tabs.List
        aria-label="Account"
        className="flex shrink-0 gap-5 overflow-x-auto border-b border-[var(--color-desk-border)] px-3"
      >
        <Tabs.Trigger value="open" className={TRIGGER}>
          Open orders ({account?.openOrderCount ?? openOrders.length})
        </Tabs.Trigger>
        <Tabs.Trigger value="history" className={TRIGGER}>
          Order history
        </Tabs.Trigger>
        <Tabs.Trigger value="trades" className={TRIGGER}>
          Trade history
        </Tabs.Trigger>
        <Tabs.Trigger value="balances" className={TRIGGER}>
          Balances &amp; positions
        </Tabs.Trigger>
      </Tabs.List>

      <Tabs.Content value="open" className={CONTENT}>
        {loading ? (
          placeholder
        ) : (
          <OpenOrdersTable
            orders={openOrders}
            cancelingId={cancelingId}
            onCancel={onCancel}
            onCancelList={onCancelList}
          />
        )}
      </Tabs.Content>

      <Tabs.Content value="history" className={CONTENT}>
        {loading ? (
          placeholder
        ) : (
          <OrderHistoryTable
            orders={history.items}
            hasMore={history.hasMore}
            loadingMore={history.loadingMore}
            onLoadMore={history.onLoadMore}
          />
        )}
      </Tabs.Content>

      <Tabs.Content value="trades" className={CONTENT}>
        {loading ? (
          placeholder
        ) : (
          <FillsTable
            fills={fills.items}
            hasMore={fills.hasMore}
            loadingMore={fills.loadingMore}
            onLoadMore={fills.onLoadMore}
          />
        )}
      </Tabs.Content>

      <Tabs.Content value="balances" className={CONTENT}>
        {loading || !account ? (
          placeholder
        ) : (
          <div className="grid gap-x-6 gap-y-4 px-0 py-3 xl:grid-cols-[minmax(0,22rem)_minmax(0,1fr)]">
            <div className="min-w-0 px-3">
              <dl className="grid grid-cols-2 gap-x-4 gap-y-2 text-[12px]">
                <Figure label="Equity" value={`${formatQuote(account.equity)} USDT`}>
                  {account.equityStale && (
                    <span
                      title="At least one holding was valued with a price older than the staleness limit."
                      className="ml-1.5 rounded border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-1 text-[10px] text-[var(--color-warn)]"
                    >
                      stale prices
                    </span>
                  )}
                </Figure>
                <Figure
                  label="Total PnL"
                  value={`${formatQuote(account.totalPnl, true)} USDT`}
                  tone={decimalSign(account.totalPnl)}
                />
                <Figure label="Net deposits" value={`${formatQuote(account.netDeposits)} USDT`} />
                {decimalSign(account.netTransfers) !== 0 && (
                  <Figure label="Net transfers" value={`${formatQuote(account.netTransfers, true)} USDT`} />
                )}
                <Figure label="Started with" value={`${formatQuote(account.startingBalance)} USDT`} />
              </dl>
              <div className="mt-3">
                <EquitySparkline points={equity} />
              </div>
              <div className="mt-3">
                <ResetAccountDialog startingBalance={account.startingBalance} onReset={onReset} />
              </div>
            </div>
            <div className="min-w-0 space-y-3">
              <PositionsTable positions={account.positions} />
              <BalancesTable balances={account.balances} />
            </div>
          </div>
        )}
      </Tabs.Content>
    </Tabs.Root>
  );
}

function Figure({
  label,
  value,
  tone = 0,
  children,
}: {
  label: string;
  value: string;
  tone?: number;
  children?: React.ReactNode;
}) {
  const color =
    tone > 0 ? 'text-[var(--color-up)]' : tone < 0 ? 'text-[var(--color-down)]' : 'text-[var(--color-text-primary)]';
  return (
    <div className="min-w-0">
      <dt className="text-[11px] text-[var(--color-text-dim)]">{label}</dt>
      <dd className={`text-[14px] font-semibold tabular-nums ${color}`}>
        {value}
        {children}
      </dd>
    </div>
  );
}
