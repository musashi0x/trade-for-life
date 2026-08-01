'use client';

import { useRef, useState } from 'react';
import type { PersistedState, ScannerSettings, Timeframe } from '@/types';
import { TIMEFRAMES } from '@/lib/timeframes';
import { parseImport, serializeExport } from '@/lib/storage/persistence';
import type { NotificationPermissionState } from '@/lib/alerts/delivery';

const inputClass =
  'w-24 rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface)] px-2 py-1 text-sm';

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <label className="flex items-center justify-between gap-3 text-sm">
      <span className="text-[var(--color-text-muted)]">{label}</span>
      {children}
    </label>
  );
}

export function SettingsPanel({
  settings,
  permission,
  onChange,
  onEnableNotifications,
  onImport,
  exportState,
}: {
  settings: ScannerSettings;
  permission: NotificationPermissionState;
  onChange: (patch: Partial<ScannerSettings>) => void;
  onEnableNotifications: () => void;
  onImport: (state: PersistedState) => void;
  exportState: () => PersistedState;
}) {
  const fileRef = useRef<HTMLInputElement>(null);
  const [importError, setImportError] = useState<string | null>(null);

  const toggleTimeframe = (tf: Timeframe) => {
    const enabled = settings.enabledTimeframes.includes(tf);
    const next = enabled
      ? settings.enabledTimeframes.filter((t) => t !== tf)
      : [...settings.enabledTimeframes, tf];
    // At least one timeframe must stay on, otherwise the scan has nothing to do.
    if (next.length > 0) onChange({ enabledTimeframes: next });
  };

  const handleExport = () => {
    const blob = new Blob([serializeExport(exportState())], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = 'ema-scanner-watchlist.json';
    link.click();
    URL.revokeObjectURL(url);
  };

  const handleImport = async (file: File) => {
    const outcome = parseImport(await file.text());
    if (outcome.ok) {
      setImportError(null);
      onImport(outcome.state);
    } else {
      setImportError(outcome.message);
    }
  };

  return (
    <section className="flex flex-col gap-3 rounded border border-[var(--color-border-subtle)] p-3">
      <h2 className="font-medium">Settings</h2>

      <Field label="EMA fast">
        <input
          type="number"
          className={inputClass}
          value={settings.emaFastPeriod}
          min={2}
          max={400}
          onChange={(e) => onChange({ emaFastPeriod: Number(e.target.value) })}
        />
      </Field>

      <Field label="EMA slow">
        <input
          type="number"
          className={inputClass}
          value={settings.emaSlowPeriod}
          min={3}
          max={400}
          onChange={(e) => onChange({ emaSlowPeriod: Number(e.target.value) })}
        />
      </Field>

      <Field label="Formation window (candles)">
        <input
          type="number"
          className={inputClass}
          value={settings.formationWindow}
          min={1}
          max={100}
          onChange={(e) => onChange({ formationWindow: Number(e.target.value) })}
        />
      </Field>

      <Field label="Touch threshold (%)">
        <input
          type="number"
          className={inputClass}
          step={0.01}
          value={(settings.touchThreshold * 100).toFixed(2)}
          onChange={(e) => onChange({ touchThreshold: Number(e.target.value) / 100 })}
        />
      </Field>

      <Field label="Min 24h volume (USDT)">
        <input
          type="number"
          className={inputClass}
          step={1_000_000}
          value={settings.minQuoteVolume24h}
          onChange={(e) => onChange({ minQuoteVolume24h: Number(e.target.value) })}
        />
      </Field>

      <Field label="Alert cooldown (s)">
        <input
          type="number"
          className={inputClass}
          value={Math.round(settings.alertCooldownMs / 1000)}
          min={0}
          onChange={(e) => onChange({ alertCooldownMs: Number(e.target.value) * 1000 })}
        />
      </Field>

      <div className="text-sm">
        <span className="text-[var(--color-text-muted)]">Timeframes</span>
        <div className="mt-1 flex flex-wrap gap-2">
          {TIMEFRAMES.map((tf) => {
            const enabled = settings.enabledTimeframes.includes(tf);
            return (
              <button
                key={tf}
                type="button"
                onClick={() => toggleTimeframe(tf)}
                aria-pressed={enabled}
                className={[
                  'rounded border px-2 py-1 text-xs',
                  enabled
                    ? 'border-[var(--color-accent)] text-[var(--color-accent)]'
                    : 'border-[var(--color-border-subtle)] text-[var(--color-text-muted)]',
                ].join(' ')}
              >
                {tf}
              </button>
            );
          })}
        </div>
      </div>

      <label className="flex items-center gap-2 text-sm">
        <input
          type="checkbox"
          checked={settings.alertsWatchlistOnly}
          onChange={(e) => onChange({ alertsWatchlistOnly: e.target.checked })}
        />
        Alert on watchlist symbols only
      </label>

      <label className="flex items-center gap-2 text-sm">
        <input
          type="checkbox"
          checked={settings.muted}
          onChange={(e) => onChange({ muted: e.target.checked })}
        />
        Mute alerts (still recorded in the feed)
      </label>

      <div className="text-sm">
        {permission === 'granted' ? (
          <span className="text-[var(--color-up)]">Browser notifications enabled</span>
        ) : permission === 'denied' ? (
          <span className="text-[var(--color-warn)]">
            Notifications blocked in browser settings. Alerts appear only while this tab is open —
            this app has no sound channel.
          </span>
        ) : (
          <button
            type="button"
            onClick={onEnableNotifications}
            className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
          >
            Enable browser notifications
          </button>
        )}
      </div>

      <div className="flex items-center gap-2 text-sm">
        <button
          type="button"
          onClick={handleExport}
          className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
        >
          Export
        </button>
        <button
          type="button"
          onClick={() => fileRef.current?.click()}
          className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
        >
          Import
        </button>
        <input
          ref={fileRef}
          type="file"
          accept="application/json"
          className="hidden"
          onChange={(e) => {
            const file = e.target.files?.[0];
            if (file) void handleImport(file);
            e.target.value = '';
          }}
        />
      </div>

      {importError && <p className="text-sm text-[var(--color-down)]">{importError}</p>}
    </section>
  );
}
