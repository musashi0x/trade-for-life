'use client';

import { useRef, useState } from 'react';
import type { PersistedState, ScannerSettings, Timeframe } from '@/types';
import { TIMEFRAMES } from '@/lib/timeframes';
import { parseImport, serializeExport } from '@/lib/storage/persistence';
import { validateEmaPeriods } from '@/lib/indicators/trend';
import type { NotificationPermissionState } from '@/lib/alerts/delivery';
import { Select, type SelectOption } from './ui/Select';

const inputClass =
  'w-24 rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface)] px-2 py-1 text-sm';

const anchorOptions: readonly SelectOption<Timeframe>[] = TIMEFRAMES.map((tf) => ({
  value: tf,
  label: tf,
}));

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <label className="flex items-center justify-between gap-3 text-sm">
      <span className="text-[var(--color-text-muted)]">{label}</span>
      {children}
    </label>
  );
}

function TimeframeToggles({
  selected,
  onToggle,
}: {
  selected: readonly Timeframe[];
  onToggle: (tf: Timeframe) => void;
}) {
  return (
    <div className="mt-1 flex flex-wrap gap-2">
      {TIMEFRAMES.map((tf) => {
        const on = selected.includes(tf);
        return (
          <button
            key={tf}
            type="button"
            onClick={() => onToggle(tf)}
            aria-pressed={on}
            className={[
              'rounded border px-2 py-1 text-xs',
              on
                ? 'border-[var(--color-accent)] text-[var(--color-accent)]'
                : 'border-[var(--color-border-subtle)] text-[var(--color-text-muted)]',
            ].join(' ')}
          >
            {tf}
          </button>
        );
      })}
    </div>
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
  // The raw text is held locally so a half-typed period list does not reach the scanner.
  const [periodsText, setPeriodsText] = useState(settings.emaPeriods.join(', '));
  const [periodsError, setPeriodsError] = useState<string | null>(null);

  const toggleTimeframe = (tf: Timeframe) => {
    const enabled = settings.enabledTimeframes.includes(tf);
    const next = enabled
      ? settings.enabledTimeframes.filter((t) => t !== tf)
      : [...settings.enabledTimeframes, tf];
    // At least one timeframe must stay on, otherwise the scan has nothing to do.
    if (next.length > 0) onChange({ enabledTimeframes: next });
  };

  const toggleCrossTimeframe = (tf: Timeframe) => {
    const on = settings.crossAlertTimeframes.includes(tf);
    onChange({
      crossAlertTimeframes: on
        ? settings.crossAlertTimeframes.filter((t) => t !== tf)
        : [...settings.crossAlertTimeframes, tf],
    });
  };

  const commitPeriods = (text: string) => {
    setPeriodsText(text);

    const parsed = text
      .split(',')
      .map((part) => part.trim())
      .filter((part) => part.length > 0)
      .map(Number);

    if (parsed.some((n) => !Number.isFinite(n))) {
      setPeriodsError('Enter EMA periods as comma-separated numbers.');
      return;
    }

    const validation = validateEmaPeriods(parsed);
    setPeriodsError(validation.ok ? null : (validation.message ?? 'Invalid EMA periods.'));
    if (validation.ok) onChange({ emaPeriods: parsed });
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

      <div className="text-sm">
        <label className="flex items-center justify-between gap-3">
          <span className="text-[var(--color-text-muted)]">EMA ribbon</span>
          <input
            type="text"
            inputMode="numeric"
            className="w-40 rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface)] px-2 py-1 text-sm"
            value={periodsText}
            onChange={(e) => commitPeriods(e.target.value)}
          />
        </label>
        <p className="mt-1 text-xs text-[var(--color-text-muted)]">
          Ascending, at least two. The first two are the trigger pair used for crossovers and
          convergence; the whole ribbon must line up before a trend counts.
        </p>
        {periodsError && <p className="mt-1 text-xs text-[var(--color-down)]">{periodsError}</p>}
      </div>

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
        <TimeframeToggles selected={settings.enabledTimeframes} onToggle={toggleTimeframe} />
      </div>

      <Field label="Timeframes needed to confirm">
        <input
          type="number"
          className={inputClass}
          value={settings.minAlignedTimeframes}
          min={1}
          max={settings.enabledTimeframes.length}
          onChange={(e) => onChange({ minAlignedTimeframes: Number(e.target.value) })}
        />
      </Field>

      <div className="text-sm">
        {/* Not a <label>: the trigger is a button, and wrapping it would make the caption
            toggle the popup on every stray click in the settings column. */}
        <div className="flex items-center justify-between gap-3">
          <span className="text-[var(--color-text-muted)]">Anchor timeframe</span>
          <Select
            size="lg"
            className="w-24"
            value={settings.anchorTimeframe}
            options={anchorOptions}
            onValueChange={(anchorTimeframe) => onChange({ anchorTimeframe })}
            label="Anchor timeframe"
          />
        </div>
        <p className="mt-1 text-xs text-[var(--color-text-muted)]">
          A confirmation must include at least one timeframe this long or longer. Without it, 5m and
          15m — which line up on the same one-hour move — would count as two agreeing timeframes.
        </p>
      </div>

      <div className="text-sm">
        <span className="text-[var(--color-text-muted)]">Crossover alerts (watchlist)</span>
        <TimeframeToggles
          selected={settings.crossAlertTimeframes}
          onToggle={toggleCrossTimeframe}
        />
        <p className="mt-1 text-xs text-[var(--color-text-muted)]">
          Short timeframes close often enough to flood the feed, so 5m and 15m are off by default.
        </p>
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
