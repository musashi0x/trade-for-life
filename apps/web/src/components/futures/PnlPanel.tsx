'use client';

import { useEffect, useState } from 'react';
import type { PaperFuturesAccount, PaperFuturesEquityPoint } from '@trade-for-life/contracts';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { useNow } from '@/hooks/useNow';
import { EquitySparkline } from '@/components/paper/EquitySparkline';
import { decimalSign, formatQuote } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import { formatSignedPercent } from '@/lib/futures/display';
import { cumulativePnl, periodPnl, periodStart } from '@/lib/futures/pnl';

const PERIODS = [
  { label: "Today's PnL", days: 1 },
  { label: '7D PnL', days: 7 },
  { label: '30D PnL', days: 30 },
] as const;
const RANGES = [7, 30] as const;
/** Fetch a little before the 30-day start so the snapshot at the boundary is included. */
const SLACK_MS = 2 * 3_600_000;

function tone(value: string): string {
  const sign = decimalSign(value);
  return sign > 0 ? 'text-[var(--color-bid)]' : sign < 0 ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]';
}

/**
 * Binance-style PnL analysis for the futures wallet: today, 7-day and 30-day PnL in UTC calendar
 * days, and the cumulative PnL curve. Periods are measured from the hourly equity snapshots to
 * the live `totalPnl`, so transfers never count as profit.
 */
export function PnlPanel({ account, client }: { account: PaperFuturesAccount | null; client: PaperFuturesClient | null }) {
  const [points, setPoints] = useState<PaperFuturesEquityPoint[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [range, setRange] = useState<(typeof RANGES)[number]>(7);
  const now = useNow(true, 60_000);

  // Snapshots are hourly, so one fetch per opening of the tab is enough.
  useEffect(() => {
    if (!client) return;
    let live = true;
    client
      .getEquity({ from: new Date(periodStart(Date.now(), 30) - SLACK_MS).toISOString() })
      .then((r) => live && setPoints(r.points))
      .catch((err) => live && setError(describePaperError(err)));
    return () => {
      live = false;
    };
  }, [client]);

  if (error) return <p className="px-3 py-6 text-center text-[12px] text-[var(--color-ask)]">{error}</p>;
  if (!account || !points) return <p className="px-3 py-6 text-center text-[12px] text-[var(--color-text-dim)]">Loading…</p>;

  return (
    <div className="flex flex-col gap-3 px-3 py-3">
      <dl className="grid grid-cols-3 gap-3">
        {PERIODS.map(({ label, days }) => {
          const p = periodPnl(points, periodStart(now, days), account);
          return (
            <div key={label}>
              <dt className="text-[12px] text-[var(--color-text-dim)]">{label}</dt>
              <dd className={`mt-1 text-[16px] font-semibold tabular-nums ${tone(p.pnl)}`}>{formatQuote(p.pnl, true)} USDT</dd>
              <dd className={`text-[12px] tabular-nums ${tone(p.pnl)}`}>{p.fraction ? formatSignedPercent(p.fraction) : '—'}</dd>
            </div>
          );
        })}
      </dl>
      <div>
        <div className="mb-1 flex items-center justify-between">
          <span className="text-[12px] text-[var(--color-text-dim)]">Cumulative PnL (USDT)</span>
          <div role="group" aria-label="Range" className="flex gap-1">
            {RANGES.map((days) => (
              <button
                key={days}
                type="button"
                aria-pressed={range === days}
                onClick={() => setRange(days)}
                className="rounded px-2 py-0.5 text-[12px] text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] aria-pressed:bg-[var(--color-desk-field)] aria-pressed:text-[var(--color-text-primary)]"
              >
                {days}D
              </button>
            ))}
          </div>
        </div>
        <EquitySparkline points={cumulativePnl(points, periodStart(now, range), account, now)} />
      </div>
      <p className="text-[11px] text-[var(--color-text-dim)]">
        Days start at 00:00 UTC. Percentages are PnL over the equity at the start of the period. Transfers are not PnL.
      </p>
    </div>
  );
}
