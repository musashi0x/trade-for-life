'use client';

import type { ReactNode } from 'react';
import type { SignalBotTradesResponse } from '@trade-for-life/contracts';
import { formatQuote } from '@/lib/paper/decimal';
import { divFloor, parseFixed, toPlain } from '@/lib/trade/fixed';
import { signedClass } from './BotTables';

/** One headline figure with a smaller line under it. */
export function StatTile({
  label,
  value,
  sub,
  valueClass = 'text-[var(--color-text-primary)]',
}: {
  label: string;
  value: ReactNode;
  sub?: ReactNode;
  valueClass?: string;
}) {
  return (
    <div className="min-w-0">
      <dt className="text-[12px] text-[var(--color-text-dim)]">{label}</dt>
      <dd className={`mt-1 truncate text-[16px] font-semibold tabular-nums ${valueClass}`}>
        {value}
      </dd>
      {sub && <dd className="text-[11px] tabular-nums text-[var(--color-text-dim)]">{sub}</dd>}
    </div>
  );
}

export function StatGrid({ children }: { children: ReactNode }) {
  return <dl className="grid grid-cols-2 gap-3 sm:grid-cols-4">{children}</dl>;
}

/** Realized and unrealized PnL, win rate and average trade of the live bot. */
export function BotSummary({
  open,
  trades,
}: {
  /** The bot's open positions: how many, and their summed unrealized PnL. */
  open: { count: number; pnl: string };
  trades: SignalBotTradesResponse | null;
}) {
  const s = trades?.summary;
  const net = parseFixed(s?.netPnl);
  const average =
    s && s.trades > 0 && net ? toPlain(divFloor(net, parseFixed(String(s.trades))!, 4)) : null;
  return (
    <StatGrid>
      <StatTile
        label="Realized PnL"
        value={s ? `${formatQuote(s.netPnl, true)} USDT` : '—'}
        valueClass={signedClass(s?.netPnl)}
        sub={s && `after ${formatQuote(s.fees)} USDT fees`}
      />
      <StatTile
        label="Unrealized PnL"
        value={`${formatQuote(open.pnl, true)} USDT`}
        valueClass={signedClass(open.pnl)}
        sub={`${open.count} open position${open.count === 1 ? '' : 's'}`}
      />
      <StatTile
        label="Win rate"
        value={s && s.trades > 0 ? `${Math.round((s.wins / s.trades) * 100)}%` : '—'}
        sub={s && `${s.wins} of ${s.trades} closed`}
      />
      <StatTile
        label="Average trade"
        value={average ? `${formatQuote(average, true)} USDT` : '—'}
        valueClass={signedClass(average)}
        sub="net, per closed trade"
      />
    </StatGrid>
  );
}
