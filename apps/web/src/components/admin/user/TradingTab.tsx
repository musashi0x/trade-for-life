'use client';

import { useCallback, useEffect, useState } from 'react';
import type {
  PaperAccount,
  PaperFill,
  PaperFuturesAccount,
  PaperFuturesOrder,
  PaperOrder,
} from '@trade-for-life/contracts';
import { Section } from '@/components/admin/AdminShell';
import {
  BotRow,
  BotTable,
  Empty,
  TD,
  formatWhen,
  signedClass,
} from '@/components/futures/BotTables';
import { formatPrice, formatQuantity, formatQuote } from '@/lib/paper/decimal';
import {
  ErrorLine,
  LoadOlder,
  Off,
  Placeholder,
  Term,
  Terms,
  sectionResult,
  type Loaded,
  type UserClients,
} from './parts';

/** Spot and futures, as the user's own pages would show them, with numbers formatted. */
export function TradingTab({
  clients,
  paper,
  futures,
  futuresOrders,
}: {
  clients: UserClients;
  paper: Loaded<PaperAccount>;
  futures: Loaded<PaperFuturesAccount>;
  futuresOrders: readonly PaperFuturesOrder[];
}) {
  const [error, setError] = useState<string | null>(null);
  const [orders, setOrders] = useState<Loaded<PaperOrder[]>>(undefined);
  const [fills, setFills] = useState<PaperFill[]>([]);
  const [fillsCursor, setFillsCursor] = useState<string | null>(null);
  const [loadingFills, setLoadingFills] = useState(false);

  useEffect(() => {
    if (!paper) return;
    let live = true;
    void Promise.all([
      sectionResult(clients.paper.listOrders({ status: 'open' }), setError),
      sectionResult(clients.paper.listFills(), setError),
    ]).then(([o, f]) => {
      if (!live) return;
      setOrders(o ? o.orders : null);
      setFills(f?.fills ?? []);
      setFillsCursor(f?.nextCursor ?? null);
    });
    return () => {
      live = false;
    };
  }, [clients, paper]);

  const loadOlderFills = useCallback(async () => {
    if (!fillsCursor) return;
    setLoadingFills(true);
    const page = await sectionResult(clients.paper.listFills({ cursor: fillsCursor }), setError);
    if (page) {
      setFills((f) => [...f, ...page.fills]);
      setFillsCursor(page.nextCursor);
    }
    setLoadingFills(false);
  }, [clients, fillsCursor]);

  return (
    <div className="flex flex-col gap-4">
      <ErrorLine message={error} />
      <div className="grid gap-4 lg:grid-cols-2">
        <Section title="Spot paper account">
          {paper === undefined ? (
            <Placeholder />
          ) : paper === null ? (
            <Off>No paper account yet. Viewing does not create one.</Off>
          ) : (
            <>
              <Terms>
                <Term
                  label="Equity"
                  value={`${formatQuote(paper.equity)} USDT${paper.equityStale ? ' (stale)' : ''}`}
                />
                <Term
                  label="Total PnL"
                  value={
                    <span className={signedClass(paper.totalPnl)}>
                      {formatQuote(paper.totalPnl, true)} USDT
                    </span>
                  }
                />
                <Term label="Starting" value={`${formatQuote(paper.startingBalance)} USDT`} />
                <Term label="Top-ups" value={`${formatQuote(paper.netDeposits)} USDT`} />
                <Term label="Resets" value={String(paper.epoch - 1)} />
              </Terms>
              {/* Three narrow columns: a plain table, since BotTable's min width scrolls in a half card. */}
              <table className="mt-3 w-full border-collapse text-[12px]">
                <thead>
                  <tr>
                    {['Asset', 'Free', 'Locked'].map((h) => (
                      <th
                        key={h}
                        className="px-3 py-2 text-left font-normal text-[var(--color-text-dim)]"
                      >
                        {h}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {paper.balances.map((b) => (
                    <BotRow key={b.asset}>
                      <td className={TD}>{b.asset}</td>
                      <td className={TD}>{formatQuantity(b.free)}</td>
                      <td className={TD}>{formatQuantity(b.locked)}</td>
                    </BotRow>
                  ))}
                </tbody>
              </table>
            </>
          )}
        </Section>

        <Section title="Futures wallet">
          {futures === undefined ? (
            <Placeholder />
          ) : futures === null ? (
            <Off>No futures wallet, or futures are off on this server.</Off>
          ) : (
            <Terms>
              <Term label="Wallet" value={`${formatQuote(futures.walletBalance)} USDT`} />
              <Term label="Available" value={`${formatQuote(futures.availableBalance)} USDT`} />
              <Term
                label="Unrealized"
                value={
                  <span className={signedClass(futures.unrealizedPnl)}>
                    {formatQuote(futures.unrealizedPnl, true)} USDT
                  </span>
                }
              />
              <Term label="Transfers in" value={`${formatQuote(futures.netTransfers)} USDT`} />
            </Terms>
          )}
        </Section>
      </div>

      {futures && (
        <Section title={`Futures positions (${futures.positions.length})`}>
          {futures.positions.length === 0 ? (
            <Empty>No open positions.</Empty>
          ) : (
            <BotTable headers={['Symbol', 'Side', 'Qty', 'Entry', 'Mark', 'Liq.', 'Lev', 'uPnL']}>
              {futures.positions.map((p) => (
                <BotRow key={p.id}>
                  <td className={TD}>{p.symbol}</td>
                  <td
                    className={`${TD} ${p.side === 'LONG' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]'}`}
                  >
                    {p.side}
                  </td>
                  <td className={TD}>{formatQuantity(p.quantity)}</td>
                  <td className={TD}>{formatPrice(p.entryPrice)}</td>
                  <td className={TD}>{p.markPrice ? formatPrice(p.markPrice) : '—'}</td>
                  <td className={TD}>
                    {p.liquidationPrice ? formatPrice(p.liquidationPrice) : '—'}
                  </td>
                  <td className={TD}>{p.leverage}×</td>
                  <td className={`${TD} ${signedClass(p.unrealizedPnl)}`}>
                    {p.unrealizedPnl ? formatQuote(p.unrealizedPnl, true) : '—'}
                  </td>
                </BotRow>
              ))}
            </BotTable>
          )}
        </Section>
      )}

      {futures && (
        <Section title={`Futures open orders (${futuresOrders.length})`}>
          {futuresOrders.length === 0 ? (
            <Empty>No open futures orders.</Empty>
          ) : (
            <BotTable
              headers={['Placed', 'Symbol', 'Side', 'Type', 'Qty', 'Price', 'Stop', 'Client id']}
            >
              {futuresOrders.map((o) => (
                <BotRow key={o.id}>
                  <td className={TD}>{formatWhen(o.acceptedAt)}</td>
                  <td className={TD}>{o.symbol}</td>
                  <td className={TD}>{o.side}</td>
                  <td className={TD}>{o.type}</td>
                  <td className={TD}>
                    {o.closePosition ? 'Close all' : o.quantity ? formatQuantity(o.quantity) : '—'}
                  </td>
                  <td className={TD}>{o.price ? formatPrice(o.price) : '—'}</td>
                  <td className={TD}>{o.stopPrice ? formatPrice(o.stopPrice) : '—'}</td>
                  <td className={`${TD} font-mono text-[11px] text-[var(--color-text-dim)]`}>
                    {o.clientOrderId}
                  </td>
                </BotRow>
              ))}
            </BotTable>
          )}
        </Section>
      )}

      {paper && (
        <Section title="Spot open orders">
          {orders === undefined ? (
            <Placeholder />
          ) : !orders || orders.length === 0 ? (
            <Empty>No open spot orders.</Empty>
          ) : (
            <BotTable headers={['Placed', 'Symbol', 'Side', 'Type', 'Qty', 'Price', 'Stop']}>
              {orders.map((o) => (
                <BotRow key={o.id}>
                  <td className={TD}>{formatWhen(o.acceptedAt)}</td>
                  <td className={TD}>{o.symbol}</td>
                  <td className={TD}>{o.side}</td>
                  <td className={TD}>{o.type}</td>
                  <td className={TD}>{formatQuantity(o.quantity)}</td>
                  <td className={TD}>{o.price ? formatPrice(o.price) : '—'}</td>
                  <td className={TD}>{o.stopPrice ? formatPrice(o.stopPrice) : '—'}</td>
                </BotRow>
              ))}
            </BotTable>
          )}
        </Section>
      )}

      {paper && (
        <Section title="Spot fills">
          {fills.length === 0 ? (
            <Empty>No spot fills.</Empty>
          ) : (
            <>
              <BotTable
                headers={['Filled', 'Symbol', 'Side', 'Qty', 'Price', 'Amount', 'Fee', 'Liquidity']}
              >
                {fills.map((f) => (
                  <BotRow key={f.id}>
                    <td className={TD}>{formatWhen(f.filledAt)}</td>
                    <td className={TD}>{f.symbol}</td>
                    <td className={TD}>{f.side}</td>
                    <td className={TD}>{formatQuantity(f.quantity)}</td>
                    <td className={TD}>{formatPrice(f.price)}</td>
                    <td className={TD}>{formatQuote(f.quoteAmount)}</td>
                    <td className={TD}>{formatQuantity(f.fee)}</td>
                    <td className={TD}>{f.liquidity}</td>
                  </BotRow>
                ))}
              </BotTable>
              {fillsCursor && (
                <LoadOlder
                  onClick={() => void loadOlderFills()}
                  busy={loadingFills}
                  label="Load older fills"
                />
              )}
            </>
          )}
        </Section>
      )}
    </div>
  );
}
