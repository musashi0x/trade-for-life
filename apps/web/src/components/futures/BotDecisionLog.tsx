'use client';

import { useState } from 'react';
import type { SignalBotDecision, SignalBotDecisionStatus } from '@trade-for-life/contracts';
import { BotDecisionsTable } from '@/components/futures/BotTables';
import { Segmented } from '@/components/ui/Segmented';
import type { useSignalBot } from '@/hooks/useSignalBot';

type LogFilter = 'ALL' | 'OPENED' | 'CLOSED' | 'SKIPPED' | 'FAILED';

/** Which statuses each log filter shows; a reversal opened a position, so it counts as opened. */
const FILTER_STATUSES: Record<Exclude<LogFilter, 'ALL'>, readonly SignalBotDecisionStatus[]> = {
  OPENED: ['OPENED', 'REVERSED'],
  CLOSED: ['CLOSED'],
  SKIPPED: ['SKIPPED'],
  FAILED: ['FAILED'],
};

function matches(d: SignalBotDecision, filter: LogFilter): boolean {
  return filter === 'ALL' || FILTER_STATUSES[filter].includes(d.status);
}

/**
 * The bot's decision log: a status filter with counts over the loaded pages, the table, and
 * "Load older decisions". Shared by the user's bot page and the admin user page.
 */
export function BotDecisionLog({ bot }: { bot: ReturnType<typeof useSignalBot> }) {
  const [filter, setFilter] = useState<LogFilter>('ALL');
  const shown = bot.decisions.filter((d) => matches(d, filter));
  const count = (f: LogFilter) => bot.decisions.filter((d) => matches(d, f)).length;
  const filters: { value: LogFilter; label: string }[] = (
    ['ALL', 'OPENED', 'CLOSED', 'SKIPPED', 'FAILED'] as const
  ).map((f) => ({
    value: f,
    label: `${f === 'ALL' ? 'All' : f[0] + f.slice(1).toLowerCase()} (${count(f)})`,
  }));

  return (
    <>
      <div className="overflow-x-auto px-3 pt-2">
        <Segmented label="Show decisions" value={filter} options={filters} onChange={setFilter} />
      </div>
      <BotDecisionsTable decisions={shown} />
      {bot.hasMore && (
        <div className="flex justify-center border-t border-[var(--color-desk-border)] p-2">
          <button
            type="button"
            onClick={() => void bot.loadMore()}
            disabled={bot.loadingMore}
            className="rounded px-3 py-1 text-[12px] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
          >
            {bot.loadingMore ? 'Loading…' : 'Load older decisions'}
          </button>
        </div>
      )}
    </>
  );
}
