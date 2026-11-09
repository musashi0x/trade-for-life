'use client';

import { Tabs } from 'radix-ui';
import type {
  PaperFuturesAccount,
  PaperFuturesFill,
  PaperFuturesIncome,
  PaperFuturesOrder,
  PaperFuturesPosition,
} from '@trade-for-life/contracts';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { decimalSign, formatPrice, formatQuantity, formatQuote } from '@/lib/paper/decimal';
import { FUTURES_ORDER_TYPE_LABEL, formatSignedPercent, futuresExpiryText } from '@/lib/futures/display';
import { formatAtTick, formatClock } from '@/lib/trade/display';
import type { Paged } from '@/components/trade/BottomTabs';
import { useSignalBot } from '@/hooks/useSignalBot';
import { BotPanel } from './BotPanel';
import { MarginDialog } from './MarginDialog';
import { PnlPanel } from './PnlPanel';

const TRIGGER =
  'relative shrink-0 py-2 text-[13px] text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] data-[state=active]:font-semibold data-[state=active]:text-[var(--color-text-primary)] data-[state=active]:after:absolute data-[state=active]:after:inset-x-0 data-[state=active]:after:-bottom-px data-[state=active]:after:h-0.5 data-[state=active]:after:bg-[var(--color-warn)]';
const CONTENT = 'min-h-0 flex-1 overflow-auto focus-visible:outline-none';
const TABLE = 'w-full min-w-[44rem] border-collapse text-[12px]';
const TH = 'px-3 py-2 text-left font-normal text-[var(--color-text-dim)]';
const TD = 'px-3 py-1.5 tabular-nums text-[var(--color-text-primary)]';
const LINK =
  'rounded px-1.5 py-0.5 text-[12px] text-[var(--color-accent)] hover:text-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

function signedClass(value: string | null | undefined): string {
  const sign = decimalSign(value);
  return sign > 0 ? 'text-[var(--color-bid)]' : sign < 0 ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]';
}

function Empty({ children }: { children: React.ReactNode }) {
  return <p className="px-3 py-6 text-center text-[12px] text-[var(--color-text-dim)]">{children}</p>;
}

function LoadMore<T>({ page }: { page: Paged<T> }) {
  if (!page.hasMore) return null;
  return (
    <div className="flex justify-center py-2">
      <button type="button" className={LINK} disabled={page.loadingMore} onClick={page.onLoadMore}>
        {page.loadingMore ? 'Loading…' : 'Load more'}
      </button>
    </div>
  );
}

/**
 * The futures account dock: open positions (marked to mark price by the server), open orders,
 * order history, fill legs and income. All server state, refreshed by the page whenever the
 * futures activity feed reports a change.
 */
export function FuturesTabs({
  account,
  client,
  openOrders,
  history,
  fills,
  income,
  closingId,
  cancelingId,
  onClose,
  onCancel,
  onChanged,
  tickFor,
}: {
  account: PaperFuturesAccount | null;
  client: PaperFuturesClient | null;
  openOrders: readonly PaperFuturesOrder[];
  history: Paged<PaperFuturesOrder>;
  fills: Paged<PaperFuturesFill>;
  income: Paged<PaperFuturesIncome>;
  closingId: string | null;
  cancelingId: string | null;
  onClose: (position: PaperFuturesPosition) => void;
  onCancel: (id: string) => void;
  onChanged: () => void;
  /** A symbol's price tick when known, so marks and liquidation prices print on its grid. */
  tickFor: (symbol: string) => string | null;
}) {
  const positions = account?.positions ?? [];
  const bot = useSignalBot(client);
  return (
    <Tabs.Root
      defaultValue="positions"
      // The bot acts in the worker, so its log is refreshed whenever the tab is opened.
      onValueChange={(value) => value === 'bot' && void bot.reload()}
      className="flex h-full min-h-0 flex-col"
    >
      <Tabs.List aria-label="Futures account" className="flex shrink-0 gap-5 overflow-x-auto border-b border-[var(--color-desk-border)] px-3">
        <Tabs.Trigger value="positions" className={TRIGGER}>
          Positions ({positions.length})
        </Tabs.Trigger>
        <Tabs.Trigger value="open" className={TRIGGER}>
          Open orders ({openOrders.length})
        </Tabs.Trigger>
        <Tabs.Trigger value="history" className={TRIGGER}>
          Order history
        </Tabs.Trigger>
        <Tabs.Trigger value="fills" className={TRIGGER}>
          Trade history
        </Tabs.Trigger>
        <Tabs.Trigger value="income" className={TRIGGER}>
          Transactions
        </Tabs.Trigger>
        <Tabs.Trigger value="pnl" className={TRIGGER}>
          PnL
        </Tabs.Trigger>
        {bot.available && (
          <Tabs.Trigger value="bot" className={TRIGGER}>
            Bot{bot.config?.enabled ? ' (on)' : ''}
          </Tabs.Trigger>
        )}
      </Tabs.List>

      <Tabs.Content value="positions" className={CONTENT}>
        {positions.length === 0 ? (
          <Empty>No open positions.</Empty>
        ) : (
          <table className={TABLE}>
            <thead>
              <tr>
                {['Symbol', 'Size', 'Entry', 'Mark', 'Liq. price', 'Margin', 'PnL (ROE)', ''].map((h) => (
                  <th key={h} className={TH}>
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {positions.map((p) => (
                <tr key={p.id} className="border-t border-[var(--color-desk-border)]">
                  <td className={TD}>
                    {p.symbol} <span className="text-[var(--color-text-dim)]">{p.leverage}×</span>
                  </td>
                  <td className={`${TD} ${p.side === 'LONG' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}>
                    {p.side === 'LONG' ? '' : '−'}
                    {formatQuantity(p.quantity)}
                  </td>
                  <td className={TD}>{formatAtTick(p.entryPrice, tickFor(p.symbol))}</td>
                  <td className={TD}>{p.markPrice ? formatAtTick(p.markPrice, tickFor(p.symbol)) : '—'}</td>
                  <td className={`${TD} text-[var(--color-warn)]`}>
                    {p.liquidationPrice ? formatAtTick(p.liquidationPrice, tickFor(p.symbol)) : '—'}
                  </td>
                  <td className={TD}>{formatQuote(p.isolatedMargin)}</td>
                  <td className={`${TD} ${signedClass(p.unrealizedPnl)}`}>
                    {p.unrealizedPnl ? `${formatQuote(p.unrealizedPnl, true)} (${formatSignedPercent(p.roe)})` : '—'}
                  </td>
                  <td className={`${TD} whitespace-nowrap text-right`}>
                    <MarginDialog position={p} available={account?.availableBalance ?? null} client={client} onChanged={onChanged} />
                    <button type="button" className={LINK} disabled={closingId === p.id} onClick={() => onClose(p)}>
                      {closingId === p.id ? 'Closing…' : 'Close'}
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Tabs.Content>

      <Tabs.Content value="open" className={CONTENT}>
        {openOrders.length === 0 ? (
          <Empty>No open orders.</Empty>
        ) : (
          <OrdersTable orders={openOrders} cancelingId={cancelingId} onCancel={onCancel} />
        )}
      </Tabs.Content>

      <Tabs.Content value="history" className={CONTENT}>
        {history.items.length === 0 ? <Empty>No orders yet.</Empty> : <OrdersTable orders={history.items} />}
        <LoadMore page={history} />
      </Tabs.Content>

      <Tabs.Content value="fills" className={CONTENT}>
        {fills.items.length === 0 ? (
          <Empty>No trades yet.</Empty>
        ) : (
          <table className={TABLE}>
            <thead>
              <tr>
                {['Time', 'Symbol', 'Side', 'Price', 'Size', 'Fee', 'Realized PnL'].map((h) => (
                  <th key={h} className={TH}>
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {fills.items.map((f) => (
                <tr key={f.id} className="border-t border-[var(--color-desk-border)]">
                  <td className={TD}>{formatClock(Date.parse(f.filledAt))}</td>
                  <td className={TD}>
                    {f.symbol}
                    {f.isLiquidation && <span className="ml-1 text-[var(--color-ask)]">Liquidation</span>}
                  </td>
                  <td className={`${TD} ${f.side === 'BUY' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}>{f.side}</td>
                  <td className={TD}>{formatPrice(f.price)}</td>
                  <td className={TD}>{formatQuantity(f.quantity)}</td>
                  <td className={TD}>{formatQuote(f.fee)}</td>
                  <td className={`${TD} ${signedClass(f.realizedPnl)}`}>{formatQuote(f.realizedPnl, true)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <LoadMore page={fills} />
      </Tabs.Content>

      <Tabs.Content value="income" className={CONTENT}>
        {income.items.length === 0 ? (
          <Empty>No transactions yet.</Empty>
        ) : (
          <table className={TABLE}>
            <thead>
              <tr>
                {['Time', 'Type', 'Symbol', 'Amount', 'Detail'].map((h) => (
                  <th key={h} className={TH}>
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {income.items.map((i) => (
                <tr key={i.id} className="border-t border-[var(--color-desk-border)]">
                  <td className={TD}>{formatClock(Date.parse(i.createdAt))}</td>
                  <td className={TD}>{i.type.replaceAll('_', ' ').toLowerCase()}</td>
                  <td className={TD}>{i.symbol ?? '—'}</td>
                  <td className={`${TD} ${signedClass(i.amount)}`}>{formatQuote(i.amount, true)} USDT</td>
                  <td className={`${TD} text-[var(--color-text-dim)]`}>
                    {i.type === 'FUNDING_FEE' && i.fundingRate ? `rate ${formatSignedPercent(i.fundingRate)} at mark ${i.markPrice ?? '—'}` : ''}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <LoadMore page={income} />
      </Tabs.Content>

      <Tabs.Content value="pnl" className={CONTENT}>
        <PnlPanel account={account} client={client} />
      </Tabs.Content>

      {bot.available && bot.config && (
        <Tabs.Content value="bot" className={CONTENT}>
          <BotPanel
            account={account}
            openOrders={openOrders}
            config={bot.config}
            decisions={bot.decisions}
            trades={bot.trades}
          />
        </Tabs.Content>
      )}
    </Tabs.Root>
  );
}

function OrdersTable({
  orders,
  cancelingId,
  onCancel,
}: {
  orders: readonly PaperFuturesOrder[];
  cancelingId?: string | null;
  onCancel?: (id: string) => void;
}) {
  return (
    <table className={TABLE}>
      <thead>
        <tr>
          {['Time', 'Symbol', 'Type', 'Side', 'Price', 'Trigger', 'Size', 'Status', ''].map((h) => (
            <th key={h} className={TH}>
              {h}
            </th>
          ))}
        </tr>
      </thead>
      <tbody>
        {orders.map((o) => (
          <tr key={o.id} className="border-t border-[var(--color-desk-border)]">
            <td className={TD}>{formatClock(Date.parse(o.acceptedAt))}</td>
            <td className={TD}>{o.symbol}</td>
            <td className={TD}>
              {FUTURES_ORDER_TYPE_LABEL[o.type]}
              {o.reduceOnly && <span className="ml-1 text-[var(--color-text-dim)]">RO</span>}
            </td>
            <td className={`${TD} ${o.side === 'BUY' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}>{o.side}</td>
            <td className={TD}>{o.price ? formatPrice(o.price) : 'Market'}</td>
            <td className={TD}>
              {o.stopPrice ? `${o.workingType === 'MARK_PRICE' ? 'Mark' : 'Last'} ${o.side === 'BUY' ? '≥' : '≤'} ${formatPrice(o.stopPrice)}` : '—'}
            </td>
            <td className={TD}>{o.closePosition ? 'Close position' : o.quantity ? formatQuantity(o.quantity) : '—'}</td>
            <td className={TD} title={o.status === 'EXPIRED' ? futuresExpiryText(o.expiryReason) : undefined}>
              {o.status === 'EXPIRED' ? futuresExpiryText(o.expiryReason) : o.status.toLowerCase()}
            </td>
            <td className={`${TD} text-right`}>
              {onCancel && o.status === 'NEW' && (
                <button type="button" className={LINK} disabled={cancelingId === o.id} onClick={() => onCancel(o.id)}>
                  {cancelingId === o.id ? 'Cancelling…' : 'Cancel'}
                </button>
              )}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
