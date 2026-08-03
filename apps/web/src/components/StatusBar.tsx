'use client';

import type { ScanProgress } from '@/types';
import type { RateLimitState } from '@/lib/binance/rateLimiter';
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

export function StatusBar({
  progress,
  universeSize,
  rateLimit,
  connection,
  errorCount,
  onPause,
  onResume,
}: {
  progress: ScanProgress;
  universeSize: number;
  rateLimit: RateLimitState | null;
  connection: ConnectionStatus;
  errorCount: number;
  onPause: () => void;
  onResume: () => void;
}) {
  const scanning = progress.phase === 'scanning';
  const paused = progress.phase === 'paused';
  const backingOff = rateLimit?.backoffUntil !== null && rateLimit?.backoffUntil !== undefined;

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

      {rateLimit && (
        <span
          className={backingOff ? 'text-[var(--color-warn)]' : 'text-[var(--color-text-muted)]'}
        >
          Weight {rateLimit.usedWeight}/{rateLimit.ceiling}
          {rateLimit.queued > 0 && ` · ${rateLimit.queued} queued`}
        </span>
      )}

      {backingOff && rateLimit?.backoffUntil && (
        <span className="text-[var(--color-warn)]">
          Rate limited — resuming at {new Date(rateLimit.backoffUntil).toLocaleTimeString()}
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
