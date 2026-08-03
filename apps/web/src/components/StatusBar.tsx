'use client';

import type { DegradedSubsystem, ScanProgress } from '@/types';
import type { ApiClientState } from '@/lib/api/marketData';
import type { ScanFreshness } from '@/lib/api/scanClient';
import type { ConnectionStatus } from '@/lib/binance/klineStream';

function relativeTime(timestamp: number | null): string {
  if (timestamp === null) return 'never';
  const seconds = Math.round((Date.now() - timestamp) / 1000);
  if (seconds < 60) return `${seconds}s ago`;
  return `${Math.round(seconds / 60)}m ago`;
}

const connectionLabel: Record<ConnectionStatus, string> = {
  idle: 'No live streams',
  connecting: 'Connecting…',
  open: 'Live',
  reconnecting: 'Reconnecting…',
  closed: 'Disconnected',
};

/** What a degraded backend subsystem means for the data on screen. */
const degradedLabel: Record<DegradedSubsystem, string> = {
  weight_budget: 'shared request budget',
  kline_cache: 'candle cache',
};

export function StatusBar({
  progress,
  universeSize,
  api,
  serverScan,
  connection,
  errorCount,
  onPause,
  onResume,
}: {
  progress: ScanProgress;
  universeSize: number;
  api: ApiClientState | null;
  /** Freshness of the backend's shared results, or null when it is not being read. */
  serverScan: ScanFreshness | null;
  connection: ConnectionStatus;
  errorCount: number;
  onPause: () => void;
  onResume: () => void;
}) {
  const scanning = progress.phase === 'scanning';
  const paused = progress.phase === 'paused';

  // Two different backoffs, and the distinction matters to a user: the backend is being
  // rate limited by Binance, or this browser is being rate limited by the backend.
  const upstream = api?.upstream ?? null;
  const clientBackoffUntil = api?.backoffUntil ?? null;
  const budget = upstream?.budget ?? null;
  const degraded = upstream?.degraded ?? [];

  return (
    <section className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface-raised)] px-3 py-2 text-sm">
      <button
        type="button"
        onClick={paused ? onResume : onPause}
        className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
      >
        {paused ? 'Resume scan' : 'Pause scan'}
      </button>

      <span className="text-[var(--color-text-muted)]">
        {scanning
          ? `Scanning ${progress.processed}/${progress.total}`
          : `Last scan ${relativeTime(progress.lastCompletedAt)}`}
      </span>

      <span className="text-[var(--color-text-muted)]">{universeSize} pairs</span>

      <span
        className={
          connection === 'open' ? 'text-[var(--color-up)]' : 'text-[var(--color-text-muted)]'
        }
      >
        ● {connectionLabel[connection]}
      </span>

      {budget && (
        <span
          className={
            upstream?.rateLimited ? 'text-[var(--color-warn)]' : 'text-[var(--color-text-muted)]'
          }
        >
          Weight {budget.usedWeight}/{budget.ceiling}
          {api && api.queued > 0 && ` · ${api.queued} queued`}
        </span>
      )}

      {upstream?.rateLimited && budget && budget.backoffUntil > 0 && (
        <span className="text-[var(--color-warn)]">
          Exchange rate limited — resuming at{' '}
          {new Date(budget.backoffUntil).toLocaleTimeString()}
        </span>
      )}

      {clientBackoffUntil !== null && (
        <span className="text-[var(--color-warn)]">
          Request limit reached — retrying at{' '}
          {new Date(clientBackoffUntil).toLocaleTimeString()}
        </span>
      )}

      {serverScan && serverScan.staleRows > 0 && (
        // Stale means the worker has stopped keeping these rows level with the candle
        // clock. Saying how many beats a bare "stale", which leaves a user unable to tell
        // one lagging pair from a stopped scan.
        <span className="text-[var(--color-warn)]">
          {serverScan.staleRows} of {serverScan.rows} server rows stale
        </span>
      )}

      {degraded.length > 0 && (
        // Data is still correct, just fetched the expensive way. Saying which subsystem
        // beats a bare "degraded" that leaves a user guessing whether to trust the rows.
        <span className="text-[var(--color-warn)]">
          Degraded: {degraded.map((name) => degradedLabel[name] ?? name).join(', ')}
        </span>
      )}

      {!scanning && progress.lastCompletedAt !== null && (
        // Without these an empty table reads as a broken scan rather than as a quiet
        // market, which is the common case once a trend needs the whole ribbon to line up.
        <span className="text-[var(--color-text-muted)]">
          {progress.excludedNotForming} not forming · {progress.excludedInsufficientHistory} short
          history
        </span>
      )}

      {(progress.errored > 0 || errorCount > 0) && (
        <span className="text-[var(--color-down)]">
          {progress.errored} symbol{progress.errored === 1 ? '' : 's'} failed this cycle
        </span>
      )}
    </section>
  );
}
