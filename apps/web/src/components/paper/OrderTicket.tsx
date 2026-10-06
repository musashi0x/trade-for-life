'use client';

import { useId, useRef, useState } from 'react';
import type {
  PaperOrderType,
  PaperSide,
  PlacePaperOrderRequest,
  PlacePaperOrderResponse,
} from '@trade-for-life/contracts';
import type { PaperClient } from '@/lib/api/paperClient';
import { describePaperError } from '@/lib/paper/errors';
import { formatPrice, formatQuantity, isDecimalInput } from '@/lib/paper/decimal';

type SizeMode = 'quantity' | 'quote';

const FIELD =
  'w-full rounded border border-[var(--color-border-subtle)] bg-[var(--color-surface)] px-2.5 py-1.5 text-sm tabular-nums text-[var(--color-text-primary)] placeholder:text-[var(--color-text-faint)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]';

function Segmented<T extends string>({
  label,
  value,
  options,
  onChange,
  tone,
}: {
  label: string;
  value: T;
  options: readonly { value: T; label: string }[];
  onChange: (v: T) => void;
  tone?: (v: T) => string | undefined;
}) {
  return (
    <div
      role="radiogroup"
      aria-label={label}
      className="grid auto-cols-fr grid-flow-col gap-1 rounded-md bg-[var(--color-surface-raised)] p-1"
    >
      {options.map((o) => {
        const active = o.value === value;
        return (
          <button
            key={o.value}
            type="button"
            role="radio"
            aria-checked={active}
            onClick={() => onChange(o.value)}
            className="rounded px-2 py-1 text-sm font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            style={
              active
                ? {
                    backgroundColor: tone?.(o.value) ?? 'var(--color-accent)',
                    color: '#fff',
                  }
                : { color: 'var(--color-text-muted)' }
            }
          >
            {o.label}
          </button>
        );
      })}
    </div>
  );
}

/**
 * Places a simulated order.
 *
 * The form sends exactly what was typed, as strings. The server owns tick size, lot step,
 * minimum notional and balance checks, and its `PAPER_*` code comes back as the message
 * under the form. The only checks here are "is this a number at all" so an empty box does
 * not cost a round trip.
 */
export function OrderTicket({
  client,
  onPlaced,
}: {
  client: PaperClient | null;
  onPlaced: () => void;
}) {
  const uid = useId();
  const [symbol, setSymbol] = useState('BTCUSDT');
  const [side, setSide] = useState<PaperSide>('BUY');
  const [type, setType] = useState<PaperOrderType>('MARKET');
  const [sizeMode, setSizeMode] = useState<SizeMode>('quantity');
  const [quantity, setQuantity] = useState('');
  const [quote, setQuote] = useState('');
  const [price, setPrice] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  // One idempotency key per draft. A resubmit after a timeout reuses it, so the server
  // returns the order it already accepted instead of placing a second one. Any edit makes it
  // a different order and the key is dropped.
  const draftId = useRef<string | null>(null);
  const touch = () => {
    draftId.current = null;
    setError(null);
    setNotice(null);
  };

  // A quote amount is only offered for market buys; other orders are sized in base units.
  const canUseQuote = type === 'MARKET' && side === 'BUY';
  const effectiveMode: SizeMode = canUseQuote ? sizeMode : 'quantity';

  async function submit(event: React.FormEvent) {
    event.preventDefault();
    if (!client || submitting) return;

    const sym = symbol.trim().toUpperCase();
    const size = (effectiveMode === 'quote' ? quote : quantity).trim();
    if (!sym) return setError('Enter a symbol, for example BTCUSDT.');
    if (!isDecimalInput(size)) {
      return setError(
        effectiveMode === 'quote'
          ? 'Enter the amount to spend as a number.'
          : 'Enter the quantity as a number.',
      );
    }
    if (type === 'LIMIT' && !isDecimalInput(price))
      return setError('Enter the limit price as a number.');

    const request: PlacePaperOrderRequest = {
      symbol: sym,
      side,
      type,
      ...(effectiveMode === 'quote' ? { quoteQuantity: size } : { quantity: size }),
      ...(type === 'LIMIT' ? { price: price.trim() } : {}),
      clientOrderId: (draftId.current ??= crypto.randomUUID()),
    };

    setSubmitting(true);
    setError(null);
    setNotice(null);
    try {
      const result = await client.placeOrder(request);
      draftId.current = null;
      setNotice(describePlacement(result));
      setQuantity('');
      setQuote('');
      onPlaced();
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSubmitting(false);
    }
  }

  const sizeId = `${uid}-size`;
  const verb = side === 'BUY' ? 'Buy' : 'Sell';
  const submitLabel = `${verb} ${symbol.trim().toUpperCase()}`.trim() + ' (simulated)';
  return (
    <form onSubmit={submit} noValidate className="space-y-3" aria-label="Order ticket">
      <div className="grid grid-cols-2 gap-3">
        <Segmented
          label="Side"
          value={side}
          options={[
            { value: 'BUY', label: 'Buy' },
            { value: 'SELL', label: 'Sell' },
          ]}
          onChange={(v) => {
            touch();
            setSide(v);
          }}
          tone={(v) => (v === 'BUY' ? 'var(--color-up)' : 'var(--color-down)')}
        />
        <Segmented
          label="Order type"
          value={type}
          options={[
            { value: 'MARKET', label: 'Market' },
            { value: 'LIMIT', label: 'Limit' },
          ]}
          onChange={(v) => {
            touch();
            setType(v);
          }}
        />
      </div>

      <div>
        <label
          htmlFor={`${uid}-symbol`}
          className="mb-1 block text-xs text-[var(--color-text-dim)]"
        >
          Symbol
        </label>
        <input
          id={`${uid}-symbol`}
          value={symbol}
          onChange={(e) => {
            touch();
            setSymbol(e.target.value.toUpperCase());
          }}
          autoCapitalize="characters"
          autoComplete="off"
          spellCheck={false}
          placeholder="BTCUSDT"
          className={FIELD}
        />
      </div>

      {type === 'LIMIT' && (
        <div>
          <label
            htmlFor={`${uid}-price`}
            className="mb-1 block text-xs text-[var(--color-text-dim)]"
          >
            Limit price (USDT)
          </label>
          <input
            id={`${uid}-price`}
            value={price}
            onChange={(e) => {
              touch();
              setPrice(e.target.value);
            }}
            inputMode="decimal"
            autoComplete="off"
            placeholder="0.00"
            className={FIELD}
          />
        </div>
      )}

      <div>
        <div className="mb-1 flex items-center justify-between gap-2">
          <label htmlFor={sizeId} className="text-xs text-[var(--color-text-dim)]">
            {effectiveMode === 'quote' ? 'Amount to spend (USDT)' : 'Quantity'}
          </label>
          {canUseQuote && (
            <button
              type="button"
              onClick={() => {
                touch();
                setSizeMode(effectiveMode === 'quote' ? 'quantity' : 'quote');
              }}
              className="rounded text-xs text-[var(--color-accent)] hover:text-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]"
            >
              {effectiveMode === 'quote' ? 'Enter quantity instead' : 'Enter USDT amount instead'}
            </button>
          )}
        </div>
        <input
          id={sizeId}
          value={effectiveMode === 'quote' ? quote : quantity}
          onChange={(e) => {
            touch();
            if (effectiveMode === 'quote') setQuote(e.target.value);
            else setQuantity(e.target.value);
          }}
          inputMode="decimal"
          autoComplete="off"
          placeholder={effectiveMode === 'quote' ? '100.00' : '0.001'}
          className={FIELD}
        />
      </div>

      <button
        type="submit"
        disabled={!client || submitting}
        className="w-full rounded px-3 py-2 text-sm font-semibold text-white focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
        style={{ backgroundColor: side === 'BUY' ? 'var(--color-up)' : 'var(--color-down)' }}
      >
        {submitting ? 'Placing…' : submitLabel}
      </button>

      <div aria-live="polite" className="min-h-5 text-sm">
        {error && (
          <p role="alert" className="text-[var(--color-down)]">
            {error}
          </p>
        )}
        {notice && !error && <p className="text-[var(--color-up)]">{notice}</p>}
      </div>
    </form>
  );
}

function describePlacement({ order, fill }: PlacePaperOrderResponse): string {
  if (fill) {
    return `Filled ${formatQuantity(fill.quantity)} ${order.symbol} at ${formatPrice(fill.price)} (simulated).`;
  }
  return `Limit order resting: ${order.side} ${formatQuantity(order.quantity)} ${order.symbol}${
    order.price ? ` at ${formatPrice(order.price)}` : ''
  }.`;
}
