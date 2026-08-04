'use client';

import { useEffect, useId, useRef, useState } from 'react';
import type { PersistedState, ScannerSettings, Timeframe } from '@/types';
import { TIMEFRAMES } from '@/lib/timeframes';
import { parseImport, serializeExport } from '@/lib/storage/persistence';
import { validateEmaPeriods } from '@/lib/indicators/trend';
import type { NotificationPermissionState } from '@/lib/alerts/delivery';
import { Select, type SelectOption } from '../ui/Select';

const inputClass =
  'w-28 rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface)] px-2 py-1 text-[12px] mono';

const anchorOptions: readonly SelectOption<Timeframe>[] = TIMEFRAMES.map((tf) => ({
  value: tf,
  label: tf,
}));

function Field({
  label,
  children,
  hint,
  // A `<label>` around a button-based control (the Select trigger) makes every click on the
  // caption open the popup, so those fields opt out and carry their name via `aria-label`.
  wrap: Wrap = 'label',
}: {
  label: string;
  children: React.ReactNode;
  hint?: string;
  wrap?: 'label' | 'div';
}) {
  return (
    <div className="text-[12px]">
      <Wrap className="flex items-center justify-between gap-3">
        <span className="text-[var(--color-text-muted)]">{label}</span>
        {children}
      </Wrap>
      {hint && <p className="mt-1 text-[10.5px] leading-snug text-[var(--color-text-faint)]">{hint}</p>}
    </div>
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
    <div className="mt-1 flex flex-wrap gap-1.5">
      {TIMEFRAMES.map((tf) => {
        const on = selected.includes(tf);
        return (
          <button
            key={tf}
            type="button"
            onClick={() => onToggle(tf)}
            aria-pressed={on}
            className={[
              'rounded border px-2 py-0.5 mono text-[11px]',
              on
                ? 'border-[var(--color-border-focus)] bg-[var(--color-surface-hover)] text-[var(--color-text-primary)]'
                : 'border-[var(--color-border-subtle)] text-[var(--color-text-ghost)]',
            ].join(' ')}
          >
            {tf}
          </button>
        );
      })}
    </div>
  );
}

/**
 * Settings as a modal overlay — matches the Workstation prototype so the three
 * columns stay free for triage / list / focus.
 */
export function SettingsModal({
  open,
  onClose,
  settings,
  permission,
  onChange,
  onEnableNotifications,
  onImport,
  exportState,
}: {
  open: boolean;
  onClose: () => void;
  settings: ScannerSettings;
  permission: NotificationPermissionState;
  onChange: (patch: Partial<ScannerSettings>) => void;
  onEnableNotifications: () => void;
  onImport: (state: PersistedState) => void;
  exportState: () => PersistedState;
}) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, onClose]);

  if (!open) return null;

  // Remount form when opened so draft fields start from current settings.
  return (
    <SettingsDialog
      key="settings-open"
      onClose={onClose}
      settings={settings}
      permission={permission}
      onChange={onChange}
      onEnableNotifications={onEnableNotifications}
      onImport={onImport}
      exportState={exportState}
    />
  );
}

function SettingsDialog({
  onClose,
  settings,
  permission,
  onChange,
  onEnableNotifications,
  onImport,
  exportState,
}: {
  onClose: () => void;
  settings: ScannerSettings;
  permission: NotificationPermissionState;
  onChange: (patch: Partial<ScannerSettings>) => void;
  onEnableNotifications: () => void;
  onImport: (state: PersistedState) => void;
  exportState: () => PersistedState;
}) {
  const titleId = useId();
  const fileRef = useRef<HTMLInputElement>(null);
  const [importError, setImportError] = useState<string | null>(null);
  const [periodsText, setPeriodsText] = useState(() => settings.emaPeriods.join(', '));
  const [periodsError, setPeriodsError] = useState<string | null>(null);

  const toggleTimeframe = (tf: Timeframe) => {
    const enabled = settings.enabledTimeframes.includes(tf);
    const next = enabled
      ? settings.enabledTimeframes.filter((t) => t !== tf)
      : [...settings.enabledTimeframes, tf];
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
    <div
      className="fixed inset-0 z-50 flex items-start justify-center overflow-y-auto bg-[var(--color-overlay)] p-4 pt-[8vh]"
      role="presentation"
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        className="w-full max-w-lg rounded border border-[var(--color-border-strong)] bg-[var(--color-surface)] shadow-[0_24px_64px_var(--color-modal-shadow)]"
        onClick={(e) => e.stopPropagation()}
      >
        <header className="flex items-center justify-between border-b border-[var(--color-border-subtle)] px-4 py-3">
          <div>
            <h2 id={titleId} className="text-[13px] font-semibold tracking-wide">
              SCANNER SETTINGS
            </h2>
            <p className="text-[10.5px] text-[var(--color-text-faint)]">
              changes take effect on the next scan cycle
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="text-[14px] text-[var(--color-text-ghost)] hover:text-[var(--color-text-primary)]"
            aria-label="Close settings"
          >
            ✕
          </button>
        </header>

        <div className="flex max-h-[70vh] flex-col gap-4 overflow-y-auto px-4 py-4">
          <section className="flex flex-col gap-3">
            <h3 className="text-[9px] font-semibold tracking-[0.12em] text-[var(--color-text-dim)]">
              RIBBON & FORMATION
            </h3>
            <div className="text-[12px]">
              <label className="flex items-center justify-between gap-3">
                <span className="text-[var(--color-text-muted)]">EMA ribbon</span>
                <input
                  type="text"
                  inputMode="numeric"
                  className="w-40 rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface)] px-2 py-1 text-[12px] mono"
                  value={periodsText}
                  onChange={(e) => commitPeriods(e.target.value)}
                />
              </label>
              <p className="mt-1 text-[10.5px] text-[var(--color-text-faint)]">
                Ascending, at least two. The first two are the trigger pair; the whole ribbon must
                line up before a trend counts.
              </p>
              {periodsError && (
                <p className="mt-1 text-[11px] text-[var(--color-down)]">{periodsError}</p>
              )}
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
          </section>

          <section className="flex flex-col gap-3">
            <h3 className="text-[9px] font-semibold tracking-[0.12em] text-[var(--color-text-dim)]">
              CONFIRMATION
            </h3>
            <div className="text-[12px]">
              <span className="text-[var(--color-text-muted)]">Timeframes scanned</span>
              <TimeframeToggles
                selected={settings.enabledTimeframes}
                onToggle={toggleTimeframe}
              />
            </div>
            <Field label="Frames to confirm">
              <input
                type="number"
                className={inputClass}
                value={settings.minAlignedTimeframes}
                min={1}
                max={settings.enabledTimeframes.length}
                onChange={(e) => onChange({ minAlignedTimeframes: Number(e.target.value) })}
              />
            </Field>
            <Field
              label="Anchor timeframe"
              wrap="div"
              hint="A confirmation must include at least one frame at or above the anchor. Without it, 5m and 15m would count as two agreeing timeframes on the same one-hour move."
            >
              <Select
                className="w-28 mono"
                label="Anchor timeframe"
                value={settings.anchorTimeframe}
                options={anchorOptions}
                onValueChange={(anchorTimeframe) => onChange({ anchorTimeframe })}
              />
            </Field>
          </section>

          <section className="flex flex-col gap-3">
            <h3 className="text-[9px] font-semibold tracking-[0.12em] text-[var(--color-text-dim)]">
              ALERTS
            </h3>
            <div className="text-[12px]">
              <span className="text-[var(--color-text-muted)]">Crossover alerts (watchlist)</span>
              <TimeframeToggles
                selected={settings.crossAlertTimeframes}
                onToggle={toggleCrossTimeframe}
              />
              <p className="mt-1 text-[10.5px] text-[var(--color-text-faint)]">
                Short frames close often enough to flood the feed, so 5m and 15m are off by default.
              </p>
            </div>
            <Field label="Alert cooldown (seconds)">
              <input
                type="number"
                className={inputClass}
                value={Math.round(settings.alertCooldownMs / 1000)}
                min={0}
                onChange={(e) => onChange({ alertCooldownMs: Number(e.target.value) * 1000 })}
              />
            </Field>
            <label className="flex items-center gap-2 text-[12px]">
              <input
                type="checkbox"
                checked={settings.alertsWatchlistOnly}
                onChange={(e) => onChange({ alertsWatchlistOnly: e.target.checked })}
              />
              Alert on watchlist symbols only
            </label>
            <label className="flex items-center gap-2 text-[12px]">
              <input
                type="checkbox"
                checked={settings.muted}
                onChange={(e) => onChange({ muted: e.target.checked })}
              />
              Mute alerts (still recorded in the feed)
            </label>
          </section>

          <section className="flex flex-col gap-3">
            <h3 className="text-[9px] font-semibold tracking-[0.12em] text-[var(--color-text-dim)]">
              DELIVERY
            </h3>
            <div className="text-[12px]">
              {permission === 'granted' ? (
                <span className="text-[var(--color-up)]">Browser notifications enabled</span>
              ) : permission === 'denied' ? (
                <span className="text-[var(--color-warn)]">
                  Notifications blocked in browser settings. Alerts appear only while this tab is
                  open.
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
            <div className="flex items-center gap-2 text-[12px]">
              <button
                type="button"
                onClick={handleExport}
                className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
              >
                Export JSON
              </button>
              <button
                type="button"
                onClick={() => fileRef.current?.click()}
                className="rounded border border-[var(--color-border-subtle)] px-2 py-1 hover:bg-[var(--color-surface-hover)]"
              >
                Import…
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
            {importError && <p className="text-[12px] text-[var(--color-down)]">{importError}</p>}
          </section>
        </div>

        <footer className="flex justify-end gap-2 border-t border-[var(--color-border-subtle)] px-4 py-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded border border-[var(--color-border-subtle)] px-3 py-1.5 text-[12px] text-[var(--color-text-muted)] hover:bg-[var(--color-surface-hover)]"
          >
            Close
          </button>
        </footer>
      </div>
    </div>
  );
}
