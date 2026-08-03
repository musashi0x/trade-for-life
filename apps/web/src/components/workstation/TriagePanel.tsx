'use client';

import { useMemo, useState } from 'react';
import type { Alert, AlertType } from '@/types';
import { describeAlert } from '@/lib/alerts/alertEngine';

const TYPE_SHORT: Record<AlertType, string> = {
  MTF_TREND: 'confirmed',
  EMA_CROSS: 'cross',
  EMA_TOUCH: 'touch',
};

const TYPE_LONG: Record<AlertType, string> = {
  MTF_TREND: 'multi-timeframe trend confirmed',
  EMA_CROSS: '7/25 cross on the last close',
  EMA_TOUCH: 'trigger pair converging (touch band)',
};

type AlertFilter = 'all' | 'confirmed' | 'cross' | 'touch';

const FILTERS: { id: AlertFilter; label: string; type?: AlertType }[] = [
  { id: 'all', label: 'ALL' },
  { id: 'confirmed', label: 'CONFIRMED', type: 'MTF_TREND' },
  { id: 'cross', label: 'CROSS', type: 'EMA_CROSS' },
  { id: 'touch', label: 'TOUCH', type: 'EMA_TOUCH' },
];

/**
 * Left column: alert-driven triage. Selecting an alert focuses the symbol in the
 * list and focus pane without leaving the workstation.
 */
export function TriagePanel({
  alerts,
  watchlist,
  onFocus,
  onToggleWatch,
  onClear,
  onDismiss,
}: {
  alerts: Alert[];
  watchlist: string[];
  onFocus: (symbol: string) => void;
  onToggleWatch: (symbol: string) => void;
  onClear: () => void;
  /** Optional per-alert dismiss (hides from feed only; does not erase delivery history). */
  onDismiss?: (id: string) => void;
}) {
  const [filter, setFilter] = useState<AlertFilter>('all');
  const [dismissed, setDismissed] = useState<Set<string>>(() => new Set());

  const visible = useMemo(() => {
    const type = FILTERS.find((f) => f.id === filter)?.type;
    return alerts.filter((a) => {
      if (dismissed.has(a.id)) return false;
      if (type && a.type !== type) return false;
      return true;
    });
  }, [alerts, filter, dismissed]);

  const dismiss = (id: string) => {
    setDismissed((prev) => new Set(prev).add(id));
    onDismiss?.(id);
  };

  return (
    <section className="flex h-full min-h-0 flex-col border-r border-[var(--color-border-subtle)] bg-[var(--color-panel)]">
      <header className="flex shrink-0 items-center gap-2 border-b border-[var(--color-border-subtle)] px-3 py-2">
        <h2 className="text-[11px] font-semibold tracking-[0.14em] text-[var(--color-text-muted)]">
          TRIAGE
        </h2>
        <span className="mono rounded bg-[var(--color-surface-hover)] px-1.5 py-0.5 text-[10px] text-[var(--color-text-muted)]">
          {visible.length}
        </span>
        <button
          type="button"
          onClick={onClear}
          disabled={alerts.length === 0}
          className="ml-auto text-[10px] text-[var(--color-text-ghost)] hover:text-[var(--color-text-primary)] disabled:opacity-40"
        >
          clear all
        </button>
      </header>

      <div className="flex shrink-0 gap-0 border-b border-[var(--color-border-subtle)] px-2 py-1.5">
        {FILTERS.map((f) => {
          const active = filter === f.id;
          return (
            <button
              key={f.id}
              type="button"
              onClick={() => setFilter(f.id)}
              className={[
                'rounded px-2 py-1 text-[10px] mono',
                active
                  ? 'bg-[var(--color-surface-hover)] text-[var(--color-text-primary)]'
                  : 'text-[var(--color-text-ghost)] hover:text-[var(--color-text-muted)]',
              ].join(' ')}
            >
              {f.label}
            </button>
          );
        })}
      </div>

      <ul className="min-h-0 flex-1 overflow-y-auto">
        {visible.length === 0 ? (
          <li className="px-3 py-6 text-[11px] leading-relaxed text-[var(--color-text-faint)]">
            {alerts.length === 0
              ? 'Nothing in this filter. Confirmed alerts need two agreeing timeframes with one at or above 1h.'
              : 'Nothing matches this filter.'}
          </li>
        ) : (
          visible.map((alert) => {
            const watched = watchlist.includes(alert.symbol);
            const where =
              alert.timeframes.length > 0
                ? alert.timeframes.join(alert.type === 'MTF_TREND' ? '+' : ' ')
                : '—';

            return (
              <li
                key={alert.id}
                className="border-b border-[var(--color-hairline)] px-3 py-2 hover:bg-[var(--color-row-hover)]"
              >
                <div className="flex items-start gap-2">
                  <span
                    className={
                      alert.direction === 'UP'
                        ? 'text-[var(--color-up)]'
                        : 'text-[var(--color-down)]'
                    }
                    aria-hidden="true"
                  >
                    {alert.direction === 'UP' ? '▲' : '▼'}
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="flex items-baseline gap-2">
                      <button
                        type="button"
                        onClick={() => onFocus(alert.symbol)}
                        className="mono text-[12px] font-semibold text-[var(--color-text-primary)] hover:underline"
                      >
                        {alert.symbol.replace(/USDT$/, '')}
                      </button>
                      <span className="mono text-[10px] text-[var(--color-text-faint)]">
                        {where}
                      </span>
                      <span className="ml-auto mono text-[10px] text-[var(--color-text-faint)]">
                        {new Date(alert.firedAt).toLocaleTimeString(undefined, {
                          hour: '2-digit',
                          minute: '2-digit',
                        })}
                      </span>
                    </div>
                    <p className="mt-0.5 text-[11px] text-[var(--color-text-dim)]">
                      {TYPE_LONG[alert.type]}
                      {alert.type === 'EMA_CROSS' && alert.withStructure === false && (
                        <span className="ml-1 text-[var(--color-warn)]">· counter-trend</span>
                      )}
                      {alert.suppressed && (
                        <span className="ml-1 text-[var(--color-warn)]">
                          · suppressed ({alert.suppressedReason})
                        </span>
                      )}
                    </p>
                    <div className="mt-1.5 flex gap-1">
                      <button
                        type="button"
                        onClick={() => onFocus(alert.symbol)}
                        className="rounded bg-[var(--color-surface-hover)] px-2 py-0.5 text-[10px] text-[var(--color-text-primary)] hover:bg-[var(--color-border-subtle)]"
                      >
                        focus
                      </button>
                      <button
                        type="button"
                        onClick={() => onToggleWatch(alert.symbol)}
                        className="rounded border border-[var(--color-border-subtle)] px-2 py-0.5 text-[10px] text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)]"
                      >
                        {watched ? 'unwatch' : 'watch'}
                      </button>
                      <button
                        type="button"
                        onClick={() => dismiss(alert.id)}
                        className="rounded border border-[var(--color-border-subtle)] px-2 py-0.5 text-[10px] text-[var(--color-text-ghost)] hover:text-[var(--color-text-muted)]"
                      >
                        dismiss
                      </button>
                    </div>
                  </div>
                </div>
                <span className="sr-only">
                  {TYPE_SHORT[alert.type]}: {describeAlert(alert)}
                </span>
              </li>
            );
          })
        )}
      </ul>
    </section>
  );
}
