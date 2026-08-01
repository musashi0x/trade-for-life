'use client';

import type { Alert } from '@/types';
import { describeAlert } from '@/lib/alerts/alertEngine';
import { tradingViewUrl } from '@/lib/scanner/results';

export function AlertFeed({ alerts, onClear }: { alerts: Alert[]; onClear: () => void }) {
  return (
    <section className="rounded border border-[var(--color-border-subtle)]">
      <div className="flex items-center justify-between border-b border-[var(--color-border-subtle)] px-3 py-2">
        <h2 className="font-medium">Alerts ({alerts.length})</h2>
        <button
          type="button"
          onClick={onClear}
          disabled={alerts.length === 0}
          className="text-xs text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] disabled:opacity-40"
        >
          Clear
        </button>
      </div>

      {alerts.length === 0 ? (
        <p className="px-3 py-4 text-sm text-[var(--color-text-muted)]">
          No alerts yet this session.
        </p>
      ) : (
        <ul className="max-h-96 divide-y divide-[var(--color-border-subtle)] overflow-y-auto">
          {alerts.map((alert) => (
            <li key={alert.id} className="px-3 py-2 text-sm">
              <a
                href={tradingViewUrl(alert.symbol, alert.timeframe)}
                target="_blank"
                rel="noopener noreferrer"
                className="hover:underline"
              >
                <span
                  className={
                    alert.direction === 'UP'
                      ? 'text-[var(--color-up)]'
                      : 'text-[var(--color-down)]'
                  }
                  aria-hidden="true"
                >
                  {alert.direction === 'UP' ? '▲' : '▼'}
                </span>{' '}
                {describeAlert(alert)}
              </a>
              <div className="text-xs text-[var(--color-text-muted)]">
                <span className="tabular">{new Date(alert.firedAt).toLocaleTimeString()}</span>
                {alert.suppressed && (
                  <span className="ml-2 text-[var(--color-warn)]">
                    suppressed ({alert.suppressedReason})
                  </span>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
