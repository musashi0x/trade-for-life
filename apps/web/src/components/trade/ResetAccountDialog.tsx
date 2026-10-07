'use client';

import { useState } from 'react';
import { AlertDialog } from 'radix-ui';
import { formatQuote } from '@/lib/paper/decimal';

export const DIALOG_OVERLAY = 'fixed inset-0 z-50 bg-[var(--color-overlay)]';
export const DIALOG_CONTENT =
  'fixed left-1/2 top-[12vh] z-50 w-[min(26rem,calc(100vw-2rem))] -translate-x-1/2 rounded-md border border-[var(--color-desk-border)] bg-[var(--color-desk-panel)] p-5 shadow-[0_16px_48px_var(--color-modal-shadow)] focus:outline-none';
// Pair-header controls share one height and radius so the badge and buttons line up.
export const HEADER_BUTTON =
  'inline-flex h-7 min-w-[5rem] items-center justify-center gap-1.5 rounded-md border border-[var(--color-border-strong)] px-3 text-[12px] font-medium text-[var(--color-text-secondary)] transition-colors hover:border-[var(--color-border-focus)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:pointer-events-none disabled:opacity-50';
export const SIMULATED_BADGE =
  'inline-flex h-7 items-center gap-1.5 rounded-md border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-2.5 text-[11px] font-semibold uppercase tracking-[0.08em] text-[var(--color-warn)]';
export const SIMULATED_DOT = 'size-1.5 rounded-full bg-[var(--color-warn)]';
export const SECONDARY_BUTTON =
  'rounded border border-[var(--color-border-subtle)] px-3 py-1.5 text-[13px] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

/**
 * Confirms an account reset. It cancels every open order, clears positions and history, zeroes
 * top-ups, and restores the starting balance, so it asks first and names what comes back.
 */
export function ResetAccountDialog({
  startingBalance,
  onReset,
  disabled,
}: {
  startingBalance: string | null;
  /** Resolves to null when the reset went through, or to the message to show when it failed. */
  onReset: () => Promise<string | null>;
  disabled?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [resetting, setResetting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  return (
    <AlertDialog.Root
      open={open}
      onOpenChange={(next) => {
        if (resetting) return;
        setOpen(next);
        setError(null);
      }}
    >
      <AlertDialog.Trigger asChild>
        <button type="button" disabled={disabled} className={SECONDARY_BUTTON}>
          Reset account…
        </button>
      </AlertDialog.Trigger>
      <AlertDialog.Portal>
        <AlertDialog.Overlay className={DIALOG_OVERLAY} />
        <AlertDialog.Content className={DIALOG_CONTENT}>
          <AlertDialog.Title className="text-[15px] font-semibold text-[var(--color-text-primary)]">
            Reset the paper account?
          </AlertDialog.Title>
          <AlertDialog.Description className="mt-2 text-[13px] leading-relaxed text-[var(--color-text-secondary)]">
            This cancels every open order, clears positions and history, removes top-ups, and
            restores {startingBalance ? `${formatQuote(startingBalance)} USDT` : 'the starting balance'}.
            It cannot be undone.
          </AlertDialog.Description>
          {error && (
            <p role="alert" className="mt-3 text-[13px] text-[var(--color-ask)]">
              {error}
            </p>
          )}
          <div className="mt-5 flex justify-end gap-2">
            <AlertDialog.Cancel asChild>
              <button type="button" disabled={resetting} className={SECONDARY_BUTTON}>
                Keep my account
              </button>
            </AlertDialog.Cancel>
            <button
              type="button"
              disabled={resetting}
              onClick={async () => {
                setResetting(true);
                setError(null);
                const failure = await onReset();
                setResetting(false);
                if (failure) setError(failure);
                else setOpen(false);
              }}
              className="rounded bg-[var(--color-ask)] px-3 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
            >
              {resetting ? 'Resetting…' : 'Reset account'}
            </button>
          </div>
        </AlertDialog.Content>
      </AlertDialog.Portal>
    </AlertDialog.Root>
  );
}
