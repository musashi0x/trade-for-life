'use client';

import { useState } from 'react';
import { AlertDialog } from 'radix-ui';
import {
  DIALOG_CONTENT,
  DIALOG_OVERLAY,
  SECONDARY_BUTTON,
} from '@/components/trade/ResetAccountDialog';

const DANGER_BUTTON =
  'rounded bg-[var(--color-ask)] px-3 py-1.5 text-[13px] font-semibold text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

/**
 * Confirms a destructive admin action by having the admin type the user's email (or id when
 * the user has none), so a slip on the wrong row cannot reset or ban someone.
 */
export function ConfirmDialog({
  trigger,
  title,
  description,
  confirmText,
  actionLabel,
  onConfirm,
  disabled,
}: {
  trigger: string;
  title: string;
  description: string;
  /** What the admin must type to enable the action. */
  confirmText: string;
  actionLabel: string;
  /** Resolves to null on success, or to the message to show. */
  onConfirm: () => Promise<string | null>;
  disabled?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [typed, setTyped] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  return (
    <AlertDialog.Root
      open={open}
      onOpenChange={(next) => {
        if (busy) return;
        setOpen(next);
        setTyped('');
        setError(null);
      }}
    >
      <AlertDialog.Trigger asChild>
        <button type="button" disabled={disabled} className={SECONDARY_BUTTON}>
          {trigger}
        </button>
      </AlertDialog.Trigger>
      <AlertDialog.Portal>
        <AlertDialog.Overlay className={DIALOG_OVERLAY} />
        <AlertDialog.Content className={DIALOG_CONTENT}>
          <AlertDialog.Title className="text-[15px] font-semibold text-[var(--color-text-primary)]">
            {title}
          </AlertDialog.Title>
          <AlertDialog.Description className="mt-2 text-[13px] leading-relaxed text-[var(--color-text-secondary)]">
            {description}
          </AlertDialog.Description>
          <label className="mt-4 block text-[12px] text-[var(--color-text-dim)]">
            Type <span className="font-mono text-[var(--color-text-primary)]">{confirmText}</span>{' '}
            to confirm
            <input
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              autoComplete="off"
              spellCheck={false}
              className="mt-1 block w-full rounded border border-[var(--color-border-subtle)] bg-[var(--color-desk-field)] px-2 py-1.5 text-[13px] text-[var(--color-text-primary)] outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            />
          </label>
          <div aria-live="polite" className="min-h-4">
            {error && (
              <p role="alert" className="mt-3 text-[13px] text-[var(--color-ask)]">
                {error}
              </p>
            )}
          </div>
          <div className="mt-4 flex justify-end gap-2">
            <AlertDialog.Cancel asChild>
              <button type="button" disabled={busy} className={SECONDARY_BUTTON}>
                Cancel
              </button>
            </AlertDialog.Cancel>
            <button
              type="button"
              disabled={busy || typed.trim() !== confirmText}
              className={DANGER_BUTTON}
              onClick={async () => {
                setBusy(true);
                setError(null);
                const failure = await onConfirm();
                setBusy(false);
                if (failure) setError(failure);
                else setOpen(false);
              }}
            >
              {busy ? 'Working…' : actionLabel}
            </button>
          </div>
        </AlertDialog.Content>
      </AlertDialog.Portal>
    </AlertDialog.Root>
  );
}
