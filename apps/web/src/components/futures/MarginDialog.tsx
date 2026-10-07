'use client';

import { useState } from 'react';
import { Dialog } from 'radix-ui';
import type { PaperFuturesPosition } from '@trade-for-life/contracts';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { formatQuote, isDecimalInput } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import { ZERO, isPositive, parseFixed } from '@/lib/trade/fixed';
import { QUOTE_DECIMALS, clampInputDecimals } from '@/lib/trade/orderMath';
import { DIALOG_CONTENT, DIALOG_OVERLAY, SECONDARY_BUTTON } from '@/components/trade/ResetAccountDialog';
import { TradeField } from '@/components/trade/TradeField';

/**
 * Adds isolated margin to a position from the free balance, or returns some to it. Adding moves
 * the liquidation price away; removing is refused by the server when it would leave less than
 * the initial margin at mark or put the position into liquidation.
 */
export function MarginDialog({
  position,
  available,
  client,
  onChanged,
}: {
  position: PaperFuturesPosition;
  available: string | null;
  client: PaperFuturesClient | null;
  onChanged: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [mode, setMode] = useState<'ADD' | 'REDUCE'>('ADD');
  const [amount, setAmount] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const valid = isDecimalInput(amount) && isPositive(parseFixed(amount) ?? ZERO);

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!client || submitting || !valid) return;
    setSubmitting(true);
    setError(null);
    try {
      await client.adjustMargin({ symbol: position.symbol, amount, type: mode });
      setOpen(false);
      setAmount('');
      onChanged();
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
          className="rounded px-1.5 py-0.5 text-[12px] text-[var(--color-accent)] hover:text-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
        >
          Margin
        </button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className={DIALOG_OVERLAY} />
        <Dialog.Content className={DIALOG_CONTENT}>
          <Dialog.Title className="text-[15px] font-semibold text-[var(--color-text-primary)]">
            Adjust margin · {position.symbol}
          </Dialog.Title>
          <Dialog.Description className="mt-2 text-[13px] leading-relaxed text-[var(--color-text-secondary)]">
            Isolated margin {formatQuote(position.isolatedMargin)} USDT
            {position.liquidationPrice ? `, liquidation near ${position.liquidationPrice}` : ''}.
          </Dialog.Description>
          <form onSubmit={submit} noValidate className="mt-4 flex flex-col gap-3">
            <div className="grid grid-cols-2 gap-1.5" role="radiogroup" aria-label="Add or remove">
              {(['ADD', 'REDUCE'] as const).map((m) => (
                <button
                  key={m}
                  type="button"
                  role="radio"
                  aria-checked={mode === m}
                  onClick={() => setMode(m)}
                  className={`rounded border py-1.5 text-[12px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                    mode === m
                      ? 'border-[var(--color-warn)] text-[var(--color-text-primary)]'
                      : 'border-[var(--color-desk-border)] text-[var(--color-text-secondary)]'
                  }`}
                >
                  {m === 'ADD' ? 'Add' : 'Remove'}
                </button>
              ))}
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
            />
            {mode === 'ADD' && available !== null && (
              <p className="text-[12px] text-[var(--color-text-dim)]">{formatQuote(available)} USDT free in the futures wallet.</p>
            )}
            <div aria-live="polite" className="min-h-4 text-[12px]">
              {error && (
                <p role="alert" className="text-[var(--color-ask)]">
                  {error}
                </p>
              )}
            </div>
            <div className="flex justify-end gap-2">
              <Dialog.Close asChild>
                <button type="button" disabled={submitting} className={SECONDARY_BUTTON}>
                  Cancel
                </button>
              </Dialog.Close>
              <button
                type="submit"
                disabled={!client || submitting || !valid}
                className="rounded bg-[var(--color-bid)] px-3 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
              >
                {submitting ? 'Saving…' : mode === 'ADD' ? 'Add margin' : 'Remove margin'}
              </button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
