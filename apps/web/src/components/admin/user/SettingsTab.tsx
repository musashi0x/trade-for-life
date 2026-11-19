'use client';

import { useEffect, useState } from 'react';
import type { TelegramLinkStatus } from '@trade-for-life/contracts';
import { Section, formatDate } from '@/components/admin/AdminShell';
import { SECONDARY_BUTTON } from '@/components/trade/ResetAccountDialog';
import {
  ErrorLine,
  Off,
  Placeholder,
  Term,
  Terms,
  sectionResult,
  type Loaded,
  type UserClients,
} from './parts';

const FIELD =
  'block w-full rounded-md border border-[var(--color-border-subtle)] bg-[var(--color-desk-field)] px-3 py-2 font-mono text-[12px] text-[var(--color-text-primary)] outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]';

/** Scanner settings and watchlist editors, and Telegram status (unlink is in the page header). */
export function SettingsTab({
  clients,
  telegram,
  run,
}: {
  clients: UserClients;
  telegram: Loaded<TelegramLinkStatus>;
  /** Runs an audited write; resolves to null on success or the message to show. */
  run: (action: () => Promise<unknown>, done: string) => Promise<string | null>;
}) {
  const [error, setError] = useState<string | null>(null);
  const [settingsText, setSettingsText] = useState<Loaded<string>>(undefined);
  const [watchText, setWatchText] = useState<Loaded<string>>(undefined);

  useEffect(() => {
    let live = true;
    void Promise.all([
      sectionResult(clients.account.settings(), setError),
      sectionResult(clients.account.watchlist(), setError),
    ]).then(([s, w]) => {
      if (!live) return;
      setSettingsText(s ? JSON.stringify(s.settings, null, 2) : null);
      setWatchText(w ? w.symbols.join(', ') : null);
    });
    return () => {
      live = false;
    };
  }, [clients]);

  return (
    <div className="flex flex-col gap-4">
      <ErrorLine message={error} />
      <div className="grid gap-4 lg:grid-cols-2">
        <Section title="Watchlist">
          {watchText === undefined ? (
            <Placeholder />
          ) : watchText === null ? (
            <Off />
          ) : (
            <SaveableText
              label="Symbols, separated by commas"
              value={watchText}
              onChange={setWatchText}
              onSave={(text) =>
                run(
                  () =>
                    clients.account.replaceWatchlist(
                      text
                        .split(/[\s,]+/)
                        .map((s) => s.trim().toUpperCase())
                        .filter(Boolean),
                    ),
                  'Watchlist saved.',
                )
              }
            />
          )}
        </Section>

        <Section title="Telegram">
          {telegram === undefined ? (
            <Placeholder />
          ) : telegram === null ? (
            <Off />
          ) : (
            <Terms>
              <Term
                label="Linked"
                value={telegram.linked ? `Yes, chat ${telegram.chatIdMasked ?? ''}` : 'No'}
              />
              <Term label="Since" value={formatDate(telegram.linkedAt)} />
              <Term label="Directions set" value={String(telegram.watchlistDirectedCount)} />
            </Terms>
          )}
        </Section>
      </div>

      <Section title="Scanner settings">
        {settingsText === undefined ? (
          <Placeholder />
        ) : settingsText === null ? (
          <Off />
        ) : (
          <SaveableText
            label="Settings document (validated by the server like the user's own save)"
            value={settingsText}
            onChange={setSettingsText}
            rows={14}
            validate={(text) => {
              try {
                JSON.parse(text);
                return null;
              } catch {
                return 'Not valid JSON.';
              }
            }}
            onSave={(text) =>
              run(() => clients.account.saveSettings(JSON.parse(text)), 'Settings saved.')
            }
          />
        )}
      </Section>
    </div>
  );
}

function SaveableText({
  label,
  value,
  onChange,
  onSave,
  rows = 4,
  validate,
}: {
  label: string;
  value: string;
  onChange: (v: string) => void;
  onSave: (v: string) => Promise<string | null>;
  rows?: number;
  validate?: (v: string) => string | null;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        const invalid = validate?.(value) ?? null;
        if (invalid) {
          setError(invalid);
          return;
        }
        setBusy(true);
        setError(await onSave(value));
        setBusy(false);
      }}
    >
      <label className="block text-[12px] text-[var(--color-text-dim)]">
        {label}
        <textarea
          value={value}
          onChange={(e) => onChange(e.target.value)}
          rows={rows}
          spellCheck={false}
          className={`mt-1 ${FIELD}`}
        />
      </label>
      <div className="mt-2 flex items-center justify-between gap-2">
        <p role="alert" className="min-h-4 text-[12px] text-[var(--color-ask)]">
          {error}
        </p>
        <button type="submit" disabled={busy} className={SECONDARY_BUTTON}>
          {busy ? 'Saving…' : 'Save'}
        </button>
      </div>
    </form>
  );
}
