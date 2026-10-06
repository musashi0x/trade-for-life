'use client';

import { useRef } from 'react';
import type { PaperOrderList, PlacePaperOrderResponse } from '@trade-for-life/contracts';
import { formatPrice, formatQuantity } from '@/lib/paper/decimal';
import { ORDER_TYPE_LABEL } from '@/lib/trade/display';

/** Shown on every form that places a stop. */
export const STOP_NOTE =
  'Stops are checked against 1-second price samples and can miss very fast wicks.';

/** What post-only means here. */
export const POST_ONLY_NOTE =
  'Rejected if it would trade immediately; checked against the last price, not the book.';

/**
 * One idempotency key per draft. A resubmit of the same order (after a timeout, say) reuses
 * it, so the server returns the order it already accepted instead of placing a second. The key
 * is bound to the request it was minted for, so any edit (typing, the slider, a book click)
 * makes a different order and gets a fresh key. Cleared once the server has answered.
 */
export function useDraftKey() {
  const draft = useRef<{ signature: string; id: string } | null>(null);
  return {
    keyFor(body: unknown): string {
      const signature = JSON.stringify(body);
      if (draft.current?.signature !== signature) {
        draft.current = { signature, id: crypto.randomUUID() };
      }
      return draft.current.id;
    },
    clear() {
      draft.current = null;
    },
  };
}

export function SummaryRow({
  label,
  value,
  tone = 'normal',
}: {
  label: string;
  value: string;
  tone?: 'normal' | 'bad';
}) {
  return (
    <div className="flex items-baseline justify-between gap-2 text-[12px]">
      <span className="text-[var(--color-text-dim)]">{label}</span>
      <span
        className={`tabular-nums ${tone === 'bad' ? 'text-[var(--color-ask)]' : 'text-[var(--color-text-primary)]'}`}
      >
        {value}
      </span>
    </div>
  );
}

/** A one-line note under the fields: neutral, a warning, or a blocking problem. */
export function FormNote({
  id,
  tone = 'dim',
  children,
}: {
  id?: string;
  tone?: 'dim' | 'warn' | 'bad';
  children: React.ReactNode;
}) {
  const color =
    tone === 'bad'
      ? 'text-[var(--color-ask)]'
      : tone === 'warn'
        ? 'text-[var(--color-warn)]'
        : 'text-[var(--color-text-dim)]';
  return (
    <p id={id} className={`text-[11px] leading-snug ${color}`}>
      {children}
    </p>
  );
}

export function SubmitButton({
  side,
  disabled,
  submitting,
  label,
}: {
  side: 'BUY' | 'SELL';
  disabled: boolean;
  submitting: boolean;
  label: string;
}) {
  return (
    <button
      type="submit"
      disabled={disabled}
      className="h-10 rounded text-[14px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] focus-visible:ring-offset-2 focus-visible:ring-offset-[var(--color-desk-panel)] disabled:cursor-not-allowed disabled:opacity-45"
      style={{ backgroundColor: side === 'BUY' ? 'var(--color-bid)' : 'var(--color-ask)' }}
    >
      {submitting ? 'Placing…' : label}
    </button>
  );
}

export function FormMessages({ error, notice }: { error: string | null; notice: string | null }) {
  return (
    <div aria-live="polite" className="min-h-4 text-[12px] leading-snug">
      {error && (
        <p role="alert" className="text-[var(--color-ask)]">
          {error}
        </p>
      )}
      {notice && !error && <p className="text-[var(--color-text-secondary)]">{notice}</p>}
    </div>
  );
}

/** The confirmation line after a single order is accepted. */
export function describePlacement({ order, fill }: PlacePaperOrderResponse): string {
  const what = `${order.side === 'BUY' ? 'buy' : 'sell'} ${formatQuantity(order.quantity)} ${order.symbol}`;
  if (fill) {
    return `Filled ${formatQuantity(fill.quantity)} ${order.symbol} at ${formatPrice(fill.price)} (simulated).`;
  }
  const at = order.price ? ` at ${formatPrice(order.price)}` : '';
  if (!order.isWorking) {
    const trigger = order.stopPrice
      ? `triggers at ${formatPrice(order.stopPrice)}`
      : 'trailing';
    return `${ORDER_TYPE_LABEL[order.type]} placed: ${what}${at}, ${trigger}.`;
  }
  return `${ORDER_TYPE_LABEL[order.type]} resting: ${what}${at}.`;
}

/** The confirmation line after an OCO list is accepted. */
export function describeOco(list: PaperOrderList): string {
  const stop = list.orders.find((o) => o.type === 'STOP_LOSS_LIMIT');
  const limit = list.orders.find((o) => o.type !== 'STOP_LOSS_LIMIT');
  const first = list.orders[0];
  if (!first) return 'OCO placed.';
  const what = `${first.side === 'BUY' ? 'buy' : 'sell'} ${formatQuantity(first.quantity)} ${list.symbol}`;
  const legs = [
    limit?.price ? `limit ${formatPrice(limit.price)}` : null,
    stop?.stopPrice ? `stop ${formatPrice(stop.stopPrice)}` : null,
  ]
    .filter(Boolean)
    .join(' / ');
  return `OCO placed: ${what}${legs ? `, ${legs}` : ''}.`;
}
