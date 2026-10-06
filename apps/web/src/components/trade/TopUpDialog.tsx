'use client';

import { useRef, useState } from 'react';
import { Dialog } from 'radix-ui';
import type { PaperAccount } from '@trade-for-life/contracts';
import type { PaperClient } from '@/lib/api/paperClient';
import { formatQuote, isDecimalInput } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import { ZERO, compareDecimal, isPositive, minDecimal, parseFixed } from '@/lib/trade/fixed';
import { QUOTE_DECIMALS, clampInputDecimals } from '@/lib/trade/orderMath';
import { DIALOG_CONTENT, DIALOG_OVERLAY, SECONDARY_BUTTON } from './ResetAccountDialog';
import { TradeField } from './TradeField';

const PRESETS = ['1000', '5000', '10000', '50000'] as const;

/**
 * Adds virtual USDT to the free balance (`POST /v1/paper/account/deposit`).
 *
 * The most one top-up can add is the smaller of the per-request cap and what is left under the
 * account cap this epoch, both from the account response; the dialog shows that figure and
 * disables anything above it. A top-up never counts as profit: the server raises equity and net
 * deposits together, so total PnL is unchanged. One `clientRef` per draft amount makes a retry
 * after a lost response credit at most once.
 */
export function TopUpDialog({
  account,
  client,
  onDeposited,
}: {
  account: PaperAccount | null;
  client: PaperClient | null;
  onDeposited: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [amount, setAmount] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const draft = useRef<{ amount: string; clientRef: string } | null>(null);

  const allowance = account ? minDecimal(account.topupMax, account.depositRemaining) : null;
  const canAdd = allowance !== null && isPositive(parseFixed(allowance) ?? ZERO);
  const over = allowance !== null && amount !== '' && compareDecimal(amount, allowance) > 0;
  const valid = isDecimalInput(amount) && isPositive(parseFixed(amount) ?? ZERO);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!client || submitting || !valid || over) return;
    if (draft.current?.amount !== amount) {
      draft.current = { amount, clientRef: crypto.randomUUID() };
    }
    setSubmitting(true);
    setError(null);
    try {
      await client.deposit({ amount, clientRef: draft.current.clientRef });
      draft.current = null;
      setOpen(false);
      setAmount('');
      onDeposited();
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        if (submitting) return;
        setOpen(next);
        setError(null);
      }}
    >
      <Dialog.Trigger asChild>
        <button
          type="button"
          disabled={!account || !client}
          className="rounded bg-[var(--color-desk-field)] px-3 py-1.5 text-[12px] font-semibold text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
        >
          Top up
        </button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className={DIALOG_OVERLAY} />
        <Dialog.Content className={DIALOG_CONTENT}>
          <Dialog.Title className="text-[15px] font-semibold text-[var(--color-text-primary)]">
            Add virtual USDT
          </Dialog.Title>
          <Dialog.Description className="mt-2 text-[13px] leading-relaxed text-[var(--color-text-secondary)]">
            Top-ups raise your free balance without counting as profit, so total PnL stays where it
            is.{' '}
            {allowance !== null &&
              (canAdd
                ? `You can add up to ${formatQuote(allowance)} USDT.`
                : 'This account has reached its top-up limit. A reset restores it.')}
          </Dialog.Description>

          <form onSubmit={submit} noValidate className="mt-4 flex flex-col gap-3">
            <div className="grid grid-cols-4 gap-1.5" role="group" aria-label="Preset amounts">
              {PRESETS.map((p) => {
                const tooBig = allowance === null || compareDecimal(p, allowance) > 0;
                const active = amount === p;
                return (
                  <button
                    key={p}
                    type="button"
                    disabled={tooBig}
                    aria-pressed={active}
                    onClick={() => {
                      setAmount(p);
                      setError(null);
                    }}
                    className={`rounded border py-1.5 text-[12px] tabular-nums focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:cursor-not-allowed disabled:opacity-40 ${
                      active
                        ? 'border-[var(--color-warn)] text-[var(--color-text-primary)]'
                        : 'border-[var(--color-desk-border)] text-[var(--color-text-secondary)] hover:border-[var(--color-border-focus)]'
                    }`}
                  >
                    {formatQuote(p).replace(/\.00$/, '')}
                  </button>
                );
              })}
            </div>
            <TradeField
              label="Amount"
              unit="USDT"
              value={amount}
              onChange={(v) => {
                setAmount(clampInputDecimals(v, QUOTE_DECIMALS));
                setError(null);
              }}
              placeholder="0.00"
              invalid={over}
              disabled={!canAdd}
            />
            <div aria-live="polite" className="min-h-4 text-[12px]">
              {over && allowance !== null ? (
                <p className="text-[var(--color-ask)]">
                  That is more than you can add. The most is {formatQuote(allowance)} USDT.
                </p>
              ) : error ? (
                <p role="alert" className="text-[var(--color-ask)]">
                  {error}
                </p>
              ) : null}
            </div>
            <div className="flex justify-end gap-2">
              <Dialog.Close asChild>
                <button type="button" disabled={submitting} className={SECONDARY_BUTTON}>
                  Cancel
                </button>
              </Dialog.Close>
              <button
                type="submit"
                disabled={!client || submitting || !valid || over || !canAdd}
                className="rounded bg-[var(--color-bid)] px-3 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
              >
                {submitting ? 'Adding…' : valid ? `Add ${formatQuote(amount)} USDT` : 'Add USDT'}
              </button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
