'use client';

import type { PaperFuturesAccount } from '@trade-for-life/contracts';
import { decimalSign, formatQuote } from '@/lib/paper/decimal';

function tone(value: string): string {
  const sign = decimalSign(value);
  return sign > 0 ? 'text-[var(--color-bid)]' : sign < 0 ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]';
}

/**
 * The account box under the order form, as on Binance: the futures wallet's margin balance,
 * wallet balance, unrealized and total PnL, and what is free to open with. All figures are the
 * server's. Transfers live in the page header.
 */
export function FuturesAccountPanel({ account }: { account: PaperFuturesAccount | null }) {
  const rows: [string, string | undefined, boolean][] = [
    ['Margin Balance', account?.equity, false],
    ['Wallet Balance', account?.walletBalance, false],
    ['Unrealized PNL', account?.unrealizedPnl, true],
    ['Total PNL', account?.totalPnl, true],
    ['Available', account?.availableBalance, false],
  ];
  return (
    <section aria-label="Futures account" className="border-t border-[var(--color-desk-border)] p-3">
      <h2 className="mb-2 text-[13px] font-semibold text-[var(--color-text-primary)]">Account</h2>
      <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1.5 text-[12px]">
        {rows.map(([label, value, signed]) => (
          <div key={label} className="contents">
            <dt className="text-[var(--color-text-dim)]">{label}</dt>
            <dd className={`text-right tabular-nums ${value && signed ? tone(value) : 'text-[var(--color-text-primary)]'}`}>
              {value ? `${formatQuote(value, signed)} USDT` : '—'}
            </dd>
          </div>
        ))}
      </dl>
      {account?.equityStale && (
        <p className="mt-2 text-[11px] text-[var(--color-warn)]">Some positions have no fresh mark.</p>
      )}
    </section>
  );
}
