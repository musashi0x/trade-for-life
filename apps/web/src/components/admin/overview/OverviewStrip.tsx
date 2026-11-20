'use client';

import type { AdminOverview } from '@trade-for-life/contracts';
import { Stat } from '@/components/admin/AdminShell';
import { decimalSign } from '@/lib/paper/decimal';
import { countText, pnlText } from '@/lib/admin/overview';

/** Totals across every user. `overview` is undefined while loading and null when it failed. */
export function OverviewStrip({ overview }: { overview: AdminOverview | null | undefined }) {
  const v = (pick: (o: AdminOverview) => number | null) =>
    overview === undefined ? '…' : countText(overview && pick(overview));
  const sign = decimalSign(overview?.botNetPnl);
  return (
    <dl className="mb-6 grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-6">
      <Stat
        label="Users"
        value={v((o) => o.users)}
        sub={overview ? `${countText(overview.withSettings)} with settings` : undefined}
      />
      <Stat label="Banned" value={v((o) => o.banned)} />
      <Stat label="Bots on" value={v((o) => o.botsEnabled)} />
      <Stat label="Open bot positions" value={v((o) => o.openBotPositions)} />
      <Stat label="Telegram linked" value={v((o) => o.telegramLinked)} />
      <Stat
        label="Bot PnL (retained)"
        value={overview === undefined ? '…' : overview ? pnlText(overview.botNetPnl) : '—'}
        sub={overview ? `${countText(overview.botTrades)} trades` : undefined}
        tone={sign > 0 ? 'good' : sign < 0 ? 'bad' : undefined}
        title="Realized PnL minus fees of closed bot trades still within SIGNALS_RETENTION"
      />
    </dl>
  );
}
