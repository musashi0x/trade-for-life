'use client';

import { useEffect, useImperativeHandle, useState } from 'react';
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
import { FUTURES_ORDER_TYPE_LABEL, marginCost, maxOpenQuantity, quantityStep } from '@/lib/futures/display';
import { baseOf } from '@/lib/trade/display';
import { percentOfBalance, snapPrice, snapQuantity } from '@/lib/trade/orderMath';
import { PercentSlider } from '@/components/trade/PercentSlider';
import { TradeField } from '@/components/trade/TradeField';
import { LeverageDialog } from './LeverageDialog';

/** Lets the page put a price into the form, as a click on the order book does. */
export interface FuturesOrderFormHandle {
  setPrice(price: string): void;
}

const TYPE_TAB = 'relative whitespace-nowrap pb-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)]';
const TYPE_TAB_ACTIVE =
  'font-semibold text-[var(--color-text-primary)] after:absolute after:inset-x-0 after:-bottom-px after:h-0.5 after:bg-[var(--color-warn)]';
const TYPE_TAB_IDLE = 'text-[var(--color-text-dim)] hover:text-[var(--color-text-primary)]';

/**
 * How long a placement confirmation stays up. It describes the moment of placing, so it must not
 * linger once the order has filled or been cancelled from the dock; the dock is where an order's
 * current state lives.
 */
const NOTICE_MS = 4_000;

const CHIP =
  'flex-1 rounded bg-[var(--color-desk-field)] py-1.5 text-center text-[12px] font-semibold text-[var(--color-text-primary)]';

/**
 * The futures order form, laid out like Binance USDⓈ-M in one-way mode: the margin-mode and
 * leverage chips, Limit / Market / Stop Market / Take Profit Market, the available balance,
 * price or stop, size with a slider over what the balance can open at this leverage, the
 * reduce-only and close-position flags, and Buy/Long and Sell/Short each with its cost and max.
 *
 * Inputs snap to the symbol's tick and step on blur; the server re-validates everything and its
 * messages, which name the value and the limit, are shown as they are. Cost (size × price ÷
 * leverage) and Max ignore fees: they are estimates, and the server computes what it takes.
 */
export function FuturesOrderForm({
  ref,
  symbol,
  rules,
  account,
  premium,
  client,
  hasOpenOrders,
  onPlaced,
}: {
  ref?: React.Ref<FuturesOrderFormHandle>;
  symbol: string;
  rules: PaperFuturesRules | null;
  account: PaperFuturesAccount | null;
  premium: FuturesPremiumIndex | null;
  client: PaperFuturesClient | null;
  /** Whether the symbol has resting orders, which lock leverage like a position does. */
  hasOpenOrders: boolean;
  onPlaced: () => void;
}) {
  const [type, setType] = useState<PaperFuturesOrderType>('LIMIT');
  const [price, setPrice] = useState('');
  const [stopPrice, setStopPrice] = useState('');
  const [quantity, setQuantity] = useState('');
  const [workingType, setWorkingType] = useState<PaperWorkingType>('CONTRACT_PRICE');
  const [reduceOnly, setReduceOnly] = useState(false);
  const [closePosition, setClosePosition] = useState(false);
  const [submitting, setSubmitting] = useState<PaperFuturesSide | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  useEffect(() => {
    if (notice === null) return;
    const id = window.setTimeout(() => setNotice(null), NOTICE_MS);
    return () => window.clearTimeout(id);
  }, [notice]);

  useImperativeHandle(
    ref,
    () => ({
      setPrice(next: string) {
        const snapped = snapPrice(next, rules?.tickSize);
        if (type === 'MARKET') setType('LIMIT');
        if (type === 'STOP_MARKET' || type === 'TAKE_PROFIT_MARKET') setStopPrice(snapped);
        else setPrice(snapped);
        setError(null);
      },
    }),
    [type, rules?.tickSize],
  );

  const isStop = type === 'STOP_MARKET' || type === 'TAKE_PROFIT_MARKET';
  const maxLeverage = rules?.maxLeverage ?? 1;
  const leverage = account?.leverage[symbol] ?? Math.min(account?.defaultLeverage ?? 20, maxLeverage);
  const locked = (account?.positions.some((p) => p.symbol === symbol) ?? false) || hasOpenOrders;
  const step = quantityStep(type, rules);
  const lastPrice = premium?.lastPrice ?? null;
  const refPrice = type === 'LIMIT' ? price || null : isStop ? stopPrice || null : lastPrice;
  const cost = closePosition ? null : marginCost(quantity, refPrice, leverage);
  const available = account?.availableBalance ?? null;
  const max = maxOpenQuantity({ available, price: refPrice, leverage, step });
  const pct = percentOfBalance(quantity || null, max ?? '0');
  const base = baseOf(symbol);

  function chooseType(next: PaperFuturesOrderType) {
    setType(next);
    setClosePosition(false);
    setError(null);
  }

  function onSlide(next: number) {
    const q = maxOpenQuantity({ available, price: refPrice, leverage, step, pct: next });
    if (q !== null) setQuantity(next === 0 ? '' : q);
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
  const disabled = !client || !rules || !inputsReady || submitting !== null;

  return (
    <section aria-label="Place a futures order" className="flex min-h-0 flex-col gap-3 p-3">
      <div className="flex gap-2">
        <span className={CHIP} title="Paper futures trade isolated margin in one-way mode">
          Isolated
        </span>
        <LeverageDialog
          key={`${symbol}:${leverage}`}
          symbol={symbol}
          leverage={leverage}
          maxLeverage={maxLeverage}
          locked={locked}
          client={rules ? client : null}
          onChanged={onPlaced}
        />
      </div>

      <div role="tablist" aria-label="Order type" className="flex items-end gap-4 border-b border-[var(--color-desk-border)] text-[13px]">
        {(['LIMIT', 'MARKET'] as const).map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={type === t}
            onClick={() => chooseType(t)}
            className={`${TYPE_TAB} ${type === t ? TYPE_TAB_ACTIVE : TYPE_TAB_IDLE}`}
          >
            {FUTURES_ORDER_TYPE_LABEL[t]}
          </button>
        ))}
        {/* Binance folds its conditional types into one tab with a menu; a select does the same. */}
        <span role="tab" aria-selected={isStop} className={`${TYPE_TAB} ${isStop ? TYPE_TAB_ACTIVE : TYPE_TAB_IDLE} focus-within:ring-2 focus-within:ring-[var(--color-accent)]`}>
          {FUTURES_ORDER_TYPE_LABEL[isStop ? type : 'STOP_MARKET']}
          <span aria-hidden className="ml-1 text-[9px]">
            ▼
          </span>
          <label className="sr-only" htmlFor="futures-conditional-type">
            Conditional order type
          </label>
          {/* Invisible over the label, so the tab is as wide as its text and still opens the menu. */}
          <select
            id="futures-conditional-type"
            value={isStop ? type : ''}
            onChange={(e) => chooseType(e.target.value as PaperFuturesOrderType)}
            className="absolute inset-0 cursor-pointer opacity-0 outline-none [&>option]:bg-[var(--color-desk-panel)] [&>option]:text-[var(--color-text-primary)]"
          >
            {!isStop && (
              <option value="" disabled hidden>
                Stop Market
              </option>
            )}
            <option value="STOP_MARKET">Stop Market</option>
            <option value="TAKE_PROFIT_MARKET">Take Profit Market</option>
          </select>
        </span>
      </div>

      <div className="flex items-center justify-between text-[12px]">
        <span className="text-[var(--color-text-dim)]">Avbl</span>
        <span className="tabular-nums text-[var(--color-text-primary)]">
          {available !== null ? `${formatQuote(available)} USDT` : '—'}
        </span>
      </div>

      {isStop && (
        <div className="flex gap-2">
          <div className="min-w-0 flex-1">
            <TradeField
              label="Stop Price"
              unit="USDT"
              value={stopPrice}
              onChange={setStopPrice}
              onBlur={() => setStopPrice((p) => snapPrice(p, rules?.tickSize))}
            />
          </div>
          <label className="sr-only" htmlFor="futures-working-type">
            Trigger on
          </label>
          <select
            id="futures-working-type"
            value={workingType}
            onChange={(e) => setWorkingType(e.target.value as PaperWorkingType)}
            className="h-9 rounded bg-[var(--color-desk-field)] px-2 text-[12px] text-[var(--color-text-primary)] outline-none focus:ring-2 focus:ring-[var(--color-accent)]"
          >
            <option value="CONTRACT_PRICE">Last</option>
            <option value="MARK_PRICE">Mark</option>
          </select>
        </div>
      )}
      {type === 'LIMIT' && (
        <div className="flex gap-2">
          <div className="min-w-0 flex-1">
            <TradeField
              label="Price"
              unit="USDT"
              value={price}
              onChange={setPrice}
              onBlur={() => setPrice((p) => snapPrice(p, rules?.tickSize))}
            />
          </div>
          <button
            type="button"
            disabled={!lastPrice}
            onClick={() => lastPrice && setPrice(snapPrice(lastPrice, rules?.tickSize))}
            className="h-9 rounded bg-[var(--color-desk-field)] px-2.5 text-[12px] text-[var(--color-text-secondary)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
          >
            Last
          </button>
        </div>
      )}
      {type === 'MARKET' && <TradeField label="Price" unit="USDT" value="Market Price" readOnly />}

      {!closePosition && (
        <>
          <TradeField
            label="Size"
            unit={base}
            value={quantity}
            onChange={setQuantity}
            onBlur={() => setQuantity((q) => snapQuantity(q, step))}
          />
          <PercentSlider
            value={pct}
            onChange={onSlide}
            disabled={!rules || max === null}
            tone="bid"
            label="Size as a share of what the available balance opens at this leverage"
          />
        </>
      )}

      <div className="flex flex-col gap-1.5 text-[12px] text-[var(--color-text-secondary)]">
        {!closePosition && (
          <label className="flex items-center gap-1.5">
            <input type="checkbox" checked={reduceOnly} onChange={(e) => setReduceOnly(e.target.checked)} />
            Reduce-Only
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
            Close Position
          </label>
        )}
      </div>

      <div className="grid grid-cols-2 gap-2">
        {(['BUY', 'SELL'] as const).map((side) => (
          <div key={side} className="flex flex-col gap-1.5">
            <button
              type="button"
              disabled={disabled}
              onClick={() => void place(side)}
              className={`rounded py-2.5 text-[13px] font-semibold text-[var(--color-on-signal)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50 ${
                side === 'BUY' ? 'bg-[var(--color-bid)]' : 'bg-[var(--color-ask)]'
              }`}
            >
              {submitting === side ? 'Placing…' : side === 'BUY' ? 'Buy/Long' : 'Sell/Short'}
            </button>
            <dl className="grid grid-cols-[auto_1fr] gap-x-2 gap-y-0.5 text-[11px]">
              <dt className="text-[var(--color-text-dim)]">Cost</dt>
              <dd className="text-right tabular-nums text-[var(--color-text-primary)]">
                {cost ? `${formatQuote(cost)} USDT` : '—'}
              </dd>
              <dt className="text-[var(--color-text-dim)]">Max</dt>
              <dd className="text-right tabular-nums text-[var(--color-text-primary)]">
                {max !== null ? `${max} ${base}` : '—'}
              </dd>
            </dl>
          </div>
        ))}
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
    </section>
  );
}
