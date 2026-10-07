'use client';

import { useRef, useState } from 'react';
import { Dialog } from 'radix-ui';
import type { PaperFuturesAccount, PaperTransferType } from '@trade-for-life/contracts';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { formatQuote, isDecimalInput } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import { ZERO, compareDecimal, isPositive, parseFixed } from '@/lib/trade/fixed';
import { QUOTE_DECIMALS, clampInputDecimals } from '@/lib/trade/orderMath';
import { DIALOG_CONTENT, DIALOG_OVERLAY, SECONDARY_BUTTON } from '@/components/trade/ResetAccountDialog';
import { TradeField } from '@/components/trade/TradeField';

/**
 * Moves USDT between the spot paper account and the futures wallet
 * (`POST /v1/paper/futures/transfer`). Each side's free balance comes from the futures account
 * response, so the dialog needs no second request. One `clientRef` per draft (direction and
 * amount) makes a retry after a lost response move the money at most once. A transfer is never
 * a gain or a loss: both wallets net it out of their PnL.
 */
export function TransferDialog({
  account,
  client,
  onTransferred,
}: {
  account: PaperFuturesAccount | null;
  client: PaperFuturesClient | null;
  onTransferred: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [direction, setDirection] = useState<PaperTransferType>('SPOT_TO_FUTURES');
  const [amount, setAmount] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const draft = useRef<{ key: string; clientRef: string } | null>(null);

  const available = account
    ? direction === 'SPOT_TO_FUTURES'
      ? account.spotAvailable
      : account.availableBalance
    : null;
  const valid = isDecimalInput(amount) && isPositive(parseFixed(amount) ?? ZERO);
  const over = available !== null && valid && compareDecimal(amount, available) > 0;

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!client || submitting || !valid || over) return;
    const key = `${direction}:${amount}`;
    if (draft.current?.key !== key) draft.current = { key, clientRef: crypto.randomUUID() };
    setSubmitting(true);
    setError(null);
    try {
      await client.transfer({ type: direction, amount, clientRef: draft.current.clientRef });
      draft.current = null;
      setOpen(false);
      setAmount('');
      onTransferred();
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSubmitting(false);
    }
  }

  const sideLabel = (d: PaperTransferType) => (d === 'SPOT_TO_FUTURES' ? 'Spot → Futures' : 'Futures → Spot');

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
          Transfer
        </button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className={DIALOG_OVERLAY} />
        <Dialog.Content className={DIALOG_CONTENT}>
          <Dialog.Title className="text-[15px] font-semibold text-[var(--color-text-primary)]">
            Transfer USDT
          </Dialog.Title>
          <Dialog.Description className="mt-2 text-[13px] leading-relaxed text-[var(--color-text-secondary)]">
            Move virtual USDT between your spot account and your futures wallet. Transfers never
            count as profit or loss.
          </Dialog.Description>

          <form onSubmit={submit} noValidate className="mt-4 flex flex-col gap-3">
            <div className="grid grid-cols-2 gap-1.5" role="radiogroup" aria-label="Direction">
              {(['SPOT_TO_FUTURES', 'FUTURES_TO_SPOT'] as const).map((d) => (
                <button
                  key={d}
                  type="button"
                  role="radio"
                  aria-checked={direction === d}
                  onClick={() => {
                    setDirection(d);
                    setError(null);
                  }}
                  className={`rounded border py-1.5 text-[12px] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                    direction === d
                      ? 'border-[var(--color-warn)] text-[var(--color-text-primary)]'
                      : 'border-[var(--color-desk-border)] text-[var(--color-text-secondary)] hover:border-[var(--color-border-focus)]'
                  }`}
                >
                  {sideLabel(d)}
                </button>
              ))}
            </div>
            <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-[12px]">
              <dt className="text-[var(--color-text-dim)]">Spot available</dt>
              <dd className="text-right tabular-nums text-[var(--color-text-primary)]">
                {account ? `${formatQuote(account.spotAvailable)} USDT` : '—'}
              </dd>
              <dt className="text-[var(--color-text-dim)]">Futures available</dt>
              <dd className="text-right tabular-nums text-[var(--color-text-primary)]">
                {account ? `${formatQuote(account.availableBalance)} USDT` : '—'}
              </dd>
            </dl>
            <div className="flex items-center gap-2">
              <div className="flex-1">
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
                />
              </div>
              <button
                type="button"
                disabled={available === null}
                onClick={() => available !== null && setAmount(clampInputDecimals(available, QUOTE_DECIMALS))}
                className="rounded px-2 py-1 text-[12px] text-[var(--color-accent)] hover:text-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
              >
                Max
              </button>
            </div>
            <div aria-live="polite" className="min-h-4 text-[12px]">
              {over && available !== null ? (
                <p className="text-[var(--color-ask)]">Only {formatQuote(available)} USDT is free to move that way.</p>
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
                disabled={!client || submitting || !valid || over}
                className="rounded bg-[var(--color-bid)] px-3 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
              >
                {submitting ? 'Transferring…' : 'Transfer'}
              </button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
