'use client';

import type { ReactNode } from 'react';
import type {
  SignalBotDecision,
  SignalBotDecisionStatus,
  SignalBotTrade,
} from '@trade-for-life/contracts';
import { decimalSign, formatPrice, formatQuote } from '@/lib/paper/decimal';
import { formatSignedPercent } from '@/lib/futures/display';
import {
  BOT_CLOSE_KIND_TEXT,
  BOT_REASON_TEXT,
  BOT_STATUS_TEXT,
  type BotPosition,
} from '@/lib/futures/bot';

/** Colour for a signed amount: green above zero, red below. */
export function signedClass(value: string | null | undefined): string {
  const sign = decimalSign(value);
  return sign > 0
    ? 'text-[var(--color-bid)]'
    : sign < 0
      ? 'text-[var(--color-ask)]'
      : 'text-[var(--color-text-primary)]';
}

/** Long and up crosses green, short and down crosses red. */
export function directionClass(direction: 'UP' | 'DOWN'): string {
  return direction === 'UP' ? 'text-[var(--color-bid)]' : 'text-[var(--color-ask)]';
}

/** `09 Nov 14:00` in the viewer's zone: bot history spans days, so the date matters. */
export function formatWhen(iso: string): string {
  return new Date(iso).toLocaleString('en-GB', {
    day: '2-digit',
    month: 'short',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  });
}

/** Cell classes, so every bot table lines up the same way. */
export const TD = 'px-3 py-1.5 tabular-nums text-[var(--color-text-primary)]';

/** A scrollable table with the bot tables' header style. */
export function BotTable({
  headers,
  children,
}: {
  headers: readonly string[];
  children: ReactNode;
}) {
  return (
    <div className="overflow-x-auto">
      <table className="w-full min-w-[44rem] border-collapse text-[12px]">
        <thead>
          <tr>
            {headers.map((h) => (
              <th key={h} className="px-3 py-2 text-left font-normal text-[var(--color-text-dim)]">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}

/** A table row with the bot tables' divider. */
export function BotRow({ children }: { children: ReactNode }) {
  return <tr className="border-t border-[var(--color-desk-border)]">{children}</tr>;
}

export function Empty({ children }: { children: ReactNode }) {
  return <p className="py-6 text-center text-[12px] text-[var(--color-text-dim)]">{children}</p>;
}

const STATUS_CLASS: Record<SignalBotDecisionStatus, string> = {
  OPENED: 'text-[var(--color-bid)]',
  REVERSED: 'text-[var(--color-accent)]',
  CLOSED: 'text-[var(--color-text-primary)]',
  SKIPPED: 'text-[var(--color-text-dim)]',
  FAILED: 'text-[var(--color-ask)]',
};

/** What the bot did with each signal, newest first. */
export function BotDecisionsTable({ decisions }: { decisions: readonly SignalBotDecision[] }) {
  if (decisions.length === 0) return <Empty>No bot decisions yet.</Empty>;
  return (
    <BotTable headers={['Time', 'Symbol', 'Signal', 'Outcome', 'Entry', 'Stop', 'Take-profit']}>
      {decisions.map((d) => (
        <BotRow key={d.id}>
          <td className={TD}>{formatWhen(d.createdAt)}</td>
          <td className={TD}>{d.symbol}</td>
          <td className={`${TD} ${directionClass(d.direction)}`}>
            {d.direction === 'UP' ? '▲' : '▼'} {d.timeframe}
          </td>
          <td className={TD} title={d.message ?? undefined}>
            <span className={STATUS_CLASS[d.status]}>{BOT_STATUS_TEXT[d.status]}</span>
            {d.reason && (
              <span className="ml-1 text-[var(--color-text-dim)]">
                · {BOT_REASON_TEXT[d.reason]}
              </span>
            )}
          </td>
          <td className={TD}>{d.entryPrice ? formatPrice(d.entryPrice) : '—'}</td>
          <td className={TD}>{d.stopPrice ? formatPrice(d.stopPrice) : '—'}</td>
          <td className={TD}>{d.takeProfitPrice ? formatPrice(d.takeProfitPrice) : '—'}</td>
        </BotRow>
      ))}
    </BotTable>
  );
}

/** The bot's open positions with their exits, marked by the server. */
export function BotPositionsTable({ positions }: { positions: readonly BotPosition[] }) {
  if (positions.length === 0) return <Empty>The bot holds no open positions.</Empty>;
  return (
    <BotTable
      headers={[
        'Symbol',
        'Side',
        'Size',
        'Entry',
        'Mark',
        'Stop',
        'Take-profit',
        'Liq. price',
        'PnL (ROE)',
      ]}
    >
      {positions.map(({ position: p, stopPrice, takeProfitPrice }) => (
        <BotRow key={p.id}>
          <td className={TD}>
            {p.symbol} <span className="text-[var(--color-text-dim)]">{p.leverage}×</span>
          </td>
          <td className={`${TD} ${directionClass(p.side === 'LONG' ? 'UP' : 'DOWN')}`}>
            {p.side === 'LONG' ? 'Long' : 'Short'}
          </td>
          <td className={TD}>{p.quantity}</td>
          <td className={TD}>{formatPrice(p.entryPrice)}</td>
          <td className={TD}>{p.markPrice ? formatPrice(p.markPrice) : '—'}</td>
          <td className={TD}>{stopPrice ? formatPrice(stopPrice) : '—'}</td>
          <td className={TD}>{takeProfitPrice ? formatPrice(takeProfitPrice) : '—'}</td>
          <td className={TD}>{p.liquidationPrice ? formatPrice(p.liquidationPrice) : '—'}</td>
          <td className={`${TD} ${signedClass(p.unrealizedPnl)}`}>
            {p.unrealizedPnl ? `${formatQuote(p.unrealizedPnl, true)} USDT` : '—'}
            {p.roe && <span className="ml-1">({formatSignedPercent(p.roe)})</span>}
          </td>
        </BotRow>
      ))}
    </BotTable>
  );
}

/** The bot's closed positions with their net PnL, newest first. */
export function BotTradesTable({ trades }: { trades: readonly SignalBotTrade[] }) {
  if (trades.length === 0) return <Empty>No closed bot trades yet.</Empty>;
  return (
    <BotTable headers={['Closed', 'Symbol', 'Side', 'Exit', 'Entry', 'Exit price', 'Net PnL']}>
      {trades.map((t) => (
        <BotRow key={`${t.symbol}-${t.closedAt}`}>
          <td className={TD}>{formatWhen(t.closedAt)}</td>
          <td className={TD}>
            {t.symbol} <span className="text-[var(--color-text-dim)]">{t.leverage}×</span>
          </td>
          <td className={`${TD} ${directionClass(t.direction)}`}>
            {t.direction === 'UP' ? 'Long' : 'Short'} {t.timeframe}
          </td>
          <td className={TD}>{BOT_CLOSE_KIND_TEXT[t.closeKind]}</td>
          <td className={TD}>{formatPrice(t.entryPrice)}</td>
          <td className={TD}>{formatPrice(t.exitPrice)}</td>
          <td className={`${TD} ${signedClass(t.netPnl)}`}>{formatQuote(t.netPnl, true)} USDT</td>
        </BotRow>
      ))}
    </BotTable>
  );
}
