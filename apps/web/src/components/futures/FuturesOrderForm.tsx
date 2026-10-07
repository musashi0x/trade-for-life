'use client';

import { useState } from 'react';
import type {
  FuturesPremiumIndex,
  PaperFuturesAccount,
  PaperFuturesOrderRequest,
  PaperFuturesOrderType,
  PaperFuturesRules,
  PaperFuturesSide,
  PaperWorkingType,
} from '@trade-for-life/contracts';
import type { PaperFuturesClient } from '@/lib/api/paperFuturesClient';
import { formatQuote } from '@/lib/paper/decimal';
import { describePaperError } from '@/lib/paper/errors';
import {
  FUTURES_ORDER_TYPE_LABEL,
  clampLeverage,
  marginCost,
  quantityStep,
} from '@/lib/futures/display';
import { snapPrice, snapQuantity } from '@/lib/trade/orderMath';
import { PanelHeader } from '@/components/trade/Panel';
import { TradeField } from '@/components/trade/TradeField';

const TYPES: PaperFuturesOrderType[] = ['MARKET', 'LIMIT', 'STOP_MARKET', 'TAKE_PROFIT_MARKET'];

/**
 * The futures order form: leverage, order type, price or stop, size, and Buy/Long or Sell/Short.
 *
 * Inputs snap to the symbol's tick and step on blur; the server re-validates everything and its
 * messages, which name the value and the limit, are shown as they are. The margin shown under
 * the size is an estimate (size × price ÷ leverage); the server computes what it takes.
 */
export function FuturesOrderForm({
  symbol,
  rules,
  account,
  premium,
  client,
  hasOpenOrders,
  onPlaced,
}: {
  symbol: string;
  rules: PaperFuturesRules | null;
  account: PaperFuturesAccount | null;
  premium: FuturesPremiumIndex | null;
  client: PaperFuturesClient | null;
  /** Whether the symbol has resting orders, which lock leverage like a position does. */
  hasOpenOrders: boolean;
  onPlaced: () => void;
}) {
  const [type, setType] = useState<PaperFuturesOrderType>('MARKET');
  const [price, setPrice] = useState('');
  const [stopPrice, setStopPrice] = useState('');
  const [quantity, setQuantity] = useState('');
  const [workingType, setWorkingType] = useState<PaperWorkingType>('CONTRACT_PRICE');
  const [reduceOnly, setReduceOnly] = useState(false);
  const [closePosition, setClosePosition] = useState(false);
  const [submitting, setSubmitting] = useState<PaperFuturesSide | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [leverageDraft, setLeverageDraft] = useState<string | null>(null);
  const [savingLeverage, setSavingLeverage] = useState(false);

  const isStop = type === 'STOP_MARKET' || type === 'TAKE_PROFIT_MARKET';
  const maxLeverage = rules?.maxLeverage ?? 1;
  const leverage = account?.leverage[symbol] ?? Math.min(account?.defaultLeverage ?? 20, maxLeverage);
  const locked = (account?.positions.some((p) => p.symbol === symbol) ?? false) || hasOpenOrders;
  const step = quantityStep(type, rules);
  const refPrice = type === 'LIMIT' ? price : isStop ? stopPrice : premium?.lastPrice ?? null;
  const cost = closePosition ? null : marginCost(quantity, refPrice, leverage);

  async function saveLeverage() {
    if (!client || leverageDraft === null) return;
    const next = clampLeverage(Number(leverageDraft), maxLeverage);
    setSavingLeverage(true);
    setError(null);
    try {
      await client.setLeverage({ symbol, leverage: next });
      setLeverageDraft(null);
      onPlaced();
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSavingLeverage(false);
    }
  }

  async function place(side: PaperFuturesSide) {
    if (!client || submitting) return;
    const order: PaperFuturesOrderRequest = { symbol, side, type };
    if (!closePosition) order.quantity = quantity;
    if (type === 'LIMIT') order.price = price;
    if (isStop) {
      order.stopPrice = stopPrice;
      order.workingType = workingType;
      if (closePosition) order.closePosition = true;
    }
    if (reduceOnly && !closePosition) order.reduceOnly = true;

    setSubmitting(side);
    setError(null);
    setNotice(null);
    try {
      const res = await client.placeOrder(order);
      setNotice(
        res.order.status === 'NEW'
          ? `${FUTURES_ORDER_TYPE_LABEL[type]} order placed.`
          : res.order.status === 'FILLED'
            ? 'Order filled.'
            : `Order ${res.order.status.toLowerCase()}.`,
      );
      if (!isStop && type !== 'LIMIT') setQuantity('');
      onPlaced();
    } catch (err) {
      setError(describePaperError(err));
    } finally {
      setSubmitting(null);
    }
  }

  const inputsReady =
    (closePosition || quantity !== '') && (type !== 'LIMIT' || price !== '') && (!isStop || stopPrice !== '');

  return (
    <section aria-label="Place a futures order" className="flex min-h-0 flex-col">
      <PanelHeader title="Order">
        <span className="text-[12px] text-[var(--color-text-dim)]">Isolated</span>
      </PanelHeader>
      <div className="flex flex-col gap-3 p-3">
        <div className="flex items-center gap-2">
          <label htmlFor="futures-leverage" className="text-[12px] text-[var(--color-text-dim)]">
            Leverage
          </label>
          <input
            id="futures-leverage"
            type="number"
            min={1}
            max={maxLeverage}
            value={leverageDraft ?? String(leverage)}
            disabled={locked || !rules}
            onChange={(e) => setLeverageDraft(e.target.value)}
            className="w-16 rounded bg-[var(--color-desk-field)] px-2 py-1 text-right text-[13px] tabular-nums text-[var(--color-text-primary)] outline-none focus:ring-2 focus:ring-[var(--color-accent)] disabled:opacity-60"
          />
          <span className="text-[12px] text-[var(--color-text-muted)]">× (max {maxLeverage}×)</span>
          {leverageDraft !== null && !locked && (
            <button
              type="button"
              onClick={() => void saveLeverage()}
              disabled={savingLeverage}
              className="ml-auto rounded px-2 py-1 text-[12px] text-[var(--color-accent)] hover:text-[var(--color-accent-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
            >
              {savingLeverage ? 'Saving…' : 'Apply'}
            </button>
          )}
        </div>
        {locked && (
          <p className="-mt-1 text-[11px] text-[var(--color-text-dim)]">
            Leverage changes need no open position or orders on {symbol}.
          </p>
        )}

        <div role="tablist" aria-label="Order type" className="flex flex-wrap gap-3 text-[12px]">
          {TYPES.map((t) => (
            <button
              key={t}
              type="button"
              role="tab"
              aria-selected={type === t}
              onClick={() => {
                setType(t);
                setClosePosition(false);
                setError(null);
              }}
              className={`rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] ${
                type === t ? 'font-semibold text-[var(--color-text-primary)]' : 'text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)]'
              }`}
            >
              {FUTURES_ORDER_TYPE_LABEL[t]}
            </button>
          ))}
        </div>

        {type === 'LIMIT' && (
          <TradeField
            label="Price"
            unit="USDT"
            value={price}
            onChange={setPrice}
            onBlur={() => setPrice((p) => snapPrice(p, rules?.tickSize))}
          />
        )}
        {isStop && (
          <>
            <TradeField
              label="Stop"
              unit="USDT"
              value={stopPrice}
              onChange={setStopPrice}
              onBlur={() => setStopPrice((p) => snapPrice(p, rules?.tickSize))}
            />
            <label className="flex items-center gap-2 text-[12px] text-[var(--color-text-secondary)]">
              Trigger on
              <select
                value={workingType}
                onChange={(e) => setWorkingType(e.target.value as PaperWorkingType)}
                className="rounded bg-[var(--color-desk-field)] px-2 py-1 text-[12px] text-[var(--color-text-primary)] outline-none focus:ring-2 focus:ring-[var(--color-accent)]"
              >
                <option value="CONTRACT_PRICE">Last price</option>
                <option value="MARK_PRICE">Mark price</option>
              </select>
            </label>
          </>
        )}
        {!closePosition && (
          <TradeField
            label="Size"
            unit={symbol.replace(/USDT$/, '')}
            value={quantity}
            onChange={setQuantity}
            onBlur={() => setQuantity((q) => snapQuantity(q, step))}
          />
        )}

        <div className="flex flex-wrap gap-4 text-[12px] text-[var(--color-text-secondary)]">
          {!closePosition && (
            <label className="flex items-center gap-1.5">
              <input type="checkbox" checked={reduceOnly} onChange={(e) => setReduceOnly(e.target.checked)} />
              Reduce-only
            </label>
          )}
          {isStop && (
            <label className="flex items-center gap-1.5">
              <input
                type="checkbox"
                checked={closePosition}
                onChange={(e) => {
                  setClosePosition(e.target.checked);
                  if (e.target.checked) setReduceOnly(false);
                }}
              />
              Close position
            </label>
          )}
        </div>

        <dl className="grid grid-cols-2 gap-y-1 text-[12px]">
          <dt className="text-[var(--color-text-dim)]">Available</dt>
          <dd className="text-right tabular-nums text-[var(--color-text-primary)]">
            {account ? `${formatQuote(account.availableBalance)} USDT` : '—'}
          </dd>
          <dt className="text-[var(--color-text-dim)]">Margin (est.)</dt>
          <dd className="text-right tabular-nums text-[var(--color-text-primary)]">{cost ? `${formatQuote(cost)} USDT` : '—'}</dd>
        </dl>

        <div className="grid grid-cols-2 gap-2">
          <button
            type="button"
            disabled={!client || !rules || !inputsReady || submitting !== null}
            onClick={() => void place('BUY')}
            className="rounded bg-[var(--color-bid)] py-2 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
          >
            {submitting === 'BUY' ? 'Placing…' : 'Buy / Long'}
          </button>
          <button
            type="button"
            disabled={!client || !rules || !inputsReady || submitting !== null}
            onClick={() => void place('SELL')}
            className="rounded bg-[var(--color-ask)] py-2 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
          >
            {submitting === 'SELL' ? 'Placing…' : 'Sell / Short'}
          </button>
        </div>

        <div aria-live="polite" className="min-h-4 text-[12px]">
          {error ? (
            <p role="alert" className="text-[var(--color-ask)]">
              {error}
            </p>
          ) : notice ? (
            <p className="text-[var(--color-text-secondary)]">{notice}</p>
          ) : null}
        </div>
        <p className="text-[11px] leading-relaxed text-[var(--color-text-dim)]">
          Simulated. Liquidation and stops are checked on 1-second price samples, so a wick between
          two samples can be missed where Binance would act on it.
          {rules && rules.bracketSource !== 'LIVE' && ' Leverage brackets come from a stored table.'}
        </p>
      </div>
    </section>
  );
}
