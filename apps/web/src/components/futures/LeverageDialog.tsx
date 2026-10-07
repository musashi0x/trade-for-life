'use client';

import { useState } from 'react';
import { Dialog, Slider } from 'radix-ui';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { describePaperError } from '@/lib/paper/errors';
import { clampLeverage } from '@/lib/futures/display';
import { DIALOG_CONTENT, DIALOG_OVERLAY, SECONDARY_BUTTON } from '@/components/trade/ResetAccountDialog';

const STEP_BUTTON =
  'flex h-9 w-9 items-center justify-center rounded text-[16px] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-40';

/** Slider marks, as on Binance: 1×, then quarters of the maximum. */
function marks(max: number): number[] {
  const out = new Set([1]);
  for (const f of [0.25, 0.5, 0.75, 1]) out.add(Math.max(1, Math.round(max * f)));
  return [...out].sort((a, b) => a - b);
}

/**
 * Binance's "Adjust Leverage" dialog: a value box with − and +, a slider from 1× to the
 * symbol's maximum, and Confirm. The trigger is the leverage chip at the top of the order form.
 * While the symbol has a position or open orders the server refuses a change, so the chip says
 * so instead of opening a dialog that cannot succeed.
 */
export function LeverageDialog({
  symbol,
  leverage,
  maxLeverage,
  locked,
  client,
  onChanged,
}: {
  symbol: string;
  leverage: number;
  maxLeverage: number;
  /** A position or open orders on the symbol pin its leverage. */
  locked: boolean;
  client: PaperFuturesClient | null;
  onChanged: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState(leverage);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function confirm() {
    if (!client || saving) return;
    setSaving(true);
    setError(null);
    try {
      await client.setLeverage({ symbol, leverage: clampLeverage(draft, maxLeverage) });
      setOpen(false);
      onChanged();
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        if (saving) return;
        if (next) setDraft(leverage);
        setOpen(next);
        setError(null);
      }}
    >
      <Dialog.Trigger asChild>
        <button
          type="button"
          disabled={!client}
          title={locked ? `Leverage changes need no open position or orders on ${symbol}` : 'Adjust leverage'}
          className="flex-1 rounded bg-[var(--color-desk-field)] py-1.5 text-[12px] font-semibold text-[var(--color-text-primary)] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
        >
          {leverage}x
        </button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className={DIALOG_OVERLAY} />
        <Dialog.Content className={DIALOG_CONTENT}>
          <Dialog.Title className="text-[15px] font-semibold text-[var(--color-text-primary)]">Adjust Leverage</Dialog.Title>
          <Dialog.Description className="mt-1 text-[12px] text-[var(--color-text-dim)]">
            {symbol} Perpetual · isolated · up to {maxLeverage}x
          </Dialog.Description>

          <div className="mt-4 flex items-center rounded bg-[var(--color-desk-field)]">
            <button
              type="button"
              aria-label="Decrease leverage"
              disabled={locked || draft <= 1}
              onClick={() => setDraft((d) => clampLeverage(d - 1, maxLeverage))}
              className={STEP_BUTTON}
            >
              −
            </button>
            <input
              aria-label="Leverage"
              inputMode="numeric"
              value={`${draft}x`}
              disabled={locked}
              onChange={(e) => {
                const n = Number(e.target.value.replace(/[^0-9]/g, ''));
                setDraft(clampLeverage(n || 1, maxLeverage));
              }}
              className="min-w-0 flex-1 bg-transparent text-center text-[15px] font-semibold tabular-nums text-[var(--color-text-primary)] outline-none disabled:opacity-60"
            />
            <button
              type="button"
              aria-label="Increase leverage"
              disabled={locked || draft >= maxLeverage}
              onClick={() => setDraft((d) => clampLeverage(d + 1, maxLeverage))}
              className={STEP_BUTTON}
            >
              +
            </button>
          </div>

          <Slider.Root
            value={[draft]}
            min={1}
            max={Math.max(1, maxLeverage)}
            step={1}
            disabled={locked}
            onValueChange={([v]) => setDraft(clampLeverage(v ?? 1, maxLeverage))}
            className="relative mt-5 flex h-4 touch-none select-none items-center data-[disabled]:opacity-50"
          >
            <Slider.Track className="relative h-1 grow rounded-full bg-[var(--color-desk-border)]">
              <Slider.Range className="absolute h-full rounded-full bg-[var(--color-text-secondary)]" />
            </Slider.Track>
            <Slider.Thumb
              aria-label="Leverage"
              className="block h-3.5 w-3.5 rotate-45 border-2 border-[var(--color-text-primary)] bg-[var(--color-desk-panel)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            />
          </Slider.Root>
          <div className="mt-1.5 flex justify-between text-[11px] tabular-nums text-[var(--color-text-dim)]">
            {marks(maxLeverage).map((m) => (
              <button
                key={m}
                type="button"
                disabled={locked}
                onClick={() => setDraft(m)}
                className="rounded hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
              >
                {m}x
              </button>
            ))}
          </div>

          <p className="mt-4 text-[12px] leading-relaxed text-[var(--color-text-secondary)]">
            {locked
              ? `${symbol} has an open position or open orders, so its leverage is fixed until they are closed.`
              : 'Higher leverage needs less margin and puts the liquidation price closer to entry.'}
          </p>
          <div aria-live="polite" className="min-h-4 text-[12px]">
            {error && (
              <p role="alert" className="text-[var(--color-ask)]">
                {error}
              </p>
            )}
          </div>
          <div className="mt-2 flex justify-end gap-2">
            <Dialog.Close asChild>
              <button type="button" disabled={saving} className={SECONDARY_BUTTON}>
                Cancel
              </button>
            </Dialog.Close>
            <button
              type="button"
              onClick={() => void confirm()}
              disabled={!client || saving || locked || draft === leverage}
              className="rounded bg-[var(--color-warn)] px-4 py-1.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
            >
              {saving ? 'Saving…' : 'Confirm'}
            </button>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
