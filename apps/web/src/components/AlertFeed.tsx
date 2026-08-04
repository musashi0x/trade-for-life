'use client';

import { useState } from 'react';
import type { Alert, AlertType } from '@/types';
import { describeAlert } from '@/lib/alerts/alertEngine';
import { tradingViewUrl } from '@/lib/scanner/results';

const TYPE_LABEL: Record<AlertType, string> = {
  MTF_TREND: 'Multi-TF',
  EMA_CROSS: 'Cross',
  EMA_TOUCH: 'Touch',
};

/** The timeframe a feed entry should link a chart to: its own, or its shortest covered one. */
function chartTimeframe(alert: Alert): Alert['timeframes'][number] {
  return alert.timeframe ?? alert.timeframes[0] ?? '1h';
}

export function AlertFeed({ alerts, onClear }: { alerts: Alert[]; onClear: () => void }) {
  const [withStructureOnly, setWithStructureOnly] = useState(false);

  // Filters the feed only. Counter-structure crosses are still delivered and recorded —
  // they are the earliest reversal signal, so hiding is a view choice, not a rule.
  const visible = withStructureOnly
    ? alerts.filter((a) => a.type !== 'EMA_CROSS' || a.withStructure)
    : alerts;

  const hasCrossAlerts = alerts.some((a) => a.type === 'EMA_CROSS');

  return (
    <section className="rounded border border-[var(--color-border-subtle)]">
      <div className="flex items-center justify-between border-b border-[var(--color-border-subtle)] px-3 py-2">
        <h2 className="font-medium">Alerts ({visible.length})</h2>
        <button
          type="button"
          onClick={onClear}
          disabled={alerts.length === 0}
          className="text-xs text-[var(--color-text-muted)] hover:text-[var(--color-text-primary)] disabled:opacity-40"
        >
          Clear
        </button>
      </div>

      {hasCrossAlerts && (
        <label className="flex items-center gap-2 border-b border-[var(--color-border-subtle)] px-3 py-2 text-xs text-[var(--color-text-muted)]">
          <input
            type="checkbox"
            checked={withStructureOnly}
            onChange={(e) => setWithStructureOnly(e.target.checked)}
          />
          Hide crosses against the 100/200 trend
        </label>
      )}

      {visible.length === 0 ? (
        <p className="px-3 py-4 text-sm text-[var(--color-text-muted)]">
          {alerts.length === 0 ? 'No alerts yet this session.' : 'No alerts match this filter.'}
        </p>
      ) : (
        <ul className="max-h-96 divide-y divide-[var(--color-border-subtle)] overflow-y-auto">
          {visible.map((alert) => (
            <li key={alert.id} className="px-3 py-2 text-sm">
              <a
                href={tradingViewUrl(alert.symbol, chartTimeframe(alert))}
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
                <span className="rounded border border-[var(--color-border-subtle)] px-1 text-xs text-[var(--color-text-muted)]">
                  {TYPE_LABEL[alert.type]}
                </span>{' '}
                {describeAlert(alert)}
              </a>
              <div className="text-xs text-[var(--color-text-muted)]">
                <span className="tabular">{new Date(alert.firedAt).toLocaleTimeString()}</span>
                {alert.type === 'EMA_CROSS' && alert.withStructure === false && (
                  <span className="ml-2 text-[var(--color-warn)]">counter-trend</span>
                )}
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
